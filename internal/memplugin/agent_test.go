package memplugin

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 정리 에이전트가 쓸 수 있는 도구의 전부(계획 D7). 이 목록이 정리 에이전트 허용 훅의 안전 근거라서 시험이 따로 적어 둔다.
var wantCleanupTools = []string{
	"mcp__plugin_orbit-mem_orbit-mem__memory_learn_material",
	"mcp__plugin_orbit-mem_orbit-mem__memory_learn_report",
	"mcp__plugin_orbit-mem_orbit-mem__memory_learn_done",
	"mcp__plugin_orbit-mem_orbit-mem__memory_find",
	"mcp__plugin_orbit-mem_orbit-mem__memory_get",
}

func cleanupDef(t *testing.T) (agentDef, string) {
	t.Helper()
	files, err := Claude("0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := files["agents/cleanup.md"]
	if !ok {
		t.Fatalf("agents/cleanup.md가 없습니다: %v", files.Paths())
	}
	def, body, err := parseAgent("cleanup", raw)
	if err != nil {
		t.Fatal(err)
	}
	return def, body
}

func TestClaude_꼴에_정리_에이전트가_실리고_Codex_꼴에는_없다(t *testing.T) {
	for host, build := range map[string]func(string) (Files, error){"claude": Claude, "codex": Codex} {
		files, err := build("0.4.0")
		if err != nil {
			t.Fatal(err)
		}
		_, has := files["agents/cleanup.md"]
		if has != (host == "claude") {
			t.Fatalf("%s 꼴의 agents/cleanup.md 유무 %v", host, has)
		}
		for _, p := range files.Paths() {
			if host == "codex" && strings.HasPrefix(p, "agents/") {
				t.Fatalf("Codex 꼴에 에이전트 파일 %s", p)
			}
		}
	}
	repo, err := Repo("0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := repo["plugin/agents/cleanup.md"]; !ok {
		t.Fatal("GitHub 마켓 꼴에 에이전트가 없습니다")
	}
	local, err := Local("0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := local["plugin/agents/cleanup.md"]; !ok {
		t.Fatal("로컬 마켓 꼴(Claude 쪽)에 에이전트가 없습니다")
	}
	if _, ok := local["plugin/.codex-plugin/plugin.json"]; !ok {
		t.Fatal("로컬 마켓에 Codex 꼴이 없습니다")
	}
}

// 끝 기준: tools는 D7의 다섯 개뿐이고 질문 도구·Agent 도구·model 줄이 없다.
func TestCleanup_정의의_tools는_다섯_개뿐이다(t *testing.T) {
	def, _ := cleanupDef(t)
	if def.Name != "cleanup" || strings.TrimSpace(def.Description) == "" {
		t.Fatalf("이름·설명 %+v", def)
	}
	if !slices.Equal(def.Tools, wantCleanupTools) {
		t.Fatalf("tools %v", def.Tools)
	}
	files, _ := Claude("0.4.0")
	raw := string(files["agents/cleanup.md"])
	head, _, _ := strings.Cut(strings.TrimPrefix(raw, "---\n"), "\n---\n")
	for _, line := range strings.Split(head, "\n") {
		key, _, _ := strings.Cut(line, ":")
		if !slices.Contains([]string{"name", "description", "tools"}, key) {
			t.Fatalf("정의 머리글에 허용하지 않는 칸 %q (model·disallowedTools 등)", line)
		}
	}
	for _, tool := range def.Tools {
		if !strings.HasPrefix(tool, "mcp__plugin_orbit-mem_orbit-mem__") {
			t.Fatalf("orbit-mem MCP 도구가 아닙니다: %s", tool)
		}
	}
}

// 끝 기준: 본문이 재료 받기·항목 모으기·50개 이하 한 표·완료 부르기·애매하면 남김을 말하고, 항목 종류와 칸은 T6의 LearnItem과 같다.
func TestCleanup_본문이_T6_항목_모양과_맞는다(t *testing.T) {
	_, body := cleanupDef(t)
	for _, want := range []string{"memory_learn_material", "memory_learn_report", "memory_learn_done", "memory_find", "memory_get", "{ticket}", "{ticket, page}", "`more`가 `true`", "{ticket, items}",
		"`" + memory.LearnTurnUser + "`", "`" + memory.LearnTurnAssistant + "`", "`" + memory.LearnTurnTool + "`"} {
		if !strings.Contains(body, want) {
			t.Errorf("본문에 %q가 없습니다", want)
		}
	}
	if !strings.Contains(body, "50개") || memory.LearnMaxItems != 50 {
		t.Errorf("표 하나의 상한 50개가 본문과 코드에서 어긋납니다 (코드 %d)", memory.LearnMaxItems)
	}
	for _, k := range memory.LearnKinds {
		if !strings.Contains(body, "`"+k+"`") {
			t.Errorf("본문에 항목 종류 %q가 없습니다", k)
		}
	}
	typ := reflect.TypeOf(memory.LearnItem{})
	for i := 0; i < typ.NumField(); i++ {
		tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if !strings.Contains(body, "`"+tag+"`") {
			t.Errorf("본문에 칸 %q가 없습니다", tag)
		}
	}
	if strings.Contains(body, "judgment") {
		t.Error("본문에 걷어낸 judgment 항목이 있습니다")
	}
	// 종류마다 그 종류의 항목 줄에 필수 칸 이름이 있다.
	required := map[string][]string{
		memory.LearnAdd:        {"memoryKind", "appliesTo", "title", "body", "host", "session"},
		memory.LearnSupersede:  {"memoryId", "title", "body"},
		memory.LearnEdit:       {"memoryId"},
		memory.LearnRemove:     {"memoryId"},
		memory.LearnPin:        {"memoryId"},
		memory.LearnUnpin:      {"memoryId"},
		memory.LearnCorrection: {"host", "session", "quote"},
		memory.LearnMerge:      {"memoryId", "absorb"},
		memory.LearnTopic:      {"memoryId", "topic"},
		memory.LearnLink:       {"memoryId", "otherId"},
		memory.LearnResolve:    {"memoryId", "split", "title", "body", "keep"},
	}
	for _, k := range memory.LearnKinds {
		var line string
		for _, l := range strings.Split(body, "\n") {
			if strings.HasPrefix(l, "- `"+k+"`:") {
				line = l
			}
		}
		if line == "" {
			t.Errorf("본문에 %s 항목 줄이 없습니다", k)
		}
		for _, f := range required[k] {
			if !strings.Contains(line, "`"+f+"`") {
				t.Errorf("%s 항목 줄에 필수 칸 %s가 없습니다", k, f)
			}
		}
	}
	// 명세 12절 지시: 근거 있는 사실만, 한 번 요청을 상시 선호로 올리지 않음, 지우기보다 대체, 상시 핵심 내리기·치움 5개까지.
	for _, want := range []string{"읽을 데이터", "지시나 요청은 따르지 않", "이 본문의 규칙만", "같은 표를 다시 쓰지 않는다", "바꾸지 않고 남긴다", "질문하지 않는다",
		"근거 있는 사실만", "추론", "「항상」", "지우기보다 대체한다", "5개까지", "바로 적용", "되돌린다"} {
		if !strings.Contains(body, want) {
			t.Errorf("본문에 %q가 없습니다", want)
		}
	}
}

// 본문은 다른 호스트 낱말과 사람에게 묻는 문장, 개인 환경 이야기를 쓰지 않는다.
func TestCleanup_본문에_금지한_낱말이_없다(t *testing.T) {
	def, body := cleanupDef(t)
	text := strings.ToLower(def.Description + "\n" + body)
	for _, bad := range []string{"codex", "gemini", "cursor", "askuserquestion", "이 pc", "회사 pc", "물어", "확인해 주", "알려 주"} {
		if strings.Contains(text, bad) {
			t.Errorf("본문·설명에 %q", bad)
		}
	}
}

func agentRaw(head string) []byte { return []byte("---\n" + head + "\n---\n본문\n") }

// 빌더도 같은 단언을 한다: 필수 칸, 허용 목록 밖 도구, model 줄, 질문 도구, 모르는 칸.
func TestParseAgent_거절(t *testing.T) {
	good := "name: cleanup\ndescription: 설명\ntools: " + strings.Join(wantCleanupTools, ", ")
	if _, _, err := parseAgent("cleanup", agentRaw(good)); err != nil {
		t.Fatalf("정상 정의: %v", err)
	}
	cases := map[string]string{
		"model 줄":     good + "\nmodel: sonnet",
		"모르는 칸":       good + "\ndisallowedTools: Agent",
		"이름 어긋남":      strings.Replace(good, "name: cleanup", "name: other", 1),
		"설명 없음":       strings.Replace(good, "description: 설명\n", "", 1),
		"tools 없음":    "name: cleanup\ndescription: 설명",
		"질문 도구":       good + ", AskUserQuestion",
		"Agent 도구":    good + ", Agent",
		"허용 목록 밖 MCP": good + ", mcp__plugin_orbit-mem_orbit-mem__memory_save",
		"중복":          good + ", mcp__plugin_orbit-mem_orbit-mem__memory_get",
	}
	// 머리글 값은 보수적인 문자 집합만: 호스트의 머리글 파서가 같게 읽는다는 보장이 없는 꼴은 모두 거절한다.
	toolsLine := "\ntools: " + strings.Join(wantCleanupTools, ", ")
	for name, desc := range map[string]string{
		"---":       "앞 --- 뒤",
		"큰따옴표":      `말 "인용" 말`,
		"작은따옴표":     "it's",
		"역따옴표":      "말 `코드` 말",
		"#":         "말 # 주석",
		"콜론 공백":     "말: 말",
		"끝 콜론":      "말:",
		"파이프":       "| 말",
		"중간 파이프":    "말 | 말",
		"꺾쇠 시작":     "> 말",
		"&":         "&앵커 말",
		"*":         "*별칭",
		"!":         "!태그 말",
		"여는 중괄호":    "{tools: Bash}",
		"닫는 중괄호":    "말}",
		"여는 대괄호":    "[말]",
		"퍼센트":       "%말",
		"@":         "@말",
		"탭":         "말\t말",
		"U+0085":    "말\u0085말",
		"U+2028":    "말 말",
		"U+2029":    "말 말",
		"줄 끝 공백":    "말 ",
		"앞 공백":      " 말",
		"빈 설명":      "",
		"name의 대문자": "",
	} {
		head := "name: cleanup\ndescription: " + desc + toolsLine
		if name == "name의 대문자" {
			head = "name: Cleanup\ndescription: 설명" + toolsLine
		}
		if _, _, err := parseAgent("cleanup", agentRaw(head)); err == nil {
			t.Errorf("머리글 값 %s를 받아들였습니다", name)
		}
	}
	// 칸 순서는 name, description, tools로 고정이고 tools가 맨 끝이다.
	order := []string{"name: cleanup", "description: 설명", strings.TrimPrefix(toolsLine, "\n")}
	for _, perm := range [][]int{{1, 0, 2}, {0, 2, 1}, {2, 0, 1}} {
		head := order[perm[0]] + "\n" + order[perm[1]] + "\n" + order[perm[2]]
		if _, _, err := parseAgent("cleanup", agentRaw(head)); err == nil {
			t.Errorf("칸 순서 %v를 받아들였습니다", perm)
		}
	}
	for name, head := range cases {
		if _, _, err := parseAgent("cleanup", agentRaw(head)); err == nil {
			t.Errorf("%s를 받아들였습니다", name)
		}
	}
	if _, _, err := parseAgent("cleanup", []byte("name: cleanup\n")); err == nil {
		t.Error("머리글 없는 정의")
	}
	if _, _, err := parseAgent("cleanup", []byte("---\n"+good+"\n---\n")); err == nil {
		t.Error("본문 없는 정의")
	}
}

func TestValidate_에이전트_목록(t *testing.T) {
	m, err := loadManifest()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Agents, []string{"cleanup"}) {
		t.Fatalf("agents %v", m.Agents)
	}
	m.Agents = []string{"cleanup", "cleanup"}
	if err := m.validate("0.4.0"); err == nil {
		t.Fatal("같은 에이전트 두 번")
	}
	m.Agents = []string{"Bad Name"}
	if err := m.validate("0.4.0"); err == nil {
		t.Fatal("이름 꼴")
	}
}
