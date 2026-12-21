package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 저장 때 정리(설계 6.1, ORBIT-25 G10, 계획 D8·D9·M7): memory_save는 비슷한 기억이 있으면 저장하지 않고 고르기를
// 돌려주고, resolve로 고른 대로 적용하며, 같은 idempotencyKey로 다시 와도 한 번만 적용한다.

const appScope = "project:github.com/me/app"

func deployArgs(title, body string) map[string]any {
	return map[string]any{"kind": "lesson", "appliesTo": "user", "title": title, "body": body, "source": map[string]any{"kind": "session", "ref": "t:s1"}}
}

var (
	deployBase   = [2]string{"배포 스크립트는 드라이런을 먼저 돌린다", "운영 배포 스크립트를 처음 돌릴 때는 드라이런으로 바뀔 것을 먼저 보고 나서 실제로 돌린다"}
	deployReword = [2]string{"배포 스크립트는 드라이런이 먼저다", "운영 배포 스크립트는 처음 돌릴 때 드라이런으로 바뀌는 것을 먼저 본 뒤에 실제로 돌린다"}
)

// saveMCP saves through the MCP tool and fails the test on a tool error.
func saveMCP(t *testing.T, cs *mcp.ClientSession, args map[string]any) SaveOut {
	t.Helper()
	var out SaveOut
	if res := call(t, cs, "memory_save", args, &out); res.IsError {
		t.Fatalf("memory_save %v: %s", args, text(res))
	}
	return out
}

// saveErr saves through the MCP tool and wants a tool error, whose text it returns.
func saveErr(t *testing.T, cs *mcp.ClientSession, args map[string]any) string {
	t.Helper()
	res := call(t, cs, "memory_save", args, nil)
	if !res.IsError {
		t.Fatalf("memory_save %v: no error: %s", args, text(res))
	}
	return text(res)
}

func with(args map[string]any, kv ...any) map[string]any {
	out := map[string]any{}
	for k, v := range args {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

func live(t *testing.T, s *memory.Store) []memory.Memory {
	t.Helper()
	ms, err := s.List(memory.StateCurrent, memory.StateCurrent)
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// 비슷한 기억은 저장을 막지 않는다(명세 · orbit-mem 2판 6절 「비슷한 기억 막기는 걷어내고 near 줄과 점수는 남김」): 저장하고,
// 가까운 기억 줄(near)에 점수 순 상위 3을 싣는다. 점수·고를 것은 응답에 없다. 거의 같은 기억 넷은 서로의 낱말을 흔한 낱말로
// 만들어 점수를 깎는다(D4 IDF, 잰 값 0.56~0.58): 상위 3을 보려고 이 시험만 문턱을 Options로 0.4에 둔다.
func TestSave_비슷한_기억이_있어도_저장하고_near에_상위_3을_보인다(t *testing.T) {
	cs, s := connectWith(t, Options{Project: appScope, ProjectLabel: "github.com/me/app", SaveSimilarMin: 0.4})
	long := strings.Repeat("운영 배포 스크립트를 처음 돌릴 때는 드라이런으로 바뀔 것을 먼저 보고 나서 실제로 돌린다. ", 6)
	var ids []string
	for i, title := range []string{deployBase[0], "배포 스크립트는 드라이런부터 돌린다", "배포 스크립트 드라이런을 먼저 한다", "배포 스크립트는 먼저 드라이런으로 본다"} {
		body := deployBase[1]
		if i == 0 {
			body = long
		}
		out := saveMCP(t, cs, deployArgs(title, body))
		if !out.Saved {
			t.Fatalf("%d번째 저장이 막혔습니다: %+v", i, out)
		}
		ids = append(ids, out.Memory.ID)
	}
	before := len(live(t, s))
	res := call(t, cs, "memory_save", deployArgs(deployReword[0], deployReword[1]), nil)
	if res.IsError {
		t.Fatal(text(res))
	}
	var out SaveOut
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Saved || out.Memory.ID == "" || len(live(t, s)) != before+1 {
		t.Fatalf("저장되지 않았습니다: %s", raw)
	}
	n := 0
	for _, id := range ids {
		if strings.Contains(out.Near, id) {
			n++
		}
	}
	if n != memory.SimilarLimit {
		t.Errorf("near에 비슷한 기억 %d개, want %d: %q", n, memory.SimilarLimit, out.Near)
	}
	for _, field := range []string{`"similar":`, `"choices":`, `"score"`} { // 점수는 내부 값이다(M5)
		if strings.Contains(string(raw), field) {
			t.Errorf("%s가 있다: %s", field, raw)
		}
	}
}

func TestSave_같은_키로_다시_부르면_한_번만_적용하고_링크를_다시_건다(t *testing.T) {
	cs, s := connect(t)
	other := saveMCP(t, cs, with(deployArgs("Docker로 DB를 띄운다", "시험 데이터베이스는 컨테이너다"), "kind", "fact"))
	args := with(deployArgs(deployBase[0], deployBase[1]), "idempotencyKey", "k-save", "links", []map[string]any{{"id": other.Memory.ID, "note": "함께"}})
	first := saveMCP(t, cs, args)
	if _, err := s.Unlink(first.Memory.ID, other.Memory.ID, memory.LinkOriginAI, "시험", memory.Who{}); err != nil {
		t.Fatal(err)
	}
	second := saveMCP(t, cs, args)
	if !second.Saved || second.Memory.ID != first.Memory.ID || second.Memory.Version != first.Memory.Version {
		t.Fatalf("replay = %+v", second.Memory)
	}
	if len(second.Memory.Links) != 1 || second.Memory.Links[0].MemoryID != other.Memory.ID {
		t.Errorf("링크가 빠진 결과: %+v", second.Memory.Links)
	}
	if got, _ := s.Get(first.Memory.ID); len(got.Sources) != 1 || len(live(t, s)) != 2 {
		t.Errorf("다시 적용했다: sources %d, live %d", len(got.Sources), len(live(t, s)))
	}
	if _, ok, _ := s.SaveRequest("k-probe-none"); ok {
		t.Error("없는 키")
	}
}

func TestSave_같은_키에_다른_인자는_충돌_오류다(t *testing.T) {
	cs, s := connect(t)
	saveMCP(t, cs, with(deployArgs(deployBase[0], deployBase[1]), "idempotencyKey", "k-1"))
	msg := saveErr(t, cs, with(deployArgs("커밋 메시지는 한글로 쓴다", "커밋 제목과 본문"), "idempotencyKey", "k-1"))
	if !strings.Contains(msg, "idempotencyKey") {
		t.Errorf("conflict = %s", msg)
	}
	if len(live(t, s)) != 1 {
		t.Error("충돌인데 썼다")
	}
	// 키·공백 순서만 다른 같은 인자는 같은 요청이다(정규화한 입력의 해시).
	if out := saveMCP(t, cs, map[string]any{"idempotencyKey": "k-1", "source": map[string]any{"ref": "t:s1", "kind": "session"}, "appliesTo": "user", "body": deployBase[1], "title": deployBase[0], "kind": "lesson"}); !out.Saved {
		t.Errorf("같은 인자 = %+v", out)
	}
}

func TestSave_MCP와_host_call_Tools_Call은_같은_값이다(t *testing.T) {
	cs, s := connect(t)
	tl := NewTools(s, Options{Project: appScope, ProjectLabel: "github.com/me/app", Actor: memory.ActorAI})
	other := saveMCP(t, cs, with(deployArgs("Docker로 DB를 띄운다", "시험 데이터베이스는 컨테이너다"), "kind", "fact"))
	saveMCP(t, cs, deployArgs(deployBase[0], deployBase[1]))
	keyed := with(deployArgs(deployReword[0], deployReword[1]), "idempotencyKey", "k-same", "links", []map[string]any{{"id": other.Memory.ID}})
	saveMCP(t, cs, keyed) // 처음 적용. 아래 두 호출은 아무것도 쓰지 않는다(같은 키, skip). 키 없는 저장은 부를 때마다 쓰므로 견주지 않는다
	for _, args := range []map[string]any{keyed} {
		in, _ := json.Marshal(args)
		got, err := tl.Call("memory_save", in, "claude", "s1")
		if err != nil {
			t.Fatal(err)
		}
		var a, b any
		raw, _ := json.Marshal(got)
		_ = json.Unmarshal(raw, &a)
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "memory_save", Arguments: args})
		if err != nil || res.IsError {
			t.Fatal(err, text(res))
		}
		raw2, _ := json.Marshal(res.StructuredContent)
		_ = json.Unmarshal(raw2, &b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%v: Tools.Call과 MCP가 다르다:\n%s\n%s", args["idempotencyKey"], raw, raw2)
		}
	}
}

func TestSave_문턱은_Options의_saveSimilarMin을_쓴다(t *testing.T) {
	cs, s := connectWith(t, Options{Project: appScope, ProjectLabel: "github.com/me/app", SaveSimilarMin: 0.99})
	saveMCP(t, cs, deployArgs(deployBase[0], deployBase[1]))
	if out := saveMCP(t, cs, deployArgs(deployReword[0], deployReword[1])); !out.Saved || len(live(t, s)) != 2 {
		t.Errorf("문턱 0.99에서 고르기를 냈다: %+v", out)
	}
	cs2, s2 := connectWith(t, Options{Project: appScope, ProjectLabel: "github.com/me/app", LoadSaveSimilarMin: func() float64 { return 0.99 }})
	saveMCP(t, cs2, deployArgs(deployBase[0], deployBase[1]))
	if out := saveMCP(t, cs2, deployArgs(deployReword[0], deployReword[1])); !out.Saved || len(live(t, s2)) != 2 {
		t.Errorf("LoadSaveSimilarMin을 읽지 않았다: %+v", out)
	}
}

type dupMemory struct {
	How       string `json:"how"`
	Kind      string `json:"kind"`
	AppliesTo string `json:"appliesTo"`
	Topic     string `json:"topic"`
	Title     string `json:"title"`
	Body      string `json:"body"`
}

func (m dupMemory) args() map[string]any {
	a := map[string]any{"kind": m.Kind, "appliesTo": "user", "title": m.Title, "source": map[string]any{"kind": "session", "ref": "t:dup"}}
	for k, v := range map[string]string{"body": m.Body, "appliesTo": m.AppliesTo, "topic": m.Topic} {
		if v != "" {
			a[k] = v
		}
	}
	return a
}

// scoreOf is the save check score of the memory id against m about to be saved (-1 when the check is the same
// title or topic, 0 when id is not among the similar ones).
func scoreOf(t *testing.T, s *memory.Store, m dupMemory, id string) float64 {
	t.Helper()
	r, err := s.SaveCheck(memory.SaveInput{Kind: m.Kind, Scope: memory.ScopeGlobal, Title: m.Title, Body: m.Body, Topic: m.Topic,
		Source: memory.Source{Kind: memory.SourceSession, Ref: "t:dup"}}, memory.CheckMins{Similar: 1e-9})
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict == memory.CheckSameTitle || r.Verdict == memory.CheckSameTopic {
		return -1
	}
	for _, h := range r.Similar {
		if h.ID == id {
			return h.Score
		}
	}
	return 0
}

// L-16(설계 6.1): 중복 사례 묶음을 다시 저장해도 같은 내용 기억이 둘 생기지 않는다. 원래 기억과 무관한 기억 여럿을
// 둔 DB에서 변형마다 저장하면 같은 제목 단축·같은 주제 대체로 바로 합쳐지거나, saved:false와 함께 원래 기억이
// similar에 온다. 그때 skip과 update:<원래 id>를 번갈아 고르면 현재값은 그 사례에 하나뿐이다.
// 원래 기억은 무관한 기억과 비슷하다고 나오면 안 된다. 사례의 allowOthers는 예외다: 「ko 시험 컨테이너」의 「시험 DB는
// 컨테이너로 띄운다」는 같은 주장이라(1-6 b6d 2차, 자료의 note) 비슷하다고 나오면 그것만 있을 때 add로 저장한다.
// 무관한 기억을 내밀지 않는다는 뜻은 낱말을 나누지만 주장이 다른 기억(「컨테이너 이미지는 버전 태그로 고정한다」)이 지킨다.
func TestSave_L16_중복_사례를_다시_저장해도_같은_내용_기억이_둘_생기지_않는다(t *testing.T) {
	raw, err := os.ReadFile("testdata/save_duplicates.json")
	if err != nil {
		t.Fatal(err)
	}
	var set struct {
		Others []dupMemory `json:"others"`
		Cases  []struct {
			Name        string      `json:"name"`
			AllowOthers []string    `json:"allowOthers"` // 같은 주장이라 원래 기억과 비슷하다고 나와도 되는 others의 제목
			Original    dupMemory   `json:"original"`
			Variants    []dupMemory `json:"variants"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		t.Fatal(err)
	}
	variants, caught := 0, map[string]int{}
	for _, c := range set.Cases {
		cs, s := connect(t)
		var others []string
		for _, o := range set.Others {
			id := saveMCP(t, cs, o.args()).Memory.ID
			others = append(others, id)
		}
		orig := saveMCP(t, cs, c.Original.args())
		if !orig.Saved {
			t.Fatalf("%s: 원래 기억이 저장되지 않았다: %+v", c.Name, orig)
		}
	variants:
		for i, v := range c.Variants {
			variants++
			cur := func() []string {
				var ids []string
				for _, m := range live(t, s) {
					if !slices.Contains(others, m.ID) {
						ids = append(ids, m.ID)
					}
				}
				return ids
			}
			if ids := cur(); len(ids) == 1 {
				t.Logf("%s · %s: 지금 기억과의 점수 %.3f (-1은 같은 제목·주제)", c.Name, v.How, scoreOf(t, s, v, ids[0]))
			}
			before := cur()
			out := saveMCP(t, cs, v.args())
			if !out.Saved {
				t.Errorf("%s · %s: 저장되지 않았다(비슷한 기억은 저장을 막지 않는다): %+v", c.Name, v.How, out)
				break
			}
			if len(cur()) == 1 {
				caught["바로 합침"]++ // 같은 제목 단축이나 같은 주제 대체
				t.Logf("%s · %s: 바로 합침(%s)", c.Name, v.How, out.Memory.ID)
				continue
			}
			// 비슷한 기억은 저장을 막지 않고 가까운 기억 줄로 알린다(명세 · orbit-mem 2판 6절): 원래 기억이 그 줄에 있어야 한다.
			if len(before) != 1 || !strings.Contains(out.Near, before[0]) {
				t.Errorf("%s · %s: near에 원래 기억이 없다: %q", c.Name, v.How, out.Near)
				caught["놓침"]++
				break variants
			}
			caught["가까운 줄"]++
			// 부른 AI가 그 줄을 보고 합친 것처럼 새 기억을 치워, 다음 변형도 원래 기억 하나와 견준다.
			removed := memory.StateRemoved
			if _, err := s.Update(memory.UpdateInput{ID: out.Memory.ID, State: &removed, Who: memory.Who{Actor: memory.ActorAI}}); err != nil {
				t.Fatal(err)
			}
			_ = i
		}
		if n := len(live(t, s)); n != len(set.Others)+1 {
			t.Errorf("%s: 현재값 %d, want %d (무관한 기억은 그대로)", c.Name, n, len(set.Others)+1)
		}
	}
	t.Logf("사례 %d개, 변형 %d개: %v", len(set.Cases), variants, caught)
	if caught["놓침"] > 0 || caught["가까운 줄"]+caught["바로 합침"] != variants {
		t.Errorf("못 잡은 변형이 있다: %v (변형 %d개)", caught, variants)
	}
	if variants < 15 {
		t.Errorf("변형 %d개", variants)
	}
}

// 같은 키의 두 연결(같은 DB 파일을 따로 연 두 서버)이 동시에 부르면 한 번만 적용한다(M7): 키 확인과 기록은
// 기억 쓰기와 같은 트랜잭션이다. 같은 제목 단축이 겹침을 가리지 않게 출처 수와 판본까지 본다.
func TestSave_같은_키를_두_연결이_동시에_부르면_한_번만_적용한다(t *testing.T) {
	path := t.TempDir() + "/m.db"
	var sessions []*mcp.ClientSession
	var stores []*memory.Store
	for i := 0; i < 2; i++ {
		s, err := memory.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		stores = append(stores, s)
		sessions = append(sessions, connectServer(t, New(s, Options{Project: appScope, ProjectLabel: "github.com/me/app"})))
	}
	for round := 0; round < 8; round++ {
		args := with(deployArgs(fmt.Sprintf("동시 저장 %d번 기억", round), fmt.Sprintf("두 연결이 같은 키로 %d번째 저장을 부른다", round)),
			"idempotencyKey", fmt.Sprintf("k-race-%d", round))
		ids := make([]string, 2)
		errs := make([]string, 2)
		var wg sync.WaitGroup
		for i := range sessions {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				res, err := sessions[i].CallTool(context.Background(), &mcp.CallToolParams{Name: "memory_save", Arguments: args})
				if err != nil || res.IsError {
					errs[i] = fmt.Sprint(err, text(res))
					return
				}
				var out SaveOut
				raw, _ := json.Marshal(res.StructuredContent)
				_ = json.Unmarshal(raw, &out)
				ids[i] = out.Memory.ID
			}(i)
		}
		wg.Wait()
		if errs[0] != "" || errs[1] != "" || ids[0] == "" || ids[0] != ids[1] {
			t.Fatalf("round %d: ids %v errs %v", round, ids, errs)
		}
		m, err := stores[0].Get(ids[0])
		if err != nil || m.Version != 1 || len(m.Sources) != 1 {
			t.Fatalf("round %d: 두 번 적용했다: version %d, sources %d (%v)", round, m.Version, len(m.Sources), err)
		}
	}
	if n := len(live(t, stores[0])); n != 8 {
		t.Errorf("live = %d", n)
	}
}
