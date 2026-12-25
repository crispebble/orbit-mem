package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/crispebble/orbit-mem/internal/ort"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/sparse"
)

// The names of the inputs and outputs of the two models of a pack.
const (
	bodyIDs    = "input_ids"
	bodyMask   = "attention_mask"
	bodyOutput = "hidden"
	headInput  = "hidden"
	headOutput = "terms"
)

// maxThreads keeps the program from taking the whole machine while it fills in old memories.
const maxThreads = 4

// libraryFile returns the path of ONNX Runtime inside a pack for a platform.
func libraryFile(goos, goarch string) (string, error) {
	switch goos + "/" + goarch {
	case "darwin/arm64":
		return manifest.LibraryDarwin, nil
	case "linux/arm64", "linux/amd64":
		return manifest.LibraryLinux, nil
	case "windows/amd64":
		return manifest.LibraryWindows, nil
	}
	return "", fmt.Errorf("there is no search model pack for %s/%s", goos, goarch)
}

// model is an open pack.
type model struct {
	encoder encoder
	close   []func() // in the order of opening
}

// Close releases what the model holds.
func (m *model) Close() {
	for _, f := range slices.Backward(m.close) {
		f()
	}
	m.close = nil
}

// openModel opens the pack in the folder dir. Close the model when it is no longer used.
func openModel(dir string) (_ *model, err error) {
	library, err := libraryFile(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	pack, err := manifest.Read(dir)
	if err != nil {
		return nil, err
	}
	// 잘린 라이브러리를 열면 까닭을 말하지 못하고 죽을 수 있다.
	if err := pack.Sizes(dir); err != nil {
		return nil, err
	}
	table, err := os.ReadFile(filepath.Join(dir, manifest.VocabFile))
	if err != nil {
		return nil, err
	}
	vocab, err := sparse.OpenVocab(table)
	if err != nil {
		return nil, err
	}

	m := &model{encoder: encoder{vocab: vocab, maxTokens: pack.MaxTokens, scale: pack.Scale}}
	defer func() {
		if err != nil {
			m.Close()
		}
	}()
	engine, err := ort.Open(filepath.Join(dir, filepath.FromSlash(library)))
	if err != nil {
		return nil, err
	}
	m.close = append(m.close, engine.Close)
	threads := min(maxThreads, runtime.NumCPU())
	body, err := engine.Load(filepath.Join(dir, manifest.BodyFile), threads)
	if err != nil {
		return nil, err
	}
	m.close = append(m.close, body.Close)
	head, err := engine.Load(filepath.Join(dir, manifest.HeadFile), threads)
	if err != nil {
		return nil, err
	}
	m.close = append(m.close, head.Close)

	m.encoder.body = func(ids []int64) ([]float32, int, error) {
		n := int64(len(ids))
		out, err := body.Run(bodyOutput, ort.Int64s(bodyIDs, []int64{1, n}, ids),
			ort.Int64s(bodyMask, []int64{1, n}, slices.Repeat([]int64{1}, len(ids))))
		if err != nil {
			return nil, 0, err
		}
		if len(out.Shape) != 3 || out.Shape[0] != 1 || out.Shape[1] != n {
			return nil, 0, fmt.Errorf("the body model gave the shape %v for %d tokens", out.Shape, n)
		}
		return out.Values, int(out.Shape[2]), nil
	}
	m.encoder.head = func(rows []float32, width int) ([]float32, error) {
		out, err := head.Run(headOutput, ort.Float32s(headInput, []int64{int64(len(rows) / width), int64(width)}, rows))
		if err != nil {
			return nil, err
		}
		if len(out.Shape) != 1 {
			return nil, fmt.Errorf("the head model gave the shape %v", out.Shape)
		}
		return out.Values, nil
	}
	return m, nil
}
