package hostbridge

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// resolvedTemp is a temporary folder with its links resolved: the bridge keeps real paths.
func resolvedTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func newStore(t *testing.T) *memory.Store {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// put writes a Claude auto memory file under cfg for the folder enc and sets its modified time to age before now.
func put(t *testing.T, cfg, enc, name, text string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(cfg, "projects", enc, "memory", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return p
}

const day = 24 * time.Hour

func opts(cfg string, known ...string) Options {
	return Options{ConfigDir: cfg, Known: known, Now: now}
}

// AC-36: 최근 30일에 바뀐 파일은 찾히고, 30일보다 오래된 파일·지워진 파일·비밀값이 든 파일은 찾히지 않는다.
func TestBridge_30일_안의_파일만_색인하고_비밀값_파일은_거절한다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	fresh := put(t, cfg, "-w-app", "deploy.md", "---\nname: 배포 메모\ndescription: 스모크 시험 순서\ntype: project\n---\n배포 전에 스모크 시험을 먼저 돈다.\n", 2*day)
	put(t, cfg, "-w-app", "old.md", "# 옛 메모\n옛 낱말 스모크 시험\n", 31*day)
	put(t, cfg, "-w-app", "secret.md", "# 키 메모\n스모크 키는 sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEF 이다\n", day)
	put(t, cfg, "-w-app", "hidden.md", "# 숨은 메모\n스모크\u200b시험 숨은 글자\n", day)
	res, err := Rescan(s, opts(cfg))
	if err != nil || res.New != 1 || res.Indexed != 1 || res.Rejected != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	hits, _ := s.BridgeFind(memory.BridgeQuery{Query: "스모크 시험", All: true, Limit: 8})
	if len(hits) != 1 || hits[0].Path != fresh || hits[0].Title != "배포 메모" || !strings.HasPrefix(hits[0].ID, "h-") {
		t.Fatalf("%+v", hits)
	}
	st, _ := s.BridgeStatus()
	if len(st.Rejected) != 2 {
		t.Fatalf("rejected %+v", st.Rejected)
	}
	// 지운 파일은 다음 훑기에서 색인에서 빠진다.
	if err := os.Remove(fresh); err != nil {
		t.Fatal(err)
	}
	res, err = Rescan(s, opts(cfg))
	if err != nil || res.Removed != 1 || res.Indexed != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if hits, _ = s.BridgeFind(memory.BridgeQuery{Query: "스모크 시험", All: true, Limit: 8}); len(hits) != 0 {
		t.Fatalf("a removed file is found: %+v", hits)
	}
}

func TestBridge_30일이_지나면_다음_훑기에서_색인에서_빠진다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	p := put(t, cfg, "-w-app", "a.md", "# 메모\n낱말 하나\n", 29*day)
	if res, _ := Rescan(s, opts(cfg)); res.Indexed != 1 {
		t.Fatalf("%+v", res)
	}
	later := opts(cfg)
	later.Now = now.Add(3 * day) // 파일은 그대로이고 때만 지나 32일이 된다
	res, err := Rescan(s, later)
	if err != nil || res.Removed != 1 || res.Indexed != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := Read(s, memory.BridgeID(p), later); err == nil {
		t.Fatal("an out of window file is read")
	}
}

func TestBridge_훑기는_새로_생긴_수와_바뀐_수를_돌려준다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	a := put(t, cfg, "-w-app", "a.md", "# A\n첫 내용\n", day)
	put(t, cfg, "-w-app", "b.md", "# B\n둘째 내용\n", day)
	if res, _ := Rescan(s, opts(cfg)); res.New != 2 || res.Changed != 0 {
		t.Fatalf("first %+v", res)
	}
	if res, _ := Rescan(s, opts(cfg)); res.New != 0 || res.Changed != 0 || res.Removed != 0 || res.Indexed != 2 {
		t.Fatalf("same %+v", res)
	}
	put(t, cfg, "-w-app", "a.md", "# A\n바뀐 내용\n", 0)
	put(t, cfg, "-w-app", "c.md", "# C\n셋째 내용\n", 0)
	if res, _ := Rescan(s, opts(cfg)); res.New != 1 || res.Changed != 1 || res.Indexed != 3 {
		t.Fatalf("changed %+v", res)
	}
	_ = a
}

// 범위: 알려진 폴더를 Claude Code와 같은 규칙(영문자·숫자 밖은 모두 -)으로 인코딩해 맞춘다.
func TestBridge_범위는_알려진_폴더를_같은_규칙으로_인코딩해_맞춘다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	put(t, cfg, "-Users-me--workspace-my-app", "a.md", "# 앱\n작업 메모 하나\n", day)
	put(t, cfg, "-Users-me-unknown", "b.md", "# 모르는 곳\n작업 메모 둘\n", day)
	put(t, cfg, "-opt-a-b", "c.md", "# 겹침\n작업 메모 셋\n", day)
	if _, err := Rescan(s, opts(cfg, "/Users/me/_workspace/my-app", "/opt/a-b", "/opt/a/b")); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	hits, _ := s.BridgeFind(memory.BridgeQuery{Query: "작업 메모", All: true, Limit: 8})
	for _, h := range hits {
		dirs[h.Title] = h.Dir
	}
	if dirs["앱"] != "/Users/me/_workspace/my-app" {
		t.Fatalf("known folder not matched: %v", dirs)
	}
	if dirs["모르는 곳"] != "" {
		t.Fatalf("unknown folder matched: %v", dirs)
	}
	if dirs["겹침"] != "" { // 두 폴더가 같은 이름이 되면 어느 쪽인지 알 수 없다: 범위 없이 all로만 찾힌다
		t.Fatalf("ambiguous folder matched: %v", dirs)
	}
}

func TestEncodeDir_영문자와_숫자_밖은_모두_하이픈이다(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/me/_workspace/my-app": "-Users-me--workspace-my-app",
		"/w/한글 폴더":                    "-w------", // 슬래시 둘, 한글 넷, 공백
		"C:\\Users\\me":               "C--Users-me",
		"/a/😀":                        "-a---", // JS 문자열의 UTF-16 단위로 둘
	} {
		if got := EncodeDir(in); got != want {
			t.Errorf("EncodeDir(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBridge_Read는_파일_본문을_주고_바뀐_뒤에는_새_본문을_준다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	p := put(t, cfg, "-w-app", "a.md", "---\nname: 포트 메모\n---\n포트는 8080을 쓴다\n", day)
	Rescan(s, opts(cfg))
	f, err := Read(s, memory.BridgeID(p), opts(cfg))
	if err != nil || f.Title != "포트 메모" || !strings.Contains(f.Body, "포트는 8080을 쓴다") || f.Path != p {
		t.Fatalf("%+v %v", f, err)
	}
	put(t, cfg, "-w-app", "a.md", "---\nname: 포트 메모\n---\n포트는 9090이다\n", 0)
	if f, _ = Read(s, memory.BridgeID(p), opts(cfg)); !strings.Contains(f.Body, "9090") {
		t.Fatalf("stale body %+v", f)
	}
	// 읽는 때에도 입구 검사를 다시 한다: 색인 뒤에 비밀값이 들어간 파일은 주지 않는다.
	put(t, cfg, "-w-app", "a.md", "포트 키 sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEF\n", 0)
	if _, err := Read(s, memory.BridgeID(p), opts(cfg)); err == nil {
		t.Fatal("a file with a secret was read")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(s, memory.BridgeID(p), opts(cfg)); err == nil {
		t.Fatal("a removed file was read")
	}
	if _, err := Read(s, "h-0000000000000000", opts(cfg)); err == nil {
		t.Fatal("an unknown id was read")
	}
}

// 읽기 전용: 훑기와 읽기는 파일의 내용·수정 시각을 바꾸지 않고 폴더에 아무것도 만들지 않는다. 링크와 폴더는 따르지 않는다.
func TestBridge_파일을_쓰지_않고_링크는_따르지_않는다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	p := put(t, cfg, "-w-app", "a.md", "# A\n읽기 전용 낱말\n", day)
	outside := filepath.Join(t.TempDir(), "outside.md")
	os.WriteFile(outside, []byte("# 밖\nzzunique 링크 너머\n"), 0o600)
	if err := os.Symlink(outside, filepath.Join(cfg, "projects", "-w-app", "memory", "link.md")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(p)
	listBefore := tree(t, cfg)
	res, err := Rescan(s, opts(cfg))
	if err != nil || res.Indexed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	Read(s, memory.BridgeID(p), opts(cfg))
	after, _ := os.Stat(p)
	if !after.ModTime().Equal(before.ModTime()) || tree(t, cfg) != listBefore {
		t.Fatal("the bridge wrote into the config folder")
	}
	if hits, _ := s.BridgeFind(memory.BridgeQuery{Query: "zzunique", All: true, Limit: 8}); len(hits) != 0 {
		t.Fatalf("followed a link: %+v", hits)
	}
}

func tree(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err == nil {
			b.WriteString(p + "|" + fi.ModTime().String() + "\n")
		}
		return nil
	})
	return b.String()
}

func TestConfigDir_CLAUDE_CONFIG_DIR가_없으면_홈의_dot_claude다(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/x/cfg")
	if got := ConfigDir(); got != "/x/cfg" {
		t.Fatalf("%q", got)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home, _ := os.UserHomeDir()
	if got := ConfigDir(); got != filepath.Join(home, ".claude") {
		t.Fatalf("%q", got)
	}
}

// N-2: 디렉터리 링크(projects/<x>, <x>/memory)는 따르지 않는다. 설정 폴더 자체의 링크는 한 번 풀어 기준으로 삼는다.
func TestBridge_디렉터리_링크는_따르지_않고_설정_폴더_링크는_푼다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	outside := t.TempDir()
	os.MkdirAll(filepath.Join(outside, "memory"), 0o755)
	os.WriteFile(filepath.Join(outside, "memory", "x.md"), []byte("# 밖\nlinkedword 밖 메모\n"), 0o600)
	os.MkdirAll(filepath.Join(cfg, "projects"), 0o755)
	if err := os.Symlink(outside, filepath.Join(cfg, "projects", "-linked-project")); err != nil { // projects/<x> 링크
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(cfg, "projects", "-real-project"), 0o755)
	if err := os.Symlink(filepath.Join(outside, "memory"), filepath.Join(cfg, "projects", "-real-project", "memory")); err != nil { // <x>/memory 링크
		t.Fatal(err)
	}
	ok := put(t, cfg, "-ok", "a.md", "# 정상\nlinkedword 정상 메모\n", day)
	res, err := Rescan(s, opts(cfg))
	if err != nil || res.Indexed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if hits, _ := s.BridgeFind(memory.BridgeQuery{Query: "linkedword", All: true, Limit: 8}); len(hits) != 1 || hits[0].Path != ok {
		t.Fatalf("followed a directory link: %+v", hits)
	}
	// 설정 폴더 자체가 링크여도 한 번 풀어 읽는다.
	link := filepath.Join(t.TempDir(), "cfg-link")
	if err := os.Symlink(cfg, link); err != nil {
		t.Fatal(err)
	}
	s2 := newStore(t)
	if res, err = Rescan(s2, opts(link)); err != nil || res.Indexed != 1 {
		t.Fatalf("config link %+v %v", res, err)
	}
	// Read도 같은 검사: 색인된 뒤에 memory 폴더가 링크로 바뀌면 주지 않는다.
	id := memory.BridgeID(ok)
	if _, err := Read(s, id, opts(cfg)); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(cfg, "projects", "-ok", "memory")
	os.Rename(moved, moved+".real")
	os.Symlink(moved+".real", moved)
	if _, err := Read(s, id, opts(cfg)); err == nil {
		t.Fatal("read through a directory link")
	}
}

// N-6: 미래 mtime은 건너뛰고, 설정 폴더가 없거나 못 읽으면 색인을 지우지 않으며, 파일 수는 500개로 막는다.
func TestBridge_미래_파일은_건너뛰고_폴더가_없으면_색인을_지우지_않는다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	put(t, cfg, "-w-app", "a.md", "# A\n정상 낱말\n", day)
	put(t, cfg, "-w-app", "future.md", "# F\n미래 낱말\n", -48*time.Hour)
	if res, _ := Rescan(s, opts(cfg)); res.Indexed != 1 {
		t.Fatalf("future file indexed: %+v", res)
	}
	gone := filepath.Join(t.TempDir(), "no-such-config")
	if _, err := Rescan(s, opts(gone)); err == nil {
		t.Fatal("a missing config folder is not told apart from an empty one")
	}
	if hits, _ := s.BridgeFind(memory.BridgeQuery{Query: "정상 낱말", All: true, Limit: 8}); len(hits) != 1 {
		t.Fatalf("the index was cleared: %+v", hits)
	}
	empty := t.TempDir()
	os.MkdirAll(filepath.Join(empty, "projects"), 0o755)
	if res, err := Rescan(s, opts(empty)); err != nil || res.Removed != 1 {
		t.Fatalf("a real empty folder clears the index: %+v %v", res, err)
	}
}

func TestBridge_색인은_500개까지이고_넘친_수를_알린다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	for i := 0; i < 503; i++ {
		put(t, cfg, "-w-app", fmt.Sprintf("f%03d.md", i), fmt.Sprintf("# F%d\n낱말\n", i), time.Duration(i+1)*time.Minute)
	}
	res, err := Rescan(s, opts(cfg))
	if err != nil || res.Indexed != MaxFiles || res.Capped != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	if st, _ := s.BridgeStatus(); st.Capped != 3 || st.Indexed != MaxFiles {
		t.Fatalf("%+v", st)
	}
	if _, err := Read(s, memory.BridgeID(filepath.Join(cfg, "projects", "-w-app", "memory", "f000.md")), opts(cfg)); err != nil { // 최근 것이 남는다
		t.Fatal(err)
	}
	if _, err := Read(s, memory.BridgeID(filepath.Join(cfg, "projects", "-w-app", "memory", "f502.md")), opts(cfg)); err == nil {
		t.Fatal("the oldest is kept over the cap")
	}
}

func TestAlive_없거나_30일이_지난_파일은_아니다(t *testing.T) {
	cfg := resolvedTemp(t)
	p := put(t, cfg, "-w-app", "a.md", "# A\n", day)
	if !Alive(p, now) {
		t.Fatal("fresh")
	}
	if Alive(p, now.Add(40*day)) {
		t.Fatal("old")
	}
	os.Remove(p)
	if Alive(p, now) {
		t.Fatal("gone")
	}
}

// N-8: 상한에 밀려 색인에서 빠진 것은 지워진 수가 아니라 넘친 수다.
func TestBridge_상한에_밀린_것은_지워진_수가_0이다(t *testing.T) {
	cfg, s := resolvedTemp(t), newStore(t)
	for i := 0; i < MaxFiles; i++ {
		put(t, cfg, "-w-app", fmt.Sprintf("o%03d.md", i), fmt.Sprintf("# O%d\n낱말\n", i), time.Duration(i+10)*time.Minute)
	}
	if res, err := Rescan(s, opts(cfg)); err != nil || res.Indexed != MaxFiles {
		t.Fatalf("%+v %v", res, err)
	}
	for i := 0; i < 3; i++ {
		put(t, cfg, "-w-app", fmt.Sprintf("n%d.md", i), fmt.Sprintf("# N%d\n낱말\n", i), time.Duration(i+1)*time.Minute)
	}
	res, err := Rescan(s, opts(cfg))
	if err != nil || res.Removed != 0 || res.Capped != 3 || res.New != 3 || res.Indexed != MaxFiles {
		t.Fatalf("%+v %v", res, err)
	}
	os.Remove(filepath.Join(cfg, "projects", "-w-app", "memory", "n0.md"))
	if res, _ = Rescan(s, opts(cfg)); res.Removed != 1 {
		t.Fatalf("a deleted file is counted removed: %+v", res)
	}
}
