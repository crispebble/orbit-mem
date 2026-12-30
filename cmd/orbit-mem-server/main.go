// Command orbit-mem-server keeps the memories of several people, a space each, for their devices. A server without an
// account shows, when it starts, a link with which the first admin is made in a browser within five minutes. The person who
// runs the server makes and removes accounts here, chooses its admins, how others sign up and the limits, with the commands. A password
// is never given to a command, only the code with which its owner sets it.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/version"
)

// dataEnv names the data folder when --data does not.
const dataEnv = "ORBIT_SERVER_DATA"

type app struct {
	stdin          io.Reader // 되돌릴 수 없는 명령의 물음에 답하는 곳
	stdout, stderr io.Writer
	getenv         func(string) string
	findIP         func() (netip.Addr, bool) // nil이면 server.FindIP
}

type command struct {
	name, usage string // usage는 카탈로그 키. 이름은 낱말 하나나 둘이다
	args        int
	run         func(a *app, o options, args []string) error
}

type options struct {
	data string
	json bool

	listen, cert, key string   // serve
	keep              int      // serve
	publicURL         string   // serve
	apps, appIDs      []string // serve
	noApps            bool     // serve
	proxies           []string // serve
	yes               bool     // restore, user delete
	readOnly          bool     // user add, user code
}

var errUsage = errors.New("usage")

func commands() []command {
	return []command{
		{"version", "usage.server.version", 0, func(a *app, _ options, _ []string) error {
			_, err := fmt.Fprintln(a.stdout, "orbit-mem-server "+version.Version)
			return err
		}},
		{"serve", "usage.server.serve", 0, cmdServe},
		{"user add", "usage.server.user_add", 1, withAccounts(cmdUserAdd)},
		{"user list", "usage.server.user_list", 0, withAccounts(cmdUserList)},
		{"user code", "usage.server.user_code", 1, withAccounts(cmdUserCode)},
		{"user password", "usage.server.user_password", 1, withAccounts(cmdUserPassword)},
		{"user disable", "usage.server.user_disable", 1, withAccounts(setDisabled(true))},
		{"user enable", "usage.server.user_enable", 1, withAccounts(setDisabled(false))},
		{"user admin", "usage.server.user_admin", 2, withAccounts(cmdUserAdmin)},
		{"user delete", "usage.server.user_delete", 1, withAccounts(cmdUserDelete)},
		{"signup", "usage.server.signup", 1, withAccounts(cmdSignup)},
		{"limit accounts", "usage.server.limit_accounts", 1, withAccounts(cmdLimitAccounts)},
		{"limit storage", "usage.server.limit_storage", 1, withAccounts(cmdLimitStorage)},
		{"limit", "usage.server.limit", 0, withAccounts(cmdLimit)}, // 두 낱말 명령보다 뒤에 둔다
		{"device list", "usage.server.device_list", 1, withAccounts(cmdDeviceList)},
		{"device access", "usage.server.device_access", 3, withAccounts(cmdDeviceAccess)},
		{"device revoke", "usage.server.device_revoke", 2, withAccounts(cmdDeviceRevoke)},
		{"backup list", "usage.server.backup_list", 1, withAccounts(cmdBackupList)},
		{"backup restore", "usage.server.backup_restore", 2, withAccounts(cmdBackupRestore)},
		{"backup", "usage.server.backup", 0, withAccounts(cmdBackup)}, // 두 낱말 명령보다 뒤에 둔다: 앞 낱말이 같다
	}
}

func main() {
	a := &app{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv}
	os.Exit(a.main(os.Args[1:]))
}

func (a *app) main(args []string) int {
	i18n.Set(i18n.Resolve(a.getenv(i18n.EnvVar), ""))
	if len(args) == 0 {
		a.usage()
		return 2
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		a.usage()
		return 0
	}
	for _, c := range commands() {
		words := strings.Fields(c.name)
		if len(args) < len(words) || strings.Join(args[:len(words)], " ") != c.name {
			continue
		}
		err := a.run(c, args[len(words):])
		switch {
		case err == nil:
			return 0
		case errors.Is(err, flag.ErrHelp):
			return 0
		case errors.Is(err, errUsage):
			fmt.Fprintln(a.stderr, i18n.T("cli.usage_line", i18n.T(c.usage)))
			return 2
		}
		fmt.Fprintln(a.stderr, "orbit-mem-server "+c.name+": "+err.Error())
		return 1
	}
	fmt.Fprintln(a.stderr, i18n.T("server.unknown_command", strings.Join(args, " ")))
	a.usage()
	return 2
}

func (a *app) usage() {
	fmt.Fprintln(a.stderr, i18n.T("server.usage_head"))
	for _, c := range commands() {
		fmt.Fprintln(a.stderr, "  "+i18n.T(c.usage))
	}
	fmt.Fprintln(a.stderr, i18n.T("server.usage_tail", dataEnv))
}

func (a *app) run(c command, args []string) error {
	var o options
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	fs.Usage = func() {
		fmt.Fprintln(a.stderr, i18n.T("cli.usage_line", i18n.T(c.usage)))
		fs.PrintDefaults()
	}
	fs.StringVar(&o.data, "data", a.getenv(dataEnv), i18n.T("server.flag.data", dataEnv))
	fs.BoolVar(&o.json, "json", false, i18n.T("server.flag.json"))
	if c.name == "serve" {
		fs.StringVar(&o.listen, "listen", "", i18n.T("server.flag.listen"))
		fs.StringVar(&o.cert, "tls-cert", "", i18n.T("server.flag.tls_cert"))
		fs.StringVar(&o.key, "tls-key", "", i18n.T("server.flag.tls_key"))
		fs.IntVar(&o.keep, "backup-keep", server.BackupKeep, i18n.T("server.flag.backup_keep"))
		fs.StringVar(&o.publicURL, "public-url", "", i18n.T("server.flag.public_url"))
		fs.Func("app", i18n.T("server.flag.app"), func(v string) error { o.apps = append(o.apps, v); return nil })
		fs.Func("app-id", i18n.T("server.flag.app_id"), func(v string) error { o.appIDs = append(o.appIDs, v); return nil })
		fs.Func("trusted-proxy", i18n.T("server.flag.trusted_proxy"), func(v string) error { o.proxies = append(o.proxies, v); return nil })
		fs.BoolVar(&o.noApps, "no-apps", false, i18n.T("server.flag.no_apps"))
	}
	if c.name == "user add" || c.name == "user code" {
		fs.BoolVar(&o.readOnly, "read-only", false, i18n.T("server.flag.read_only"))
	}
	if c.name == "backup restore" {
		fs.BoolVar(&o.yes, "yes", false, i18n.T("server.flag.yes"))
	}
	if c.name == "user delete" {
		fs.BoolVar(&o.yes, "yes", false, i18n.T("server.flag.yes_delete"))
	}
	var pos []string
	for { // 플래그는 인자 뒤에 와도 된다
		// limit의 음수는 모르는 플래그가 아니라 범위 밖의 값이라고 답한다
		if strings.HasPrefix(c.name, "limit ") && len(args) > 0 && len(args[0]) > 1 && args[0][0] == '-' && args[0][1] >= '0' && args[0][1] <= '9' {
			pos, args = append(pos, args[0]), args[1:]
			continue
		}
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return err
			}
			return errUsage
		}
		if args = fs.Args(); len(args) == 0 {
			break
		}
		pos, args = append(pos, args[0]), args[1:]
	}
	if len(pos) != c.args {
		return errUsage
	}
	return c.run(a, o, pos)
}

// withAccounts runs a command on the accounts. It never brings an older server.db to this version: only serve does.
func withAccounts(f func(a *app, s *server.Accounts, o options, args []string) error) func(*app, options, []string) error {
	return func(a *app, o options, args []string) error {
		if o.data == "" {
			return i18n.Errorf("server.err.no_data", dataEnv)
		}
		s, err := server.OpenAccounts(o.data)
		if err != nil {
			return err
		}
		defer s.Close()
		return f(a, s, o, args)
	}
}

func (a *app) json(v any) error {
	enc := json.NewEncoder(a.stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// say prints one line in the person's language, or v with --json.
func (a *app) say(o options, v any, text string) error {
	if o.json {
		return a.json(v)
	}
	_, err := fmt.Fprintln(a.stdout, text)
	return err
}

func when(ms int64) string { return time.UnixMilli(ms).Local().Format("2006-01-02 15:04") }

type codeOut struct {
	User    server.User   `json:"user"`
	Code    string        `json:"code"`
	Expires int64         `json:"expiresAt"`
	Access  server.Access `json:"access"`
}

// code makes a connect code of u and prints it; made says the account is new.
func (a *app) code(s *server.Accounts, o options, u server.User, made bool) error {
	access := server.AccessWrite
	if o.readOnly {
		access = server.AccessRead
	}
	code, until, err := s.NewAccessCode(u.ID, access)
	if err != nil {
		return err
	}
	out := codeOut{u, code, until.UnixMilli(), access}
	text := i18n.T("server.user.code", u.Name, code, when(out.Expires))
	if made {
		text = i18n.T("server.user.added", u.Name, code, when(out.Expires))
		if u.Admin {
			text += "\n" + i18n.T("server.user.first_admin")
		}
	}
	if o.readOnly {
		text += "\n" + i18n.T("server.code.read_only")
	}
	return a.say(o, out, text)
}

func cmdUserAdd(a *app, s *server.Accounts, o options, args []string) error {
	u, err := s.AddUser(args[0])
	if err != nil {
		return err
	}
	return a.code(s, o, u, true)
}

func cmdUserCode(a *app, s *server.Accounts, o options, args []string) error {
	u, err := s.UserNamed(args[0])
	if err != nil {
		return err
	}
	if err := mayComeIn(u); err != nil {
		return err
	}
	return a.code(s, o, u, false)
}

// mayComeIn says with nil that a code of u would work.
func mayComeIn(u server.User) error {
	switch u.State {
	case server.StateWaiting:
		return server.ErrWaiting
	case server.StateStopped:
		return i18n.Errorf("server.err.disabled", u.Name)
	}
	return nil
}

type passwordCodeOut struct {
	User    server.User `json:"user"`
	Code    string      `json:"code"`
	Expires int64       `json:"expiresAt"`
	Link    string      `json:"link,omitempty"` // 서버가 공개 주소로 켜진 적이 있을 때만
}

func cmdUserPassword(a *app, s *server.Accounts, o options, args []string) error {
	u, err := s.UserNamed(args[0])
	if err != nil {
		return err
	}
	if err := mayComeIn(u); err != nil {
		return err
	}
	settings, err := s.Settings()
	if err != nil {
		return err
	}
	code, until, err := s.NewPasswordCode(u.ID)
	if err != nil {
		return err
	}
	out := passwordCodeOut{User: u, Code: code, Expires: until.UnixMilli()}
	if settings.Address == "" { // 링크를 만들 수 없다: 서버 주소 뒤에 붙여 열 것을 보인다
		text := i18n.T("server.user.password_code", u.Name, url.QueryEscape(code), when(out.Expires)) // 아직 켠 적이 없어 주소를 모른다
		if settings.AddressFrom == server.FromNone {
			text = i18n.T("server.user.password_no_pages", u.Name, url.QueryEscape(code), when(out.Expires))
		}
		return a.say(o, out, text)
	}
	out.Link = strings.TrimSuffix(settings.Address, "/") + "/password?code=" + url.QueryEscape(code)
	return a.say(o, out, i18n.T("server.user.password_link", u.Name, out.Link, when(out.Expires)))
}

func cmdUserList(a *app, s *server.Accounts, o options, _ []string) error {
	us, err := s.Users()
	if err != nil {
		return err
	}
	if o.json {
		if us == nil {
			us = []server.User{}
		}
		return a.json(us)
	}
	if len(us) == 0 {
		return a.say(o, nil, i18n.T("server.user.none"))
	}
	for _, u := range us {
		count := i18n.T("server.user.connections", u.Devices)
		if u.Devices == 1 {
			count = i18n.T("server.user.connection_one")
		}
		line := i18n.T("server.user.line", u.Name, count, when(u.CreatedAt))
		if u.Admin {
			line += "  " + i18n.T("server.user.mark_admin")
		}
		switch u.State {
		case server.StateWaiting:
			line += "  " + i18n.T("server.user.mark_waiting")
		case server.StateStopped:
			line += "  " + i18n.T("server.user.mark_stopped")
		}
		if err := a.say(o, nil, line); err != nil {
			return err
		}
	}
	return nil
}

func setDisabled(on bool) func(*app, *server.Accounts, options, []string) error {
	return func(a *app, s *server.Accounts, o options, args []string) error {
		u, err := s.UserNamed(args[0])
		if err != nil {
			return err
		}
		if err := s.SetDisabled(u.ID, on); err != nil {
			return err
		}
		u.Disabled, u.State = on, server.StateActive
		if on {
			u.State = server.StateStopped
			return a.say(o, u, i18n.T("server.user.disabled", u.Name))
		}
		return a.say(o, u, i18n.T("server.user.enabled", u.Name))
	}
}

func cmdUserAdmin(a *app, s *server.Accounts, o options, args []string) error {
	on := args[1] == "on"
	if !on && args[1] != "off" {
		return errUsage
	}
	u, err := s.UserNamed(args[0])
	if err != nil {
		return err
	}
	if err := s.SetAdmin(u.ID, on); err != nil {
		return err
	}
	u.Admin = on
	if on {
		return a.say(o, u, i18n.T("server.user.admin_on", u.Name))
	}
	return a.say(o, u, i18n.T("server.user.admin_off", u.Name))
}

type deletedOut struct {
	Deleted string   `json:"deleted"`
	Copies  []string `json:"copies"` // 이름이 남아 있을 수 있는 올리기 전 사본
}

// cmdUserDelete removes one stopped account and its memories. Without --yes the person types the name once more. 묻는 사이
// 다시 사용한 계정은 DeleteUser가 트랜잭션 안에서 다시 보고 거절한다.
func cmdUserDelete(a *app, s *server.Accounts, o options, args []string) error {
	u, err := s.UserNamed(args[0])
	if errors.Is(err, server.ErrNoUser) {
		// 앞의 지우기가 계정만 지우고 멈췄을 수 있다. 남은 폴더가 누구의 것이었는지는 남기지 않으므로, 이 이름의 계정을 지웠다고 답하지
		// 않는다: 이름을 잘못 쳤을 수도 있다.
		gone, tidied := s.TidyGone()
		if gone.Removed > 0 {
			fmt.Fprintln(a.stderr, i18n.T("server.user.tidied", gone.Removed))
		}
		if tidied != nil {
			fmt.Fprintln(a.stderr, i18n.T("server.gone.failed", tidied))
		}
		return i18n.Errorf("server.err.no_such_user", strings.TrimSpace(args[0]))
	}
	if err != nil {
		return err
	}
	if u.State != server.StateStopped {
		return server.ErrNotStopped
	}
	if !o.yes {
		fmt.Fprint(a.stderr, i18n.T("server.user.ask_delete", u.Name))
		typed, err := bufio.NewReader(a.stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if again, err := s.UserNamed(typed); err != nil || again.ID != u.ID {
			return i18n.Errorf("server.err.not_deleted")
		}
	}
	if err := s.DeleteUser(u.ID); err != nil {
		return err
	}
	copies, err := s.UpgradeCopies()
	if err != nil {
		return err
	}
	text := i18n.T("server.user.deleted", u.Name)
	if len(copies) > 0 {
		text += "\n" + i18n.T("server.user.deleted_copies") + "\n  " + strings.Join(copies, "\n  ")
	}
	return a.say(o, deletedOut{u.Name, append([]string{}, copies...)}, text)
}

type signupOut struct {
	Signup server.Signup `json:"signup"`
	Needs  []string      `json:"needs,omitempty"` // 이 서버에 없어 아직 가입할 수 없게 하는 것: address, admin
}

// cmdSignup keeps how people sign up, and says what this server lacks for anybody to do it.
func cmdSignup(a *app, s *server.Accounts, o options, args []string) error {
	mode, err := server.ParseSignup(args[0])
	if err != nil {
		return err
	}
	if err := s.SaveSettings(func(set *server.Settings) { set.Signup = mode }); err != nil {
		return err
	}
	out, text := signupOut{Signup: mode}, i18n.T("server.signup.closed")
	switch mode {
	case server.SignupOpen:
		text = i18n.T("server.signup.open")
	case server.SignupRequest:
		text = i18n.T("server.signup.request")
	}
	if mode == server.SignupClosed {
		return a.say(o, out, text)
	}
	settings, err := s.Settings()
	if err != nil {
		return err
	}
	users, err := s.Users()
	if err != nil {
		return err
	}
	var needs []string
	if settings.Address == "" {
		out.Needs, needs = append(out.Needs, "address"), append(needs, i18n.T("server.signup.needs_address"))
	}
	if !slices.ContainsFunc(users, func(u server.User) bool { return u.Admin && u.State == server.StateActive }) {
		out.Needs, needs = append(out.Needs, "admin"), append(needs, i18n.T("server.signup.needs_admin"))
	}
	if len(needs) > 0 {
		text += "\n" + i18n.T("server.signup.not_yet", strings.Join(needs, ", "))
	}
	return a.say(o, out, text)
}

type limitOut struct {
	MaxAccounts int   `json:"maxAccounts"`
	MaxBytes    int64 `json:"maxBytes"`
}

// cmdLimit prints the number of accounts sign-up goes up to and the storage of each account, as they are now.
func cmdLimit(a *app, s *server.Accounts, o options, _ []string) error {
	now, err := s.Settings()
	if err != nil {
		return err
	}
	return a.say(o, limitOut{now.MaxAccounts, now.MaxBytes}, i18n.T("server.limit.now", now.MaxAccounts, now.MaxBytes>>20))
}

func cmdLimitAccounts(a *app, s *server.Accounts, o options, args []string) error {
	n, err := strconv.Atoi(args[0])
	if err != nil {
		return server.ErrBadLimit
	}
	if err := s.SaveSettings(func(set *server.Settings) { set.MaxAccounts = n }); err != nil {
		return err
	}
	return cmdLimit(a, s, o, nil)
}

// cmdLimitStorage takes MB. 범위는 SaveSettings가 본다. 여기서는 바이트로 바꾸는 곱셈이 넘쳐 범위 안의 값이 되는 것만 막는다.
func cmdLimitStorage(a *app, s *server.Accounts, o options, args []string) error {
	mb, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || mb < 0 || mb > math.MaxInt64>>20 {
		return server.ErrBadLimit
	}
	if err := s.SaveSettings(func(set *server.Settings) { set.MaxBytes = mb << 20 }); err != nil {
		return err
	}
	return cmdLimit(a, s, o, nil)
}

func cmdDeviceList(a *app, s *server.Accounts, o options, args []string) error {
	u, err := s.UserNamed(args[0])
	if err != nil {
		return err
	}
	ds, err := s.Devices(u.ID)
	if err != nil {
		return err
	}
	if o.json {
		return a.json(ds)
	}
	if len(ds) == 0 {
		return a.say(o, nil, i18n.T("server.device.none", u.Name))
	}
	for _, d := range ds {
		line := i18n.T("server.device.line", d.ID, d.Name, kindName(d.Kind), accessName(d.Access), when(d.UsedAt))
		if d.RevokedAt != 0 {
			line = i18n.T("server.device.line_revoked", d.ID, d.Name, kindName(d.Kind), accessName(d.Access), when(d.UsedAt))
		}
		if err := a.say(o, nil, line); err != nil {
			return err
		}
	}
	return nil
}

func kindName(k server.Kind) string {
	if k == server.KindApp {
		return i18n.T("server.device.kind.app")
	}
	return i18n.T("server.device.kind.device")
}

func accessName(a server.Access) string {
	if a == server.AccessWrite {
		return i18n.T("server.device.access.write")
	}
	return i18n.T("server.device.access.read")
}

func cmdDeviceAccess(a *app, s *server.Accounts, o options, args []string) error {
	access, err := server.ParseAccess(args[2])
	if err != nil {
		return err
	}
	u, err := s.UserNamed(args[0])
	if err != nil {
		return err
	}
	if err := s.SetAccess(u.ID, args[1], access); err != nil {
		return err
	}
	return a.say(o, map[string]string{"device": args[1], "access": string(access)}, i18n.T("server.device.access_set", args[1], accessName(access)))
}

func cmdDeviceRevoke(a *app, s *server.Accounts, o options, args []string) error {
	u, err := s.UserNamed(args[0])
	if err != nil {
		return err
	}
	ds, err := s.Devices(u.ID)
	if err != nil {
		return err
	}
	if err := s.Revoke(u.ID, args[1]); err != nil {
		return err
	}
	text := i18n.T("server.device.revoked", args[1])
	if slices.ContainsFunc(ds, func(d server.Device) bool { return d.ID == args[1] && d.Kind == server.KindDevice }) {
		text = i18n.T("server.device.revoked_computer", args[1]) // 사본은 컴퓨터에만 있다
	}
	return a.say(o, map[string]string{"revoked": args[1]}, text)
}
