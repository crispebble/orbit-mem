package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
)

type web struct {
	t        *testing.T
	accounts *Accounts
	clock    *clock
	server   *Server
	url      string
	log      *bytes.Buffer
	host     string // 요청이 대는 Host. 비면 url의 것
}

type safeWriter struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (w *safeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func newWeb(t *testing.T, opts ...Option) *web {
	t.Helper()
	a, c, dir := newAccounts(t)
	buf := &bytes.Buffer{}
	s := New(dir, a, log.New(&safeWriter{b: buf}, "", 0), opts...)
	s.spaces.free = func(string) (int64, error) { return plenty, nil } // 시험을 돌리는 컴퓨터의 디스크와 상관없게 한다
	ts := httptest.NewServer(s)
	t.Cleanup(func() { ts.Close(); s.Wait() })
	return &web{t: t, accounts: a, clock: c, server: s, url: ts.URL, log: buf}
}

// newPublicWeb is a server with a public address behind a proxy on the same computer: every request comes from 127.0.0.1 and
// names the public address.
func newPublicWeb(t *testing.T, opts ...Option) *web {
	t.Helper()
	public, err := ParsePublicURL(publicURL)
	if err != nil {
		t.Fatal(err)
	}
	w := newWeb(t, append([]Option{WithPublicURL(public)}, opts...)...)
	w.host = publicHost
	return w
}

// do sends one request and decodes a 2xx answer into out. It gives the status and the error code.
func (w *web) do(method, path, token string, in, out any) (int, string) {
	w.t.Helper()
	var body io.Reader
	switch v := in.(type) {
	case nil:
	case string:
		body = strings.NewReader(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			w.t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, w.url+path, body)
	if err != nil {
		w.t.Fatal(err)
	}
	req.Host = w.host
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		w.t.Fatal(err)
	}
	if res.StatusCode/100 != 2 {
		var e cloudapi.Error
		_ = json.Unmarshal(b, &e)
		return res.StatusCode, e.Code
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			w.t.Fatalf("%s %s: %v: %s", method, path, err, b)
		}
	}
	return res.StatusCode, ""
}

// toolCall is a tool of host contract 3 as a device asks for it.
type toolCall struct {
	Request json.RawMessage `json:"request"`
	Person  bool            `json:"person,omitempty"`
	At      memory.Position `json:"at"`
}

// tool runs the tool of the body in (a toolCall or its text) for the device of token, as every way that runs one does
// (runTool), with the checks of a device's request but without the rules of a late write: those have tests of their own.
func (w *web) tool(token string, in any, out *cloudapi.CallOut) (status int, code string) {
	w.t.Helper()
	text, ok := in.(string)
	if !ok {
		b, err := json.Marshal(in)
		if err != nil {
			w.t.Fatal(err)
		}
		text = string(b)
	}
	s, rec := w.server, httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/tool", http.MaxBytesReader(rec, io.NopCloser(strings.NewReader(text)), cloudapi.MaxBody))
	r.Header.Set("Authorization", "Bearer "+token)
	s.guard(route{"POST /tool", needRead, func(rw http.ResponseWriter, r *http.Request, id Identity) {
		var in toolCall
		if !read(rw, r, &in) {
			return
		}
		req, ok := toolRequest(rw, in.Request)
		if !ok {
			return
		}
		res, herr, err := s.runTool(id, req, in.Person)
		if err != nil {
			s.fail(rw, err)
			return
		}
		got, err := toolAnswer(res, herr)
		if err != nil {
			s.fail(rw, err)
			return
		}
		got.Changes = s.after(id, in.At)
		writeJSON(rw, http.StatusOK, got)
	}})(rec, r)
	if rec.Code != http.StatusOK {
		var e cloudapi.Error
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return rec.Code, e.Code
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			w.t.Fatal(err)
		}
	}
	return rec.Code, ""
}

func (w *web) call(token, name string, args map[string]any, at memory.Position) cloudapi.CallOut {
	w.t.Helper()
	req, err := json.Marshal(map[string]any{"contract": 3, "host": "claude", "session": "s-1", "name": name, "args": args,
		"cwd": "/home/ha/app", "where": map[string]any{"key": "github.com/acme/app", "kind": "remote", "dir": "/home/ha/app", "home": "/home/ha", "git": true}})
	if err != nil {
		w.t.Fatal(err)
	}
	var out cloudapi.CallOut
	if st, code := w.tool(token, toolCall{Request: req, At: at}, &out); st != 200 {
		w.t.Fatalf("%s: %d %s", name, st, code)
	}
	return out
}

// save saves a memory of the person as a whole and gives its id.
func (w *web) save(token, title, topic string) (string, *memory.Changes) {
	w.t.Helper()
	out := w.call(token, "memory_save", map[string]any{"kind": "rule", "title": title, "body": title + ".", "topic": topic, "appliesTo": "user",
		"source": map[string]any{"kind": "quote", "excerpt": title}}, memory.Position{})
	if out.Error != nil {
		w.t.Fatalf("%+v", out.Error)
	}
	var res struct {
		Result struct {
			Memory struct{ ID string }
		}
	}
	if err := json.Unmarshal(out.Result, &res); err != nil || res.Result.Memory.ID == "" {
		w.t.Fatalf("%v: %s", err, out.Result)
	}
	return res.Result.Memory.ID, out.Changes
}

func (w *web) deviceOf(name string) (string, User, Device) {
	w.t.Helper()
	u, err := w.accounts.UserNamed(name)
	if err != nil {
		u = addUser(w.t, w.accounts, name)
	}
	var out cloudapi.ConnectOut
	if st, code := w.do("POST", cloudapi.PathConnect, "", cloudapi.ConnectIn{Code: newCode(w.t, w.accounts, u.ID), Name: "기기"}, &out); st != 200 {
		w.t.Fatal(st, code)
	}
	return out.Token, u, Device{ID: out.Device}
}

func TestHTTP_두_기기가_한_공간을_쓴다(t *testing.T) {
	w := newWeb(t)
	t1, _, d1 := w.deviceOf("하영")
	t2, _, _ := w.deviceOf("하영")
	id, ch := w.save(t1, "배포는 금요일에 하지 않는다", "배포")
	if ch == nil || len(ch.Items) == 0 {
		t.Fatal("저장의 답에 바뀐 것이 없다")
	}
	var c memory.Changes
	if st, code := w.do("GET", cloudapi.PathChanges, t2, nil, &c); st != 200 {
		t.Fatal(st, code)
	}
	replica, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()
	if err := replica.ApplyChanges(c); err != nil {
		t.Fatal(err)
	}
	if _, err := replica.Get(id); err != nil {
		t.Errorf("다른 기기의 사본에 없다: %v", err)
	}
	lines, err := replica.Ledger(memory.LedgerFilter{Limit: 1})
	if err != nil || len(lines) != 1 || lines[0].Connection != memory.DeviceConnection(d1.ID) {
		t.Errorf("쓴 기기: %+v %v", lines, err)
	}
	at, _ := replica.ReplicaPosition()
	if st, _ := w.do("GET", fmt.Sprintf("%s?epoch=%s&after=%d", cloudapi.PathChanges, at.Epoch, at.Seq), t2, nil, &c); st != 200 || len(c.Items) != 0 || c.After != at.Seq {
		t.Errorf("이어 받기: %d %+v", st, c)
	}
	// 지우기도 사본에 온다
	var f cloudapi.ForgetOut
	if st, code := w.do("POST", cloudapi.PathForget, t2, cloudapi.ForgetIn{IDs: []string{id}, At: at}, &f); st != 200 || len(f.Forgotten) != 1 {
		t.Fatalf("%d %s %+v", st, code, f)
	}
	if err := replica.ApplyChanges(*f.Changes); err != nil {
		t.Fatal(err)
	}
	if _, err := replica.Get(id); err == nil {
		t.Error("지운 기억이 사본에 남았다")
	}
}

// 다른 계정의 기억 id, 변경 id, 기기 id를 넣은 어떤 요청도 그것을 보이거나 바꾸지 못한다.
func TestHTTP_다른_계정의_것에는_닿지_않는다(t *testing.T) {
	w := newWeb(t)
	mine, _, myDevice := w.deviceOf("하영")
	other, _, _ := w.deviceOf("민")
	secret := "하영만 아는 배포 규칙"
	id, ch := w.save(mine, secret, "배포")
	w.save(other, "민의 규칙", "배포") // 같은 주제여도 서로 대체하지 않는다
	var ledger string
	for _, it := range ch.Items {
		if it.Kind == memory.ChangedLedger {
			ledger = it.ID
		}
	}
	quote := map[string]any{"kind": "quote", "excerpt": "그렇게"}
	for name, args := range map[string]map[string]any{
		"memory_find":   {"query": "배포 규칙", "state": "all"},
		"memory_get":    {"ids": []string{id}},
		"memory_update": {"id": id, "body": "바뀜", "source": quote},
		"memory_revert": {"change": ledger},
		"memory_save": {"kind": "rule", "title": "다른 것", "body": "본문", "topic": "다른 것", "appliesTo": "user", "source": quote,
			"supersedes": []string{id}},
	} {
		out := w.call(other, name, args, memory.Position{})
		b, _ := json.Marshal(out)
		if strings.Contains(string(b), secret) {
			t.Errorf("%s가 남의 글을 보였다: %s", name, b)
		}
		if (name == "memory_update" || name == "memory_revert" || name == "memory_save") && out.Error == nil {
			t.Errorf("%s가 거절되지 않았다: %s", name, out.Result)
		}
	}
	if st, code := w.do("POST", cloudapi.PathForget, other, cloudapi.ForgetIn{IDs: []string{id}}, nil); st != 404 {
		t.Errorf("남의 기억 지우기: %d %s", st, code)
	}
	if st, code := w.do("DELETE", cloudapi.PathDevices+"/"+myDevice.ID, other, nil, nil); st != 404 {
		t.Errorf("남의 기기 끊기: %d %s", st, code)
	}
	var ds []Device
	if st, _ := w.do("GET", cloudapi.PathDevices, other, nil, &ds); st != 200 || len(ds) != 1 || ds[0].ID == myDevice.ID {
		t.Errorf("기기 목록: %d %+v", st, ds)
	}
	var c memory.Changes
	w.do("GET", cloudapi.PathChanges, other, nil, &c)
	if b, _ := json.Marshal(c); strings.Contains(string(b), secret) || len(c.Items) == 0 {
		t.Errorf("바뀐 것에 남의 글이 있다: %s", b)
	}
	w.do("GET", cloudapi.PathChanges, mine, nil, &c)
	if b, _ := json.Marshal(c); !strings.Contains(string(b), secret) || strings.Contains(string(b), "바뀜") || strings.Contains(string(b), "민의 규칙") {
		t.Errorf("내 기억이 바뀌었다: %s", b)
	}
}

func TestHTTP_토큰이_없으면_모든_길이_거절한다(t *testing.T) {
	w := newPublicWeb(t)
	addUser(t, w.accounts, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	token, u, d := w.deviceOf("하영")
	var paths [][2]string
	for _, rt := range w.server.routes() {
		if method, path, _ := strings.Cut(rt.pattern, " "); !takesNoToken(rt.need) {
			paths = append(paths, [2]string{method, strings.ReplaceAll(path, "{id}", d.ID)})
		}
	}
	refused := func(when, token string) {
		for _, p := range paths {
			if st, code := w.do(p[0], p[1], token, map[string]any{}, nil); st != 401 || code != cloudapi.CodeUnauthorized {
				t.Errorf("%s %v: %d %s", when, p, st, code)
			}
		}
	}
	refused("없음", "")
	refused("틀림", token+"x")
	if err := w.accounts.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	refused("멈춘 계정", token)
	if err := w.accounts.SetDisabled(u.ID, false); err != nil {
		t.Fatal(err)
	}
	if st, _ := w.do("DELETE", cloudapi.PathDevices+"/"+d.ID, token, nil, nil); st != 200 {
		t.Fatal(st)
	}
	refused("끊은 기기", token)
	if st, _ := w.do("GET", cloudapi.PathHealth, "", nil, nil); st != 200 {
		t.Error("healthz", st)
	}
}

func TestHTTP_틀린_요청과_너무_많은_요청(t *testing.T) {
	w := newWeb(t)
	token, _, _ := w.deviceOf("하영")
	where := `"where":{"key":"github.com/a/b","kind":"remote"}`
	for name, c := range map[string]struct {
		body   string
		status int
	}{
		"JSON 아님":     {`{`, 400},
		"옛 계약":        {`{"request":{"contract":2,"name":"memory_find","args":{}}}`, 400},
		"활동은 기기에만":    {`{"request":{"contract":3,"name":"activity_find","args":{},` + where + `}}`, 400},
		"정리 에이전트의 도구": {`{"request":{"contract":3,"name":"memory_learn_report","args":{},` + where + `}}`, 400},
		"너무 큼":        {`{"request":{"name":"` + strings.Repeat("a", cloudapi.MaxBody) + `"}}`, 413},
	} {
		if st, code := w.tool(token, c.body, nil); st != c.status {
			t.Errorf("%s: %d %s", name, st, code)
		}
	}
	// 폴더만 있고 판정이 없으면 서버의 폴더로 추측하지 않는다
	var out cloudapi.CallOut
	if st, _ := w.tool(token, `{"request":{"contract":3,"name":"memory_find","cwd":"/tmp","args":{}}}`, &out); st != 200 || out.Error == nil || out.Error.Code != host.CodeUsage {
		t.Errorf("where 없음: %d %+v", st, out.Error)
	}
	if st, _ := w.do("GET", cloudapi.PathChanges+"?after=-1", token, nil, nil); st != 400 {
		t.Error("음수 순번", st)
	}
	w.clock.t = w.clock.t.Add(time.Minute)
	last := 0
	for range callsPerMinute + 1 {
		last, _ = w.do("GET", cloudapi.PathDevices, token, nil, nil)
	}
	if last != 429 {
		t.Errorf("기기 한도: %d", last)
	}
	for range codesPerMinute + 1 {
		last, _ = w.do("POST", cloudapi.PathConnect, "", cloudapi.ConnectIn{Code: "AAAAA-AAAAA", Name: "x"}, nil)
	}
	if last != 429 {
		t.Errorf("코드 한도: %d", last)
	}
	w.clock.t = w.clock.t.Add(time.Minute)
	if st, _ := w.do("GET", cloudapi.PathDevices, token, nil, nil); st != 200 {
		t.Errorf("1분 뒤: %d", st)
	}
}

// 0.30.0 전의 컴퓨터는 거절의 말을 사람에게 보인다. 본문은 읽지 않고 아무것도 적지 않는다.
func TestHTTP_옛_컴퓨터의_부르기는_올리라는_거절만_받는다(t *testing.T) {
	w := newWeb(t)
	token, u, _ := w.deviceOf("하영")
	w.save(token, "있던 규칙", "주제")
	before := w.memoryRows(u)
	read := false
	r := httptest.NewRequest("POST", cloudapi.PathCall, &onRead{do: func() { read = true }, text: strings.NewReader("{")})
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	w.server.ServeHTTP(rec, r)
	var e cloudapi.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 422 || e.Code != cloudapi.CodeRefused || !strings.Contains(e.Message, "0.30.0") || read {
		t.Errorf("%d %+v, 본문을 읽었나 %v", rec.Code, e, read)
	}
	if st, code := w.do("POST", cloudapi.PathCall, "omd_none", callBody(t, "memory_save", rule("새 규칙", "글", "새 주제")), nil); st != 401 || code != cloudapi.CodeUnauthorized {
		t.Errorf("모르는 토큰: %d %s", st, code)
	}
	if st, code := w.do("POST", cloudapi.PathCall, token, callBody(t, "memory_save", rule("새 규칙", "글", "새 주제")), nil); st != 422 || code != cloudapi.CodeRefused {
		t.Errorf("저장: %d %s", st, code)
	}
	w.server.Wait()
	sameRows(t, "옛 부르기", before, w.memoryRows(u))
}

func TestHTTP_기록에_글과_토큰이_없고_서버의_파일을_읽지_않는다(t *testing.T) {
	w := newWeb(t)
	token, _, d := w.deviceOf("하영")
	file := filepath.Join(t.TempDir(), "비밀.txt")
	if err := os.WriteFile(file, []byte("서버에만 있는 글이다"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out cloudapi.WriteOut
	in := lateBody(t, "memory_save", map[string]any{"kind": "fact", "title": "로그에 없어야 할 글", "body": "본문", "topic": "x", "appliesTo": "user",
		"source": map[string]any{"kind": "verification", "ref": file, "excerpt": "서버에만 있는 글이다"}})
	if st, code := w.do("POST", cloudapi.PathWrite, token, in, &out); st != 200 || out.Error != nil {
		t.Fatalf("%d %s %+v", st, code, out.Error)
	}
	for _, it := range out.Changes.Items {
		for _, src := range it.Rows["sources"] {
			if n, _ := src["rechecked"].(json.Number); n == "1" || src["rechecked"] == int64(1) {
				t.Error("서버의 파일을 읽어 확인했다")
			}
		}
	}
	w.do("GET", "/v1/없는길/"+token, "", nil, nil)
	w.server.Wait()
	s := w.log.String()
	for _, bad := range []string{"로그에 없어야 할 글", token} {
		if strings.Contains(s, bad) {
			t.Errorf("기록에 %q가 있다:\n%s", bad, s)
		}
	}
	if !strings.Contains(s, d.ID) {
		t.Errorf("기록에 기기가 없다:\n%s", s)
	}
}

func TestRemoteAddr(t *testing.T) {
	for _, c := range []struct{ addr, forwarded, want string }{
		{"203.0.113.9:1", "", "203.0.113.9"},
		{"203.0.113.9:1", "198.51.100.1", "203.0.113.9"}, // 밖에서 온 머리글은 믿지 않는다
		{"127.0.0.1:1", "10.9.9.9, 198.51.100.1", "198.51.100.1"},
		{"172.18.0.2:1", "198.51.100.1", "198.51.100.1"},
		{"127.0.0.1:1", "엉터리", "127.0.0.1"},
		{"[2001:db8:1:2:3::4]:1", "", "2001:db8:1:2::/64"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.addr
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		if got := (&Server{}).remoteAddr(r); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}
