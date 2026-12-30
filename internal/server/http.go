package server

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/version"
)

// HTTP. 지키는 것:
//   - 공간은 토큰에서만 온다. 요청의 글에는 계정도 공간도 없고, 있어도 읽지 않는다(cloudapi에 칸이 없다).
//   - 쓴 기기도 토큰에서 온다(Options.Connection).
//   - 기록(log)에는 길, 상태, 기기 id, 시간만 남긴다. 기억의 글, 토큰, 연결 코드는 남기지 않는다.

const (
	pageItems       = 500 // PathChanges 한 쪽
	callsPerMinute  = 300 // 기기 하나
	codesPerMinute  = 10  // 주소 하나가 연결 코드를 시도하는 수
	contractVersion = host.Contract
)

// Server answers the devices.
type Server struct {
	accounts *Accounts
	spaces   *spaces
	calls    limiter
	codes    limiter
	log      *log.Logger
	mux      *http.ServeMux
}

// New is a Server on the data folder dir. logs may be nil.
func New(dir string, accounts *Accounts, logs *log.Logger) *Server {
	if logs == nil {
		logs = log.New(io.Discard, "", 0)
	}
	now := func() time.Time { return accounts.Now() }
	s := &Server{accounts: accounts, log: logs, mux: http.NewServeMux(),
		spaces: &spaces{dir: dir, now: now, services: map[string]*host.Service{}},
		calls:  limiter{max: callsPerMinute, window: time.Minute, now: now},
		codes:  limiter{max: codesPerMinute, window: time.Minute, now: now}}
	s.mux.HandleFunc("GET "+cloudapi.PathHealth, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, map[string]bool{"ok": true}) })
	s.mux.HandleFunc("POST "+cloudapi.PathConnect, s.connect)
	for path, h := range map[string]deviceHandler{
		"POST " + cloudapi.PathCall:                s.call,
		"GET " + cloudapi.PathChanges:              s.changes,
		"POST " + cloudapi.PathForget:              s.forget,
		"POST " + cloudapi.PathImport:              s.importIn,
		"GET " + cloudapi.PathDevices:              s.devices,
		"DELETE " + cloudapi.PathDevices + "/{id}": s.revoke,
		"POST " + cloudapi.PathCodes:               s.newCode,
	} {
		s.mux.HandleFunc(path, s.device(h))
	}
	return s
}

// Wait ends when the operations that outlived their request have ended.
func (s *Server) Wait() { s.spaces.wait() }

type statusWriter struct {
	http.ResponseWriter
	status int
	device string
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	begin := time.Now()
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	defer func() {
		if p := recover(); p != nil { // 값에는 요청의 글이 들었을 수 있다: 종류만 남긴다
			s.log.Printf("panic %T", p)
			writeError(sw, http.StatusInternalServerError, cloudapi.CodeInternal, "")
		}
		path := r.Pattern // 받은 길 대신 정해 둔 꼴만 적는다
		if path == "" {
			path = "-"
		}
		if path == "GET "+cloudapi.PathHealth && sw.status == http.StatusOK {
			return // 살아 있는지 보는 요청은 몇십 초마다 온다
		}
		s.log.Printf("%s %d %s %dms", path, sw.status, sw.device, time.Since(begin).Milliseconds())
	}()
	sw.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(sw, r.Body, cloudapi.MaxBody)
	s.mux.ServeHTTP(sw, r)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, cloudapi.Error{Code: code, Message: message})
}

// fail answers an error of the accounts or the store. What it does not know is the server's own trouble: the log has
// it, the device only the code.
func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, cloudapi.CodeUnauthorized, err.Error())
	case errors.Is(err, ErrBadCode):
		writeError(w, http.StatusForbidden, cloudapi.CodeBadCode, err.Error())
	case errors.Is(err, ErrNoDevice), errors.Is(err, ErrNoUser), errors.Is(err, memory.ErrNotFound):
		writeError(w, http.StatusNotFound, cloudapi.CodeNotFound, err.Error())
	case errors.Is(err, ErrBadName), errors.Is(err, memory.ErrInvalid):
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, err.Error())
	default:
		var rejected *memory.RejectError
		if errors.As(err, &rejected) {
			writeError(w, http.StatusUnprocessableEntity, cloudapi.CodeRefused, err.Error())
			return
		}
		s.log.Printf("error %v", err)
		writeError(w, http.StatusInternalServerError, cloudapi.CodeInternal, "")
	}
}

// read decodes the body into v, or answers why not.
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	err := json.NewDecoder(r.Body).Decode(v)
	var big *http.MaxBytesError
	switch {
	case errors.As(err, &big):
		writeError(w, http.StatusRequestEntityTooLarge, cloudapi.CodeTooLarge, "")
	case err != nil:
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
	}
	return err == nil
}

// remoteAddr is the address the request came from. A proxy on this machine or its private network (Caddy, a container)
// tells the real one in the last X-Forwarded-For; from anywhere else that header is the caller's own word.
func remoteAddr(r *http.Request) string {
	hostname, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		hostname = r.RemoteAddr
	}
	near, err := netip.ParseAddr(hostname)
	if err != nil {
		return hostname
	}
	if near = near.Unmap(); near.IsLoopback() || near.IsPrivate() {
		list := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if real, err := netip.ParseAddr(strings.TrimSpace(list[len(list)-1])); err == nil {
			near = real.Unmap()
		}
	}
	if near.Is6() { // 집 하나가 /64를 통째로 받는다
		if p, err := near.Prefix(64); err == nil {
			return p.String()
		}
	}
	return near.String()
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	if !s.codes.allow(remoteAddr(r)) {
		writeError(w, http.StatusTooManyRequests, cloudapi.CodeTooMany, "")
		return
	}
	var in cloudapi.ConnectIn
	if !read(w, r, &in) {
		return
	}
	token, d, err := s.accounts.Connect(in.Code, in.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cloudapi.ConnectOut{Token: token, Device: d.ID, Server: version.Version, Schema: memory.SchemaVersion, Contract: contractVersion})
}

type deviceHandler func(w http.ResponseWriter, r *http.Request, id Identity)

// device runs h for the device whose token the request carries.
func (s *Server) device(h deviceHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			token = ""
		}
		id, err := s.accounts.Authenticate(strings.TrimSpace(token))
		if err != nil {
			s.fail(w, err)
			return
		}
		if sw, ok := w.(*statusWriter); ok {
			sw.device = id.Device
		}
		if !s.calls.allow(id.Device) {
			writeError(w, http.StatusTooManyRequests, cloudapi.CodeTooMany, "")
			return
		}
		h(w, r, id)
	}
}

// callTools are the tools a device may call. activity_find is not one: the activity stays on the devices.
var callTools = []string{"memory_find", "memory_get", "memory_save", "memory_update", "memory_revert"}

func (s *Server) call(w http.ResponseWriter, r *http.Request, id Identity) {
	var in cloudapi.CallIn
	if !read(w, r, &in) {
		return
	}
	req, herr := host.Decode(in.Request)
	if herr != nil || req.Contract != contractVersion || !slices.Contains(callTools, req.Name) {
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
		return
	}
	svc, err := s.spaces.service(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	o := host.Options{Actor: memory.ActorAI, TrustLimit: memory.TrustAgent, Connection: memory.DeviceConnection(id.Device)}
	if in.Person {
		o.Actor, o.TrustLimit = memory.ActorUser, memory.TrustOwner
	}
	var out cloudapi.CallOut
	res, herr := svc.Do(host.OpCall, req, o)
	if herr != nil {
		if herr.Code == host.CodeInternal {
			s.log.Printf("call %s: %s", req.Name, herr.Message)
			herr = &host.Error{Code: herr.Code, Name: herr.Name}
		}
		out.Error = herr
	} else if out.Result, err = json.Marshal(res); err != nil {
		s.fail(w, err)
		return
	}
	out.Changes = s.after(id, in.At)
	writePacked(w, r, out)
}

// after is what changed after at, nil when it cannot be read: what the call did stands, and the device asks again later.
func (s *Server) after(id Identity, at memory.Position) *memory.Changes {
	var c memory.Changes
	err := s.spaces.with(id, func(st *memory.Store) (err error) {
		c, err = st.Changes(at, pageItems)
		return err
	})
	if err != nil {
		s.log.Printf("changes: %v", err)
		return nil
	}
	return &c
}

func (s *Server) changes(w http.ResponseWriter, r *http.Request, id Identity) {
	at := memory.Position{Epoch: r.URL.Query().Get(cloudapi.QueryEpoch)}
	if v := r.URL.Query().Get(cloudapi.QueryAfter); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
			return
		}
		at.Seq = n
	}
	var c memory.Changes
	if err := s.spaces.with(id, func(st *memory.Store) (err error) {
		c, err = st.Changes(at, pageItems)
		return err
	}); err != nil {
		s.fail(w, err)
		return
	}
	writePacked(w, r, c)
}

// writePacked is writeJSON, compressed for a device that takes it: a first page is megabytes of text.
func writePacked(w http.ResponseWriter, r *http.Request, v any) {
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		writeJSON(w, http.StatusOK, v)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Encoding", "gzip")
	w.WriteHeader(http.StatusOK)
	z := gzip.NewWriter(w)
	enc := json.NewEncoder(z)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	_ = z.Close()
}

func (s *Server) forget(w http.ResponseWriter, r *http.Request, id Identity) {
	var in cloudapi.ForgetIn
	if !read(w, r, &in) {
		return
	}
	var out cloudapi.ForgetOut
	if err := s.spaces.with(id, func(st *memory.Store) error {
		res, err := st.Forget(memory.ForgetInput{IDs: in.IDs, Reason: in.Reason,
			Who: memory.Who{Actor: memory.ActorUser, UserQuote: strings.TrimSpace(in.Quote), Connection: memory.DeviceConnection(id.Device)}})
		out.Forgotten, out.Touched = res.Forgotten, res.Touched
		return err
	}); err != nil {
		s.fail(w, err)
		return
	}
	out.Changes = s.after(id, in.At)
	writePacked(w, r, out)
}

func (s *Server) devices(w http.ResponseWriter, _ *http.Request, id Identity) {
	ds, err := s.accounts.Devices(id.User)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ds)
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request, id Identity) {
	if err := s.accounts.Revoke(id.User, r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) newCode(w http.ResponseWriter, _ *http.Request, id Identity) {
	code, until, err := s.accounts.NewCode(id.User)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cloudapi.CodeOut{Code: code, ExpiresAt: until.UnixMilli()})
}
