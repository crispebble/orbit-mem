package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestMetrics_설정은_기본_꺼짐이고_config_set으로_켠다(t *testing.T) {
	home(t)
	seed(t)
	out, _, code := run(t, "", "config", "show")
	if code != 0 || !strings.Contains(out, `"metrics": false`) {
		t.Fatalf("show %d %s", code, out)
	}
	out, _, code = run(t, "", "stats")
	if code != 0 || !strings.Contains(out, "orbit-mem config set metrics true") {
		t.Fatalf("stats %d %s", code, out)
	}
	if _, errs, code := run(t, "", "config", "set", "metrics", "maybe"); code == 0 {
		t.Fatalf("bool이 아닌 값: %s", errs)
	}
	if _, errs, code := run(t, "", "config", "set", "metrics", "true"); code != 0 {
		t.Fatal(errs)
	}
	s := seed(t)
	if !s.MetricsEnabled() {
		t.Fatal("켠 설정이 저장소에 이어지지 않았다")
	}
	out, _, code = run(t, "", "stats", "--json")
	var rep struct {
		Tracking struct {
			Enabled bool `json:"enabled"`
		} `json:"tracking"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil || !rep.Tracking.Enabled {
		t.Fatalf("stats --json %d %s", code, out)
	}
	_, errs, _ := run(t, "", "config", "set", "nope", "1")
	if !strings.Contains(errs, "metrics") {
		t.Fatalf("모르는 키 안내에 metrics가 없다: %s", errs)
	}
}

func TestMetrics_읽기_다리_다시_훑기는_새로_생긴_수를_남긴다(t *testing.T) {
	h := home(t)
	dir := filepath.Join(h, "no-claude", "projects", "-x", "memory")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("# 제목표지\n본문표지\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := seed(t)
	bridge := func() []memory.Event {
		if _, errs, code := run(t, "", "tidy", "bridge"); code != 0 {
			t.Fatal(errs)
		}
		evs, err := s.Events(memory.EventFilter{FromDay: "2000-01-01", ToDay: "2999-12-31", KindPrefix: memory.EventMetricBridge})
		if err != nil {
			t.Fatal(err)
		}
		return evs
	}
	if evs := bridge(); len(evs) != 0 {
		t.Fatalf("꺼져 있는데 %v", evs)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.md"), []byte("# 둘째\n내용\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, errs, code := run(t, "", "config", "set", "metrics", "true"); code != 0 {
		t.Fatal(errs)
	}
	evs := bridge()
	if len(evs) != 1 || string(evs[0].Data) != `{"changed":0,"new":1}` {
		t.Fatalf("events %+v", evs)
	}
}

func TestMetrics_켤_때와_끌_때를_남긴다(t *testing.T) {
	home(t)
	s := seed(t)
	set := func(v string) {
		if _, errs, code := run(t, "", "config", "set", "metrics", v); code != 0 {
			t.Fatal(errs)
		}
	}
	set("true")
	set("true")
	if ps := s.MetricPeriods(); len(ps) != 1 || ps[0].To != 0 {
		t.Fatalf("on: %+v", ps)
	}
	set("false")
	if ps := s.MetricPeriods(); len(ps) != 1 || ps[0].To == 0 {
		t.Fatalf("off: %+v", ps)
	}
	evs, err := s.Events(memory.EventFilter{FromDay: "2000-01-01", ToDay: "2999-12-31"})
	if err != nil || len(evs) != 0 {
		t.Fatalf("설정만으로는 사건을 쓰지 않는다: %v %v", evs, err)
	}
}

// config.json을 손으로 끄면 켜진 구간이 열린 채 남는다. stats와 하루 정리가 닫아야 다시 켰을 때 꺼 둔
// 동안의 쓰기가 세어지지 않는다.
func TestMetrics_손으로_끈_설정은_stats와_tidy가_구간을_닫는다(t *testing.T) {
	for _, cmd := range []string{"stats", "tidy"} {
		t.Run(cmd, func(t *testing.T) {
			h := home(t)
			s := seed(t)
			if _, errs, code := run(t, "", "config", "set", "metrics", "true"); code != 0 {
				t.Fatal(errs)
			}
			path := filepath.Join(h, "config.json")
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			off := strings.Replace(string(b), `"metrics": true`, `"metrics": false`, 1)
			if off == string(b) {
				t.Fatalf("metrics가 없다: %s", b)
			}
			if err := os.WriteFile(path, []byte(off), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, errs, code := run(t, "", cmd); code != 0 {
				t.Fatal(errs)
			}
			if ps := s.MetricPeriods(); len(ps) != 1 || ps[0].To == 0 {
				t.Fatalf("periods %+v", ps)
			}
			evs, err := s.Events(memory.EventFilter{FromDay: "2000-01-01", ToDay: "2999-12-31", KindPrefix: memory.EventMetricPrefix})
			if err != nil || len(evs) != 0 {
				t.Fatalf("지표 사건 %v %v", evs, err)
			}
		})
	}
}

// 설정을 읽지 못하는 것은 끈 것이 아니다. stats는 그때 켜진 구간을 닫지 않는다.
func TestMetrics_읽지_못하는_설정은_stats가_구간을_닫지_않는다(t *testing.T) {
	for name, broken := range map[string]string{"깨진 JSON": `{"metrics": tru`, "검증에 걸린 값": `{"metrics": true, "saveNearMin": 9}`} {
		t.Run(name, func(t *testing.T) {
			h := home(t)
			s := seed(t)
			if _, errs, code := run(t, "", "config", "set", "metrics", "true"); code != 0 {
				t.Fatal(errs)
			}
			if err := os.WriteFile(filepath.Join(h, "config.json"), []byte(broken), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadConfig(); err == nil {
				t.Fatal("읽히는 설정이다")
			}
			run(t, "", "stats")
			if ps := s.MetricPeriods(); len(ps) != 1 || ps[0].To != 0 {
				t.Fatalf("periods %+v", ps)
			}
		})
	}
}
