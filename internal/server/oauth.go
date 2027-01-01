package server

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/version"
)

// 인증 서버(OAuth 2.1, MCP authorization 2026-07-28): 컴퓨터와 앱이 사람의 로그인과 허락으로 연결을 얻는 길.
//
//	GET  /.well-known/…       앱이 길과 할 수 있는 일을 아는 문서
//	GET  /oauth/authorize     요청을 확인하고 로그인을 받는다
//	POST /oauth/authorize     로그인, 이름과 권한 고르기, 취소. 끝나면 돌아갈 주소로 넘어가는 화면으로 답한다
//	POST /oauth/token         코드나 갱신 토큰을 토큰으로 바꾼다
//	POST /oauth/revoke        토큰을 끝낸다
//
// 지키는 것:
//   - 앱과 돌아갈 주소를 먼저 본다. 둘 가운데 하나라도 믿을 수 없으면 사람을 어디로도 보내지 않고 화면에 알린다. 그 뒤의 잘못은
//     모두 돌아갈 주소로 error, state, iss를 들고 간다.
//   - 요청의 값은 폼의 숨긴 칸으로 오간다. 사람이 고칠 수 있는 값이므로 POST마다 처음처럼 다시 확인하고, 로그인할 때의 값과
//     하나라도 다르면 허락하지 않는다(asked.text를 TakeConsent가 견준다).
//   - 늘 이름과 비밀번호를 받는다. 허락의 로그인은 숨긴 칸에만 있고, 쿠키나 주소에 두지 않는다.
//   - 권한은 요청의 scope가 아니라 사람이 고른 것이다. 답의 scope가 그것을 알린다.
//   - 앱의 토큰은 이 서버의 /mcp에만 쓴다. 다른 자원을 말하는 요청은 invalid_target이다.
//   - 토큰의 길은 누구나 부를 수 있다. 주소마다 횟수를, 본문의 크기를 막고, 거절에는 RFC 6749의 이름만 적는다. 까닭은 요청의 꼴이
//     틀렸을 때만 말한다.

const (
	pathToken  = "/oauth/token"
	pathRevoke = "/oauth/revoke"
	pathMCP    = "/mcp"

	pathResourceInfo = "/.well-known/oauth-protected-resource"

	scopeRead  = "memory:read"
	scopeWrite = "memory:write"

	consentField    = "consent" // 허락의 로그인을 담는 숨긴 칸
	tokensPerMinute = 60        // 주소 하나의 토큰과 끊기 요청
)

// The errors of the standards that this server answers with.
const (
	oauthBadRequest   = "invalid_request"
	oauthBadClient    = "invalid_client"
	oauthBadGrant     = "invalid_grant"
	oauthBadTarget    = "invalid_target"
	oauthBadGrantType = "unsupported_grant_type"
	oauthBadResponse  = "unsupported_response_type"
	oauthDenied       = "access_denied"
	oauthBusy         = "temporarily_unavailable"
	oauthInternal     = "server_error"
)

// scopeOf is access as the scope of a token.
func scopeOf(access Access) string {
	if access.allows(AccessWrite) {
		return scopeRead + " " + scopeWrite
	}
	return scopeRead
}

type resourceInfo struct {
	Resource string   `json:"resource"`
	Servers  []string `json:"authorization_servers"`
	Scopes   []string `json:"scopes_supported"`
	Methods  []string `json:"bearer_methods_supported"`
	Name     string   `json:"resource_name"`
}

func (s *Server) resourceInfo(w http.ResponseWriter, _ *http.Request, _ Identity) {
	writeJSON(w, http.StatusOK, resourceInfo{Resource: s.public.String() + pathMCP, Servers: []string{s.public.String()},
		Scopes: []string{scopeRead, scopeWrite}, Methods: []string{"header"}, Name: "orbit-mem"})
}

type serverInfo struct {
	Issuer        string   `json:"issuer"`
	Authorize     string   `json:"authorization_endpoint"`
	Token         string   `json:"token_endpoint"`
	Revoke        string   `json:"revocation_endpoint"`
	Scopes        []string `json:"scopes_supported"`
	Responses     []string `json:"response_types_supported"`
	ResponseModes []string `json:"response_modes_supported"`
	Grants        []string `json:"grant_types_supported"`
	Challenges    []string `json:"code_challenge_methods_supported"`
	TokenAuth     []string `json:"token_endpoint_auth_methods_supported"`
	RevokeAuth    []string `json:"revocation_endpoint_auth_methods_supported"`
	Metadata      bool     `json:"client_id_metadata_document_supported"`
	Iss           bool     `json:"authorization_response_iss_parameter_supported"`
}

func (s *Server) serverInfo(w http.ResponseWriter, _ *http.Request, _ Identity) {
	at, none := s.public.String(), []string{"none"}
	writeJSON(w, http.StatusOK, serverInfo{Issuer: at, Authorize: at + consentPath, Token: at + pathToken, Revoke: at + pathRevoke,
		Scopes: []string{scopeRead, scopeWrite}, Responses: []string{"code"}, ResponseModes: []string{"query"},
		Grants: []string{"authorization_code", "refresh_token"}, Challenges: []string{"S256"}, TokenAuth: none, RevokeAuth: none, Metadata: !s.noApps, Iss: true})
}

// rightResource says whether sent, the resource of a request, is the one client gets tokens for: /mcp for an app, and for a
// computer, whose token is for /v1, the server itself.
func (s *Server) rightResource(client, sent string) bool {
	path := pathMCP
	if kindOf(client) == KindDevice {
		path = ""
	}
	return s.public.names(sent, path)
}

// resourceOf is what a grant of client is written down for.
func (s *Server) resourceOf(client string) string {
	if kindOf(client) == KindDevice {
		return s.public.String()
	}
	return s.public.String() + pathMCP
}

// requestFields are the values of a request that the pages of the consent carry, and loginFields those that the login of a
// computer has besides. What else an app sends is ignored.
var (
	requestFields = []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "resource", "state", "scope"}
	loginFields   = []string{"connection", "previous", "device_name"}
)

// asked is a request for a connection. Its app and return address are good.
type asked struct {
	app    App
	values url.Values // requestFields와 loginFields에서 온 것. 하나씩이고 비지 않았다
}

func (q asked) get(name string) string { return q.values.Get(name) }

// text is all of the request as one text, which the login of its consent is tied to.
func (q asked) text() string { return q.values.Encode() }

// carried says whether a hidden field of a form brings value back as it is: a page has no NUL, and a browser writes the ends
// of lines anew. The request would then never be the one the person logged in for.
func carried(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

var errReturnTo = errors.New("the return address is not one of the app's")

// refusal is an error the app is told of at its return address.
type refusal struct{ code, about string }

func (r *refusal) Error() string { return r.code + ": " + r.about }

var challengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// wrongValue is what is wrong with sent, all that a request has under name, before it is read; nil when it is one value or
// none.
func wrongValue(name string, sent []string) *refusal {
	switch {
	case len(sent) > 1 && name == "resource":
		return &refusal{oauthBadTarget, "one resource only"}
	case len(sent) > 1:
		return &refusal{oauthBadRequest, name + " is there more than once"}
	case len(sent) == 1 && !carried(sent[0]):
		return &refusal{oauthBadRequest, name + " has characters it may not have"}
	}
	return nil
}

// readRequest checks the request in v, whether an app sent it or a form of ours did. With errNoApp, errAppUnread and
// errReturnTo nobody may be sent anywhere; a *refusal goes to the return address of the request it gives.
func (s *Server) readRequest(ctx context.Context, v url.Values) (asked, error) {
	q := asked{values: url.Values{}}
	fields := requestFields
	if v.Get("client_id") == cloudapi.LoginClient {
		fields = slices.Concat(requestFields, loginFields)
	}
	var bad *refusal // 처음 만난 잘못. 뒤의 것이 덮지 않는다: 여기서 빠진 값은 거절하지 않으면 보내지 않은 값이 된다
	for _, name := range fields {
		sent := v[name]
		switch wrong := wrongValue(name, sent); {
		case wrong == nil && v.Get(name) != "": // 빈 값은 보내지 않은 것과 같다(RFC 6749, 3.1)
			q.values.Set(name, sent[0])
		case wrong != nil && bad == nil && (name != "device_name" || len(sent) > 1): // 권하는 이름은 깨졌으면 사람이 적는다
			bad = wrong
		}
	}
	app, err := s.apps.find(ctx, q.get("client_id"))
	if err != nil {
		return asked{}, err
	}
	if to := q.get("redirect_uri"); !app.returns(to) || !goodReturn(to) {
		return asked{}, errReturnTo
	}
	q.app = app
	switch {
	case bad != nil:
		return q, bad
	case q.get("response_type") == "":
		return q, &refusal{oauthBadRequest, "response_type is missing"}
	case q.get("response_type") != "code":
		return q, &refusal{oauthBadResponse, "response_type must be code"}
	case q.get("code_challenge_method") != "S256" || !challengePattern.MatchString(q.get("code_challenge")): // 방법이 없으면 plain이라는 뜻이다
		return q, &refusal{oauthBadRequest, "a code_challenge with code_challenge_method S256 is required"}
	case q.get("resource") == "" && kindOf(app.ID) == KindApp || q.get("resource") != "" && !s.rightResource(app.ID, q.get("resource")):
		return q, &refusal{oauthBadTarget, "resource must be " + s.resourceOf(app.ID)}
	}
	return q, nil
}

// request is readRequest that answers a request that is not good.
func (s *Server) request(w http.ResponseWriter, r *http.Request, v url.Values) (asked, bool) {
	q, err := s.readRequest(r.Context(), v)
	var back *refusal
	switch {
	case err == nil:
		return q, true
	case errors.As(err, &back):
		s.sendBack(w, r, q, endRefused, url.Values{"error": {back.code}, "error_description": {back.about}})
	case errors.Is(err, errNoApp):
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.app")
	case errors.Is(err, errReturnTo):
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.return_to")
	default: // 앱 정보를 읽지 못했거나, 기다리던 사람이 떠났다
		w.Header().Set("Retry-After", "60")
		s.showProblem(w, r, http.StatusServiceUnavailable, "web.problem.app_unread")
	}
	return asked{}, false
}

// sendBack sends the person to the return address of q with answer: from a form by the page of showReturn, which says how it
// ended, and from the app's own link by a redirect.
func (s *Server) sendBack(w http.ResponseWriter, r *http.Request, q asked, e ending, answer url.Values) {
	if state := q.get("state"); state != "" {
		answer.Set("state", state)
	}
	answer.Set("iss", s.public.String()) // RFC 9207: 앱이 어느 서버의 답인지 안다
	to, sep := q.get("redirect_uri"), "?"
	if strings.Contains(to, "?") {
		sep = "&"
	}
	to += sep + answer.Encode()
	if r.Method == http.MethodPost {
		if q.app.ID == cloudapi.LoginClient {
			e = e.ofComputer()
		}
		s.showReturn(w, r, to, e)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// deny sends the person back without a connection. The app cannot tell a cancelled request from a refused one (e).
func (s *Server) deny(w http.ResponseWriter, r *http.Request, q asked, e ending) {
	s.sendBack(w, r, q, e, url.Values{"error": {oauthDenied}})
}

// page is the consent page of q before anything is chosen.
func (q asked) page() consentPage {
	p := consentPage{App: q.app.Name, ReturnTo: q.get("redirect_uri"), Name: q.app.Name, Access: AccessRead, Hidden: maps.Clone(q.values)}
	if q.app.ID == cloudapi.LoginClient {
		p.Computer = true
		p.Name, _ = cleanName(q.get("device_name")) // 쓸 수 없는 이름이면 사람이 적는다
	}
	return p
}

func (s *Server) authorizePage(w http.ResponseWriter, r *http.Request, _ Identity) {
	v, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
		return
	}
	if q, ok := s.request(w, r, v); ok {
		s.askLogin(w, r, q.page(), "", nil)
	}
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request, _ Identity) {
	q, ok := s.request(w, r, r.PostForm)
	if !ok {
		return
	}
	switch r.PostForm.Get("decision") {
	case "login":
		s.consentLogin(w, r, q)
	case "connect":
		s.agree(w, r, q)
	case "cancel":
		if token := r.PostForm.Get(consentField); token != "" { // 로그인하기 전의 취소는 DB를 쓰지 않는다
			if err := s.accounts.EndSession(token); err != nil {
				s.log.Printf("error %v", err)
			}
		}
		s.deny(w, r, q, endCancelled)
	default:
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
	}
}

// askLogin is showConsentLogin with the way to sign up of now.
func (s *Server) askLogin(w http.ResponseWriter, r *http.Request, page consentPage, user string, err error) {
	page.Signup = s.signupNow()
	s.showConsentLogin(w, r, page, user, err)
}

// consentLogin takes the name and the password, and shows what there is to choose.
func (s *Server) consentLogin(w http.ResponseWriter, r *http.Request, q asked) {
	page, name := q.page(), r.PostForm.Get("user")
	u, err := s.accounts.Login(name, r.PostForm.Get("password"), s.remoteAddr(r))
	if err != nil {
		s.askLogin(w, r, page, name, err)
		return
	}
	if id := q.get("connection"); id != "" {
		d, err := s.accounts.Renewable(u.ID, id)
		if errors.Is(err, ErrNoDevice) { // 남의 것인지 없는 것인지 알리지 않는다
			s.deny(w, r, q, endRefused)
			return
		}
		if err != nil {
			s.showServerError(w, r, err)
			return
		}
		page.Name = d.Name
		if d.RevokedAt == 0 {
			page.Access = d.Access
		}
	} else if page.Computer {
		if d, err := s.accounts.Renewable(u.ID, q.get("previous")); err == nil && d.RevokedAt != 0 {
			page.Name = d.Name
		}
		if u.Devices == 0 { // 처음 연결하는 컴퓨터는 기억을 쓰려는 것이다. 앱은 늘 사람이 골라 올린다
			page.Access = AccessWrite
		}
	}
	token, _, err := s.accounts.StartConsent(u, q.text())
	if err != nil {
		s.askLogin(w, r, page, name, err)
		return
	}
	page.Hidden.Set(consentField, token)
	s.showConsent(w, r, page, nil)
}

// agree writes down what the person chose and sends them back with the code.
func (s *Server) agree(w http.ResponseWriter, r *http.Request, q asked) {
	access, err := ParseAccess(r.PostForm.Get("access"))
	if err != nil { // 화면이 보내지 않는 값이다
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
		return
	}
	token, name := r.PostForm.Get(consentField), r.PostForm.Get("name")
	code, err := s.accounts.Allow(token, q.text(), Grant{Client: q.app.ID, ReturnTo: q.get("redirect_uri"), Challenge: q.get("code_challenge"),
		Resource: s.resourceOf(q.app.ID), Name: name, Access: access, Connection: q.get("connection"), Previous: q.get("previous")})
	page := q.page()
	switch {
	case err == nil:
		s.sendBack(w, r, q, endAllowed, url.Values{"code": {code}})
	case errors.Is(err, ErrNoSession): // 고르는 사이에 끝났거나, 로그인한 요청과 다른 요청이다
		s.askLogin(w, r, page, "", err)
	case errors.Is(err, ErrBadName):
		page.Name, page.Access = name, access
		page.Hidden.Set(consentField, token)
		s.showConsent(w, r, page, err)
	case errors.Is(err, ErrNoDevice):
		s.deny(w, r, q, endRefused)
	default:
		s.showServerError(w, r, err)
	}
}

// guardOAuth is the check of the paths programs call (needOAuth). They are not pages: a request from another site is as
// good as any, as nothing in it comes from a browser by itself, and what is refused is refused in JSON.
func (s *Server) guardOAuth(rt route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setOAuthHeaders(w.Header())
		if r.Method == http.MethodPost {
			if !s.tokens.allow(s.remoteAddr(r)) {
				w.Header().Set("Retry-After", "60")
				oauthError(w, http.StatusTooManyRequests, &refusal{code: oauthBusy})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxForm)
			if err := r.ParseForm(); err != nil {
				var big *http.MaxBytesError
				status := http.StatusBadRequest
				if errors.As(err, &big) {
					status = http.StatusRequestEntityTooLarge
				}
				oauthError(w, status, &refusal{oauthBadRequest, "the form could not be read"})
				return
			}
			r.Form, r.URL.RawQuery = r.PostForm, "" // 토큰을 주소로 받지 않는다
		}
		rt.handle(w, r, Identity{})
	}
}

func setOAuthHeaders(h http.Header) {
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
}

func oauthError(w http.ResponseWriter, status int, r *refusal) {
	writeJSON(w, status, struct {
		Code  string `json:"error"`
		About string `json:"error_description,omitempty"`
	}{r.code, r.about})
}

// failGrant answers what the accounts refused, or could not do.
func (s *Server) failGrant(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errGrant):
		oauthError(w, http.StatusBadRequest, &refusal{code: oauthBadGrant})
	case errors.Is(err, errTarget):
		oauthError(w, http.StatusBadRequest, &refusal{code: oauthBadTarget})
	default:
		s.log.Printf("error %v", err)
		oauthError(w, http.StatusInternalServerError, &refusal{code: oauthInternal})
	}
}

// client is the app that sent the form f and the values it must have, or false once it has answered why not. An app that
// was taken off the list gets no more tokens here.
func (s *Server) client(w http.ResponseWriter, f url.Values, needed ...string) (string, bool) {
	for name, sent := range f {
		if len(sent) > 1 {
			code := oauthBadRequest
			if name == "resource" {
				code = oauthBadTarget
			}
			oauthError(w, http.StatusBadRequest, &refusal{code, "a value is there more than once"})
			return "", false
		}
	}
	for _, name := range append([]string{"client_id"}, needed...) {
		if f.Get(name) == "" {
			oauthError(w, http.StatusBadRequest, &refusal{oauthBadRequest, name + " is missing"})
			return "", false
		}
	}
	client := f.Get("client_id")
	if !s.apps.has(client) {
		oauthError(w, http.StatusBadRequest, &refusal{code: oauthBadClient})
		return "", false
	}
	return client, true
}

type appTokensOut struct {
	Access  string `json:"access_token"`
	Type    string `json:"token_type"`
	Life    int    `json:"expires_in"`
	Refresh string `json:"refresh_token"`
	Scope   string `json:"scope"`
}

func (s *Server) token(w http.ResponseWriter, r *http.Request, _ Identity) {
	f := r.PostForm
	needed := []string{"grant_type"}
	switch f.Get("grant_type") {
	case "authorization_code":
		needed = append(needed, "code", "code_verifier")
	case "refresh_token":
		needed = append(needed, "refresh_token")
	}
	client, ok := s.client(w, f, needed...)
	if !ok {
		return
	}
	resource := ""
	if sent := f.Get("resource"); sent != "" {
		if !s.rightResource(client, sent) {
			s.failGrant(w, errTarget)
			return
		}
		resource = s.resourceOf(client)
	}
	var got Tokens
	var err error
	switch f.Get("grant_type") {
	case "authorization_code":
		got, err = s.accounts.Redeem(CodeUse{Code: f.Get("code"), Client: client, ReturnTo: f.Get("redirect_uri"), Verifier: f.Get("code_verifier"), Resource: resource})
	case "refresh_token":
		got, err = s.accounts.Refresh(f.Get("refresh_token"), client)
	default:
		oauthError(w, http.StatusBadRequest, &refusal{code: oauthBadGrantType})
		return
	}
	if err != nil {
		s.failGrant(w, err)
		return
	}
	logDevice(w, got.Device.ID)
	scope := scopeOf(got.Device.Access)
	if got.Device.Kind == KindDevice {
		writeJSON(w, http.StatusOK, cloudapi.LoginOut{Token: got.Access, TokenType: "Bearer", Scope: scope, Device: got.Device.ID, Name: got.Device.Name, Access: string(got.Device.Access),
			Account: got.User, Server: version.Version, Schema: memory.SchemaVersion, Contract: contractVersion})
		return
	}
	writeJSON(w, http.StatusOK, appTokensOut{Access: got.Access, Type: "Bearer", Life: int(got.Life.Seconds()), Refresh: got.Refresh, Scope: scope})
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request, _ Identity) {
	client, ok := s.client(w, r.PostForm, "token")
	if !ok {
		return
	}
	if err := s.accounts.EndToken(r.PostForm.Get("token"), client); err != nil {
		s.failGrant(w, err)
		return
	}
	w.WriteHeader(http.StatusOK) // 없는 토큰도 같은 답이다(RFC 7009, 2.2)
}
