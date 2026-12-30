package place

import "testing"

func TestDeviceKey_기기의_폴더_키를_만들고_읽는다(t *testing.T) {
	for _, c := range []struct{ id, folder, key string }{
		{"", "/home/ha/app", "/home/ha/app"},
		{"dev-1", "/home/ha/app", "@dev-1/home/ha/app"},
		{"dev-1", "C:/src/app", "@dev-1/C:/src/app"},
	} {
		if got := DeviceKey(c.id, c.folder); got != c.key {
			t.Errorf("DeviceKey(%q, %q) = %q", c.id, c.folder, got)
		}
		if id, folder := splitDevice(c.key); id != c.id || folder != c.folder {
			t.Errorf("splitDevice(%q) = %q, %q", c.key, id, folder)
		}
	}
	for _, key := range []string{"github.com/acme/app", "@", "@dev-1", "@/x"} { // 기기의 폴더 키가 아니다
		if id, rest := splitDevice(key); id != "" || rest != key {
			t.Errorf("splitDevice(%q) = %q, %q", key, id, rest)
		}
	}
}

// 폴더 키는 그 기기의 그 폴더와 아래에서만 보인다. 기기가 없는 키(로컬)와 기기의 키도 서로 섞이지 않는다.
func TestSees_폴더_키는_같은_기기에서만_보인다(t *testing.T) {
	at := func(id string) Place {
		return In(Folder{Scope: "project:" + DeviceKey(id, "/home/ha/app/web"), Dir: "/home/ha/app/web", Machine: Machine{Home: "/home/ha", ID: id}}, nil)
	}
	ids := []string{"", "dev-1", "dev-2"}
	for _, session := range ids {
		for _, saved := range ids {
			key := DeviceKey(saved, "/home/ha/app")
			if got := at(session).Sees("project:"+key, ""); got != (session == saved) {
				t.Errorf("%q의 세션에서 %q의 폴더: %v", session, saved, got)
			}
			if got := at(session).Sees(ScopeUnknown, key); got != (session == saved) {
				t.Errorf("%q의 세션에서 %q의 product:?: %v", session, saved, got)
			}
		}
	}
	if at("dev-1").Sees("project:github.com/acme/app", "") {
		t.Error("다른 저장소가 보인다")
	}
}

// 제품 지도의 폴더 줄은 그 지도의 컴퓨터의 폴더에만 맞는다.
func TestIn_제품_지도의_폴더_줄은_다른_기기의_폴더에_맞지_않는다(t *testing.T) {
	m := Map{"acme": {Match: []string{"/home/ha/app"}}}
	for scope, want := range map[string]string{"project:/home/ha/app": "acme", "project:@dev-1/home/ha/app": ""} {
		if got := ResolveIn(scope, m, "/home/ha").Product(); got != want {
			t.Errorf("%s: %q", scope, got)
		}
	}
}
