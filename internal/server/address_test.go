package server

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// found is a find that has ip; "" has none.
func found(ip string) func() (netip.Addr, bool) {
	return func() (netip.Addr, bool) {
		if ip == "" {
			return netip.Addr{}, false
		}
		return netip.MustParseAddr(ip), true
	}
}

func TestDecide_주소와_듣는_곳(t *testing.T) {
	const ip = "192.168.0.10"
	empty := Standing{}
	v2 := Standing{Version: 2, Accounts: 2}
	v3 := func(accounts int, address, from string) Standing {
		return Standing{Version: 3, Accounts: accounts, Address: address, From: from}
	}
	for name, c := range map[string]struct {
		o                         AddressOptions
		now                       Standing
		ip                        string
		listen, public, from, was string
	}{
		// --public-url
		"https를 준다":            {AddressOptions{PublicURL: "HTTPS://Mem.Example.com:443"}, v2, ip, "127.0.0.1:8377", "https://mem.example.com", FromGiven, ""},
		"localhost를 준다":        {AddressOptions{PublicURL: "http://localhost:9000"}, empty, ip, "127.0.0.1:8377", "http://localhost:9000", FromGiven, ""},
		"자기 컴퓨터가 아닌 http를 준다":  {AddressOptions{PublicURL: "http://192.168.0.10:9000"}, empty, ip, ":9000", "http://192.168.0.10:9000", FromGiven, ""},
		"포트 없는 http를 준다":       {AddressOptions{PublicURL: "http://mem.example.com"}, v2, ip, ":80", "http://mem.example.com", FromGiven, ""},
		"준 주소가 저장한 것보다 앞선다":    {AddressOptions{PublicURL: "https://mem.example.com"}, v3(1, "http://192.168.0.10:8377", FromFound), ip, "127.0.0.1:8377", "https://mem.example.com", FromGiven, ""},
		"none은 저장한 주소를 지운다":    {AddressOptions{PublicURL: "none"}, v3(1, "https://mem.example.com", FromGiven), ip, "127.0.0.1:8377", "", FromNone, ""},
		"none은 계정이 없어도 화면이 없다": {AddressOptions{PublicURL: "none"}, empty, ip, "127.0.0.1:8377", "", FromNone, ""},
		"none과 --listen":       {AddressOptions{PublicURL: "none", Listen: "0.0.0.0:9000"}, v2, ip, "0.0.0.0:9000", "", FromNone, ""},
		"준 https와 --listen":    {AddressOptions{PublicURL: "https://mem.example.com", Listen: ":9000"}, empty, ip, ":9000", "https://mem.example.com", FromGiven, ""},
		"준 http와 --listen":     {AddressOptions{PublicURL: "http://192.168.0.10", Listen: "127.0.0.1:9000"}, empty, ip, "127.0.0.1:9000", "http://192.168.0.10", FromGiven, ""},

		// 쓰던 서버: 0.28.0 그대로
		"버전 1에 계정":            {AddressOptions{}, Standing{Version: 1, Accounts: 1}, ip, "127.0.0.1:8377", "", FromNone, ""},
		"버전 2에 계정":            {AddressOptions{}, v2, ip, "127.0.0.1:8377", "", FromNone, ""},
		"address_from이 none":  {AddressOptions{}, v3(1, "", FromNone), ip, "127.0.0.1:8377", "", FromNone, ""},
		"쓰던 서버와 --listen":     {AddressOptions{Listen: "0.0.0.0:9000"}, v2, ip, "0.0.0.0:9000", "", FromNone, ""},
		"쓰던 서버는 IP를 몰라도 그대로다": {AddressOptions{}, v2, "", "127.0.0.1:8377", "", FromNone, ""},

		// 저장한 주소가 사람이 준 것
		"저장한 https": {AddressOptions{}, v3(1, "https://mem.example.com", FromGiven), ip, "127.0.0.1:8377", "https://mem.example.com", FromGiven, ""},
		"저장한 http":  {AddressOptions{}, v3(1, "http://203.0.113.10:9000", FromGiven), ip, ":9000", "http://203.0.113.10:9000", FromGiven, ""},
		"저장한 주소는 계정이 없어도 남는다": {AddressOptions{}, v3(0, "https://mem.example.com", FromGiven), ip, "127.0.0.1:8377", "https://mem.example.com", FromGiven, ""},
		"저장한 주소와 --listen":    {AddressOptions{Listen: ":9000"}, v3(1, "https://mem.example.com", FromGiven), ip, ":9000", "https://mem.example.com", FromGiven, ""},

		// 그 밖: 찾은 IP
		"새 서버":                      {AddressOptions{}, empty, ip, "192.168.0.10:8377", "http://192.168.0.10:8377", FromFound, ""},
		"새 서버의 IPv6":                {AddressOptions{}, empty, "2001:db8::1", "[2001:db8::1]:8377", "http://[2001:db8::1]:8377", FromFound, ""},
		"새 서버에 TLS":                 {AddressOptions{TLS: true}, empty, ip, "192.168.0.10:8377", "https://192.168.0.10:8377", FromFound, ""},
		"새 서버가 IP를 못 찾는다":           {AddressOptions{}, empty, "", "127.0.0.1:8377", "http://localhost:8377", FromFound, ""},
		"계정 0개의 none은 첫 설정":         {AddressOptions{}, v3(0, "", FromNone), ip, "192.168.0.10:8377", "http://192.168.0.10:8377", FromFound, ""},
		"계정 0개의 버전 2는 첫 설정":         {AddressOptions{}, Standing{Version: 2}, ip, "192.168.0.10:8377", "http://192.168.0.10:8377", FromFound, ""},
		"켜기 전에 user add를 했다":        {AddressOptions{}, v3(1, "", ""), ip, "192.168.0.10:8377", "http://192.168.0.10:8377", FromFound, ""},
		"전과 같은 IP":                  {AddressOptions{}, v3(1, "http://192.168.0.10:8377", FromFound), ip, "192.168.0.10:8377", "http://192.168.0.10:8377", FromFound, ""},
		"IP가 바뀌었다":                  {AddressOptions{}, v3(1, "http://192.168.0.9:8377", FromFound), ip, "192.168.0.10:8377", "http://192.168.0.10:8377", FromFound, "http://192.168.0.9:8377"},
		"localhost로 돌던 서버는 내려가도 된다": {AddressOptions{}, v3(1, "http://localhost:8377", FromFound), "", "127.0.0.1:8377", "http://localhost:8377", FromFound, ""},
		"계정 없는 서버는 전에 찾았어도 내려간다":    {AddressOptions{}, v3(0, "http://192.168.0.9:8377", FromFound), "", "127.0.0.1:8377", "http://localhost:8377", FromFound, "http://192.168.0.9:8377"},

		// --listen을 주면 그대로 듣고 주소가 따른다
		"listen이 자기 컴퓨터":         {AddressOptions{Listen: "127.0.0.1:9000"}, empty, ip, "127.0.0.1:9000", "http://localhost:9000", FromFound, ""},
		"listen이 localhost":      {AddressOptions{Listen: "LocalHost:9000"}, empty, ip, "LocalHost:9000", "http://localhost:9000", FromFound, ""},
		"listen이 [::1]":          {AddressOptions{Listen: "[::1]:9000"}, empty, ip, "[::1]:9000", "http://localhost:9000", FromFound, ""},
		"listen이 한 IP":           {AddressOptions{Listen: "203.0.113.10:9000"}, empty, ip, "203.0.113.10:9000", "http://203.0.113.10:9000", FromFound, ""},
		"listen이 빈 호스트":          {AddressOptions{Listen: ":9000"}, empty, ip, ":9000", "http://192.168.0.10:9000", FromFound, ""},
		"listen이 0.0.0.0":        {AddressOptions{Listen: "0.0.0.0:80"}, empty, ip, "0.0.0.0:80", "http://192.168.0.10", FromFound, ""},
		"listen이 [::]":           {AddressOptions{Listen: "[::]:443", TLS: true}, empty, ip, "[::]:443", "https://192.168.0.10", FromFound, ""},
		"listen이 모든 주소인데 IP가 없다": {AddressOptions{Listen: ":9000"}, empty, "", ":9000", "http://localhost:9000", FromFound, ""},
		"listen이 이름":             {AddressOptions{Listen: "mem.example.com:9000"}, empty, ip, "mem.example.com:9000", "http://mem.example.com:9000", FromFound, ""},
		"한 IP로 들으면 못 찾아도 된다":     {AddressOptions{Listen: "203.0.113.10:8377"}, v3(1, "http://192.168.0.9:8377", FromFound), "", "203.0.113.10:8377", "http://203.0.113.10:8377", FromFound, "http://192.168.0.9:8377"},
	} {
		d, err := Decide(c.o, c.now, found(c.ip))
		public := ""
		if d.Public != nil {
			public = d.Public.String()
		}
		if err != nil || d.Listen != c.listen || public != c.public || d.From != c.from || d.Was != c.was {
			t.Errorf("%s: listen %q public %q from %q was %q err %v", name, d.Listen, public, d.From, d.Was, err)
		}
	}
}

// 주지 않은 --public-url을 탓하면 사람이 고칠 것을 못 찾는다.
func TestDecide_주소로_만들_수_없는_listen은_listen을_가리킨다(t *testing.T) {
	for _, listen := range []string{"[fe80::1%en0]:8377", "mem_host:8377", "192.168.0.10:http", "127.0.0.1", "127.0.0.1:0"} {
		d, err := Decide(AddressOptions{Listen: listen}, Standing{}, found("192.168.0.10"))
		if err == nil || !strings.Contains(err.Error(), "--listen "+listen) {
			t.Errorf("%s: %+v %v", listen, d, err)
		}
	}
	for listen, want := range map[string]string{"[::ffff:0.0.0.0]:8377": "http://192.168.0.10:8377", "[::ffff:203.0.113.10]:8377": "http://203.0.113.10:8377", "[2001:DB8:0::1]:8377": "http://[2001:db8::1]:8377"} {
		if d, err := Decide(AddressOptions{Listen: listen}, Standing{}, found("192.168.0.10")); err != nil || d.Public.String() != want || d.Listen != listen {
			t.Errorf("%s: %+v %v", listen, d, err)
		}
	}
}

func TestDecide_쓰던_서버는_IP를_못_찾으면_localhost로_내려가지_않는다(t *testing.T) {
	now := Standing{Version: 3, Accounts: 1, Address: "http://192.168.0.10:8377", From: FromFound}
	for _, o := range []AddressOptions{{}, {Listen: ":8377"}} {
		if d, err := Decide(o, now, found("")); !errors.Is(err, ErrNoIP) || d.Public != nil {
			t.Errorf("%+v: %+v %v", o, d, err)
		}
	}
}

func TestDecide_읽을_수_없는_값은_오류다(t *testing.T) {
	for name, c := range map[string]struct {
		o   AddressOptions
		now Standing
	}{
		"길이 붙은 --public-url": {AddressOptions{PublicURL: "https://mem.example.com/x"}, Standing{}},
		"사용자 정보":             {AddressOptions{PublicURL: "https://u:p@mem.example.com"}, Standing{}},
		"저장한 주소가 깨졌다":        {AddressOptions{}, Standing{Version: 3, Address: "mem.example.com", From: FromGiven}},
		"포트 없는 --listen":     {AddressOptions{Listen: "127.0.0.1"}, Standing{}},
		"잡기 전의 포트 0":         {AddressOptions{Listen: "127.0.0.1:0"}, Standing{}},
	} {
		if d, err := Decide(c.o, c.now, found("192.168.0.10")); err == nil {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

func TestLocalAddr_쓸_수_없는_주소는_찾은_것이_아니다(t *testing.T) {
	// 자기 컴퓨터로 맞춘 소켓의 자기 주소는 루프백이라 다른 기기에 줄 수 없다. 패킷은 나가지 않는다.
	if ip, ok := localAddr("udp4", "127.0.0.1:9"); ok {
		t.Errorf("루프백을 받았다: %v", ip)
	}
	if ip, ok := localAddr("udp4", "주소가 아닌 글"); ok {
		t.Errorf("%v", ip)
	}
	if ip, ok := FindIP(); ok && (!ip.IsValid() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast()) {
		t.Errorf("%v", ip)
	}
}

// 계획 「구조 1」의 버전 3 꼴.
const lookSchema3 = `
CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT NOT NULL, name_key TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL, password_hash TEXT NOT NULL DEFAULT '',
  state       TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','waiting','stopped')),
  state_at    INTEGER NOT NULL DEFAULT 0,
  admin       INTEGER NOT NULL DEFAULT 0,
  note        TEXT NOT NULL DEFAULT '',
  signup_from TEXT NOT NULL DEFAULT '');
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
`

// 0.28.0의 users.
const lookSchema2 = `
CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT NOT NULL, name_key TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL, disabled_at INTEGER NOT NULL DEFAULT 0, password_hash TEXT NOT NULL DEFAULT '');
`

// lookData makes a data folder whose server.db has what statements say.
func lookData(t *testing.T, statements string) string {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(statements); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLook_버전_1_2_3_4의_계정_수와_저장한_주소(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	v1, err := os.ReadFile(filepath.Join("testdata", "accounts-v1.sql"))
	if err != nil {
		t.Fatal(err)
	}
	v1Dir := lookData(t, string(v1))
	var v1Accounts int
	if err := openDB(t, filepath.Join(v1Dir, "server.db")).QueryRow(`SELECT count(*) FROM users`).Scan(&v1Accounts); err != nil || v1Accounts == 0 {
		t.Fatal(v1Accounts, err)
	}
	const two = `INSERT INTO users (id, name, name_key, created_at) VALUES ('u-1','a','a',1), ('u-2','b','b',2);`
	for name, c := range map[string]struct {
		dir  string
		want Standing
	}{
		"버전 1": {v1Dir, Standing{Version: 1, Accounts: v1Accounts}},
		"버전 2": {lookData(t, lookSchema2+two+`PRAGMA user_version=2;`), Standing{Version: 2, Accounts: 2}},
		"버전 3": {lookData(t, lookSchema3+two+`INSERT INTO settings VALUES ('address','https://mem.example.com'), ('address_from','given'), ('signup','open');
			PRAGMA user_version=3;`), Standing{Version: 3, Accounts: 2, Address: "https://mem.example.com", From: FromGiven}},
		"버전 4": {lookData(t, lookSchema3+two+`INSERT INTO settings VALUES ('address_from','found'); PRAGMA user_version=4;`),
			Standing{Version: 4, Accounts: 2, From: FromFound}},
		"버전 3의 빈 설정":   {lookData(t, lookSchema3+`PRAGMA user_version=3;`), Standing{Version: 3}},
		"표를 만들기 전의 파일": {lookData(t, ``), Standing{}},
	} {
		got, err := Look(c.dir)
		if err != nil || got != c.want {
			t.Errorf("%s: %+v %v, 바라는 것 %+v", name, got, err, c.want)
		}
		if v := userVersion(t, filepath.Join(c.dir, "server.db")); v != c.want.Version {
			t.Errorf("%s: 들여다본 뒤의 버전 %d", name, v)
		}
	}
}

func TestLook_파일이_없을_때만_새_서버다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := filepath.Join(t.TempDir(), "data")
	if got, err := Look(dir); err != nil || got != (Standing{}) {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("들여다보기가 폴더를 만들었다: %v", err)
	}

	damaged := t.TempDir()
	if err := os.WriteFile(filepath.Join(damaged, "server.db"), []byte("SQLite가 아닌 글"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{
		"깨진 파일":             damaged,
		"폴더 자리의 파일":         file,
		"users가 없는 버전 2":    lookData(t, `PRAGMA user_version=2;`),
		"settings가 없는 버전 3": lookData(t, lookSchema2+`PRAGMA user_version=3;`),
	} {
		if got, err := Look(dir); err == nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if _, err := Look(lookData(t, `PRAGMA user_version=5;`)); !errors.Is(err, ErrNewerAccounts) {
		t.Errorf("더 새 버전: %v", err)
	}
	if accountsVersion > lookNewest || settingsSince > lookNewest {
		t.Errorf("Look이 지금의 버전 %d를 읽지 못한다", accountsVersion)
	}
}
