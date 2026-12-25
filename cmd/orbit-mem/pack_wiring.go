package main

import (
	"os"
	"path/filepath"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack"
)

// 검색 모델 확장팩을 명령에 잇는 자리. 다른 꾸러미는 확장팩을 모르고 여기서 준 함수만 부른다.

// packSearcher scores memories by meaning with the pack the settings from load name. It is given to every find,
// with a pack or without: it asks load on every call, so a server that is already running follows the settings.
func packSearcher(load func() (config.Config, error)) memory.MeaningFunc {
	return pack.Searcher(paths().Home, load)
}

// startPackWork starts `orbit-mem pack work`, which makes the vectors that are missing, as its own process and does
// not wait. Without a pack that is on it does nothing. A start that fails is dropped: the next session start or
// change of a memory starts one that finds the same work.
func startPackWork(cfg config.Config) {
	if cfg.SearchPack == nil || !cfg.SearchPack.On {
		return
	}
	_ = startBackground("pack", "work")
}

// startPackUpkeep is startPackWork for the start of a session. It also starts the process without a pack that is on, when
// there are vectors: an orbit-mem that knows no packs may have removed their memories for good.
func startPackUpkeep(cfg config.Config) {
	if _, err := os.Lstat(filepath.Join(paths().Home, pack.VectorsName)); err == nil {
		_ = startBackground("pack", "work")
		return
	}
	startPackWork(cfg)
}

// packChanged gives what to call after memories changed: startPackWork with the settings of that moment.
func packChanged(load func() (config.Config, error)) func() {
	return func() {
		if cfg, err := load(); err == nil {
			startPackWork(cfg)
		}
	}
}

// changesMemories says whether a command (its name and arguments) may change the memories a vector is made from.
// mcp, hook, host, inject and tool are not here: their tools say so themselves (mcpserver.Options.Changed). Nor is
// forget, which removes the vectors itself.
func changesMemories(args []string) bool {
	switch args[0] {
	case "edit", "remove", "stale", "revert", "restore", "import", "core", "product", "place", "proposals", "migrate", "tidy", "install":
		return true
	case "backup":
		return len(args) > 1 && args[1] == "restore"
	}
	return false
}

// packLauncher runs launch in its own goroutine after changed is called, so that a memory tool answers without
// waiting for a process to start. Calls that come while launch runs become one more run after it: no change is
// left without a launch that began after it.
type packLauncher struct {
	wake          chan struct{} // 자리 하나: 아직 안 띄운 바뀜이 있다
	stop, stopped chan struct{}
}

func newPackLauncher(launch func()) *packLauncher {
	l := &packLauncher{wake: make(chan struct{}, 1), stop: make(chan struct{}), stopped: make(chan struct{})}
	go func() {
		defer close(l.stopped)
		for {
			select {
			case <-l.wake:
				launch()
			case <-l.stop:
				select { // 끝나기 직전의 저장도 띄우고 간다
				case <-l.wake:
					launch()
				default:
				}
				return
			}
		}
	}()
	return l
}

// changed never blocks.
func (l *packLauncher) changed() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// close launches for the changes that are left and ends the goroutine. Call it once; changed may still be called.
func (l *packLauncher) close() {
	close(l.stop)
	<-l.stopped
}
