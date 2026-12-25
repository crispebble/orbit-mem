// Command orbit-mem-encoder is the part of a search model pack that runs the model: it reads texts
// and answers with their sparse vectors. orbit-mem starts it, and it is a program of its own so that
// orbit-mem itself loads no native library and a crash of the model does not take it down.
//
//	orbit-mem-encoder --pack <folder of the pack>
//
// It speaks version 1 of the encoder protocol, one JSON value per line:
//
//	out, once it is ready  {"protocol":1,"ready":true}
//	in                     {"id":1,"text":"…"}
//	out                    {"id":1,"vector":"<base64>"} or {"id":1,"error":"…"}
//
// Every line gets one answer, in the order of the lines. A line whose id cannot be read is answered
// with the id 0. The vector has the form that sparse.Pack writes. The program ends with exit code 0
// when its input is closed. When it cannot get ready, or cannot read or write any more, it writes the
// reason to the standard error output and ends with exit code 1.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
)

func main() {
	lowerPriority()
	out, err := takeStdout()
	if err != nil {
		fmt.Fprintln(os.Stderr, "orbit-mem-encoder:", err)
		os.Exit(1)
	}
	os.Exit(run(os.Args[1:], os.Stdin, out, os.Stderr))
}

// run is the program without what it does to its process. It returns the exit code.
func run(args []string, in io.Reader, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("orbit-mem-encoder", flag.ContinueOnError)
	flags.SetOutput(errOut)
	dir := flags.String("pack", "", "the `folder` of the search model pack")
	if flags.Parse(args) != nil {
		return 1 // flag가 까닭을 썼다
	}
	if err := encode(*dir, flags.Args(), in, out); err != nil {
		fmt.Fprintln(errOut, "orbit-mem-encoder:", err)
		return 1
	}
	return 0
}

func encode(dir string, rest []string, in io.Reader, out io.Writer) error {
	if dir == "" {
		return fmt.Errorf("--pack <folder> is missing")
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	m, err := openModel(dir, openRuntime)
	if err != nil {
		return err
	}
	defer m.Close()
	if err := ready(out); err != nil {
		return err
	}
	return serve(in, out, m.encoder.encode)
}
