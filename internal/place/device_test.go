package place

import "testing"

func TestToDevice_폴더만_기기의_것이_되고_되돌아온다(t *testing.T) {
	for _, c := range []struct{ scope, label, there, thereLabel string }{
		{"global", "", "global", ""},
		{"product:shop", "", "product:shop", ""},
		{"project:github.com/acme/shop", "github.com/acme/shop", "project:github.com/acme/shop", "github.com/acme/shop"},
		{"project:/home/me/app", "/home/me/app", "project:@d-1/home/me/app", "@d-1/home/me/app"},
		{"project:C:/src/app", "C:/src/app", "project:@d-1/C:/src/app", "@d-1/C:/src/app"},
		{ScopeUnknown, "/home/me/app", ScopeUnknown, "@d-1/home/me/app"},
	} {
		scope, label := ToDevice(c.scope, c.label, "d-1")
		if scope != c.there || label != c.thereLabel {
			t.Errorf("%s: %s %s", c.scope, scope, label)
		}
		if s, l, ok := FromDevice(scope, label, "d-1"); !ok || s != c.scope || l != c.label {
			t.Errorf("%s: 되돌아온 것 %s %s %v", c.scope, s, l, ok)
		}
		if _, _, ok := FromDevice(scope, label, "d-2"); ok == IsFolder(c.label) {
			t.Errorf("%s: 다른 기기에서 %v", c.scope, ok)
		}
	}
}
