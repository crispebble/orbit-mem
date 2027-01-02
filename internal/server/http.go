package server

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/diskfree"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/version"
)

// HTTP. 지키는 것:
//   - 길마다 필요한 권한은 routes.go의 표에 적는다. 기억과 계정을 바꾸는 곳(spaces.go, accounts.go)이 권한을 한 번 더 본다.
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
	tokens   limiter // oauth.go
	log      *log.Logger
	lang     i18n.Lang    // 사람이 읽는 기록의 언어(WithLang)
	mux      http.Handler // newMux가 만든다: 길은 routes의 표로만 더한다
	public   *PublicURL   // 없으면 공개 주소의 길이 없다
	apps     *appList
	noApps   bool             // WithoutApps
	setup    bool             // WithSetup
	gate     *gate            // 첫 설정이 있는 서버에만 있다. 없으면 늘 사용 상태다
	proxies  []netip.Prefix   // WithTrustedProxies
	direct   bool             // WithoutProxy
	mcp      http.Handler     // remote.go
	schemas  *mcp.SchemaCache // 도구 입력의 꼴. 요청마다 다시 만들지 않는다

	memoryPaths map[string]bool // 이 서버에 있는 기억 화면의 길(web_return.go)
	searches    searchQueue     // 로그인마다 도는 찾기 하나(searches.go)
	counted     menuCache       // 메뉴의 수(menu_counts.go)
}

// New is a Server on the data folder dir. logs may be nil.
func New(dir string, accounts *Accounts, logs *log.Logger, opts ...Option) *Server {
	if logs == nil {
		logs = log.New(io.Discard, "", 0)
	}
	now := func() time.Time { return accounts.Now() }
	s := &Server{accounts: accounts, log: logs, lang: i18n.Current(),
		spaces: &spaces{dir: dir, now: now, stillWrites: accounts.stillWrites, session: accounts.Session, limit: accounts.LimitOf, free: diskfree.Of, services: map[string]*host.Service{}},
		calls:  limiter{max: callsPerMinute, window: time.Minute, now: now},
		codes:  limiter{max: codesPerMinute, window: time.Minute, now: now},
		tokens: limiter{max: tokensPerMinute, window: time.Minute, now: now},
		apps:   newAppList(now, logs), mcp: newRemote(), schemas: mcp.NewSchemaCache()}
	for _, o := range opts {
		o(s)
	}
	if s.noApps {
		s.apps.onlyLogin()
	}
	if s.setup && s.public != nil {
		s.gate = &gate{now: now, any: func() (bool, error) { users, err := accounts.Users(); return len(users) > 0, err }}
	}
	routes := s.routes()
	s.memoryPaths = memoryPaths(routes)
	s.mux = s.newMux(routes)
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

// logDevice has the log say which connection the request of w was for.
func logDevice(w http.ResponseWriter, device string) {
	if sw, ok := w.(*statusWriter); ok {
		sw.device = device
	}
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
	r.Body = incoming{http.MaxBytesReader(sw, r.Body, cloudapi.MaxBody)}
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
//
// 권한은 토큰을 확인한 뒤에 바뀔 수 있다. 그때는 device가 적은 HeaderAccess도 지금의 것으로 고친다.
func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrUnauthorized):
		w.Header().Del(cloudapi.HeaderAccess)
		writeError(w, http.StatusUnauthorized, cloudapi.CodeUnauthorized, err.Error())
	case errors.Is(err, ErrReadOnly):
		w.Header().Set(cloudapi.HeaderAccess, cloudapi.AccessRead)
		writeError(w, http.StatusForbidden, cloudapi.CodeReadOnly, err.Error())
	case errors.Is(err, ErrTooManyCodes): // 0.27과 0.28의 컴퓨터도 아는 code로 답한다
		writeError(w, http.StatusTooManyRequests, cloudapi.CodeTooMany, err.Error())
	case errors.Is(err, ErrBadCode):
		writeError(w, http.StatusForbidden, cloudapi.CodeBadCode, err.Error())
	case errors.Is(err, ErrNoDevice), errors.Is(err, ErrNoUser), errors.Is(err, memory.ErrNotFound):
		writeError(w, http.StatusNotFound, cloudapi.CodeNotFound, err.Error())
	case errors.Is(err, ErrBadName), errors.Is(err, ErrBadAccess), errors.Is(err, ErrNoTool), errors.Is(err, ErrLongName), errors.Is(err, memory.ErrInvalid):
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, err.Error())
	case roomless(err):
		writeError(w, http.StatusUnprocessableEntity, cloudapi.CodeFull, err.Error())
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
	return decoded(w, json.NewDecoder(r.Body).Decode(v))
}

// readOptional is read of a body that may be left out: v stays as it is then.
func readOptional(w http.ResponseWriter, r *http.Request, v any) bool {
	err := json.NewDecoder(r.Body).Decode(v)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return decoded(w, err)
}

// incoming is the body of a request, whose errors are brokenOff when it did not come whole: the time was up, or the connection ended.
// 해독기의 오류만으로는 잘린 본문과 다 왔지만 꼴이 틀린 본문을 가르지 못한다.
type incoming struct{ io.ReadCloser }

type brokenOff struct{ error }

func (b incoming) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if _, big := errors.AsType[*http.MaxBytesError](err); err != nil && err != io.EOF && !big {
		err = brokenOff{err}
	}
	return n, err
}

func decoded(w http.ResponseWriter, err error) bool {
	var big *http.MaxBytesError
	_, cut := errors.AsType[brokenOff](err)
	switch {
	case errors.As(err, &big):
		writeError(w, http.StatusRequestEntityTooLarge, cloudapi.CodeTooLarge, "")
	case cut: // 틀린 요청이라고 답하면 컴퓨터가 그 쓰기를 버린다
		writeError(w, http.StatusRequestTimeout, cloudapi.CodeNotReady, i18n.T("server.err.body_cut"))
	case err != nil:
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
	}
	return err == nil
}

// WithTrustedProxies has the server believe the X-Forwarded-For of requests from these addresses, and of no others.
func WithTrustedProxies(from ...netip.Prefix) Option {
	return func(s *Server) { s.proxies = append(s.proxies, from...) }
}

// WithoutProxy says that people reach the server itself, with nothing before it: then the X-Forwarded-For of an https server
// is believed only from the addresses of WithTrustedProxies too.
func WithoutProxy() Option { return func(s *Server) { s.direct = true } }

// ParseProxy reads a --trusted-proxy: an IP address, or a range such as 172.18.0.0/16.
func ParseProxy(text string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(text); err == nil && ip.Zone() == "" {
		ip = ip.Unmap()
		return netip.PrefixFrom(ip, ip.BitLen()), nil
	}
	p, err := netip.ParsePrefix(text)
	if err != nil || p.Addr().Is4In6() { // 견줄 때 IPv4로 바꾸므로 이 꼴의 대역에는 아무것도 들지 않는다
		return netip.Prefix{}, i18n.Errorf("server.err.trusted_proxy", text)
	}
	return p.Masked(), nil
}

// forwards says whether near is a proxy whose X-Forwarded-For is true. --trusted-proxy로 적었으면 적은 곳뿐이다. 적지 않았으면
// https의 앞단이 이 컴퓨터나 사설망(Caddy, 컨테이너)에 있다고 본다. http와 WithoutProxy에는 손님이 바로 오고, 같은 망의 손님도
// 사설 주소다.
func (s *Server) forwards(near netip.Addr) bool {
	switch {
	case len(s.proxies) > 0:
		return slices.ContainsFunc(s.proxies, func(p netip.Prefix) bool { return p.Contains(near) })
	case s.direct || s.public != nil && s.public.scheme == "http":
		return false
	}
	return near.IsLoopback() || near.IsPrivate()
}

// peer is the other end of the connection of r: the caller, or a proxy before the server. It is not valid when RemoteAddr is not
// an IP address with a port.
func peer(r *http.Request) netip.Addr {
	at, _ := netip.ParseAddrPort(r.RemoteAddr)
	return at.Addr().Unmap()
}

// remoteAddr is the address the request came from. A proxy the server trusts (forwards) tells the real one in the last
// X-Forwarded-For; from anywhere else that header is the caller's own word.
func (s *Server) remoteAddr(r *http.Request) string {
	near := peer(r)
	if !near.IsValid() {
		return r.RemoteAddr
	}
	if s.forwards(near) {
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

func (s *Server) connect(w http.ResponseWriter, r *http.Request, _ Identity) {
	if !s.codes.allow(s.remoteAddr(r)) {
		writeError(w, http.StatusTooManyRequests, cloudapi.CodeTooMany, "")
		return
	}
	var in cloudapi.ConnectIn
	if !read(w, r, &in) {
		return
	}
	token, d, err := s.accounts.ConnectAgain(in.Code, in.Name, in.Was)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set(cloudapi.HeaderAccess, string(d.Access))
	writeJSON(w, http.StatusOK, cloudapi.ConnectOut{Token: token, Device: d.ID, Server: version.Version, Schema: memory.SchemaVersion, Contract: contractVersion})
}

// oldCall answers what a computer of before 0.30.0 sends its writes to: it shows the message to the person. The body is not
// read.
func (s *Server) oldCall(w http.ResponseWriter, _ *http.Request, _ Identity) {
	writeError(w, http.StatusUnprocessableEntity, cloudapi.CodeRefused, i18n.T("server.err.old_computer"))
}

// toolRequest reads the tool request of a body, or answers that it is not one.
func toolRequest(w http.ResponseWriter, raw json.RawMessage) (host.Request, bool) {
	req, herr := host.Decode(raw)
	if herr != nil {
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
	}
	return req, herr == nil
}

// toolAnswer is what runTool gave in the form of an answer, without the changes.
func toolAnswer(res any, herr *host.Error) (out cloudapi.CallOut, err error) {
	if out.Error = herr; herr == nil {
		out.Result, err = json.Marshal(res)
	}
	return out, err
}

// write applies a late write (memory.Late) and tells the device what to do with it (cloudapi.WriteOut).
func (s *Server) write(w http.ResponseWriter, r *http.Request, id Identity) {
	var in cloudapi.WriteIn
	if !read(w, r, &in) {
		return
	}
	req, ok := toolRequest(w, in.Request)
	if !ok {
		return
	}
	if !soundWrite(in) {
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
		return
	}
	o := toolOptions(id, in.Person)
	o.Late = &memory.Late{Op: in.Op, Memory: in.Memory, Seen: in.Seen, Mine: in.Mine, Splits: in.Splits, Undone: in.Undoes, Made: in.MadeAt}
	err := s.spaces.read(id, func(st *memory.Store) (err error) {
		o.At, err = st.LateAt(o.Connection, in.SentAt, o.Late)
		return err
	})
	var res any
	var herr *host.Error
	if err == nil {
		res, herr, err = s.runWith(id, req, o)
	}
	if notTaken(err) {
		s.fail(w, err)
		return
	}
	s.answerLate(w, r, id, in.At, s.written(id, req.Name, o.Late, res, herr, err))
}

// answerLate answers out, of written, to a device whose replica is at at.
func (s *Server) answerLate(w http.ResponseWriter, r *http.Request, id Identity, at memory.Position, out cloudapi.WriteOut) {
	if ended(out.Outcome) {
		out.Through = s.reached(id)
	}
	out.Changes = s.after(id, at)
	writePacked(w, r, out)
}

// newMemoryForm is the id a device gives a new memory (memory.NewID).
var newMemoryForm = regexp.MustCompile(`^m-[0-9a-f]{12}$`)

// soundWrite says whether in has what every late write has, in the right form. 있던 기억의 id는 들여온 것일 수 있어 더 넓게 받는다.
func soundWrite(in cloudapi.WriteIn) bool {
	if !memory.ValidOp(in.Op) || in.MadeAt <= 0 || in.SentAt <= 0 || in.Memory != "" && !newMemoryForm.MatchString(in.Memory) {
		return false
	}
	for id := range in.Seen {
		if !memory.ValidMemoryID(id) {
			return false
		}
	}
	for id := range in.Mine {
		if !memory.ValidMemoryID(id) {
			return false
		}
	}
	return !slices.ContainsFunc(in.Undoes, func(line string) bool { return !memory.ValidOp(line) }) // 원장 줄의 id는 모두 이 꼴이다
}

// notTaken says whether err, of spaces, is one of the request or the connection, which fail answers with a status of its
// own. Any other is the server's: the write has to come again (WriteOut.Retry).
func notTaken(err error) bool {
	return errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrReadOnly) || errors.Is(err, ErrNoTool) || errors.Is(err, ErrLongName)
}

// ended says whether a late write with this outcome is over for the device that sent it.
func ended(outcome string) bool {
	return outcome != "" && outcome != memory.LateUnseen
}

// written is the answer to the late write l of what name calls, which gave res, herr and err (runWith), without its Changes and
// Through. Every late write is answered by it (write, learn).
//
// 여기가 「끝났다」, 「나중에 다시 보낸다」, 「거절이다」를 가르는 한 곳이다. 모르는 것은 나중에 다시 보내게 한다: 다시 온 것은 op가 막지만,
// 거절로 잘못 알린 쓰기는 사라진다.
func (s *Server) written(id Identity, name string, l *memory.Late, res any, herr *host.Error, err error) (out cloudapi.WriteOut) {
	if err = s.spaces.low(err); err != nil { // 도구가 돌기 전이다
		if !roomless(err) {
			s.log.Printf("error %v", err)
			out.Retry, out.Error = true, &host.Error{Code: host.CodeInternal, Name: name}
			return out
		}
		herr = &host.Error{Code: host.CodeTool, Message: err.Error(), Name: name}
		out.Retry, out.Why, out.Error = true, herr.Message, herr
		return out
	}
	if herr != nil && herr.Code == host.CodeTimeout { // 계산이 아직 돌고 있다: l에서 나온 값을 읽지 않는다
		out.Retry, out.Error = true, herr
		return out
	}
	// 커밋한 뒤 답을 만들다 난 오류는 쓰기의 결과를 바꾸지 않는다.
	if ended(l.Outcome) {
		out.Outcome, out.Notes = l.Outcome, l.Notes
		if herr != nil {
			return out
		}
		if out.CallOut, err = toolAnswer(res, nil); err != nil {
			s.log.Printf("error %v", err)
		}
		return out
	}
	if l.Outcome == memory.LateUnseen {
		out.Outcome = l.Outcome
		return out
	}
	switch {
	case herr == nil: // 쓰는 도구가 오류 없이 끝났는데 op가 적히지 않았다
		s.log.Printf("write %s: no outcome %s", name, id.Device)
		herr = &host.Error{Code: host.CodeInternal, Name: name}
		out.Retry = true
	case herr.Code == host.CodeTool && (roomless(l.Err) || herr.NoRoom):
		out.Retry, out.Why = true, herr.Message
	case herr.Code == host.CodeTool && l.Err != nil && memory.Fault(l.Err) == nil, herr.Code == host.CodeUsage:
		out.Why = herr.Message
	default:
		if herr.Code == host.CodeTool {
			s.log.Printf("write %s: %v %s", name, memory.Fault(l.Err), id.Device) // 겉의 글에는 기억의 글이 들었을 수 있다
			herr = &host.Error{Code: host.CodeInternal, Name: name}
		}
		out.Retry = true
	}
	out.Error = herr
	return out
}

// reached is where the space of id is now, the zero Position when it cannot be read: what was written stands.
func (s *Server) reached(id Identity) (at memory.Position) {
	err := s.spaces.read(id, func(st *memory.Store) error {
		c, err := st.Clock()
		at = memory.Position{Epoch: c.Epoch, Seq: c.Seq}
		return err
	})
	if err != nil {
		s.log.Printf("clock: %v", err)
		return memory.Position{}
	}
	return at
}

// toolOptions are the options of a tool call of the connection id. person says a person gave the command and not an AI. Only a
// device can say so; an app's word for it is not taken. What is no device is an app, held to what an app may write
// (host.Options.Guarded).
func toolOptions(id Identity, person bool) host.Options {
	o := host.DeviceOptions(id.Device, person && id.Kind == KindDevice)
	o.Guarded = id.Kind != KindDevice
	return o
}

// runTool runs one memory tool for the connection id, whichever way its request came: runWith with the toolOptions.
func (s *Server) runTool(id Identity, req host.Request, person bool) (any, *host.Error, error) {
	o := toolOptions(id, person)
	o.ConnectionNames = func() map[string]string {
		names, _ := s.names(id)
		return names.Names
	}
	return s.runWith(id, req, o)
}

// runWith runs one memory tool for the connection id: the tool's answer (host.CallOut), or the contract's error without what is
// only the server's to know. The error at the end is of spaces.call: the tool did not run.
func (s *Server) runWith(id Identity, req host.Request, o host.Options) (any, *host.Error, error) {
	res, herr, err := s.spaces.call(id, req, o)
	if herr != nil && herr.Code == host.CodeInternal {
		// 글(herr.Message)은 적지 않는다: 되살린 panic의 값이라 기억의 글이 들었을 수 있다
		s.log.Printf("call %s: %s %s", req.Name, herr.Code, id.Device)
		herr = &host.Error{Code: herr.Code, Name: herr.Name}
	}
	return res, herr, err
}

// after is what changed after at, nil when it cannot be read: what the call did stands, and the device asks again later.
func (s *Server) after(id Identity, at memory.Position) *memory.Changes {
	var c memory.Changes
	err := s.spaces.read(id, func(st *memory.Store) (err error) {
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
	var out cloudapi.ChangesOut
	if err := s.spaces.read(id, func(st *memory.Store) (err error) {
		out.Changes, err = st.Changes(at, pageItems)
		return err
	}); err != nil {
		s.fail(w, err)
		return
	}
	if q := r.URL.Query(); q.Has(cloudapi.QueryNames) {
		if names, ok := s.names(id); ok && names.Tag != q.Get(cloudapi.QueryNames) {
			out.Connections = &names
		}
	}
	if id.Access.allows(AccessWrite) { // 읽기 전용 연결은 짝을 보내지 않는다
		if tag, err := s.accounts.ProductsTag(id); err != nil { // 이름처럼, 읽지 못해도 바뀐 것은 준다
			s.log.Printf("products: %v", err)
		} else {
			out.Products = &tag
		}
	}
	writePacked(w, r, out)
}

// setProducts keeps what the device says of its products in place of what it said before.
func (s *Server) setProducts(w http.ResponseWriter, r *http.Request, id Identity) {
	var in cloudapi.ProductsIn
	if !read(w, r, &in) {
		return
	}
	switch err := s.accounts.SetProducts(id, in.Pairs); {
	case errors.Is(err, errPairs): // 까닭에 키를 싣지 않는다: 저장소의 이름과 폴더의 경로다
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
	case err != nil:
		s.fail(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

// names is Accounts.ConnectionNames, false when they cannot be read: what they go with is right without them.
func (s *Server) names(id Identity) (memory.ConnectionNames, bool) {
	names, err := s.accounts.ConnectionNames(id)
	if err != nil {
		s.log.Printf("connection names: %v", err)
	}
	return names, err == nil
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
	if err := s.spaces.write(id, func(st *memory.Store) error {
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

// roomLeft tells how much of its storage the account uses, for a device about to push its memories.
func (s *Server) roomLeft(w http.ResponseWriter, _ *http.Request, id Identity) {
	var out cloudapi.RoomOut
	err := s.spaces.read(id, func(st *memory.Store) (err error) {
		out.Used, err = st.Used()
		return err
	})
	if err == nil {
		out.Limit, err = s.spaces.limit(id.User)
	}
	if errors.Is(err, ErrNoUser) { // 토큰을 확인한 뒤에 지워진 계정
		err = ErrUnauthorized
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if out.Limit > 0 {
		out.Left = max(0, out.Limit-out.Used)
	}
	writeJSON(w, http.StatusOK, out)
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
	if err := s.accounts.RevokeFrom(id, r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) newCode(w http.ResponseWriter, r *http.Request, id Identity) {
	in := cloudapi.CodeIn{}
	if !readOptional(w, r, &in) {
		return
	}
	if in.Access == "" { // 0.27의 기기는 본문을 보내지 않는다
		in.Access = cloudapi.AccessWrite
	}
	code, until, err := s.accounts.CodeFrom(id, Access(in.Access))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cloudapi.CodeOut{Code: code, ExpiresAt: until.UnixMilli(), Access: in.Access})
}
