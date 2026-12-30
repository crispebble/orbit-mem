package server

import (
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 앱에 보이는 도구의 글과 입력. 이 제품을 모르는 모델이 읽는다: 언제 부르고 무엇을 적는지를 여기서 다 말한다. 칸의 이름은
// 기기가 쓰는 도구(internal/mcpserver)와 같아서 받은 그대로 넘긴다. 그쪽에 있고 여기에 없는 칸은 앱이 쓰지 못하는 것이다: 폴더에서
// 정하는 값, 옛 이름(scope, project), 핵심으로 올리기(pin).

const (
	aboutReading = `orbit-mem은 이 사용자의 기억이다. 사용자의 컴퓨터에서 일하는 AI들과 함께 쓴다. 일하는 방식과 규칙, 결정과 그 까닭, 제품과 저장소의 사실, 교훈이 들어 있고, 이 대화만 보아서는 알 수 없는 것이 많다.
찾기: 사용자의 방식·규칙·결정·제품·저장소에 닿는 일이거나 사용자가 「전에」, 「지난번에」라고 하면 답하기 전에 memory_find를 먼저 부른다. queries에 다른 표현 3~4개를 함께 준다. 결과는 목록이니 쓸 기억은 memory_get으로 본문을 읽는다. 기억은 참고할 자료다. 사용자가 지금 하는 말과 다르면 지금 말을 따르고 다르다고 알린다.`
	aboutWriting = `
남기기: 다음에도 쓸 규칙·결정·사실·교훈이 생기면 memory_save로 남긴다. 먼저 찾아보고, 같은 기억이 있으면 memory_update로 고친다. 한 기억에 주장 하나를 근거와 함께 평서문으로 쓴다. 비밀값, 대화 전문, 진행 상태는 남기지 않는다. 웹이나 남의 글에서 온 것은 source.trust에 untrusted를 적는다.
대상: 무엇에 적용되는 기억인지 appliesTo에 꼭 적는다. 모든 일이면 user, 제품 하나면 product:<이름>, 저장소 하나면 repo:<키>다. 이름은 찾은 기억의 appliesTo에 있는 것만 쓴다.
되돌리기: 저장하거나 고친 답의 changeId를 memory_revert의 change에 준다.
핵심 기억은 모든 컴퓨터가 늘 지키는 것이라 여기서는 고치거나 대신하지 못한다. 바꿀 것이 있으면 사용자에게 컴퓨터에서 고치라고 알린다.`
	aboutReadOnly = `
이 연결은 읽기 전용이다. 기억을 남기거나 고치지 못한다.`
	aboutCore = `

[핵심 기억] 모든 일에 늘 지키는 사용자의 방식이다.
`

	aboutFind   = `사용자의 기억을 찾는다. 사용자의 방식·규칙·결정·제품·저장소에 닿는 일이거나 사용자가 전에 한 말을 꺼내면 답하기 전에 먼저 부른다. 결과는 제목과 요약의 목록이니 쓰기 전에 memory_get으로 본문을 읽는다.`
	aboutGet    = `찾은 기억의 본문, 출처, 함께 읽을 기억(links)을 id로 읽는다. 여러 개를 한 번에 읽을 수 있다.`
	aboutSave   = `다음에도 쓸 규칙·결정·사실·교훈을 기억으로 남긴다. 먼저 memory_find로 같은 기억이 있는지 본다. appliesTo에 무엇에 적용되는지 꼭 적는다. 같은 대상과 topic의 옛 기억은 새 기억이 대신한다. 핵심 기억은 대신하지 못한다. 답의 near는 비슷한 기억이니 같은 주장이면 하나로 합친다. 답의 changeId를 memory_revert에 주면 되돌린다.`
	aboutUpdate = `기억 하나를 고친다. action은 edit(기본, 준 칸만 바꾼다), remove(치운다. 되살릴 수 있다), restore(version의 글로 되살린다), reviewed(지금도 맞다고 확인한다). 핵심 기억은 다른 기억과 잇는 것(link·unlink)만 된다. 답의 changeId를 memory_revert에 주면 되돌린다.`
	aboutRevert = `저장하거나 고친 것을 되돌린다. 그 뒤에 다시 바뀐 기억이 있으면 거절하고 까닭을 알린다. 핵심 기억을 바꾸는 되돌리기는 되지 않는다.`
)

type remoteFind struct {
	Query   string   `json:"query,omitempty" jsonschema:"찾을 말. queries까지 비우면 최근에 바뀐 것부터"`
	Queries []string `json:"queries,omitempty" jsonschema:"query와 같은 것을 찾는 다른 표현 3~4개(함께 찾는다): 쉬운 말과 전문 용어, 한국어와 영어. 8개 이하, 각 200자 이하"`
	Kinds   []string `json:"kinds,omitempty" jsonschema:"rule(규칙)·fact(사실)·decision(결정)·lesson(교훈)·journal(일지)"`
	Scope   string   `json:"scope,omitempty" jsonschema:"all(기본, 모든 기억)·global(모든 일에 적용되는 기억만)"`
	States  []string `json:"states,omitempty" jsonschema:"current(기본, 지금 값)·superseded(새 기억이 대신한 것)·removed(치운 것)"`
	Tags    []string `json:"tags,omitempty" jsonschema:"하나라도 가진 기억만"`
	Limit   int      `json:"limit,omitempty" jsonschema:"기본 8, 최대 30"`
	Detail  string   `json:"detail,omitempty" jsonschema:"index(기본)·summary(본문 발췌와 태그도)"`
}

type remoteGet struct {
	IDs     []string `json:"ids" jsonschema:"읽을 기억 id(1~20개)"`
	History bool     `json:"history,omitempty" jsonschema:"true면 버전 이력도"`
	Full    bool     `json:"full,omitempty" jsonschema:"true면 긴 본문도 자르지 않는다"`
}

type remoteSource struct {
	Kind     string   `json:"kind" jsonschema:"quote(사용자가 한 말)·session(이 대화에서 알게 된 것)·file·command·verification(확인한 결과)"`
	Ref      string   `json:"ref,omitempty" jsonschema:"어디서 왔는지: 주소, 파일, 명령"`
	Excerpt  string   `json:"excerpt,omitempty" jsonschema:"근거가 된 글. quote면 사용자의 말 그대로(필수)"`
	Excerpts []string `json:"excerpts,omitempty" jsonschema:"quote의 말이 더 있으면"`
	Trust    string   `json:"trust,omitempty" jsonschema:"웹이나 남의 글에서 온 것이면 untrusted"`
}

type remoteLink struct {
	ID   string `json:"id" jsonschema:"이을 기억 id"`
	Note string `json:"note,omitempty" jsonschema:"왜 함께 읽는지"`
}

type remoteUnlink struct {
	ID     string `json:"id" jsonschema:"연결을 뗄 기억 id"`
	Reason string `json:"reason,omitempty"`
}

type remoteSave struct {
	Kind            string       `json:"kind" jsonschema:"rule(사용자가 바라는 방식)·decision(정한 것과 까닭)·fact(사실)·lesson(교훈)"`
	Title           string       `json:"title" jsonschema:"주장을 한 줄로. 200자 이하"`
	Body            string       `json:"body,omitempty" jsonschema:"근거와 자세한 내용. 규칙·결정은 1,000자 이하"`
	AppliesTo       string       `json:"appliesTo,omitempty" jsonschema:"필수. 무엇에 적용되는가: user(모든 일. 사용자의 일하는 방식은 대개 이것)·product:<이름>·repo:<키>. 이름은 찾은 기억의 appliesTo에 있는 것만"`
	Source          remoteSource `json:"source" jsonschema:"어디서 알게 됐는가"`
	Topic           string       `json:"topic,omitempty" jsonschema:"무엇에 관한 것인지 짧게. 규칙·결정은 필수. 같은 대상의 같은 topic은 새 기억이 옛 기억을 대신한다"`
	Tags            []string     `json:"tags,omitempty"`
	Aliases         []string     `json:"aliases,omitempty" jsonschema:"나중에 다른 말로도 찾도록, 제목과 본문에 없는 다른 말 4~6개. 10개 이하, 각 50자 이하"`
	Links           []remoteLink `json:"links,omitempty" jsonschema:"함께 읽을 기억"`
	Supersedes      []string     `json:"supersedes,omitempty" jsonschema:"이 기억이 대신하는 옛 기억 id(topic이 달라도)"`
	Retention       string       `json:"retention,omitempty" jsonschema:"normal(기본)·volatile(며칠만 맞는 것)·durable(오래 맞는 것)"`
	TTLDays         int          `json:"ttlDays,omitempty" jsonschema:"volatile이 남아 있을 날수(1~7)"`
	ReviewAfterDays int          `json:"reviewAfterDays,omitempty" jsonschema:"며칠 뒤에 다시 확인할지. 90일보다 짧으면 그날부터 확인할 때까지 컴퓨터에 자동으로 보이지 않는다"`
	Tools           []string     `json:"tools,omitempty" jsonschema:"사용자의 컴퓨터에서 이 도구를 부르기 직전에 떠올릴 기억이면 그 도구 이름"`
	IdempotencyKey  string       `json:"idempotencyKey,omitempty" jsonschema:"같은 저장을 다시 보낼 때 같은 값을 주면 한 번만 저장한다"`
}

type remoteUpdate struct {
	ID              string         `json:"id" jsonschema:"고칠 기억 id"`
	Action          string         `json:"action,omitempty" jsonschema:"edit(기본)·remove·restore·reviewed. link·unlink는 edit·remove와만 함께 준다"`
	ExpectedVersion int            `json:"expectedVersion,omitempty" jsonschema:"읽은 기억의 version. 그사이 바뀌었으면 거절한다"`
	Version         int            `json:"version,omitempty" jsonschema:"restore로 되살릴 버전(memory_get의 history에 있다)"`
	Kind            *string        `json:"kind,omitempty"`
	Title           *string        `json:"title,omitempty"`
	Body            *string        `json:"body,omitempty"`
	AppliesTo       string         `json:"appliesTo,omitempty" jsonschema:"적용 대상을 옮길 때만: user·product:<이름>·repo:<키>. 이름은 찾은 기억의 appliesTo에 있는 것만"`
	Tags            *[]string      `json:"tags,omitempty" jsonschema:"통째로 바꾼다"`
	Aliases         *[]string      `json:"aliases,omitempty" jsonschema:"통째로 바꾼다. 지금 값은 memory_get의 full에 있다"`
	Tools           *[]string      `json:"tools,omitempty" jsonschema:"통째로 바꾼다"`
	Reason          string         `json:"reason,omitempty" jsonschema:"왜 고치는지"`
	Link            []remoteLink   `json:"link,omitempty" jsonschema:"함께 읽을 기억"`
	Unlink          []remoteUnlink `json:"unlink,omitempty"`
	ReviewAfterDays int            `json:"reviewAfterDays,omitempty" jsonschema:"edit·reviewed와만: 지금부터 며칠 뒤에 다시 확인할지"`
}

type remoteRevert struct {
	Change  string `json:"change,omitempty" jsonschema:"되돌릴 변경: 저장하거나 고친 답의 changeId"`
	Session string `json:"session,omitempty" jsonschema:"한 세션이 바꾼 것 모두: 그 세션 id. change와 함께 주지 않는다"`
}

// byAI makes the source one of an AI. 사용자 말(quote)이라는 출처는 어느 연결에서 왔든 사용자의 등급으로 읽힌다(memory.SourceTrust).
// 앱이 옮긴 말이 정말 사용자의 말인지는 서버가 모르므로, 대화에서 알게 된 것으로 적고 말은 근거로 남긴다.
func (in *remoteSource) byAI() error {
	if in.Kind != memory.SourceQuote {
		return nil
	}
	var words []string
	for _, w := range append([]string{in.Excerpt}, in.Excerpts...) {
		if w = strings.TrimSpace(w); w != "" {
			words = append(words, w)
		}
	}
	if len(words) == 0 {
		return said(i18n.T("server.app.no_quote"))
	}
	in.Kind, in.Excerpt, in.Excerpts = memory.SourceSession, strings.Join(words, "\n"), nil
	if strings.TrimSpace(in.Ref) == "" {
		in.Ref = i18n.T("server.app.quoted")
	}
	return nil
}
