package server

import (
	"errors"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 컴퓨터가 거르지 않고 보내도 서버가 거른다: 적용 대상도 저장이 보는 칸이다.
func TestScreenImport_적용_대상의_비밀값을_받지_않는다(t *testing.T) {
	m := memory.Memory{Title: "사실", Body: "글", Scope: "product:shop"}
	if err := screenImport(m); err != nil {
		t.Errorf("보통의 적용 대상: %v", err)
	}
	m.Scope = "product:ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	if err := screenImport(m); !errors.Is(err, memory.ErrRejected) {
		t.Errorf("비밀값이 든 적용 대상: %v", err)
	}
}
