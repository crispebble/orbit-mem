// Package config holds this computer's orbit-mem settings and file locations.
package config

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// Injection levels: how much memory goes into a session.
const (
	InjectFull  = "full"  // 규칙 전문, 최근 결정, 요청마다 관련 기억
	InjectRules = "rules" // 규칙 전문만
	InjectOff   = "off"   // 아무것도 넣지 않음(MCP로만 씀)
)

// Recall modes (설계 보완 T-2): the new key `recall`. The old key `inject` reads as the same meaning
// (full=auto, rules=on_demand, off=off).
const (
	RecallAuto     = "auto"      // 기본: 규칙·B1 회상·요청마다 회상
	RecallOnDemand = "on_demand" // B1 없음(옛 inject=rules와 같은 뜻)
	RecallOff      = "off"       // 아무것도 넣지 않음
)

var recallRank = map[string]int{RecallAuto: 0, RecallOnDemand: 1, RecallOff: 2}

// InjectOfRecall maps a recall mode to the old inject value, which an older executable still reads.
func InjectOfRecall(recall string) string {
	switch recall {
	case RecallOnDemand:
		return InjectRules
	case RecallOff:
		return InjectOff
	}
	return InjectFull
}

// RecallMode is the recall setting: `recall` and the old `inject` read alike; when they differ the
// more restrictive one wins (off > on_demand > auto). An empty recall (the default, or a file from
// before the key) follows inject.
func (c Config) RecallMode() string {
	mode := RecallAuto
	switch c.Inject {
	case InjectRules:
		mode = RecallOnDemand
	case InjectOff:
		mode = RecallOff
	}
	if r, ok := recallRank[c.Recall]; ok && r > recallRank[mode] {
		mode = c.Recall
	}
	return mode
}

// Config is this computer's settings. Keys of earlier versions that are gone (the retrospective
// settings retroHost·sessionRetro·graphTidy*·legacy*·applyTargets·pluginSource… removed
// in 0.17.0, the old work record settings, and the ones 2판 removed: see Removed) are ignored when read and
// kept as they were in the file when saved.
type Config struct {
	Language    string `json:"language,omitempty"` // en(기본) | ko: orbit-mem이 사람에게 보이는 글의 언어(ORBIT_LANG이 앞선다)
	Inject      string `json:"inject"`             // full | rules | off (옛 키: recall과 같은 뜻으로 읽는다)
	Recall      string `json:"recall,omitempty"`   // auto | on_demand | off (비면 inject를 따른다)
	BackupKeep  int    `json:"backupKeep"`         // 하루 사본을 남길 날수(사본이 있는 날로 센다. 그보다 오래된 날의 memory-YYYYMMDD 사본을 지운다)
	AutoBackup  bool   `json:"autoBackup"`         // 세션 시작 훅이 마지막 사본이 24시간보다 오래됐으면 뒤에서 사본을 만든다
	AutoTidy    bool   `json:"autoTidy"`           // 세션 시작 훅이 하루 한 번 뒤에서 모델 없는 정리(orbit-mem tidy auto)를 돌린다
	RecallChars int    `json:"recallChars"`        // 요청마다 넣는 작업 회상의 글자 수 상한

	// 보관: 하루 정리가 historyDays일 지난 주입 기록을 하루 합계로 바꾸고 그동안 쓰지 않은 세션의 표시를 지운다. 바꾸기 전 사본
	// (before-*)은 종류마다 최근 snapshotKeep개와 30일 안의 것을 남긴다. 0은 모두 남긴다는 뜻이다. 어느 것이든 먼저 알린 뒤에 지운다
	// (memory/retention.go).
	HistoryDays  int `json:"historyDays"`
	SnapshotKeep int `json:"snapshotKeep"`

	// 반복 교정 표시 기준: 같은 대상 교정이 나온 세션 수가 이 이상이면 표시한다. 기본값은
	// 추천값이라 감사 목록이 policyPending으로 알린다.
	CorrectionRepeatSessions int `json:"correctionRepeatSessions"`

	// 새 판 알림: 세션 시작 훅이 하루 한 번 이하로 최신 판을 확인해 새 판이 있으면 문맥 끝에 안내 한 줄을 붙인다. false면 요청하지 않는다.
	UpdateCheck bool `json:"updateCheck"`
	// Claude Code 플러그인을 받을 마켓 출처: claude plugin marketplace add가 받는 GitHub owner/repo, git 주소, 로컬 폴더 절대경로.
	// install·update·uninstall·doctor가 따른다. 기본은 orbit-mem 자기 GitHub 마켓이고, 여러 플러그인을 모은 카탈로그 마켓을
	// 주면 orbit-mem@<그 마켓 이름>을 쓴다. orbit-mem install --marketplace가 정하고 남긴다(꼴은 install.MarketSource가 본다).
	// 비어 있으면 기본값이다.
	ClaudeMarketplace string `json:"claudeMarketplace"`
	// 제품 지도: 제품 이름 → 그 제품의 저장소 원격 키·폴더(글롭 가능)와 요청 글에서
	// 그 제품을 가리키는 말. 제품 범위 기억(product:<이름>)이 어느 폴더에서 보이는지를 정한다. 비어 있으면 제품이 없다.
	Products place.Map `json:"products,omitempty"`
	// host 계약의 시간 한도: op 이름 → Go 기간 글(예 "1.5s"). 빠진 op는 기본값이다.
	// 이 판이 모르는 op 키(뒤 판의 op)는 검사하지 않고 무시하며, 저장할 때 그대로 남는다.
	HostTimeouts map[string]string `json:"hostTimeouts,omitempty"`
	// 가까운 기억(1-6 b6dn): memory_save가 저장할 때 같은 범위의 기억 가운데 저장 때 비슷함 점수(0~1, 두 기억 사이 낱말 두 방향
	// 덮음의 기하 평균)가 이 값 이상인 것을 최대 3개 id·제목 한 줄로 붙인다. 0 < x ≤ 1. 이 키가 없는 옛 파일은
	// 기본값(memory.DefaultNearMin)이다.
	SaveNearMin float64 `json:"saveNearMin"`
	// 요청 회상의 두 문턱: 기억은 찾기 점수(0~1, memory.RecallQuery로 찾은
	// 점수)가 recallMinScore 이상이고 요청의 뜻 있는 낱말 중 맞은 비율(0~1)이 recallMinCoverage 이상일 때만 요청 회상에 든다.
	// 0 < x ≤ 1. 이 키가 없는 옛 파일은 기본값이다.
	// recallMinCoverage는 맞은 낱말이 둘 이상인 기억의 비율 문턱이고, 맞은 낱말이 하나뿐인 기억은 recallMinCoverageOneWord를
	// 넘어야 한다(설계 보완, 계획 1-6 b6 R1): 「낱말 넷 중 하나」처럼 흔한 낱말 하나로 맞은 주제 밖 기억을 막는다.
	RecallMinScore           float64 `json:"recallMinScore"`
	RecallMinCoverage        float64 `json:"recallMinCoverage"`
	RecallMinCoverageOneWord float64 `json:"recallMinCoverageOneWord"`
	// 요청 회상의 상대 문턱(설계 보완, 계획 1-6 b6): 두 문턱을 넘은 기억 가운데 찾기 점수가 1위의 recallMinRelative배
	// 미만인 것은 뺀다. 확정을 앞에 두는 순서 때문에 약하게 맞은 기억이 3줄에 끼는 것을 막는다. 0 < x ≤ 1. 이 키가 없는 옛
	// 파일은 기본값이다.
	RecallMinRelative float64 `json:"recallMinRelative"`
	// 요청 회상의 후보 단(계획 T11b): 확실한 단에 들지 않은 기억 가운데 찾기 점수가 recallCandidateMinScore 이상이고, 지금
	// 자리에서 보이는 기억 전체의 1위 점수의 recallCandidateMinRelative배 이상이며, 맞은 낱말이 둘 이상이거나 맞은 비율이
	// 0.3 이상인 것을 제목과 id만 덧붙인다. 0 < x ≤ 1. recallMaxLines는 두 단을 합친 줄 수 상한이고(3~10), 확실한 단의
	// 상한(3줄)과 같은 3으로 두면 후보 단이 꺼진다. 이 키들이 없는 옛 파일은 기본값이다.
	RecallCandidateMinScore    float64 `json:"recallCandidateMinScore"`
	RecallCandidateMinRelative float64 `json:"recallCandidateMinRelative"`
	RecallMaxLines             int     `json:"recallMaxLines"`
	// 위임 회상의 문턱(설계 보완, 계획 1-6 b6 T1): 위임 글은 길고 여러 주제라 맞은 비율을 쓰지 않는다. 위임 글의 내용 낱말
	// (명령형 어미·위임 머리 낱말·항목 번호를 뺀 것, memory.TaskWords) 가운데 taskRecallMinWords개 이상이 맞고, 찾기 점수가
	// taskRecallMinScore 이상이며, 1위 점수의 taskRecallMinRelative배 이상인 기억만 넣는다. 점수·배는 0 < x ≤ 1, 낱말 수는
	// 2~40이다(MinTaskRecallMinWords). 이 키가 없는 옛 파일은 기본값이다.
	TaskRecallMinScore    float64 `json:"taskRecallMinScore"`
	TaskRecallMinWords    int     `json:"taskRecallMinWords"`
	TaskRecallMinRelative float64 `json:"taskRecallMinRelative"`
	// 위임 회상의 제목 몫 문턱(설계 보완, 계획 1-6 b7f): 위의 세 문턱을 넘어도, 내용 낱말 가운데 그 기억의 제목·주제에 나온
	// 낱말의 드묾(저장소 IDF를 한 기억에만 있는 낱말의 IDF로 나눈 합, 「드문 낱말 몇 개 몫」)을 내용 낱말 수로 나눈 값
	// (memory.RecallHit.TitleShare)이 taskRecallMinTitleShare 미만이면 넣지 않는다. 0 < x ≤ 1. 이 키가 없는 옛 파일은 기본값이다.
	TaskRecallMinTitleShare float64 `json:"taskRecallMinTitleShare"`
	// 도구 입력 문(명세 T-1): 기본은 켬이다. 켜면 도구 직전 회상은 호스트가 도구 입력(명령·경로)을 준 호출에서, 확정된 규칙이 아닌 기억
	// (교훈·사실·결정, 그리고 모든 후보)을 그 입력에 대한 맞은 몫(memory.ToolInputMatch.Shares: 입력의 뜻 있는 낱말 가운데 그 기억에
	// 있는 것의 IDF 비율. 도구 조건이 달린 어느 기억에도 없는 낱말은 뺀다. 칸·길이·반복은 보지 않고, 더 긴 낱말의 앞부분으로만 있으면 절반)이 toolInputMinScore 이상일 때만
	// 넣는다. 끄면 그 기억들도 도구 이름만으로 판정한다. 입력 조건(tools 칸의 Bash(git commit), T-2)은 이 스위치와 관계없이
	// 지킨다. 문턱 기본값은 0.5다. toolInputMinScore는 0 < x ≤ 1이고, 이 키가 없는 옛 파일은 기본값이다.
	// IDF는 도구 트리거가 달린 기억 집합 기준이라 요청 회상의 점수와 값이 다를 수 있다. 문을 지난 기억의 순서는 길이를 보는
	// 점수(memory.ToolInputMatch.Scores)가 정한다.
	ToolInputGate     bool    `json:"toolInputGate"`
	ToolInputMinScore float64 `json:"toolInputMinScore"`
	// 순위 스위치(명세 R-1): 스위치는 점수 단계 하나만 켜고 끈다. 켜면 회상 순위(요청·위임·도구 직전)는 점수를
	// 0.05 칸(memory.ScoreBin)으로 묶어 큰 칸을 먼저 두고, 사용자 말 기억의 점수에는 rankScoreMargin을 더해 칸을 정한다. 같은 칸에서는
	// 재검토 지남이 뒤, 이 장소가 먼저, 사용자 말 출처가 먼저, 그다음 원래 점수다. 그래서 재검토 지남과 장소가 같으면 사용자 말
	// 기억은 점수가 rankScoreMargin만큼 높은 AI 추론 기억보다 앞이고, 칸의 자리에 따라 rankScoreMargin+0.05 미만까지 높은
	// 것보다도 앞일 수 있다. 그보다 크면 점수가 앞선다. rankScoreMargin을 칸 폭(0.05)보다 작게 해도 같은 칸이면 사용자 말이
	// 먼저라 우대 폭이 그 값까지 좁아지지 않는다. 끄면 사용자 말 출처가 먼저이고 그다음 점수다.
	// 점수와 출처가 같을 때 재검토 지남(Memory.ReviewAt이 지난 기억)을 뒤로 보내는 것(R-3)은 스위치와 관계없이 늘 적용된다.
	// 도구 직전 회상에서는 사용자 말 규칙이 점수 단계에서 밀리지 않는다(명세 T-2). rankScoreMargin은 0 < x ≤ 1이고, 이 키가 없는
	// 옛 파일은 기본값이다. 기본은 켬(0.1)이다(R-2): 켜도 공개 평가 묶음의 요청 적중은 내려가지 않고 틀린 회상도 늘지 않으며
	// 경로별 글자 수는 그대로다(0.1~0.2는 같은 결과, 0.05는 요청 회상의 몇 호출이 바뀐다). 켜면 점수가 높은
	// AI 추론 기억이 약하게 걸린 사용자 말 기억보다 앞선다. 끄려면 설정에서 false로 둔다.
	RankByScore     bool    `json:"rankByScore"`
	RankScoreMargin float64 `json:"rankScoreMargin"`
	// 배우는 정리를 켠다: 기본은 켬이다. 켜면 정리할 때가 되었을 때 세션의 첫 사람 요청에
	// 정리 에이전트를 뒤에서 띄우라는 지시 한 줄이 붙고, 정리가 끝난 뒤 처음 시작하는 세션에 지난 정리 결과 한 줄이 나온다. 끄면
	// 지시도 잠금도 없다(지난 결과가 아직 안 보였으면 한 번은 나온다). 회상 설정(recall)과 따로 돈다. 파일이 없거나 이 키가 없는 옛
	// 파일은 켬이다.
	AutoLearn bool `json:"autoLearn"`
	// 정리 한 번이 받는 재료의 쪽 수 상한(1~5). 한 쪽은 40,000자까지이고 정리는 24시간에 한 번이라 이것이 하루에 읽는 양의 상한이다.
	// 넘친 세션은 다음 정리가 읽는다. 이 키가 없는 옛 파일은 기본값이다.
	AutoLearnPages int `json:"autoLearnPages"`
	// 찾기 질의의 조사 떼기(명세 Q-2): 켜면 memory_find가 질의의 어절마다 원래 낱말 뒤에 닫힌 조사·어미 목록(요청 회상과
	// 같은 규칙, memory.StripParticlesQuery)을 뗀 어간을 더해 찾는다: 「배포를」은 「배포를 배포」로 찾는다. 끄면 질의를 쓴
	// 그대로 찾는다. 기본은 꺼짐이고 이 키가 없는 옛 파일도 꺼짐이다. 공개 평가 묶음에서 켜면 지표는 같고 정답의 평균 순위가
	// 조금 나빠져(0.19 → 0.20, 원래 낱말을 남긴 꼴) 평가가 낫다고 보일 때까지 끈다.
	FindStripParticles bool `json:"findStripParticles"`
	// 실사용 지표 수집(계획 T10, 명세 F-10): 기본은 꺼짐이고 설치·업데이트가 켜지 않는다. 켜면 훅·도구가 id·종류·수·시간만
	// 사건으로 남기고(글은 넣지 않는다) orbit-mem stats가 보인다. 아무것도 이 컴퓨터 밖으로 나가지 않는다.
	Metrics bool `json:"metrics"`

	// 검색 모델 확장팩(계획 2026-12-25-search-pack-plan): 기억을 찾을 때 어느 확장팩을 쓰는지는 이 값 하나가 정한다. 없으면
	// 확장팩이 없는 것이다. 이름과 버전은 여기서 검사하지 않는다: 쓸 수 없는 확장팩은 키워드 검색으로 끝날 일이지 설정
	// 전체를 못 읽을 일이 아니다.
	SearchPack *SearchPack `json:"searchPack,omitempty"`
}

// SearchPack names the search model pack of this computer and says whether finds use it.
type SearchPack struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	On      bool   `json:"on"`
}

// 회상 문턱의 기본값(계획 1-6 b6 2차). 공개 평가 묶음 전체(internal/bench/testdata/public_set.json, 학습용과 옛 판정용 모두
// 개발 자료)로 골랐다. 지금 기본값으로 잰 공개 묶음 전체(195사례, 회귀를 고친 뒤 3차 지표 정의, 보완안 9.1절)는 요청 적중 82/91 90.1%·
// 틀린 회상 6/98 6.1%·넣지 않음 43/46 93.5%다. 고를 때는 요청 적중 77/91·틀린 회상 7/104·넣지 않음 42/46·위임 적중 4/21(당시
// 정의)이었고, deploy-fact를 6개 사례의 허용으로 낮춘 라벨 변경·위임 제목 몫 문턱(b7f)·지표 정의
// 변경을 거쳐 지금 값이 됐다. 아래 비교 값은 고를 때의 것이다.
//   - 아래 「같은 결과」 구간은 칸 길이를 보지 않던 점수 식에서 잰 것이다. 지금 식(memory의 rank.go)에서도 기본값의 공개 묶음
//     지표는 같다.
//   - recallMinScore 0.3: 저장소가 모르는 낱말을 빼고 재는 회상 점수에서 0.2~0.35가 같은 결과인 평탄 구간의 가운데다(0.4부터
//     적중이 준다).
//   - recallMinCoverage 0.25·recallMinCoverageOneWord 0.3: 한 낱말 비율을 0.25로 내리면 틀린 회상이 14.7%로, 0.35로 올리면
//     적중이 73/91로 바뀐다.
//   - recallMinRelative 0.9: 0.85와 같은 결과다.
//   - 위임 taskRecallMinWords 3: 2면 틀린 회상 35%, 4면 적중 1/21. taskRecallMinRelative 0.3(0.25~0.35 같음).
//   - 위임 taskRecallMinScore 0.07: 공개 묶음의 위임 지표는 0.03~0.1에서 같다. 지금 점수 식은 본문이 길수록 점수를 낮춰,
//     0.1이면 holdout 묶음의 본문을 약 4,000자로 늘렸을 때 위임에 오던 정답 30개 중 13개가 11개로 준다(0.08이면 12개).
//     0.07이면 13개가 그대로다. 긴 본문 개발 묶음 하나에서는 0.1보다 틀린 위임 회상이 4건 늘고 적중은
//     같다.
const (
	DefaultRecallMinScore           = 0.3
	DefaultRecallMinCoverage        = 0.25
	DefaultRecallMinCoverageOneWord = 0.3
	DefaultRecallMinRelative        = 0.9
	// DefaultRecallCandidateMinScore·DefaultRecallCandidateMinRelative·DefaultRecallMaxLines는 후보 단의 기본값이다(계획 T11b).
	DefaultRecallCandidateMinScore    = 0.2
	DefaultRecallCandidateMinRelative = 0.6
	DefaultRecallMaxLines             = 5
	DefaultTaskRecallMinScore         = 0.07
	DefaultTaskRecallMinWords         = 3
	DefaultTaskRecallMinRelative      = 0.3
	DefaultTaskRecallMinTitleShare    = 0.05
	// DefaultToolInputMinScore는 도구 입력 문(toolInputGate)의 맞은 몫 문턱이다. 스위치는 기본으로 켜져 있다. 입력과 낱말이
	// 겹치지 않는 기억은 0이라 막히고, 긴 본문에만 낱말이 있는 기억은 길이 때문에 막히지 않는다. 공개 평가 묶음의 도구
	// 사례는 0.2~0.7에서 적중이 같다(20/20). 틀린 주입(도구 사례에 실렸는데 정답에도 허용에도 없는 기억 수)은 0.2에서 2,
	// 0.5·0.55에서 1, 0.7에서 0이고, 본문을 약 400자로 채우면(internal/bench/scale_test.go의 paddedBodies, 씨앗 1) 4, 2, 1이다.
	// 값을 올릴수록 무관 반복은 줄지만 입력과 관련 있는 기억도 함께 막힌다. 요청 회상의
	// 문턱(DefaultRecallMinScore)과는 따로 둔다.
	DefaultToolInputMinScore = 0.5
	// DefaultRankScoreMargin은 순위 스위치(rankByScore)의 점수 차 문턱이다. 스위치는 기본으로 켜져 있고, 평가 묶음에서
	// 0.1~0.2가 같은 결과여서 그 가운데 가장 작은 값을 쓴다(명세 R-2).
	DefaultRankScoreMargin = 0.1
)

// MinTaskRecallMinWords and MaxTaskRecallMinWords bound taskRecallMinWords. The least is 2: a task, like a
// request, needs two words or more for any recall (one word scores every memory that has it alike), so 1 would
// act as 2 for a one-word task and as 1 for a longer one. The most is 40: a request has at most 40 meaningful words.
const (
	MinTaskRecallMinWords = 2
	MaxTaskRecallMinWords = 40
)

// MinRecallMaxLines and MaxRecallMaxLines bound recallMaxLines. The least is the sure tier's own lines (3), which
// leaves no room for candidates; the character limit of the recall keeps the most from growing the injection.
const (
	MinRecallMaxLines = 3
	MaxRecallMaxLines = 10
)

// MinHistoryDays and MaxHistoryDays bound historyDays, and MaxSnapshotKeep snapshotKeep; 0 keeps everything in both.
// The least is 30 days: a host keeps its conversation logs that long, so a session younger than it can still go on.
const (
	MinHistoryDays  = 30
	MaxHistoryDays  = 3650
	MaxSnapshotKeep = 100
)

// MaxPromptRecallChars is the length of the work recall of one request (설계 4절 B1 ≤500자). recallChars can only lower it.
const MaxPromptRecallChars = 500

// PromptRecallChars is the length the work recall of one request may use: recallChars, at most MaxPromptRecallChars.
func (c Config) PromptRecallChars() int {
	if c.RecallChars <= 0 {
		return MaxPromptRecallChars
	}
	return min(c.RecallChars, MaxPromptRecallChars)
}

// defaultHostTimeouts are the time limits of the host contract operations (설계 10.1 op 표).
// Its keys are the operations whose hostTimeouts value is checked; other keys are ignored.
var defaultHostTimeouts = map[string]time.Duration{
	"version":      500 * time.Millisecond,
	"context":      1500 * time.Millisecond,
	"recall":       time.Second,
	"tool-context": 500 * time.Millisecond,
	"call":         5 * time.Second,
	"delivered":    500 * time.Millisecond,
	"reset":        3 * time.Second, // 다른 프로세스의 잠금을 기다린다(host의 resetWait)
	"session-end":  500 * time.Millisecond,
	"trail":        time.Second,            // 턴 끝의 대화 기록 읽기: 요청 훅의 recall과 같은 한도
	"gate":         500 * time.Millisecond, // 에이전트 시작 직전의 허용 판정
}

// DefaultHostTimeouts is a copy of the default time limit of each host contract operation.
func DefaultHostTimeouts() map[string]time.Duration {
	out := make(map[string]time.Duration, len(defaultHostTimeouts))
	for op, d := range defaultHostTimeouts {
		out[op] = d
	}
	return out
}

// HostTimeout is the time limit of a host contract operation: hostTimeouts, else the
// default. An operation with no default and no valid setting gets 0.
func (c Config) HostTimeout(op string) time.Duration {
	if v, ok := c.HostTimeouts[op]; ok {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return defaultHostTimeouts[op]
}

// DefaultClaudeMarketplace is orbit-mem's own GitHub marketplace (memplugin.GitHubRepo; config
// cannot import memplugin, so a test keeps the two equal).
const DefaultClaudeMarketplace = "crispebble/orbit-mem"

// ClaudeMarketplaceSource is the marketplace source the Claude Code plugin comes from:
// claudeMarketplace, else the default.
func (c Config) ClaudeMarketplaceSource() string {
	if c.ClaudeMarketplace == "" {
		return DefaultClaudeMarketplace
	}
	return c.ClaudeMarketplace
}

// maxRecallChars is the largest recallChars a file may hold (files written before the work recall
// was bounded keep loading, the old default 1000 among them). The work recall itself uses PromptRecallChars,
// MaxPromptRecallChars at most, which is also the default.
const maxRecallChars = 9000

// Default is the starting configuration.
func Default() Config {
	return Config{Language: string(i18n.EN), Inject: InjectFull, BackupKeep: 14, AutoBackup: true, AutoTidy: true,
		HistoryDays: MinHistoryDays, SnapshotKeep: 3,
		RecallChars:              MaxPromptRecallChars,
		CorrectionRepeatSessions: 3, UpdateCheck: true, ClaudeMarketplace: DefaultClaudeMarketplace,
		SaveNearMin: memory.DefaultNearMin, RecallMinScore: DefaultRecallMinScore, RecallMinCoverage: DefaultRecallMinCoverage,
		RecallMinCoverageOneWord: DefaultRecallMinCoverageOneWord, RecallMinRelative: DefaultRecallMinRelative,
		RecallCandidateMinScore: DefaultRecallCandidateMinScore, RecallCandidateMinRelative: DefaultRecallCandidateMinRelative, RecallMaxLines: DefaultRecallMaxLines,
		TaskRecallMinScore: DefaultTaskRecallMinScore, TaskRecallMinWords: DefaultTaskRecallMinWords, TaskRecallMinRelative: DefaultTaskRecallMinRelative,
		TaskRecallMinTitleShare: DefaultTaskRecallMinTitleShare, ToolInputGate: true, ToolInputMinScore: DefaultToolInputMinScore, RankByScore: true, RankScoreMargin: DefaultRankScoreMargin,
		AutoLearn: true, AutoLearnPages: memory.DefaultLearnPages, FindStripParticles: false}
}

// Validate checks values a person may have typed by hand.
func (c Config) Validate() error {
	if _, ok := i18n.Parse(c.Language); c.Language != "" && !ok {
		return i18n.Errorf("config.err.language", c.Language)
	}
	if c.Inject != InjectFull && c.Inject != InjectRules && c.Inject != InjectOff {
		return i18n.Errorf("config.err.inject", c.Inject)
	}
	if _, ok := recallRank[c.Recall]; c.Recall != "" && !ok {
		return i18n.Errorf("config.err.recall", c.Recall)
	}
	if c.BackupKeep < 1 {
		return i18n.Errorf("config.err.backup_keep")
	}
	if c.HistoryDays != 0 && (c.HistoryDays < MinHistoryDays || c.HistoryDays > MaxHistoryDays) {
		return i18n.Errorf("config.err.history_days", MinHistoryDays, MaxHistoryDays, c.HistoryDays)
	}
	if c.SnapshotKeep < 0 || c.SnapshotKeep > MaxSnapshotKeep {
		return i18n.Errorf("config.err.snapshot_keep", MaxSnapshotKeep, c.SnapshotKeep)
	}
	if c.RecallChars < 100 || c.RecallChars > maxRecallChars {
		return i18n.Errorf("config.err.recall_chars", maxRecallChars, c.RecallChars)
	}
	// 마켓 출처는 claude 명령의 인자로 넘어간다: 옵션처럼 읽히거나 앞뒤 빈칸·제어 문자가 든 값은 받지 않는다(폴더 이름 안의 빈칸은 된다).
	if m := c.ClaudeMarketplace; strings.HasPrefix(m, "-") || strings.TrimSpace(m) != m || strings.ContainsFunc(m, unicode.IsControl) {
		return i18n.Errorf("config.err.claude_marketplace", m)
	}
	if !(c.SaveNearMin > 0 && c.SaveNearMin <= 1) { // NaN도 거절한다
		return i18n.Errorf("config.err.save_near_min", c.SaveNearMin)
	}
	if !(c.RecallMinScore > 0 && c.RecallMinScore <= 1) { // NaN도 거절한다
		return i18n.Errorf("config.err.recall_min_score", c.RecallMinScore)
	}
	if !(c.RecallMinCoverage > 0 && c.RecallMinCoverage <= 1) {
		return i18n.Errorf("config.err.recall_min_coverage", c.RecallMinCoverage)
	}
	if !(c.RecallMinRelative > 0 && c.RecallMinRelative <= 1) {
		return i18n.Errorf("config.err.recall_min_relative", c.RecallMinRelative)
	}
	if !(c.RecallCandidateMinScore > 0 && c.RecallCandidateMinScore <= 1) {
		return i18n.Errorf("config.err.recall_candidate_min_score", c.RecallCandidateMinScore)
	}
	if !(c.RecallCandidateMinRelative > 0 && c.RecallCandidateMinRelative <= 1) {
		return i18n.Errorf("config.err.recall_candidate_min_relative", c.RecallCandidateMinRelative)
	}
	if c.RecallMaxLines < MinRecallMaxLines || c.RecallMaxLines > MaxRecallMaxLines {
		return i18n.Errorf("config.err.recall_max_lines", MinRecallMaxLines, MaxRecallMaxLines, c.RecallMaxLines)
	}
	if c.AutoLearnPages < memory.MinLearnPages || c.AutoLearnPages > memory.MaxLearnPages {
		return i18n.Errorf("config.err.auto_learn_pages", memory.MinLearnPages, memory.MaxLearnPages, c.AutoLearnPages)
	}
	if !(c.RecallMinCoverageOneWord > 0 && c.RecallMinCoverageOneWord <= 1) {
		return i18n.Errorf("config.err.recall_min_coverage_one_word", c.RecallMinCoverageOneWord)
	}
	if !(c.TaskRecallMinScore > 0 && c.TaskRecallMinScore <= 1) {
		return i18n.Errorf("config.err.task_recall_min_score", c.TaskRecallMinScore)
	}
	if c.TaskRecallMinWords < MinTaskRecallMinWords || c.TaskRecallMinWords > MaxTaskRecallMinWords {
		return i18n.Errorf("config.err.task_recall_min_words", MinTaskRecallMinWords, MaxTaskRecallMinWords, c.TaskRecallMinWords)
	}
	if !(c.TaskRecallMinRelative > 0 && c.TaskRecallMinRelative <= 1) {
		return i18n.Errorf("config.err.task_recall_min_relative", c.TaskRecallMinRelative)
	}
	if !(c.TaskRecallMinTitleShare > 0 && c.TaskRecallMinTitleShare <= 1) {
		return i18n.Errorf("config.err.task_recall_min_title_share", c.TaskRecallMinTitleShare)
	}
	if !(c.ToolInputMinScore > 0 && c.ToolInputMinScore <= 1) {
		return i18n.Errorf("config.err.tool_input_min_score", c.ToolInputMinScore)
	}
	if !(c.RankScoreMargin > 0 && c.RankScoreMargin <= 1) {
		return i18n.Errorf("config.err.rank_score_margin", c.RankScoreMargin)
	}
	for op, v := range c.HostTimeouts {
		if _, ok := defaultHostTimeouts[op]; !ok {
			continue // 뒤 판의 op: 이 판은 쓰지 않으니 거절하지 않는다(옛 실행 파일이 새 설정 파일을 읽는다)
		}
		if d, err := time.ParseDuration(v); err != nil || d <= 0 {
			return i18n.Errorf("config.err.host_timeout", op, v)
		}
	}
	if err := c.Products.Validate(); err != nil {
		return err
	}
	if n := c.CorrectionRepeatSessions; n < 1 || n > 30 {
		return i18n.Errorf("config.err.correction_sessions")
	}
	return nil
}

// removedKeys are the settings 2판 removed: nothing reads them any more.
var removedKeys = map[string]bool{
	"autoMode": true, "candidateExpiryDays": true, "confirmFollowedVerified": true, "confirmSeenDays": true,
	"hostMemory": true, "hosts": true, "ledgerWindowDays": true, "recentDecisions": true, "saveSimilarMin": true,
}

// Removed says whether key is a setting an earlier version had and this one removed. A settings file that holds
// one still loads, its value unchecked, and Save keeps the value as it does any key it does not know, so an
// older executable reading the same file still finds what its user chose.
func Removed(key string) bool { return removedKeys[key] }

// Language is the language setting of the configuration file, read even when
// the rest of the file does not validate (so its errors are in that language).
func Language(path string) string {
	var c struct {
		Language string `json:"language"`
	}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	return c.Language
}

// Home is orbit-mem's data directory: ORBIT_HOME, else the OS config directory + /orbit.
func Home() string {
	if h := os.Getenv("ORBIT_HOME"); h != "" {
		return h
	}
	return DefaultHome()
}

// DefaultHome is the home without ORBIT_HOME: orbit under the user config folder.
func DefaultHome() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "orbit")
}

// Paths are the files under Home.
type Paths struct{ Home string }

func (p Paths) Config() string      { return filepath.Join(p.Home, "config.json") }
func (p Paths) DB() string          { return filepath.Join(p.Home, "memory.db") }
func (p Paths) Backups() string     { return filepath.Join(p.Home, "backups") }
func (p Paths) Marketplace() string { return filepath.Join(p.Home, "plugin") }
func (p Paths) Logs() string        { return filepath.Join(p.Home, "logs") }

// Load reads the configuration; a missing file gives the defaults.
func Load(path string) (Config, error) {
	c := Default()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, i18n.Errorf("config.err.read", path, err)
	}
	if l, ok := i18n.Parse(c.Language); ok {
		c.Language = string(l) // 손으로 쓴 "KO"·"ko_KR"도 받는다
	}
	return c, c.Validate()
}

// Save writes the configuration. Keys in the file that Config does not know (orbit-code's
// work settings, a newer version's) are kept as they were; the known keys are overwritten.
// The file is replaced in one step, so a process that reads it meanwhile gets the settings of
// before or after, whole. When path is a symbolic link, the file it leads to is replaced.
func Save(path string, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	// 두 키를 같은 뜻으로 쓴다: 옛 실행 파일은 recall을 모르고 inject대로 돈다.
	c.Recall = c.RecallMode()
	c.Inject = InjectOfRecall(c.Recall)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	cur, _ := json.Marshal(c)
	var mine map[string]json.RawMessage
	_ = json.Unmarshal(cur, &mine)
	out := map[string]json.RawMessage{}
	if old, err := os.ReadFile(path); err == nil {
		var prev map[string]json.RawMessage
		if json.Unmarshal(old, &prev) == nil {
			known := knownKeys()
			for k, v := range prev {
				if !known[k] {
					out[k] = v
				}
			}
		}
	}
	for k, v := range mine {
		out[k] = v
	}
	b, _ := json.MarshalIndent(out, "", "  ") // 맵은 키 순서로 쓴다
	return ReplaceFile(path, append(b, '\n'))
}

// ReplaceFile gives the file at path the content b by renaming a new file over it. The file keeps its mode; a new one
// is for its owner only.
func ReplaceFile(path string, b []byte) error {
	path, err := linkTarget(path)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	// 이름 바꾸기가 한 번에 끝나려면 같은 폴더에 있어야 한다.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // 이름을 바꾼 뒤에는 지울 것이 없다
	_, err = f.Write(b)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync() // 이름만 바뀌고 내용은 아직 디스크에 없는 채로 전원이 꺼지지 않게 한다
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	err = os.Rename(f.Name(), path)
	// Windows는 다른 프로세스가 읽으려고 연 파일을 덮지 못한다. 읽기는 금방 끝난다.
	for try := 0; err != nil && runtime.GOOS == "windows" && try < 50; try++ {
		time.Sleep(20 * time.Millisecond)
		err = os.Rename(f.Name(), path)
	}
	return err
}

// linkTarget follows the symbolic links at path to the file they lead to, which need not exist.
func linkTarget(path string) (string, error) {
	for range 40 {
		link, err := os.Readlink(path)
		if err != nil {
			return path, nil // 링크가 아니거나 아직 없다
		}
		if !filepath.IsAbs(link) {
			// 상대 링크는 링크가 실제로 놓인 폴더에서 센다. 그 폴더까지 링크로 왔을 수 있다.
			dir, err := filepath.EvalSymlinks(filepath.Dir(path))
			if err != nil {
				return "", err
			}
			link = filepath.Join(dir, link)
		}
		path = link
	}
	return "", &fs.PathError{Op: "open", Path: path, Err: errors.New("too many symbolic links")}
}

// knownKeys are the JSON keys of Config's fields (also those left out when empty).
func knownKeys() map[string]bool {
	known := map[string]bool{}
	t := reflect.TypeOf(Config{})
	for i := 0; i < t.NumField(); i++ {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			known[name] = true
		}
	}
	return known
}
