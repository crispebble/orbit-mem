package host_test

import (
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
)

// dbBytes are the bytes of the env's DB files (the DB and its write-ahead log).
func dbBytes(t *testing.T, e *env) []byte {
	t.Helper()
	var all []byte
	for _, p := range []string{e.db, e.db + "-wal"} {
		b, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		all = append(all, b...)
	}
	return all
}

// M1: 정리 에이전트에게 맡기는 Agent 호출의 도구 직전 주입(tool-context)은 위임 글을 저장하지 않는다: 그 글에는 잠금 표 원문이 든다.
// 같은 글을 다른 종류에게 맡기면 저장된다(이 시험이 DB 바이트를 제대로 보는지의 대조).
func TestToolContext_정리_에이전트의_위임_글은_DB에_남기지_않는다(t *testing.T) {
	for _, kind := range []string{host.CleanupAgentKind, "Orbit-Mem:Cleanup"} {
		e := newEnv(t)
		tk := ticket(t, e)
		a := e.adapter("s-1")
		a.recall(host.OpToolContext, map[string]any{"tool": "Agent", "task": "잠금 표: " + tk, "agentKind": kind, "toolInput": "잠금 표: " + tk})
		e.svc.Wait()
		if bytes.Contains(dbBytes(t, e), []byte(tk)) {
			t.Fatalf("%s: the ticket is in the DB", kind)
		}
	}
	e := newEnv(t)
	tk := ticket(t, e)
	e.adapter("s-1").recall(host.OpToolContext, map[string]any{"tool": "Agent", "task": "잠금 표: " + tk, "agentKind": "general-purpose"})
	e.svc.Wait()
	if !bytes.Contains(dbBytes(t, e), []byte(tk)) {
		t.Fatal("control: another kind's task was not kept (the check does not see the DB)")
	}
}

// 표 후보가 없으면 DB를 열지 않는다: DB가 없어도 오류 없이 허용하지 않음이다.
func TestGate_표_후보가_없으면_DB를_열지_않는다(t *testing.T) {
	e := newEnv(t)
	for _, task := range []string{"", "기억을 정리해 주세요", "잠금 표: LK-7bf9cbf8c46c"} {
		if ok, err := gate(t, e.adapter("s-1"), host.CleanupAgentKind, task); err != nil || ok {
			t.Fatalf("%q: %v %v", task, ok, err)
		}
	}
	if _, err := os.Stat(e.db); err == nil {
		t.Fatal("a DB was made")
	}
}

// 후보는 앞에서부터 4개만 조회한다: 다섯째에 둔 살아 있는 표로는 허용하지 않는다(넷째면 허용한다).
func TestGate_표_후보는_넷까지만_본다(t *testing.T) {
	e := newEnv(t)
	tk := ticket(t, e)
	var decoys []string
	for i := range 4 {
		decoys = append(decoys, base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{byte(i + 1)}, 32)))
	}
	a := e.adapter("s-1")
	if ok, err := gate(t, a, host.CleanupAgentKind, strings.Join(decoys[:3], " ")+" "+tk); err != nil || !ok {
		t.Fatalf("fourth: %v %v", ok, err)
	}
	if ok, err := gate(t, a, host.CleanupAgentKind, strings.Join(decoys, " ")+" "+tk); err != nil || ok {
		t.Fatalf("fifth: %v %v", ok, err)
	}
}
