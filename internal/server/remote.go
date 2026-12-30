package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/version"
)

// 원격 MCP(/mcp): claude.ai 같은 앱이 사람이 허락한 권한으로 그 계정의 기억을 찾고, 읽고, 남기고, 고친다.
//
// 지키는 것:
//   - 앱의 토큰만 받는다. 컴퓨터의 토큰은 401이고, 앱의 토큰은 /v1에서 401이다. 무엇이 틀렸는지는 말하지 않는다.
//   - 요청과 요청 사이에 남는 것이 없다. MCP 서버를 요청마다 그 연결의 권한으로 새로 만들고, 세션 id를 주지도 읽지도 않는다. 나눠
//     쓰는 것은 도구 입력의 꼴(schemas)뿐이고, 거기에는 기억의 글이 없다.
//   - 앱이 보내는 글에는 다른 사람의 글이 섞여 있을 수 있다. 그래서 앱이 쓴 것은 AI가 쓴 것이고(사용자의 말이라고 해도, 사용자의
//     말에서 온 기억을 고쳐도), 컴퓨터가 늘 지키거나 도구를 부르기 직전에 따르는 기억은 어떤 길로도 바꾸지 못한다
//     (host.Options.Guarded).
//   - 앱에는 폴더가 없다. 기억을 둘 곳은 앱이 이름으로 말하고, 그 이름은 계정에 이미 있는 것이어야 한다. 폴더에서 정하는 값과 옛
//     이름의 칸은 받지 않으며, 보내면 거절한다.
//   - 도구는 runTool로만 부른다. 권한은 거기서 다시 본다.
//   - 권한이 없는 도구를 부르면 도구의 오류로 답한다(HTTP 200). 403이면 앱이 로그인부터 다시 시킨다.

// guardApp puts rt behind the checks of an app, in this order: the public address, the page that calls (Origin), the token
// of an app, and the calls per minute of its connection.
func (s *Server) guardApp(rt route) http.HandlerFunc {
	checked := func(w http.ResponseWriter, r *http.Request) {
		if !s.fromHere(r) {
			writeError(w, http.StatusForbidden, cloudapi.CodeBadRequest, "")
			return
		}
		token := bearer(r)
		id, err := s.accounts.AuthenticateApp(token)
		if errors.Is(err, ErrUnauthorized) {
			w.Header().Set("WWW-Authenticate", s.challenge(token != ""))
			writeError(w, http.StatusUnauthorized, cloudapi.CodeUnauthorized, i18n.T("server.app.unauthorized"))
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		logDevice(w, id.Device)
		if !s.calls.allow(id.Device) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, cloudapi.CodeTooMany, "")
			return
		}
		rt.handle(w, r, id)
	}
	behind := s.onPublicHost(checked, func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMisdirectedRequest, cloudapi.CodeBadRequest, "")
	})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		behind(w, r)
	}
}

// challenge is the WWW-Authenticate of a 401: where the app learns how to connect (RFC 9728), and what it may ask for. wrong
// says that a token was sent (RFC 6750, 3.1: without one there is no error to name).
func (s *Server) challenge(wrong bool) string {
	out := fmt.Sprintf(`Bearer resource_metadata="%s%s%s", scope="%s"`, s.public, pathResourceInfo, pathMCP, scopeOf(AccessWrite))
	if wrong {
		out += `, error="invalid_token"`
	}
	return out
}

// fromHere says whether the page the request came from, when a browser says so, may call /mcp: one of this server or of an
// app on the list. MCP 2026-07-28은 Origin을 확인하고 틀리면 403으로 답하라고 한다(DNS rebinding). 앱의 서버와 명령줄 프로그램은
// Origin을 보내지 않는다.
func (s *Server) fromHere(r *http.Request) bool {
	sent := r.Header.Values("Origin")
	return len(sent) == 0 || len(sent) == 1 && (s.public.names(sent[0], "") || s.apps.lives(sent[0]))
}

type remoteKey struct{}

// newRemote is the handler of the MCP requests: it answers with the server that remote puts in their context.
func newRemote() http.Handler {
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		srv, _ := r.Context().Value(remoteKey{}).(*mcp.Server)
		return srv
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: cloudapi.MaxBody,
		// 같은 컴퓨터의 프록시를 거친 요청은 127.0.0.1로 와서 공개 주소의 Host를 댄다. SDK는 그것을 403으로 막는다. Host는
		// onPublicHost가 이미 보았다.
		DisableLocalhostProtection: true})
}

// remote answers one MCP request of the app id.
func (s *Server) remote(w http.ResponseWriter, r *http.Request, id Identity) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		decoded(w, err)
		return
	}
	// 옛 규격은 한 요청에 여러 부르기를 묶게 했다. 분당 횟수는 요청마다 세므로 받지 않는다(새 규격에는 없다).
	if bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("[")) {
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), remoteKey{}, s.remoteServer(id)))
	r.Body = io.NopCloser(bytes.NewReader(body))
	s.mcp.ServeHTTP(unstored{w}, r)
}

// unstored keeps the answers of the MCP handler out of every cache: it sets a Cache-Control of its own, which lets them be
// stored.
type unstored struct{ http.ResponseWriter }

func (w unstored) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(status)
}

func (w unstored) Write(p []byte) (int, error) {
	w.Header().Set("Cache-Control", "no-store")
	return w.ResponseWriter.Write(p)
}

// remoteServer is the MCP server of one request of the connection id: the tools of its access, and nothing of any other.
func (s *Server) remoteServer(id Identity) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "orbit-mem", Version: version.Version}, &mcp.ServerOptions{
		SchemaCache: s.schemas,
		// 도구 목록은 바뀌었다고 알리지 않는다: 알릴 연결이 남아 있지 않다
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		// 안내에는 그 계정의 핵심 기억이, 목록에는 그 연결의 권한이 들었다
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) { c.TTLMs, c.CacheScope = 0, "private" },
	})
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
			defer func() {
				if p := recover(); p != nil { // SDK의 고루틴이라 여기서 막지 않으면 서버가 끝난다
					s.log.Printf("panic %T", p)
					res, err = nil, errors.New("internal error")
				}
			}()
			if call, ok := req.(*mcp.CallToolRequest); ok {
				if needs, known := toolNeeds[call.Params.Name]; known && !id.Access.allows(needs) {
					return refusedCall(ErrReadOnly), nil
				}
			}
			res, err = next(ctx, method, req)
			switch r := res.(type) {
			case *mcp.InitializeResult:
				if r != nil {
					r.Instructions = s.instructions(id)
				}
			case *mcp.DiscoverResult:
				if r != nil {
					r.Instructions = s.instructions(id)
				}
			}
			return res, err
		}
	})
	addRemote(s, srv, id, "memory_find", aboutFind, func(in *remoteFind) error {
		if in.Scope == "" || in.Scope == "here" {
			in.Scope = "all"
		}
		return nil
	})
	addRemote(s, srv, id, "memory_get", aboutGet, func(*remoteGet) error { return nil })
	addRemote(s, srv, id, "memory_save", aboutSave, func(in *remoteSave) error {
		if err := in.Source.byAI(); err != nil {
			return err
		}
		return s.checkTarget(id, &in.AppliesTo)
	})
	addRemote(s, srv, id, "memory_update", aboutUpdate, func(in *remoteUpdate) error {
		switch in.Action {
		case "", "edit", "remove", "restore", "reviewed":
		case "pin", "unpin":
			return memory.ErrKeepCore
		default:
			return said(i18n.T("server.app.action"))
		}
		if in.AppliesTo == "" {
			return nil
		}
		return s.checkTarget(id, &in.AppliesTo)
	})
	addRemote(s, srv, id, "memory_revert", aboutRevert, func(*remoteRevert) error { return nil })
	return srv
}

// addRemote gives srv the tool name, when id's access is enough for it. prepare checks and completes the arguments, which
// then go to the tool of the same name as they are.
func addRemote[In any](s *Server, srv *mcp.Server, id Identity, name, about string, prepare func(in *In) error) {
	if !id.Access.allows(toolNeeds[name]) {
		return
	}
	no := false
	hints := &mcp.ToolAnnotations{ReadOnlyHint: toolNeeds[name] == AccessRead, OpenWorldHint: &no}
	if !hints.ReadOnlyHint {
		hints.DestructiveHint = &no // 모든 변경은 되돌릴 수 있다
	}
	mcp.AddTool(srv, &mcp.Tool{Name: name, Description: about, Annotations: hints}, func(_ context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		if err := prepare(&in); err != nil {
			return nil, nil, s.told(err)
		}
		out, err := s.runRemote(id, name, in)
		return nil, out, err
	})
}

func refusedCall(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}
}

// said is an error whose text is for the app.
type said string

func (e said) Error() string { return string(e) }

// told is err as the app may see it. What is only the server's to know goes to the log.
func (s *Server) told(err error) error {
	var text said
	var fixed *i18n.Error // 정해 둔 글이라 아무것도 새지 않는다. 그것을 감싼 글은 아니다
	switch {
	case errors.Is(err, ErrUnauthorized): // 그 글은 컴퓨터에게 하는 말이다
		return said(i18n.T("server.app.unauthorized"))
	case errors.As(err, &text):
		return text
	case errors.As(err, &fixed):
		return fixed
	}
	s.log.Printf("error %v", err)
	return said(i18n.T("server.app.failed"))
}

// runRemote runs the memory tool name with args for the app id: what the tool gives, or the error the app is told.
func (s *Server) runRemote(id Identity, name string, args any) (any, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, s.told(err)
	}
	// 나머지 칸은 비운다: 앱에는 폴더도, 기기가 확인해 준 것도 없다
	return s.answer(s.runTool(id, host.Request{Contract: contractVersion, Name: name, Args: b}, false))
}

// answer is what runTool gave as the app gets it: the tool's own answer or refusal, and no more than that of anything else.
func (s *Server) answer(res any, herr *host.Error, err error) (any, error) {
	switch {
	case err != nil:
		return nil, s.told(err)
	case herr == nil:
		if out, ok := res.(host.CallOut); ok {
			return out.Result, nil
		}
		return nil, s.told(fmt.Errorf("answer %T", res))
	case herr.Code == host.CodeTool:
		return nil, said(herr.Message)
	case herr.MayHaveApplied:
		return nil, said(i18n.T("server.app.maybe"))
	}
	return nil, s.told(fmt.Errorf("answer %s", herr.Code))
}

// maxNames is how many targets a refusal shows.
const maxNames = 30

// checkTarget refuses a target (appliesTo) that is not user or one of the names the current memories of id's account have.
// Without this an app would make up a name, and no computer would ever recall the memory.
func (s *Server) checkTarget(id Identity, applies *string) error {
	*applies = strings.TrimSpace(*applies)
	if *applies == place.AppliesTo(memory.ScopeGlobal) {
		return nil
	}
	var names []string
	if err := s.spaces.read(id, func(st *memory.Store) error {
		ms, err := st.List(memory.StateCurrent) // 최근에 바뀐 것부터
		for _, m := range ms {
			if name := place.AppliesTo(m.Scope); named(m.Scope) && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		return err
	}); err != nil {
		return err
	}
	if slices.Contains(names, *applies) {
		return nil
	}
	list := i18n.T("server.app.no_names")
	if len(names) > 0 {
		list = strings.Join(names[:min(len(names), maxNames)], ", ")
	}
	if len(names) > maxNames {
		list = i18n.T("server.app.more_names", list, len(names)-maxNames)
	}
	if *applies == "" {
		return said(i18n.T("server.app.no_target", list))
	}
	return said(i18n.T("server.app.unknown_target", memory.ClipRunes(*applies, 100), list))
}

// named says whether scope is one an app may name: a product or a repository. A folder is one computer's own, and product:? is
// a folder whose product is not known.
func named(scope string) bool {
	key, repo := strings.CutPrefix(place.AppliesTo(scope), "repo:")
	return place.ProductOf(scope) != "" || repo && !place.IsFolder(key) && !strings.HasPrefix(key, "@")
}

// instructions is what the app's model is told of this server, with the core memories that apply to all work.
func (s *Server) instructions(id Identity) string {
	out := aboutReading
	if id.Access.allows(AccessWrite) {
		out += aboutWriting
	} else {
		out += aboutReadOnly
	}
	core, err := s.userCore(id)
	if err != nil { // 핵심 없이도 찾고 남길 수 있다
		s.log.Printf("instructions: %v", err)
	}
	if core != "" {
		out += aboutCore + core
	}
	return out
}

// userCore is the core memories of id's account that apply to all work, as a computer puts them in at the start of a
// session: only those that hold now, and whole ones, up to memory.UserCoreRunes.
func (s *Server) userCore(id Identity) (string, error) {
	var b strings.Builder
	err := s.spaces.read(id, func(st *memory.Store) error {
		core, err := st.Core(memory.ScopeGlobal)
		if err != nil {
			return err
		}
		judge, err := st.Viewer()
		if err != nil {
			return err
		}
		left := memory.UserCoreRunes
		for _, m := range core {
			entry := memory.CoreEntry(m)
			n := utf8.RuneCountInString(entry)
			if v := judge.Of(m); !v.Current() || v.HeldForReview || n > left {
				continue
			}
			left -= n
			b.WriteString(entry)
		}
		return nil
	})
	return b.String(), err
}
