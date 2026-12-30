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
	needPage        // 브라우저의 화면. 로그인 없이 연다
	needWeb         // 브라우저의 화면. 웹 로그인이 있어야 한다
	needOAuth       // 앱과 컴퓨터의 프로그램이 부르는 인증 서버의 길. 화면이 아니고, 토큰 없이 연다
)

// published says whether a route of this need lives at the public address: a server without one has no such route.
func (n need) published() bool {
	return n == needPage || n == needWeb || n == needOAuth || n == needApp
}

// deviceHandler answers a request of the connection id. id is the zero Identity on a needPublic, needPage or needOAuth route, and
// on a needWeb route has only the User of the web session.
type deviceHandler func(w http.ResponseWriter, r *http.Request, id Identity)

// route is one path of the server. Every path is one, with what it needs: nothing is added to the mux by another way.
type route struct {
	pattern string // http.ServeMux의 꼴
	need    need
	handle  deviceHandler
}

// routes are all the paths of the server.
func (s *Server) routes() []route {
	out := []route{
		{"GET " + cloudapi.PathHealth, needPublic, s.health},
		{"POST " + cloudapi.PathConnect, needPublic, s.connect},
		{"POST " + cloudapi.PathCall, needRead, s.call}, // 도구마다 필요한 권한은 spaces.call이 본다
		{"GET " + cloudapi.PathChanges, needRead, s.changes},
		{"POST " + cloudapi.PathForget, needWrite, s.forget},
		{"POST " + cloudapi.PathImport, needWrite, s.importIn},
		{"GET " + cloudapi.PathRoom, needRead, s.roomLeft},
		{"GET " + cloudapi.PathDevices, needWrite, s.devices},
		{"DELETE " + cloudapi.PathDevices + "/{id}", needSelf, s.revoke},
		{"POST " + cloudapi.PathCodes, needWrite, s.newCode},

		{"GET /{$}", needPage, s.home},
		{"GET /style.css", needPage, s.style},
		{"GET /login", needPage, s.loginPage},
		{"POST /login", needPage, s.logIn},
		{"POST /logout", needPage, s.logOut}, // 로그인이 이미 끝났어도 쿠키를 지운다
		{"GET /password", needPage, s.passwordPage},
		{"POST /password", needPage, s.setPassword},
		{"GET /connections", needWeb, s.connections},
		{"GET /connections/{id}/access", needWeb, s.accessPage},
		{"POST /connections/{id}/access", needWeb, s.changeAccessPage},
		{"GET /connections/{id}/revoke", needWeb, s.revokePage},
		{"POST /connections/{id}/revoke", needWeb, s.endConnection},

		{"GET " + cloudapi.PathServerInfo, needOAuth, s.serverInfo},
		{"GET " + consentPath, needPage, s.authorizePage},
		{"POST " + consentPath, needPage, s.authorize},
		{"POST " + pathToken, needOAuth, s.token},
		{"POST " + pathRevoke, needOAuth, s.revokeToken},
	}
	if s.noApps {
		return out
	}
	return append(out,
		route{"GET " + pathResourceInfo, needOAuth, s.resourceInfo},
		route{"GET " + pathResourceInfo + pathMCP, needOAuth, s.resourceInfo},
		route{"POST " + pathMCP, needApp, s.remote}, // 도구마다 필요한 권한은 remote.go와 spaces.call이 본다
	)
}

// newMux is the paths of routes, each behind the check of its need. It panics on a route whose need is not written down
// or has no check yet: such a server must not start. Without a public address the routes that live there are left out, and
// their paths answer 404.
func (s *Server) newMux(routes []route) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range routes {
		h := s.guard(rt) // 공개 주소가 없어도 확인한다
		if rt.need.published() && s.public == nil {
			continue
		}
		mux.HandleFunc(rt.pattern, h)
	}
	return mux
}

func (s *Server) guard(rt route) http.HandlerFunc {
	switch rt.need {
	case needPublic:
		return func(w http.ResponseWriter, r *http.Request) { rt.handle(w, r, Identity{}) }
	case needPage, needWeb:
		return s.guardPage(rt)
	case needOAuth:
		return s.guardOAuth(rt)
	case needApp:
		return s.guardApp(rt)
	case needRead, needWrite, needSelf:
		return func(w http.ResponseWriter, r *http.Request) {
			if id, ok := s.device(w, r, rt.need); ok {
				rt.handle(w, r, id)
			}
		}
	}
	panic(fmt.Sprintf("server: the route %q has no need, or one nothing checks (%d)", rt.pattern, rt.need))
}

// bearer is the token the request carries, "" without one.
func bearer(r *http.Request) string {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// device is the device whose token the request carries, when it may do what needs n. Otherwise it answers the request.
// The accounts and the spaces check the access once more where they change something: this one refuses before the body is
// read.
func (s *Server) device(w http.ResponseWriter, r *http.Request, n need) (Identity, bool) {
	id, err := s.accounts.Authenticate(bearer(r))
	if err == nil && id.Kind != KindDevice { // /v1은 「사람이 한 명령」이라는 표시를 받는다: 앱이 쓰면 안 된다
		err = ErrUnauthorized
	}
	if err != nil {
		s.fail(w, err)
		return Identity{}, false
	}
	logDevice(w, id.Device)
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
