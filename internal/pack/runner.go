package pack

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/crispebble/orbit-mem/internal/pack/manifest"
)

// 실행기 규약 1판(계획 「고정한 규약」): 줄마다 JSON 하나다. 실행기가 준비되면 {"protocol":1,"ready":true}를 한 번 쓰고, 그 뒤
// {"id":1,"text":"…"}마다 {"id":1,"vector":"<base64>"}나 {"id":1,"error":"…"}로 답한다. 표준 입력이 닫히면 끝난다: 이 프로세스가
// 강제로 끝나도 파이프가 닫히므로 실행기가 혼자 남지 않는다.

// limits are how long the encoder may take: to get ready, for one text, and to end once its input is closed.
type limits struct{ ready, text, exit time.Duration }

// encoderLimits is a variable so that tests need not wait this long.
var encoderLimits = limits{ready: time.Minute, text: time.Minute, exit: 5 * time.Second}

const (
	// maxVector is the length of the longest vector: 512 words of 3 bytes.
	maxVector = 1536
	// maxLine is the longest line read from the encoder. The longest vector takes 2,048 characters.
	maxLine = 64 << 10
	// keptOutput is how much of the encoder's standard error is kept.
	keptOutput = 4 << 10
)

// runner is the Encoder that is a process of its own.
type runner struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    io.ReadCloser
	lines  *bufio.Reader
	said   firstBytes // standard error; read it only after wait
	limits limits
	last   int64 // id of the last text
	broken error // why the encoder is of no use any more

	waited  sync.Once
	waitErr error
}

// StartEncoder starts the encoder of the pack in dir and waits until it is ready, a minute at most. The process
// ends with Close, when ctx ends during a call, or when this process ends. The caller must have checked that dir
// holds the pack it wants to run.
func StartEncoder(ctx context.Context, dir string) (Encoder, error) {
	dir, err := filepath.Abs(dir) // 실행기는 이 폴더를 작업 폴더로 돌아, 상대경로면 어긋난다
	if err != nil {
		return nil, err
	}
	name := manifest.EncoderFile
	if runtime.GOOS == "windows" {
		name = manifest.EncoderFileWindows
	}
	r := &runner{limits: encoderLimits, said: firstBytes{left: keptOutput}}
	r.cmd = exec.Command(filepath.Join(dir, name), "--pack", dir)
	r.cmd.Dir = dir // 훅이 시작된 폴더를 붙들지 않는다
	r.cmd.Stderr = &r.said
	r.cmd.SysProcAttr = noWindow()
	// 실행기가 띄운 것이 표준 오류를 쥐고 있어도 Wait가 끝나게 한다.
	r.cmd.WaitDelay = r.limits.exit
	if r.in, err = r.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	if r.out, err = r.cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	if err := r.cmd.Start(); err != nil {
		return nil, &encoderError{reason: "the encoder cannot be started", words: err.Error()}
	}
	r.lines = bufio.NewReaderSize(r.out, maxLine)
	err = r.within(ctx, r.limits.ready, "the encoder was not ready in time", func() error {
		line, err := r.line()
		if err != nil {
			return err
		}
		var hello struct {
			Protocol int
			Ready    bool
		}
		if json.Unmarshal(line, &hello) != nil || !hello.Ready {
			return errors.New("the encoder wrote something else before it was ready")
		}
		if hello.Protocol != manifest.Protocol {
			return fmt.Errorf("the encoder speaks protocol %d, not %d", hello.Protocol, manifest.Protocol)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

func (r *runner) Encode(ctx context.Context, text string) ([]byte, error) {
	if r.broken != nil {
		return nil, r.broken
	}
	r.last++
	req, err := json.Marshal(struct {
		ID   int64  `json:"id"`
		Text string `json:"text"`
	}{r.last, text})
	if err != nil {
		return nil, errors.New("pack: the text cannot be sent")
	}
	var answer struct {
		ID     int64
		Vector *string
		Error  *string
	}
	err = r.within(ctx, r.limits.text, "the encoder took too long for a text", func() error {
		if _, err := r.in.Write(append(req, '\n')); err != nil {
			return errEnded
		}
		line, err := r.line()
		if err != nil {
			return err
		}
		if json.Unmarshal(line, &answer) != nil || (answer.Vector == nil) == (answer.Error == nil) {
			return errors.New("the encoder gave an answer that is not in the protocol")
		}
		if answer.ID != r.last {
			return errors.New("the encoder answered for another text")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if answer.Error != nil {
		return nil, &encoderError{reason: "the encoder could not encode the text", words: *answer.Error, refused: true}
	}
	v, err := base64.StdEncoding.Strict().DecodeString(*answer.Vector)
	if err != nil || len(v) > maxVector || len(v)%3 != 0 {
		return nil, r.fail(errors.New("the encoder gave a vector that is not in the protocol"))
	}
	return append([]byte{}, v...), nil
}

// Close closes the input of the encoder, which ends it, and kills it when it does not end in time.
func (r *runner) Close() error {
	if r.broken == nil {
		r.broken = errors.New("pack: the encoder is closed")
	}
	r.in.Close()
	return r.wait(r.limits.exit)
}

// within runs talk, which writes to and reads from the encoder. The reads and writes have no limit of their own:
// killing the encoder is what ends them, when limit passes or ctx ends. After any error the encoder is gone.
func (r *runner) within(ctx context.Context, limit time.Duration, late string, talk func() error) error {
	timer := time.AfterFunc(limit, r.kill)
	stop := context.AfterFunc(ctx, r.kill)
	err := talk()
	onTime, open := timer.Stop(), stop()
	switch {
	case !open:
		r.fail(errors.New("the encoder was stopped"))
		return ctx.Err()
	case !onTime:
		return r.fail(errors.New(late))
	case err != nil:
		return r.fail(err)
	}
	return nil
}

// errEnded says that the encoder closed its output or input, as a process that ends does.
var errEnded = errors.New("the encoder ended by itself")

// fail ends the encoder and says why, with what it wrote to its standard error.
func (r *runner) fail(reason error) error {
	var grace time.Duration
	if reason == errEnded { // 스스로 끝나는 중이다: 종료 코드를 받을 틈을 준다
		grace = min(time.Second, r.limits.exit)
	}
	exit := r.wait(grace)
	e := &encoderError{reason: reason.Error(), words: r.said.String()}
	var code *exec.ExitError
	if reason == errEnded && errors.As(exit, &code) {
		e.reason += " (" + code.String() + ")"
	}
	r.broken = e
	return e
}

// wait waits until the process is gone, killing it after grace, and gives how it ended.
func (r *runner) wait(grace time.Duration) error {
	r.waited.Do(func() {
		timer := time.AfterFunc(grace, r.kill)
		defer timer.Stop()
		r.waitErr = r.cmd.Wait()
	})
	return r.waitErr
}

// kill ends the process and every read and write that waits for it. The pipes are closed too, for a process the
// encoder started could hold their other ends.
func (r *runner) kill() {
	_ = r.cmd.Process.Kill()
	r.in.Close()
	r.out.Close()
}

// line reads one whole line. One that does not end within maxLine is an error, so an encoder that writes without
// end cannot fill the memory.
func (r *runner) line() ([]byte, error) {
	line, err := r.lines.ReadSlice('\n')
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, errors.New("the encoder wrote a line that is too long")
	case err != nil:
		return nil, errEnded
	}
	return line, nil
}

// firstBytes keeps the first bytes written to it and takes the rest without a word: refusing them would stop a
// process that writes much.
type firstBytes struct {
	kept []byte // bytes.Buffer를 품지 않는다: 그 ReadFrom이 드러나 io.Copy가 Write를 거치지 않고 끝없이 담는다
	left int
}

func (f *firstBytes) String() string { return string(f.kept) }

func (f *firstBytes) Write(p []byte) (int, error) {
	n := min(len(p), f.left)
	f.left -= n
	f.kept = append(f.kept, p[:n]...)
	return len(p), nil
}
