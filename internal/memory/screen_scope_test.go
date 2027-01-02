package memory

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 적용 대상(저장소, 제품, 폴더)도 기억과 함께 남고 보인다: 글에서 거절하는 비밀 값은 거기서도 거절한다.

const fakeKey = "sk-abcdefghijklmnop1234"

func isSecretRefusal(err error) bool {
	var rej *RejectError
	return errors.As(err, &rej) && rej.Reason == RejectSecret
}

var secretPlaces = map[string]struct{ scope, project string }{
	"저장소 주소의 토큰":     {"project:github.com/me/ghp_" + strings.Repeat("a1", 18), ""},
	"폴더의 키":          {"project:/home/me/work/" + fakeKey, ""},
	"마디가 나뉜 키":       {"project:/home/me/work/sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEF", ""},
	"제품 이름의 키":       {"product:" + fakeKey, ""},
	"숫자가 하나뿐인 키":     {"project:/home/me/work/sk-InventoryServic3Client", ""},
	"product:?의 폴더":  {"product:?", "/home/me/work/" + fakeKey},
	"주소의 password=값": {"project:example.com/r?password=hunter2", ""},
}

func TestScope_비밀_값이_든_적용_대상은_저장과_고침에서_거절된다(t *testing.T) {
	s, _ := newTestStore(t)
	m, err := s.Save(fact("기억", "본문", ""))
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range secretPlaces {
		in := fact("다른 기억", "본문", "")
		in.Scope, in.Project = p.scope, p.project
		if _, err := Screen(&in, s.Now()); !isSecretRefusal(err) {
			t.Errorf("%s 저장의 입구 검사: %v", name, err)
		}
		if _, err := s.Save(in); !isSecretRefusal(err) {
			t.Errorf("%s 저장: %v", name, err)
		}
		if _, err := s.Update(UpdateInput{ID: m.ID, Scope: &p.scope, Project: &p.project}); !isSecretRefusal(err) {
			t.Errorf("%s 고침: %v", name, err)
		}
	}
	if n, _ := s.Count(); n != 1 {
		t.Errorf("기억 %d개", n)
	}
	if got, _ := s.Get(m.ID); got.Version != m.Version || got.Scope != m.Scope {
		t.Errorf("버전 %d, 적용 대상 %s", got.Version, got.Scope)
	}
}

// 서버에서 갈라진 고침도 같다: 쓴 컴퓨터가 검사하지 않았어도 거기서 막힌다.
func TestScope_갈라진_늦은_고침의_적용_대상도_검사한다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "본문", ""))
	seen := seenNow(t, s)
	scope := "project:/home/me/work/" + fakeKey
	to := seen[oldID].Content
	to.Scope = scope
	c.t = c.t.Add(time.Hour)
	doing(t, s, bodyEdit(oldID, "남의 글"))
	l := &Late{Op: "l-3333000000d1", Seen: seen, Mine: map[string]Content{oldID: to}, Made: c.t.UnixMilli()}
	if err := asLate(s, l, c.t, c.t, updateBy(UpdateInput{ID: oldID, Scope: &scope})); !isSecretRefusal(err) {
		t.Errorf("%q %v", l.Outcome, err)
	}
	if m := getNow(t, s, oldID); m.Scope == scope {
		t.Error("비밀 값이 남았다")
	}
}

// 낱말로 봐 주는 것은 적용 대상뿐이다. 글에서는 숫자가 없어도 키의 모양이면 거절한다.
func TestScreenEntry_글에서는_숫자가_없는_키도_거절한다(t *testing.T) {
	if err := ScreenEntry([]string{"sk-InventoryManagementServiceClient"}, nil); !isSecretRefusal(err) {
		t.Errorf("%v", err)
	}
}

func TestScope_보통의_저장소와_제품과_긴_폴더는_거절되지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	for i, p := range []struct{ scope, project string }{
		{ScopeGlobal, ""},
		{"project:github.com/some-organization/some-long-repository-name.with.dots", "github.com/some-organization/some-long-repository-name.with.dots"},
		{"project:git.example.com:8443/team/sub-team/secret-manager", ""},
		{"project:/home/me/work/app/.claude/worktrees/agent-aef5efa0b689f85e2", ""},
		{"project:/private/tmp/claude-501/-home-me--work-app/1800acc6-9d58-4985-b89a-73b4aff67f48/scratchpad", ""},
		{"project:/var/folders/nj/s9ymx3_s19x4xtlt4m67hyb80000gn/T/build.da39a3ee5e6b4b0d3255bfef95601890afd80709", ""},
		{"product:?", "/home/me/.cache/go-build/e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855-d"},
		{"product:password-manager", ""},
		{"product:api-key-rotation", ""},
		// sk-로 시작하는 이름도 낱말로 되어 있으면 키가 아니다
		{"project:github.com/some-organization/sk-learn-contrib-extensions", ""},
		{"project:/home/me/work/app/.claude/worktrees/sk-refactor-authentication-flow", ""},
		{"project:/home/me/work/app/.claude/worktrees/sk-agent-aef5efa0b689f85e2", ""},
		{"project:/home/me/work/sk-internationalization", ""},
		{"project:/home/me/work/sk-InventoryService", ""},
		{"product:?", "/home/me/work/sk-InventoryManagementServiceClient/src"},
		{"project:/home/me/work/risk-assessment-for-2026-q4/task-0123456789abcdef0123", ""},
	} {
		in := fact(fmt.Sprintf("기억 %d", i), "본문", "")
		in.Scope, in.Project = p.scope, p.project
		if _, err := Screen(&in, s.Now()); err != nil {
			t.Errorf("%s %s 입구 검사: %v", p.scope, p.project, err)
		}
		m, err := s.Save(in)
		if err != nil {
			t.Errorf("%s %s 저장: %v", p.scope, p.project, err)
			continue
		}
		global, none := ScopeGlobal, ""
		if _, err := s.Update(UpdateInput{ID: m.ID, Scope: &global, Project: &none}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Update(UpdateInput{ID: m.ID, Scope: &p.scope, Project: &p.project}); err != nil {
			t.Errorf("%s %s 고침: %v", p.scope, p.project, err)
		}
	}
}
