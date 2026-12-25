package main

// 검색 모델 확장팩을 명령줄, MCP 서버, 훅, 영구 삭제에 이은 자리. 확장팩의 실행기는 이 시험 바이너리가 대신한다.

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/project"
	"github.com/crispebble/orbit-mem/internal/sparse"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const packScale = 3.52

// interruptFile in a pack folder makes its encoder press Ctrl+C on the command that started it.
const interruptFile = "interrupt"

// packEncoder answers as the encoder of a pack does: every word of the text that the word table has gets the
// highest strength. It does not start when the model file is another, and cannot encode a text with 못만들.
func packEncoder(args []string) int {
	if body, err := os.ReadFile(filepath.Join(args[1], manifest.BodyFile)); err != nil || string(body) != "body" {
		fmt.Fprintln(os.Stderr, "bad model")
		return 1
	}
	b, err := os.ReadFile(filepath.Join(args[1], manifest.VocabFile))
	if err != nil {
		panic(err)
	}
	vocab, err := sparse.OpenVocab(b)
	if err != nil {
		panic(err)
	}
	if _, err := os.Stat(filepath.Join(args[1], interruptFile)); err == nil {
		parent, _ := os.FindProcess(os.Getppid())
		_ = parent.Signal(os.Interrupt)
		_, _ = io.Copy(io.Discard, os.Stdin) // 답하지 않으므로 신호가 닿아야만 끝난다
		return 1
	}
	fmt.Println(`{"protocol":1,"ready":true}`)
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return 0
		}
		var req struct {
			ID   int64
			Text string
		}
		if err := json.Unmarshal(line, &req); err != nil {
			panic(err)
		}
		if strings.Contains(req.Text, "못만들") {
			fmt.Printf("{\"id\":%d,\"error\":\"no\"}\n", req.ID)
			continue
		}
		raw := make([]float32, 64)
		for _, id := range vocab.Document(req.Text, 512) {
			if id > 5 {
				raw[id] = packScale
			}
		}
		fmt.Printf("{\"id\":%d,\"vector\":%q}\n", req.ID, base64.StdEncoding.EncodeToString(sparse.Pack(vocab.Merge(raw), packScale)))
	}
}

// packVocab is a word table in which 거래처 means what 계약 means.
func packVocab() []byte {
	type word struct {
		text      string
		id, canon uint16
		weight    float32
	}
	words := []word{{"<s>", 0, 0, 0}, {"<unk>", 1, 1, 0}, {"<sep>", 2, 2, 0}, {"<cls>", 3, 3, 0}, {"[D] ", 4, 4, 0}, {"계약", 6, 6, 16}, {"거래처", 7, 6, 16}, {"백업", 8, 8, 16}}
	slices.SortFunc(words, func(a, b word) int { return cmp.Compare(a.text, b.text) })
	le := binary.LittleEndian
	b := le.AppendUint32([]byte("OMVOCAB1"), uint32(len(words)))
	for _, id := range []uint16{3, 2, 4, 1} { // cls, sep, doc, unk
		b = le.AppendUint16(b, id)
	}
	var text []byte
	for _, w := range words {
		text = append(text, w.text...)
		b = le.AppendUint32(b, uint32(len(text)))
		b = le.AppendUint16(le.AppendUint16(b, w.id), w.canon)
		b = le.AppendUint32(b, math.Float32bits(w.weight))
	}
	return append(b, text...)
}

// putPack installs a pack that works into home and switches it on or off.
func putPack(t *testing.T, home string, on bool) config.SearchPack {
	t.Helper()
	testtier.Heavy(t, "process, SQLite")
	entry, ok := pack.Current()
	if !ok {
		t.Fatal("목록에 쓸 확장팩이 없다")
	}
	dir := pack.Dir(home, entry.Name, entry.Version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var files []map[string]any
	for name, content := range map[string][]byte{manifest.BodyFile: []byte("body"), manifest.HeadFile: []byte("head"), manifest.VocabFile: packVocab()} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		files = append(files, map[string]any{"path": name, "size": len(content), "sha256": hex.EncodeToString(sum[:])})
	}
	b, _ := json.Marshal(map[string]any{"protocol": 1, "name": entry.Name, "version": entry.Version, "kind": "sparse",
		"model":   map[string]string{"name": "m", "url": "https://example.com/m", "commit": "c"},
		"license": "Apache-2.0", "languages": []string{"ko"}, "maxTokens": 512, "scale": packScale, "minMemoryMB": 1, "files": files,
		"selfCheck": map[string]any{"query": "계약", "texts": []string{"계약", "백업", "안내"}, "scores": []float64{14.08, 0, 0}}})
	if err := os.WriteFile(filepath.Join(dir, manifest.FileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	encoder := manifest.EncoderFile
	if runtime.GOOS == "windows" {
		encoder = manifest.EncoderFileWindows
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(dir, encoder)); err != nil {
		t.Fatal(err)
	}
	p := config.SearchPack{Name: entry.Name, Version: entry.Version, On: on}
	turnPack(t, p)
	return p
}

func turnPack(t *testing.T, p config.SearchPack) {
	t.Helper()
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.SearchPack = &p
	if err := config.Save(paths().Config(), cfg); err != nil {
		t.Fatal(err)
	}
}

// packStarts records the starts of `pack work` instead of making them.
func packStarts(t *testing.T) func() int {
	t.Helper()
	var mu sync.Mutex
	n := 0
	old := startBackground
	startBackground = func(args ...string) error {
		if len(args) > 0 && args[0] == "pack" {
			if !slices.Equal(args, []string{"pack", "work"}) {
				t.Errorf("started %v", args)
			}
			mu.Lock()
			n++
			mu.Unlock()
		}
		return nil
	}
	t.Cleanup(func() { startBackground = old })
	return func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func packWorkNow(t *testing.T) {
	t.Helper()
	if out, errOut, code := run(t, "", "pack", "work"); code != 0 || out != "" || errOut != "" {
		t.Fatalf("pack work: %d %q %q", code, out, errOut)
	}
}

func foundIDs(t *testing.T, query string) string {
	t.Helper()
	out, errOut, code := run(t, "", "search", query, "--json")
	if code != 0 {
		t.Fatalf("search: %d %s", code, errOut)
	}
	return out
}

// 저장하면 서버가 뒤에서 채우고, 그다음 찾기가 낱말이 다른 기억을 찾는다. 도는 서버가 끄기와 켜기를 따른다.
func TestPack_MCP_서버가_저장을_채우고_설정을_따른다(t *testing.T) {
	h := home(t)
	set := putPack(t, h, false)
	filled := make(chan int, 8)
	old := startBackground
	startBackground = func(args ...string) error {
		go func() {
			filled <- (&app{stdin: strings.NewReader(""), stdout: os.Stderr, stderr: os.Stderr}).main(args)
		}()
		return nil
	}
	changes := newPackLauncher(packChanged(loadConfig))
	t.Cleanup(func() { startBackground = old })
	t.Cleanup(changes.close)
	cs := mcpOver(t, seed(t), mcpOptions(project.Project{Scope: "project:x"}, memory.ActorAI, changes.changed))
	save := func(title string) mcpserver.MemoryOut {
		var out mcpserver.MemoryOut
		tool(t, cs, "memory_save", map[string]any{"kind": "fact", "title": title, "appliesTo": "user", "source": map[string]any{"kind": "session", "ref": "x"}}, &out)
		return out
	}
	find := func() []string {
		var out mcpserver.FindOut
		tool(t, cs, "memory_find", map[string]any{"query": "거래처"}, &out)
		ids := []string{}
		for _, it := range out.Items {
			ids = append(ids, it.ID)
		}
		return ids
	}
	a := save("계약 갱신 절차")
	if ids := find(); len(ids) != 0 {
		t.Fatalf("꺼져 있는데 찾았다: %v", ids)
	}
	set.On = true
	turnPack(t, set)
	b := save("다른 이야기")
	if code := <-filled; code != 0 {
		t.Fatalf("pack work: %d", code)
	}
	if ids := find(); !slices.Equal(ids, []string{a.Memory.ID}) {
		t.Fatalf("found %v, want %s (not %s)", ids, a.Memory.ID, b.Memory.ID)
	}
	if out := foundIDs(t, "거래처"); !strings.Contains(out, a.Memory.ID) { // 명령줄의 찾기도 같은 길이다
		t.Fatalf("search: %s", out)
	}
	set.On = false
	turnPack(t, set)
	if ids := find(); len(ids) != 0 {
		t.Fatalf("껐는데 찾았다: %v", ids)
	}
}

// 띄우기가 끝나지 않아도 저장의 답이 온다. 그동안의 저장은 한 번으로 모이고, 닫을 때 남은 것을 띄운 뒤 끝난다.
func TestPackLauncher_알리는_쪽은_기다리지_않고_마지막_바뀜을_잃지_않는다(t *testing.T) {
	h := home(t)
	putPack(t, h, true)
	entered, release := make(chan struct{}, 8), make(chan struct{})
	n := 0
	old := startBackground
	startBackground = func(args ...string) error { n++; entered <- struct{}{}; <-release; return nil }
	t.Cleanup(func() { startBackground = old })
	changes := newPackLauncher(packChanged(loadConfig))
	cs := mcpOver(t, seed(t), mcpOptions(project.Project{Scope: "project:x"}, memory.ActorAI, changes.changed))
	save := func(title string) {
		tool(t, cs, "memory_save", map[string]any{"kind": "fact", "title": title, "appliesTo": "user", "source": map[string]any{"kind": "session", "ref": "x"}}, nil)
	}
	save("하나") // 띄우기를 기다리면 여기서 멈춘다
	<-entered
	save("둘")
	save("셋")
	close(release)
	changes.close()
	if n != 2 {
		t.Fatalf("started %d times, want 2: 첫 저장과, 띄우는 동안의 저장", n)
	}
}

func TestPack_기억을_바꾸는_명령이_성공하면_한_번_띄운다(t *testing.T) {
	h := home(t)
	set := putPack(t, h, true)
	m := forgetSeed(t, seed(t), "계약 갱신 절차")
	starts := packStarts(t)
	step := func(want, wantCode int, args ...string) {
		t.Helper()
		before := starts()
		if _, errOut, code := run(t, "", args...); code != wantCode {
			t.Fatalf("%v: %d %s", args, code, errOut)
		}
		if n := starts() - before; n != want {
			t.Errorf("%v: started %d times, want %d", args, n, want)
		}
	}
	step(1, 0, "edit", m.ID, "--body", "고친 본문")
	step(0, 1, "edit", "m-none", "--body", "없는 기억")
	step(1, 0, "tidy", "auto")
	step(0, 0, "search", "계약")
	step(0, 0, "backup", "list")
	step(0, 0, "config")
	set.On = false
	turnPack(t, set)
	step(0, 0, "edit", m.ID, "--body", "다시 고친 본문")
}

func TestChangesMemories_명령_목록(t *testing.T) {
	changing := []string{"edit", "remove", "stale", "revert", "restore", "import", "core", "product", "place", "proposals", "migrate", "tidy", "install"}
	for _, c := range commands() {
		if got, want := changesMemories([]string{c.name}), slices.Contains(changing, c.name); got != want {
			t.Errorf("%s: %v, want %v", c.name, got, want)
		}
		changing = slices.DeleteFunc(changing, func(name string) bool { return name == c.name })
	}
	if len(changing) != 0 {
		t.Errorf("없는 명령: %v", changing)
	}
	for sub, want := range map[string]bool{"restore": true, "list": false, "auto": false, "status": false} {
		if got := changesMemories([]string{"backup", sub, "restore"}); got != want {
			t.Errorf("backup %s: %v", sub, got)
		}
	}
}

func TestPack_훅과_호스트가_띄운다(t *testing.T) {
	h := home(t)
	roomyHost(t)
	set := putPack(t, h, true)
	starts := packStarts(t)
	seedRule(t)
	saveJSON := func(title string) string {
		return `{"kind":"fact","title":"` + title + `","appliesTo":"user","source":{"kind":"session","ref":"x"}}`
	}
	step := func(want int, stdin string, args ...string) {
		t.Helper()
		before := starts()
		if _, errOut, code := run(t, stdin, args...); code != 0 {
			t.Fatalf("%v: %d %s", args, code, errOut)
		}
		if n := starts() - before; n != want {
			t.Errorf("%v: started %d times, want %d", args, n, want)
		}
	}
	step(1, startInput, "hook", "session-start", "--host", "claude")
	step(1, saveJSON("하나"), "tool", "memory_save", "--host", "claude", "--session", "s-1", "--cwd", h)
	step(0, `{"query":"하나"}`, "tool", "memory_find", "--host", "claude", "--session", "s-1", "--cwd", h)
	set.On = false
	turnPack(t, set)
	step(0, strings.Replace(startInput, "s-1", "s-2", 1), "hook", "session-start", "--host", "claude")
	// 벡터 파일이 있으면 꺼져 있어도 세션 시작에는 띄운다: 지운 기억의 벡터를 치운다.
	if err := os.WriteFile(filepath.Join(h, pack.VectorsName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	step(1, strings.Replace(startInput, "s-1", "s-3", 1), "hook", "session-start", "--host", "claude")
	step(0, saveJSON("둘"), "tool", "memory_save", "--host", "claude", "--session", "s-1", "--cwd", h)
}

func TestPack_요청_훅과_why가_뜻으로_맞은_기억을_보인다(t *testing.T) {
	h := home(t)
	roomyHost(t)
	putPack(t, h, true)
	m := forgetSeed(t, seed(t), "계약 갱신 절차")
	packWorkNow(t)
	const prompt = "거래처 담당자를 바꾸려고 해"
	out, errOut, code := run(t, "", "why", m.ID, prompt, "--json")
	var d inject.Diagnosis
	if err := json.Unmarshal([]byte(out), &d); code != 0 || err != nil {
		t.Fatalf("why: %d %v %s", code, err, errOut)
	}
	i := slices.IndexFunc(d.Stages, func(s inject.Stage) bool { return s.Name == inject.StageSelected })
	// 벡터 점수: 무게 16인 낱말 하나 = 16 × 3.52 ÷ √16. 바탕: (1 × 14.08 + 100 × (0.27 × √16 - 0.21)) ÷ 101
	if want := []string{"13.08", "14.08", "1.00", "4", "0.00", "0.00", "7.50", "6.00", "4.00"}; d.Stages[i].Code != "meaning_sure" || !slices.Equal(d.Stages[i].Args, want) {
		t.Fatalf("selected %+v, want %v", d.Stages[i], want)
	}
	out, _, _ = run(t, `{"cwd":"/tmp","hook_event_name":"UserPromptSubmit","session_id":"s-1","prompt":"`+prompt+`"}`, "hook", "prompt", "--host", "claude")
	if !strings.Contains(out, m.ID) {
		t.Fatalf("hook: %s", out)
	}
}

func TestWhyText_뜻_점수의_글에_숫자가_다_든다(t *testing.T) {
	numbers := []string{"8.35", "7.00", "2.10", "4", "1.05", "0.75", "7.50", "6.00", "4.25"}
	t.Cleanup(func() { i18n.Set(i18n.EN) })
	for _, lang := range []i18n.Lang{i18n.KO, i18n.EN} {
		i18n.Set(lang)
		for code, more := range map[string][]string{"meaning_sure": nil, "meaning_candidate": nil, "meaning_filled": nil,
			"meaning_full": {"3"}, "meaning_domain": {"법무"}, "meaning_low": nil, "meaning_below_sure": nil} {
			args := append(slices.Clone(numbers), more...)
			text := whyText(code, args)
			if strings.HasPrefix(text, code) || strings.Contains(text, "%!") {
				t.Errorf("%s %s: %q", lang, code, text)
				continue
			}
			for _, a := range args {
				if !strings.Contains(text, a) {
					t.Errorf("%s %s: %q에 %s가 없다", lang, code, text, a)
				}
			}
		}
	}
	// 확실 기준에만 못 미친 까닭은 후보 단이 꺼졌다는 것까지 말한다.
	for lang, want := range map[i18n.Lang][]string{i18n.KO: {"확실 기준 밑", "후보 단이 꺼져"}, i18n.EN: {"below the sure score", "candidate tier is off"}} {
		i18n.Set(lang)
		for _, w := range want {
			if text := whyText("meaning_below_sure", numbers); !strings.Contains(text, w) {
				t.Errorf("%s: %q에 %q가 없다", lang, text, w)
			}
		}
	}
}

func TestForgetCmd_벡터도_지우고_못_지우면_알리되_성공이다(t *testing.T) {
	h := home(t)
	set := putPack(t, h, true)
	s := seed(t)
	a, b := forgetSeed(t, s, "계약 갱신 절차"), forgetSeed(t, s, "계약 해지 절차")
	packWorkNow(t)
	stored := func() map[string]memory.MeaningScore {
		m := pack.Searcher(h, func() (config.Config, error) { on := set; on.On = true; return config.Config{SearchPack: &on}, nil })([]string{"계약"})
		if m == nil {
			return nil
		}
		return m.Scores
	}
	if len(stored()) != 2 {
		t.Fatalf("stored %v", stored())
	}
	set.On = false // 꺼져 있어도 지운다
	turnPack(t, set)
	_, errOut, code := run(t, "", "forget", a.ID, "--yes")
	if _, left := stored()[a.ID]; code != 0 || left || len(stored()) != 1 || strings.Contains(errOut, "search vectors") {
		t.Fatalf("code %d, stderr %q, stored %v", code, errOut, stored())
	}

	// 벡터 파일 자리를 폴더로 막아 지우지 못하게 한다.
	files, _ := filepath.Glob(filepath.Join(h, pack.VectorsName+"*"))
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(h, pack.VectorsName), 0o700); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := run(t, "", "forget", b.ID, "--yes", "--json")
	var res forgetResult
	if err := json.Unmarshal([]byte(out), &res); code != 0 || err != nil || !slices.Equal(res.Forgotten, []string{b.ID}) {
		t.Fatalf("code %d, out %q", code, out)
	}
	if !strings.Contains(errOut, "search vectors") {
		t.Fatalf("알리지 않았다: %q", errOut)
	}
	if _, err := s.Get(b.ID); err == nil {
		t.Fatal("기억이 남았다")
	}
}

func TestPackWork_오류는_기록에만_남긴다(t *testing.T) {
	h := home(t)
	log := filepath.Join(h, "logs", "pack.log")
	packWorkNow(t) // 확장팩이 없으면 아무것도 만들지 않는다
	if _, err := os.Stat(filepath.Dir(log)); err == nil {
		t.Fatal("기록 폴더가 생겼다")
	}
	p := putPack(t, h, true)
	forgetSeed(t, seed(t), "남에게 보이면 안 되는 계약")
	if err := os.Remove(filepath.Join(pack.Dir(h, p.Name, p.Version), manifest.FileName)); err != nil {
		t.Fatal(err)
	}
	packWorkNow(t)
	b, err := os.ReadFile(log)
	if err != nil || strings.Count(string(b), "\n") != 1 || !strings.Contains(string(b), "pack work: ") {
		t.Fatalf("log %q %v", b, err)
	}
	if strings.Contains(string(b), "보이면 안 되는") {
		t.Fatalf("기억의 글이 남았다: %s", b)
	}
}

func TestPackWork_꺼져_있으면_판이_다른_기억_DB를_기록에_적지_않는다(t *testing.T) {
	h := home(t)
	set := putPack(t, h, true)
	s := seed(t)
	forgetSeed(t, s, "계약")
	packWorkNow(t)
	set.On = false
	turnPack(t, set)
	if _, err := s.DB().Exec(`UPDATE meta SET value='999' WHERE key='schema.version'`); err != nil {
		t.Fatal(err)
	}
	packWorkNow(t)
	if b, err := os.ReadFile(filepath.Join(h, "logs", "pack.log")); err == nil {
		t.Fatalf("log %q", b)
	}
}

func TestPackCmd_도움말에_한_줄로_나오고_work는_숨은_명령이다(t *testing.T) {
	_, help, _ := run(t, "", "help")
	if strings.Count(help, "orbit-mem pack") != 1 || !strings.Contains(help, "orbit-mem pack install") || strings.Contains(help, "work") {
		t.Fatalf("도움말: %s", help)
	}
	for _, args := range [][]string{{"pack"}, {"pack", "other"}, {"pack", "work", "x"}, {"pack", "install", "x"}, {"pack", "status", "x"},
		{"pack", "check", "x"}, {"pack", "on", "x"}, {"pack", "off", "x"}, {"pack", "remove", "x"}} {
		if _, errOut, code := run(t, "", args...); code != 2 || strings.Contains(errOut, "%!") || !strings.Contains(errOut, "orbit-mem pack install") {
			t.Errorf("%v: %d %q", args, code, errOut)
		}
	}
}

// 오래 사는 서버가 띄운 자식은 끝나면 거둔다: 거두지 않으면 서버가 사는 동안 좀비로 남는다.
func TestStartDetached_끝난_자식을_거둔다(t *testing.T) {
	testtier.Heavy(t, "process")
	reaped, err := startDetached("-test.run=^$")
	if err != nil {
		t.Fatal(err)
	}
	<-reaped
}
