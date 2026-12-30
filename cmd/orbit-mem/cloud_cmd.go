package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func cloudDir() cloud.Dir { return cloud.In(paths().Home) }

// cloudSpace is the replica for the recall (host.Setup.Cloud), false on a device that is not connected.
func cloudSpace() (host.Cloud, bool) {
	d := cloudDir()
	a, ok, err := d.Account()
	if !ok || err != nil {
		return host.Cloud{}, false
	}
	return host.Cloud{DB: d.DB(), Device: a.Device}, true
}

// How long the commands wait for the server: a person waits for the first, the first sync may bring many memories.
const (
	cloudAskWait  = 30 * time.Second
	cloudSyncWait = 30 * time.Minute
)

// startCloudSync starts a sync behind a hook when the last one is a while ago. A device that is not connected costs one
// look for a file.
func startCloudSync() {
	if cloudDir().Due(time.Now()) {
		_ = startBackground("cloud", "sync", "--auto")
	}
}

// cloudNote is the line of a session's start when the sync needs the person: "" otherwise.
func cloudNote() string {
	switch cloudDir().State().Error {
	case cloud.ProblemUnauthorized:
		return i18n.T("cli.cloud.note.unauthorized")
	case cloud.ProblemSchema:
		return i18n.T("cli.cloud.note.schema")
	}
	return ""
}

// cmdConnect connects this device to a server with a connect code and gets the account's memories.
func cmdConnect(a *app, args []string) error {
	fs := a.flags("connect")
	code := fs.String("code", "", i18n.T("flag.connect.code"))
	name := fs.String("name", "", i18n.T("flag.connect.name"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errUsage
	}
	url, err := cloud.CleanURL(pos[0])
	if err != nil {
		return err
	}
	d := cloudDir()
	if old, ok, err := d.Account(); err != nil {
		return err
	} else if ok {
		return i18n.Errorf("cli.cloud.err.connected", old.URL)
	}
	if *code == "" {
		fmt.Fprint(a.stderr, i18n.T("cli.cloud.ask_code"))
		line, err := bufio.NewReader(a.stdin).ReadString('\n')
		if *code = strings.TrimSpace(line); *code == "" {
			return errors.Join(errUsage, err)
		}
	}
	if *name == "" {
		if *name, _ = os.Hostname(); *name == "" {
			*name = "orbit-mem"
		}
	}
	ctx, cancel := signalContext()
	defer cancel()
	ask, end := context.WithTimeout(ctx, cloudAskWait)
	defer end()
	c := cloud.Client{URL: url}
	out, err := c.Connect(ask, *code, *name)
	if err != nil {
		return err
	}
	acc := cloud.Account{URL: url, Token: out.Token, Device: out.Device, Name: *name, ConnectedAt: time.Now().UnixMilli()}
	if err := d.Connect(acc); err != nil {
		_ = acc.Client().Revoke(ask, out.Device) // 토큰을 간직하지 못했다: 아무도 못 쓰는 기기를 남기지 않는다
		return err
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.connected", url, *name))
	// 세션이 무엇을 받았는지는 이 기기의 DB에 남는다: 아직 저장한 적이 없는 기기도 클라우드 기억을 회상하게 만들어 둔다.
	if s, err := memory.Open(paths().DB()); err != nil {
		return err
	} else if err := s.Close(); err != nil {
		return err
	}
	if out.Schema != memory.SchemaVersion {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.note.schema"))
		return nil
	}
	return a.cloudSync(ctx)
}

func (a *app) cloudSync(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cloudSyncWait)
	defer cancel()
	did, err := cloudDir().Sync(ctx, cloudAskWait)
	if errors.Is(err, cloud.ErrBusy) {
		return i18n.Errorf("cli.cloud.err.busy")
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.synced", did.Changes))
	return nil
}

// cmdDisconnect ends the connection: the token at the server, and the connection and the replica here.
func cmdDisconnect(a *app, args []string) error {
	pos, err := parse(a.flags("disconnect"), args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errUsage
	}
	d := cloudDir()
	acc, err := connected(d)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), cloudAskWait)
	defer cancel()
	rerr := acc.Client().Revoke(ctx, acc.Device)
	if err := d.Disconnect(); err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.disconnected", acc.URL))
	if rerr != nil && !errors.Is(rerr, cloud.ErrUnauthorized) {
		fmt.Fprintln(a.stderr, i18n.T("cli.cloud.token_left", acc.Device, rerr))
	}
	return nil
}

func connected(d cloud.Dir) (cloud.Account, error) {
	acc, ok, err := d.Account()
	if err == nil && !ok {
		err = i18n.Errorf("cli.cloud.err.not_connected")
	}
	return acc, err
}

type cloudStatus struct {
	Connected bool   `json:"connected"`
	URL       string `json:"url,omitempty"`
	Device    string `json:"device,omitempty"`
	Name      string `json:"name,omitempty"`
	Memories  int    `json:"memories"`
	SyncedAt  int64  `json:"syncedAt,omitempty"`
	TriedAt   int64  `json:"triedAt,omitempty"`
	Problem   string `json:"problem,omitempty"`
}

// cmdCloud shows the connection, syncs now, and manages the account's devices.
func cmdCloud(a *app, args []string) error {
	fs := a.flags("cloud")
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	auto := fs.Bool("auto", false, i18n.T("flag.cloud.auto"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		pos = []string{"status"}
	}
	d := cloudDir()
	ctx, cancel := signalContext()
	defer cancel()
	ask, end := context.WithTimeout(ctx, cloudAskWait)
	defer end()
	switch what := strings.Join(pos[:min(2, len(pos))], " "); {
	case what == "status":
		return a.cloudStatus(d, *asJSON)
	case what == "sync" && *auto: // 훅이 띄운 것: 아무도 보지 않는다. 결과는 state.json에 남는다
		ctx, cancel := context.WithTimeout(ctx, cloudSyncWait)
		defer cancel()
		_, _ = d.Sync(ctx, 0)
		return nil
	case what == "sync":
		if _, err := connected(d); err != nil {
			return err
		}
		return a.cloudSync(ctx)
	case what == "code":
		acc, err := connected(d)
		if err != nil {
			return err
		}
		out, err := acc.Client().NewCode(ask)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.json(out)
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.code", acc.URL, out.Code, clockOf(out.ExpiresAt)))
		return nil
	case what == "devices":
		acc, err := connected(d)
		if err != nil {
			return err
		}
		ds, err := acc.Client().Devices(ask)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.json(ds)
		}
		for _, v := range ds {
			line := i18n.T("cli.cloud.device", v.ID, v.Name, clockOf(v.UsedAt))
			switch {
			case v.RevokedAt != 0:
				line = i18n.T("cli.cloud.device_revoked", v.ID, v.Name, clockOf(v.UsedAt))
			case v.ID == acc.Device:
				line = i18n.T("cli.cloud.device_this", v.ID, v.Name, clockOf(v.UsedAt))
			}
			fmt.Fprintln(a.stdout, line)
		}
		return nil
	case what == "devices revoke" && len(pos) == 3:
		acc, err := connected(d)
		if err != nil {
			return err
		}
		if pos[2] == acc.Device {
			return i18n.Errorf("cli.cloud.err.this_device")
		}
		if err := acc.Client().Revoke(ask, pos[2]); err != nil {
			return err
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.revoked", pos[2]))
		return nil
	}
	return errUsage
}

func clockOf(ms int64) string { return time.UnixMilli(ms).Local().Format("2006-01-02 15:04") }

func (a *app) cloudStatus(d cloud.Dir, asJSON bool) error {
	acc, ok, err := d.Account()
	if err != nil {
		return err
	}
	st := d.State()
	out := cloudStatus{Connected: ok, URL: acc.URL, Device: acc.Device, Name: acc.Name, SyncedAt: st.OK, TriedAt: st.At, Problem: st.Error}
	if s, info, err := memory.OpenRead(d.DB()); err == nil {
		if info.State == memory.SchemaOK {
			list, err := s.List(memory.StateCurrent)
			if err != nil {
				s.Close()
				return err
			}
			out.Memories = len(list)
		}
		s.Close()
	}
	if asJSON {
		return a.json(out)
	}
	if !ok {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.none"))
		return nil
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.connected", acc.URL, acc.Name, acc.Device))
	if st.OK == 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.never"))
	} else {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.synced", out.Memories, clockOf(st.OK)))
	}
	switch st.Error {
	case "":
	case cloud.ProblemUnauthorized, cloud.ProblemSchema:
		fmt.Fprintln(a.stdout, cloudNote())
	default:
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.failed", clockOf(st.At)))
	}
	return nil
}
