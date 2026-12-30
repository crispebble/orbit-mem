package place

import "testing"

// 장소는 폴더를 가진 컴퓨터의 규칙으로 정한다: 이 프로세스가 도는 컴퓨터의 홈과 대소문자 규칙이 섞이지 않는다.
func TestIn_폴더의_컴퓨터가_가진_대소문자_규칙과_홈을_쓴다(t *testing.T) {
	in := func(home string, foldCase bool) Place {
		return In(Folder{Scope: "project:/Users/Ha/Work/App", Dir: "/Users/Ha/Work/App/web", Machine: Machine{Home: home, FoldCase: foldCase}},
			Map{"app": {Match: []string{"/users/ha/work/app"}}})
	}
	if mac := in("/Users/Ha", true); mac.Product() != "app" || !mac.Sees("project:/users/ha/work", "") {
		t.Errorf("대소문자를 가리지 않는 컴퓨터: 제품 %q, 상위 폴더 %v", mac.Product(), mac.Sees("project:/users/ha/work", ""))
	}
	linux := in("/Users/Ha", false)
	if linux.Product() != "" || linux.Sees("project:/users/ha/work", "") || !linux.Sees("project:/Users/Ha/Work", "") {
		t.Errorf("대소문자를 가리는 컴퓨터: %+v", linux)
	}
	// 홈 자체는 상위로 치지 않는다. 홈이 다른 컴퓨터에서는 같은 경로가 상위 폴더다.
	if linux.Sees("project:/Users/Ha", "") || !in("/home/other", false).Sees("project:/Users/Ha", "") {
		t.Error("홈은 폴더를 가진 컴퓨터의 것이어야 한다")
	}
}

func TestIn_세션_폴더가_없으면_폴더_범위의_폴더다(t *testing.T) {
	if p := In(Folder{Scope: "project:/w/app"}, nil); p.Dir != "/w/app" {
		t.Errorf("폴더 범위: %q", p.Dir)
	}
	if p := In(Folder{Scope: "project:github.com/a/b"}, nil); p.Dir != "" {
		t.Errorf("원격 범위: %q", p.Dir)
	}
}
