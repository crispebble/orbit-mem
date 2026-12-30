package server

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
)

// need is what a route asks of the one who calls it.
type need int

// The needs of a route. The zero value says nothing was written down: a server with such a route is not made.
const (
	needUnset  need = iota
	needPublic      // 토큰 없이 연다
	needRead        // 기기
	needWrite       // 쓰는 기기
	needSelf        // 길의 {id}가 자기 연결이면 어느 기기나, 아니면 쓰는 기기
	needApp         // 앱의 토큰(원격 MCP)
	needWeb         // 웹 로그인
)

// deviceHandler answers a request of the connection id. id is the zero Identity on a needPublic route.
type deviceHandler func(w http.ResponseWriter, r *http.Request, id Identity)

// route is one path of the server. Every path is one, with what it needs: nothing is added to the mux by another way.
type route struct {
	pattern string // http.ServeMux의 꼴
	need    need
	handle  deviceHandler
}

// routes are all the paths of the server.
func (s *Server) routes() []route {
	return []route{
		{"GET " + cloudapi.PathHealth, needPublic, s.health},
		{"POST " + cloudapi.PathConnect, needPublic, s.connect},
		{"POST " + cloudapi.PathCall, needRead, s.call}, // 도구마다 필요한 권한은 spaces.call이 본다
		{"GET " + cloudapi.PathChanges, needRead, s.changes},
		{"POST " + cloudapi.PathForget, needWrite, s.forget},
		{"POST " + cloudapi.PathImport, needWrite, s.importIn},
		{"GET " + cloudapi.PathDevices, needWrite, s.devices},
		{"DELETE " + cloudapi.PathDevices + "/{id}", needSelf, s.revoke},
		{"POST " + cloudapi.PathCodes, needWrite, s.newCode},
	}
}

// newMux is the paths of routes, each behind the check of its need. It panics on a route whose need is not written down
// or has no check yet: such a server must not start.
func (s *Server) newMux(routes []route) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.HandleFunc(rt.pattern, s.guard(rt))
	}
	return mux
}

func (s *Server) guard(rt route) http.HandlerFunc {
	switch rt.need {
	case needPublic:
		return func(w http.ResponseWriter, r *http.Request) { rt.handle(w, r, Identity{}) }
	case needRead, needWrite, needSelf:
		return func(w http.ResponseWriter, r *http.Request) {
			if id, ok := s.device(w, r, rt.need); ok {
				rt.handle(w, r, id)
			}
		}
	}
	panic(fmt.Sprintf("server: the route %q has no need, or one nothing checks (%d)", rt.pattern, rt.need))
}

// device is the device whose token the request carries, when it may do what needs n. Otherwise it answers the request.
// The accounts and the spaces check the access once more where they change something: this one refuses before the body is
// read.
func (s *Server) device(w http.ResponseWriter, r *http.Request, n need) (Identity, bool) {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		token = ""
	}
	id, err := s.accounts.Authenticate(strings.TrimSpace(token))
	if err == nil && id.Kind != KindDevice { // /v1은 「사람이 한 명령」이라는 표시를 받는다: 앱이 쓰면 안 된다
		err = ErrUnauthorized
	}
	if err != nil {
		s.fail(w, err)
		return Identity{}, false
	}
	if sw, ok := w.(*statusWriter); ok {
		sw.device = id.Device
	}
	w.Header().Set(cloudapi.HeaderAccess, string(id.Access))
	if !s.calls.allow(id.Device) {
		writeError(w, http.StatusTooManyRequests, cloudapi.CodeTooMany, "")
		return Identity{}, false
	}
	access := AccessWrite
	if n == needRead || n == needSelf && r.PathValue("id") == id.Device {
		access = AccessRead
	}
	if !id.Access.allows(access) {
		s.fail(w, ErrReadOnly)
		return Identity{}, false
	}
	return id, true
}
