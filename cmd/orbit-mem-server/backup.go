package main

import (
	"context"
	"os/signal"
	"syscall"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/server"
)

// cmdBackup copies everything now. It works beside a running server.
func cmdBackup(a *app, s *server.Accounts, o options, _ []string) error {
	made, err := server.New(o.data, s, nil).Backup()
	if err != nil {
		return err
	}
	if o.json {
		if err := a.json(made); err != nil {
			return err
		}
	}
	failed := false
	for _, c := range made {
		line := i18n.T("server.backup.space", c.User, c.Path)
		switch {
		case c.Error != "":
			failed = true
			name := c.User
			if name == "" {
				name = "server.db"
			}
			line = i18n.T("server.backup.failed", name, c.Error)
		case c.Skipped != "":
			line = i18n.T("server.backup.accounts_skipped", c.Skipped)
		case c.User == "":
			line = i18n.T("server.backup.accounts", c.Path)
		}
		if !o.json {
			if err := a.say(o, nil, line); err != nil {
				return err
			}
		}
	}
	if failed {
		return i18n.Errorf("server.backup.some_failed")
	}
	return nil
}

func cmdBackupList(a *app, s *server.Accounts, o options, args []string) error {
	u, err := s.UserNamed(args[0])
	if err != nil {
		return err
	}
	list, err := server.New(o.data, s, nil).Copies(u)
	if err != nil {
		return err
	}
	if o.json {
		if list == nil {
			list = []backup.Copy{}
		}
		return a.json(list)
	}
	if len(list) == 0 {
		return a.say(o, nil, i18n.T("server.backup.none", u.Name))
	}
	for _, c := range list {
		if err := a.say(o, nil, i18n.T("server.backup.line", when(c.At.UnixMilli()), c.Name, c.Size)); err != nil {
			return err
		}
	}
	return nil
}

// cmdBackupRestore puts one account's memories back from a copy. Without --yes it says what it would do and changes nothing.
func cmdBackupRestore(a *app, s *server.Accounts, o options, args []string) error {
	u, err := s.UserNamed(args[0])
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv := server.New(o.data, s, nil)
	c, err := srv.OpenCopy(ctx, u, args[1])
	if err != nil {
		return err
	}
	defer c.Close()
	info, err := c.Info()
	if err != nil {
		return err
	}
	if !o.yes {
		return a.say(o, map[string]any{"restored": false, "copy": info}, i18n.T("server.backup.ask", u.Name, args[1], info.Memories))
	}
	r, err := srv.Restore(ctx, u, c)
	if err != nil {
		return err
	}
	return a.say(o, map[string]any{"restored": true, "copy": r.Info, "before": r.Before}, i18n.T("server.backup.restored", u.Name, r.Info.Memories, r.Before))
}
