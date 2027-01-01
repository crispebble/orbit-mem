package place

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/project"
)

func TestIsRemote_원격에서_만든_키는_모두_받는다(t *testing.T) {
	for _, u := range []string{
		"git@github.com:me/app.git", "https://github.com/me/app.git", "https://user:word@git.example.com:8443/team/sub/app/", "ssh://git@host-1:2222/me/app",
		"myserver:project.git", "git@myserver:project", "my_server:team/app", "git@myserver:/srv/git/app.git", "myserver:/srv/git/app.git", "myserver:~/app",
		"ssh://git@[2001:db8::1]:22/me/app.git", "https://git.example.com/me/앱", "git@github.com:me/.github.git", "git@github.com:me/a..b",
	} {
		if key := project.NormalizeRemote(u); !IsRemote(key) {
			t.Errorf("%s의 키 %q를 받지 않는다", u, key)
		}
	}
}

func TestIsRemote_원격의_꼴이_아닌_키는_받지_않는다(t *testing.T) {
	for _, key := range []string{
		"", "이름만", "github.com", "github.com/", "myserver:", "Users/someone/work/app", "GitHub.com/me/app", "../someone/app", "./app", "..", "~/app", "/srv/app", "c:/src/app",
		"github.com/../app", "github.com/me/..", "myserver:..", "myserver:./app", "file:///home/someone/app", "https://github.com/me/app", "git@github.com:me/app", "@d-1/home/me/app",
		"github.com/me/an app", "github.com/me\napp", "-o/app", ".hidden/app", "회사/인수/이야기",
	} {
		if IsRemote(key) {
			t.Errorf("%q를 받았다", key)
		}
	}
}
