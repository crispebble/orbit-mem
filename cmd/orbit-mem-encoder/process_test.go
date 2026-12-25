//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
	"golang.org/x/sys/unix"
)

const childEnv = "ORBIT_MEM_ENCODER_TEST_CHILD"

// TestMain lets a test start this binary as the encoder: main changes its process.
func TestMain(m *testing.M) {
	switch os.Getenv(childEnv) {
	case "main":
		main()
	case "process":
		lowerPriority()
		out, err := takeStdout()
		if err != nil {
			panic(err)
		}
		unix.Write(1, []byte("라이브러리의 글\n"))
		p, err := unix.Getpriority(unix.PRIO_PROCESS, 0)
		fmt.Fprintln(out, p, err)
	default:
		os.Exit(m.Run())
	}
}

func child(t *testing.T, mode, in string, args ...string) (out, errOut string, code int) {
	t.Helper()
	testtier.Heavy(t, "starts itself as the encoder")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var o, e strings.Builder
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), childEnv+"="+mode)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(in), &o, &e
	if err := cmd.Run(); cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return o.String(), e.String(), cmd.ProcessState.ExitCode()
}

func TestProcess_우선순위를_낮추고_다른_출력을_표준_오류로_돌린다(t *testing.T) {
	testtier.Heavy(t, "starts itself as the encoder")
	out, errOut, code := child(t, "process", "")
	// Linux의 시스템 호출은 20에서 뺀 값을 준다. 10이면 어느 쪽이든 10이다.
	if out != "10 <nil>\n" || errOut != "라이브러리의 글\n" || code != 0 {
		t.Errorf("표준 출력 %q, 표준 오류 %q, 종료 코드 %d", out, errOut, code)
	}
}

func TestMain_모델_파일이_없으면_까닭을_말하고_1로_끝난다(t *testing.T) {
	testtier.Heavy(t, "starts itself as the encoder")
	dir := testPack(t)
	if err := os.Remove(dir + "/body.onnx"); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := child(t, "main", `{"id":1,"text":"a"}`+"\n", "--pack", dir)
	if code != 1 || out != "" || !strings.HasPrefix(errOut, "orbit-mem-encoder: ") || !strings.Contains(errOut, "body.onnx") {
		t.Errorf("표준 출력 %q, 표준 오류 %q, 종료 코드 %d", out, errOut, code)
	}
}
