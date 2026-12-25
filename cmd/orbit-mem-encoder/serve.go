package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/crispebble/orbit-mem/internal/pack/manifest"
)

// maxLine is the longest line that is read, in bytes. The rest of a longer one is skipped, so that
// no input makes the program keep more than this in memory.
const maxLine = 16 << 20

type request struct {
	ID   *int64  `json:"id"`
	Text *string `json:"text"`
}

type response struct {
	ID     int64  `json:"id"`
	Vector []byte `json:"vector,omitempty"`
	Error  string `json:"error,omitempty"`
}

// ready tells that texts can come.
func ready(out io.Writer) error {
	return writeLine(out, struct {
		Protocol int  `json:"protocol"`
		Ready    bool `json:"ready"`
	}{manifest.Protocol, true})
}

// serve answers the lines of in on out until in ends. It returns an error only when in cannot be
// read or out cannot be written; everything that is wrong with a line is the answer to that line.
func serve(in io.Reader, out io.Writer, encode func(string) ([]byte, error)) error {
	r := bufio.NewReaderSize(in, 64<<10)
	for {
		line, tooLong, err := readLine(r)
		if err != nil && err != io.EOF {
			return fmt.Errorf("read the input: %w", err)
		}
		end := err == io.EOF
		if end && len(line) == 0 && !tooLong {
			return nil
		}
		var a response
		if tooLong {
			a.Error = fmt.Sprintf("the line is longer than %d bytes", maxLine)
		} else {
			a = answer(line, encode)
		}
		if err := writeLine(out, a); err != nil {
			return err
		}
		if end {
			return nil
		}
	}
}

func answer(line []byte, encode func(string) ([]byte, error)) response {
	var q request
	var a response
	// 한 칸의 종류만 틀린 줄에서는 나머지 칸이 채워지므로, 오류여도 번호를 먼저 본다.
	err := json.Unmarshal(line, &q)
	if q.ID != nil {
		a.ID = *q.ID
	}
	switch {
	case err != nil:
	case q.ID == nil:
		err = errors.New("no id")
	case q.Text == nil:
		err = errors.New("no text")
	default:
		a.Vector, err = encode(*q.Text)
	}
	if err != nil {
		a.Vector, a.Error = nil, err.Error()
	}
	return a
}

// readLine reads up to and with the next line break. Of a line that is too long nothing is returned.
func readLine(r *bufio.Reader) (line []byte, tooLong bool, err error) {
	for {
		part, err := r.ReadSlice('\n')
		if tooLong = tooLong || len(line)+len(part) > maxLine; tooLong {
			line = nil
		} else {
			line = append(line, part...)
		}
		if err != bufio.ErrBufferFull {
			return line, tooLong, err
		}
	}
}

func writeLine(out io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := out.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("write the output: %w", err)
	}
	return nil
}
