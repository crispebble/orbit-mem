package pack

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/sparse"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 시험 실행 파일은 두 가지로도 돈다: 확장팩 폴더에 실행기의 이름으로 놓이면 가짜 실행기이고, workEnv가 있으면 그 홈에서
// Work를 한 번 부르는 다른 프로세스다.
const workEnv = "PACK_TEST_WORK"

func TestMain(m *testing.M) {
	if strings.HasPrefix(filepath.Base(os.Args[0]), manifest.EncoderFile) {
		os.Exit(fakeEncoder(os.Args[1:]))
	}
	if home := os.Getenv(workEnv); home != "" {
		encoderLimits = endless
		if err := Work(context.Background(), home); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// -race로 만든 프로세스는 끝날 때 1초를 쉰다. 가짜 실행기를 수십 번 띄우므로 그 쉼을 뺀다.
	os.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	os.Exit(m.Run())
}

// fake says how the encoder of a test pack behaves. It is a file in the pack folder, so that a test can change it
// between two starts of the encoder. The zero value is an encoder that works.
type fake struct {
	Start   string // silent | exit | early | protocol | flood: 준비하는 대신 하는 일
	On      string // 이 말이 든 글마다 Do를 한다. "*"이면 모든 글이다(자가 점검 문장도)
	Do      string // hang | crash | error | other-id | garbage | both | neither | bad-base64 | long | not-triple | flood
	Sick    int    // 모든 프로세스를 합쳐 이만큼 만든 뒤에는 어느 글에서나 멈춘다
	Tired   int    // 프로세스마다 이만큼 만든 뒤에 멈춘다
	Gate    int    // 모든 프로세스를 합쳐 이만큼 만든 뒤에는 시험이 문을 열 때까지(box.open) 답을 미룬다
	DelayMS int    // 글마다 걸리는 시간
}

const (
	fakeFile = "fake.json"
	fakeLog  = "fake.log"  // 줄마다 start, made, hang, gate, end 가운데 하나
	fakeGate = "fake.open" // 있으면 문이 열려 있다
)

// 붐비는 컴퓨터는 무엇이든 늦출 수 있으므로 걸린 시간은 재지 않는다. 영영 답하지 않을 글에만 짧은 한도(hangLimit)를 주고,
// 나머지의 한도(endless)는 시험 전체의 시간 한도보다 길게 둔다: 끝났다면 한도를 기다린 것이 아니다. 어느 순간에 끼어드는
// 시험은 가짜 실행기가 적은 말을 기다린다(box.wait).
const hangLimit = 100 * time.Millisecond

var endless = limits{ready: time.Hour, text: time.Hour, exit: time.Hour}

func readFake(dir string) (f fake) {
	if b, err := os.ReadFile(filepath.Join(dir, fakeFile)); err == nil {
		if err := json.Unmarshal(b, &f); err != nil {
			panic(err)
		}
	}
	return f
}

// does is what the encoder does with text after it made here vectors in this process and all in every process; empty
// is a vector.
func (f fake) does(text string, here, all int) string {
	switch {
	case f.On == "*" || (f.On != "" && strings.Contains(text, f.On)):
		return f.Do
	case (f.Sick > 0 && all >= f.Sick) || (f.Tired > 0 && here >= f.Tired):
		return "hang"
	}
	return ""
}

// count is how often the encoder in dir wrote word into its log.
func count(dir, word string) int {
	log, _ := os.ReadFile(filepath.Join(dir, fakeLog))
	return strings.Count(string(log), word+"\n")
}

func fakeEncoder(args []string) int {
	if len(args) != 2 || args[0] != "--pack" {
		fmt.Fprintln(os.Stderr, "wrong arguments")
		return 2
	}
	dir := args[1]
	f := readFake(dir)
	note := func(word string) {
		l, err := os.OpenFile(filepath.Join(dir, fakeLog), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			panic(err)
		}
		fmt.Fprintln(l, word)
		l.Close()
	}
	flood := func() {
		junk := bytes.Repeat([]byte("x"), 1<<16)
		for {
			if _, err := os.Stdout.Write(junk); err != nil {
				os.Exit(1)
			}
		}
	}
	note("start")
	switch f.Start {
	case "silent":
		io.Copy(io.Discard, os.Stdin)
		note("end")
		return 0
	case "exit":
		fmt.Fprintln(os.Stderr, "body.onnx: no such file")
		return 1
	case "early":
		fmt.Println(`{"id":1,"vector":""}`)
	case "protocol":
		fmt.Println(`{"protocol":2,"ready":true}`)
	case "flood":
		flood()
	default:
		fmt.Println(`{"protocol":1,"ready":true}`)
	}
	b, err := os.ReadFile(filepath.Join(dir, manifest.VocabFile))
	if err != nil {
		panic(err)
	}
	vocab, err := sparse.OpenVocab(b)
	if err != nil {
		panic(err)
	}
	signal.Ignore(syscall.SIGPIPE) // 부모가 죽은 뒤의 답 때문이 아니라 입력이 닫혀서 끝나는지를 본다
	made := 0
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			note("end")
			return 0
		}
		var req struct {
			ID   int64
			Text string
		}
		if err := json.Unmarshal(line, &req); err != nil {
			panic(err)
		}
		time.Sleep(time.Duration(f.DelayMS) * time.Millisecond)
		all := count(dir, "made")
		if f.Gate > 0 && all >= f.Gate {
			note("gate")
			for end := time.Now().Add(10 * time.Minute); ; time.Sleep(5 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(dir, fakeGate)); err == nil {
					break
				}
				if time.Now().After(end) { // 시험이 죽어 문을 열 쪽이 없다
					return 1
				}
			}
		}
		do := f.does(req.Text, made, all)
		vector := base64.StdEncoding.EncodeToString(fakeVector(vocab, req.Text))
		switch do {
		case "":
			made++
			note("made")
			fmt.Printf("{\"id\":%d,\"vector\":%q}\n", req.ID, vector)
		case "hang":
			note("hang")
			io.Copy(io.Discard, os.Stdin)
			note("end")
			return 0
		case "crash":
			fmt.Fprintln(os.Stderr, "fatal: "+req.Text)
			return 3
		case "error":
			fmt.Printf("{\"id\":%d,\"error\":%q}\n", req.ID, "cannot do: "+req.Text)
		case "other-id":
			fmt.Printf("{\"id\":%d,\"vector\":%q}\n", req.ID+1, vector)
		case "garbage":
			fmt.Println("not json: " + req.Text)
		case "both":
			fmt.Printf("{\"id\":%d,\"vector\":%q,\"error\":\"x\"}\n", req.ID, vector)
		case "neither":
			fmt.Printf("{\"id\":%d}\n", req.ID)
		case "bad-base64":
			fmt.Printf("{\"id\":%d,\"vector\":\"AAE$\"}\n", req.ID)
		case "long":
			fmt.Printf("{\"id\":%d,\"vector\":%q}\n", req.ID, base64.StdEncoding.EncodeToString(make([]byte, 1539)))
		case "not-triple":
			fmt.Printf("{\"id\":%d,\"vector\":%q}\n", req.ID, base64.StdEncoding.EncodeToString(make([]byte, 4)))
		case "flood":
			flood()
		default:
			panic(do)
		}
	}
}

const testScale = 3.52

// fakeVector gives every word of text that the word table has the highest strength.
func fakeVector(vocab *sparse.Vocab, text string) []byte {
	raw := make([]float32, 64)
	for _, id := range vocab.Document(text, 512) {
		if id > 5 {
			raw[id] = testScale
		}
	}
	return sparse.Pack(vocab.Merge(raw), testScale)
}

// testVocab is a word table in the file format of internal/sparse: the special tokens and a few words.
func testVocab() []byte {
	type word struct {
		text   string
		id     uint16
		weight float32
	}
	words := []word{{"<s>", 0, 0}, {"<unk>", 1, 0}, {"<sep>", 2, 0}, {"<cls>", 3, 0}, {"[D] ", 4, 0},
		{"계약", 6, 2}, {"해지", 7, 3}, {"백업", 8, 2}, {"복구", 9, 3}, {"안내", 10, 1}}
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
		b = le.AppendUint16(b, w.id)
		b = le.AppendUint16(b, w.id)
		b = le.AppendUint32(b, math.Float32bits(w.weight))
	}
	return append(b, text...)
}

// testPack puts a pack whose encoder is this test binary into home and gives its folder and manifest.
func testPack(t *testing.T, home, name, version string) (string, manifest.Manifest) {
	t.Helper()
	dir := Dir(home, name, version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := map[string]any{"protocol": 1, "name": name, "version": version, "kind": "sparse",
		"model":   map[string]string{"name": "m", "url": "https://example.com/m", "commit": "c"},
		"license": "Apache-2.0", "languages": []string{"ko"}, "maxTokens": 512, "scale": testScale, "minMemoryMB": 1,
		"selfCheck": map[string]any{"query": "계약", "texts": []string{"점검 계약", "점검 백업", "점검 안내"}, "scores": []float64{1, 0, 0}}}
	var files []map[string]any
	for name, content := range map[string][]byte{
		manifest.BodyFile: []byte("body " + version), manifest.HeadFile: []byte("head"), manifest.VocabFile: testVocab(),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		files = append(files, map[string]any{"path": name, "size": len(content), "sha256": hex.EncodeToString(sum[:])})
	}
	m["files"] = files
	b, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, manifest.FileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	encoder := filepath.Join(dir, manifest.EncoderFile)
	if runtime.GOOS == "windows" {
		encoder = filepath.Join(dir, manifest.EncoderFileWindows)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, encoder); err != nil {
		t.Fatal(err)
	}
	read, err := manifest.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, read
}

// box is a temporary home with a memory DB and a pack that is switched on.
type box struct {
	t     *testing.T
	home  string
	dir   string
	m     manifest.Manifest
	store *memory.Store
	at    int64
}

func newBox(t *testing.T) *box {
	t.Helper()
	testtier.Heavy(t, "file SQLite, process")
	limit(t, endless)
	entry, ok := Current()
	if !ok {
		t.Fatal("목록에 쓸 확장팩이 없다")
	}
	b := &box{t: t, home: t.TempDir(), at: time.Now().Add(-time.Hour).UnixMilli()}
	b.dir, b.m = testPack(t, b.home, entry.Name, entry.Version)
	s, err := memory.Open(filepath.Join(b.home, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.Now = func() time.Time { return time.UnixMilli(b.at) } // 1초 안의 저장들도 새것의 차례가 정해져 있게 한다
	b.store = s
	b.turn(true)
	return b
}

// turn writes the setting of the pack.
func (b *box) turn(on bool) {
	b.t.Helper()
	b.choose(&config.SearchPack{Name: b.m.Name, Version: b.m.Version, On: on})
}

func (b *box) choose(p *config.SearchPack) {
	b.t.Helper()
	c := config.Default()
	c.SearchPack = p
	if err := config.Save(b.config(), c); err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) config() string               { return config.Paths{Home: b.home}.Config() }
func (b *box) load() (config.Config, error) { return config.Load(b.config()) }
func (b *box) vectorsPath() string          { return filepath.Join(b.home, VectorsName) }
func (b *box) fingerprint() string          { return b.m.Fingerprint(memory.MeaningTextRule) }
func (b *box) find(p ...string) *memory.Meaning {
	testtier.Heavy(b.t, "file SQLite")
	return Searcher(b.home, b.load)(p)
}

func (b *box) behave(f fake) {
	b.t.Helper()
	raw, _ := json.Marshal(f)
	if err := os.WriteFile(filepath.Join(b.dir, fakeFile), raw, 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) count(word string) int { return count(b.dir, word) }

// wait waits until the encoder wrote word n times. It is false when the test ended first, which a goroutine must not
// go on after.
func (b *box) wait(word string, n int) bool {
	for b.count(word) < n {
		select {
		case <-b.t.Context().Done():
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
	return true
}

// open lets the encoder that waits at its gate go on.
func (b *box) open() {
	b.t.Helper()
	if err := os.WriteFile(filepath.Join(b.dir, fakeGate), nil, 0o600); err != nil {
		b.t.Error(err)
	}
}

// start starts the encoder of the pack, with a short limit only for the answers that never come.
func (b *box) start(ctx context.Context) (Encoder, error) {
	testtier.Heavy(b.t, "process")
	e, err := StartEncoder(ctx, b.dir)
	if err != nil {
		return nil, err
	}
	return &patient{runner: e.(*runner), dir: b.dir, f: readFake(b.dir)}, nil
}

// patient is the encoder of a pack that knows at which texts the fake hangs.
type patient struct {
	*runner
	dir  string
	f    fake
	made int
}

func (p *patient) Encode(ctx context.Context, text string) ([]byte, error) {
	p.limits.text = endless.text
	if p.f.does(text, p.made, count(p.dir, "made")) == "hang" {
		p.limits.text = hangLimit
	}
	v, err := p.runner.Encode(ctx, text)
	if err == nil {
		p.made++
	}
	return v, err
}

// save adds a memory newer than those saved before it.
func (b *box) save(title string) memory.Memory {
	b.t.Helper()
	b.at += 1000
	m, err := b.store.Save(memory.SaveInput{Kind: memory.KindFact, Title: title, Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceSession}})
	if err != nil {
		b.t.Fatal(err)
	}
	return m
}

func (b *box) saveMany(n int) {
	b.t.Helper()
	for i := range n {
		b.save(fmt.Sprintf("계약 %d", i))
	}
}

// forget removes a memory for good the way the forget command does.
func (b *box) forget(id string) {
	b.t.Helper()
	testtier.Heavy(b.t, "file SQLite")
	if _, err := b.store.Forget(memory.ForgetInput{IDs: []string{id}, Who: memory.Who{}}); err != nil {
		b.t.Fatal(err)
	}
	if err := Forget(b.home, []string{id}); err != nil {
		b.t.Fatal(err)
	}
}

// input is a fill of the pack with an encoder in this process.
func (b *box) input(encode encodeFunc) FillInput {
	return FillInput{Home: b.home, Dir: b.dir, Manifest: b.m, Store: b.store,
		NewEncoder: func(context.Context) (Encoder, error) { return encode, nil }}
}

func (b *box) fill(in FillInput) FillResult {
	b.t.Helper()
	testtier.Heavy(b.t, "file SQLite")
	r, err := Fill(context.Background(), in)
	if err != nil {
		b.t.Fatal(err)
	}
	return r
}

func (b *box) work() {
	b.t.Helper()
	if err := Work(context.Background(), b.home); err != nil {
		b.t.Fatal(err)
	}
}

// other is a process that calls Work in the home of the box.
func (b *box) other() *exec.Cmd {
	testtier.Heavy(b.t, "process")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), workEnv+"="+b.home)
	return cmd
}

// raw opens the vector file without the code under test.
func (b *box) raw() *sql.DB {
	b.t.Helper()
	testtier.Heavy(b.t, "file SQLite")
	db, err := sqlitedb.OpenWith(b.vectorsPath(), sqlitedb.Options{Busy: 5 * time.Second, Existing: true})
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { db.Close() })
	return db
}

// stored are the keys of the texts the vectors of the pack were made from, by memory id. It fails on a row that is
// not a whole vector.
func (b *box) stored() map[string]string {
	b.t.Helper()
	db := b.raw()
	defer db.Close()
	rows, err := db.Query(`SELECT memory_id, text_key, v FROM vectors WHERE fingerprint=?`, b.fingerprint())
	if err != nil {
		b.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id string
		var key, v []byte
		if err := rows.Scan(&id, &key, &v); err != nil {
			b.t.Fatal(err)
		}
		if len(key) != 16 || len(v)%3 != 0 {
			b.t.Fatalf("%s의 줄이 온전하지 않다: 해시 %d바이트, 벡터 %d바이트", id, len(key), len(v))
		}
		out[id] = string(key)
	}
	if err := rows.Err(); err != nil {
		b.t.Fatal(err)
	}
	return out
}

// tries are the failures kept for the memories of the pack.
func (b *box) tries() map[string]int {
	b.t.Helper()
	db := b.raw()
	defer db.Close()
	rows, err := db.Query(`SELECT memory_id, tries FROM skips WHERE fingerprint=?`, b.fingerprint())
	if err != nil {
		b.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			b.t.Fatal(err)
		}
		out[id] = n
	}
	return out
}

// fault is the error kept for the pack and when it began.
func (b *box) fault() (text string, at int64) {
	b.t.Helper()
	db := b.raw()
	defer db.Close()
	if err := db.QueryRow(`SELECT error, error_at FROM models WHERE fingerprint=?`, b.fingerprint()).Scan(&text, &at); err != nil {
		b.t.Fatal(err)
	}
	return text, at
}

// wantAllFilled checks that exactly the current memories, but for those named, have a vector of their text.
func (b *box) wantAllFilled(but ...string) {
	b.t.Helper()
	list, err := b.store.List(memory.StateCurrent)
	if err != nil {
		b.t.Fatal(err)
	}
	stored, want := b.stored(), 0
	for _, m := range list {
		if slices.Contains(but, m.ID) {
			continue
		}
		want++
		if stored[m.ID] != memory.MeaningTextKey(m) {
			b.t.Errorf("%s(%s)에 지금 글의 벡터가 없다", m.ID, m.Title)
		}
	}
	if len(stored) != want {
		b.t.Errorf("벡터 %d개, 기억 %d개", len(stored), want)
	}
}

// encodeFunc is an encoder in this process.
type encodeFunc func(text string) ([]byte, error)

func (f encodeFunc) Encode(ctx context.Context, text string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f(text)
}
func (encodeFunc) Close() error { return nil }

func works(string) ([]byte, error) { return []byte{6, 0, 100}, nil }

// limit sets the limits of the encoders started from here on in the test.
func limit(t *testing.T, l limits) {
	t.Helper()
	was := encoderLimits
	encoderLimits = l
	t.Cleanup(func() { encoderLimits = was })
}
