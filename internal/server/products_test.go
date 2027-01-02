package server

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/place"
)

func pairsOf(products map[string]string) (out []cloudapi.ProductPair) {
	for key, product := range products {
		out = append(out, cloudapi.ProductPair{Key: key, Product: product})
	}
	return out
}

// device is a new connection of u that writes.
func device(t *testing.T, a *Accounts, u User, name string) Identity {
	t.Helper()
	token, _ := connect(t, a, u.ID, name)
	id, err := a.Authenticate(token)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func say(t *testing.T, a *Accounts, id Identity, products map[string]string) {
	t.Helper()
	if err := a.SetProducts(id, pairsOf(products)); err != nil {
		t.Fatal(err)
	}
}

func wantProducts(t *testing.T, a *Accounts, what string, u User, want map[string]string) {
	t.Helper()
	if got, err := a.ProductPairs(u.ID); err != nil || !maps.Equal(got, want) {
		t.Errorf("%s: %v %v, 바라는 것 %v", what, got, err, want)
	}
}

// saidAt is when each pair of device was said.
func saidAt(t *testing.T, a *Accounts, device string) map[string]int64 {
	t.Helper()
	rows, err := a.db.Query(`SELECT key, at FROM product_pairs WHERE device_id=?`, device)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var key string
		var at int64
		if err := rows.Scan(&key, &at); err != nil {
			t.Fatal(err)
		}
		out[key] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

const (
	webRepo = "github.com/acme/web"
	apiRepo = "github.com/acme/api"
	docRepo = "github.com/acme/doc"
)

// 모두 새로 적으면, 짝 하나를 고친 컴퓨터의 옛 짝이 다른 컴퓨터가 나중에 말한 것을 이긴다.
func TestSetProducts_통째로_바꾸고_그대로인_짝의_때는_남긴다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	id := device(t, a, u, "노트북")
	say(t, a, id, map[string]string{webRepo: "shop", apiRepo: "shop", docRepo: "docs"})
	first := saidAt(t, a, id.Device)
	c.t = c.t.Add(time.Hour)
	say(t, a, id, map[string]string{webRepo: "shop", apiRepo: "backend", "/home/ha/app": "app"})
	got := saidAt(t, a, id.Device)
	now := c.t.UnixMilli()
	if want := map[string]int64{webRepo: first[webRepo], apiRepo: now, "/home/ha/app": now}; len(first) != 3 || !maps.Equal(got, want) {
		t.Errorf("%v, 바라는 것 %v", got, want)
	}
	wantProducts(t, a, "바꾼 뒤", u, map[string]string{webRepo: "shop", apiRepo: "backend", "@" + id.Device + "/home/ha/app": "app"})
	say(t, a, id, nil)
	wantProducts(t, a, "빈 목록을 보낸 뒤", u, map[string]string{})
}

// 기억의 적용 대상과 같은 꼴이어야 화면이 짝을 찾는다.
func TestProductPairs_폴더에는_보낸_컴퓨터를_붙인다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	one, two := device(t, a, u, "노트북"), device(t, a, u, "데스크톱")
	want := map[string]string{webRepo: "shop"}
	for id, product := range map[Identity]string{one: "app", two: "other"} {
		sent := map[string]string{webRepo: "shop"}
		for _, folder := range []string{"/home/ha/app", "C:/src/app", "//server/share"} {
			sent[folder] = product
			scope, _ := place.ToDevice("project:"+folder, "", id.Device)
			want[strings.TrimPrefix(scope, "project:")] = product
		}
		say(t, a, id, sent)
		if at := saidAt(t, a, id.Device); len(at) != 4 || at["/home/ha/app"] == 0 {
			t.Errorf("키를 온 그대로 두지 않았다: %v", at)
		}
	}
	wantProducts(t, a, "같은 경로의 두 컴퓨터", u, want)
	wantProducts(t, a, "다른 계정", addUser(t, a, "Min"), map[string]string{})
}

func TestProductPairs_여러_연결이_다르게_말하면_나중_것이고_해제하면_남은_것이다(t *testing.T) {
	for _, step := range []time.Duration{time.Hour, 0, -time.Hour} { // 시계가 멈추거나 뒤로 가도 나중에 온 것이 나중이다
		a, c, _ := newAccounts(t)
		u := addUser(t, a, "하영")
		one, two, silent := device(t, a, u, "노트북"), device(t, a, u, "데스크톱"), device(t, a, u, "거실")
		name := "시계 " + step.String()
		say(t, a, one, map[string]string{webRepo: "shop", apiRepo: "shop"})
		c.t = c.t.Add(step)
		say(t, a, two, map[string]string{webRepo: "store"})
		wantProducts(t, a, name, u, map[string]string{webRepo: "store", apiRepo: "shop"})
		c.t = c.t.Add(step)
		say(t, a, silent, nil)
		say(t, a, one, map[string]string{webRepo: "shop", apiRepo: "shop"}) // 같은 말을 다시 해도 새 말이 아니다
		wantProducts(t, a, name+", 말이 없는 연결", u, map[string]string{webRepo: "store", apiRepo: "shop"})
		if err := a.Revoke(u.ID, two.Device); err != nil {
			t.Fatal(err)
		}
		wantProducts(t, a, name+", 나중 것을 해제", u, map[string]string{webRepo: "shop", apiRepo: "shop"})
	}
}

// 말하기, 해제, 시계를 무작위로 섞어도: 키마다 살아 있는 연결이 가장 나중에 바꿔 말한 것이 보인다.
func TestProductPairs_무작위로_섞어도_가장_나중에_바꿔_말한_것이다(t *testing.T) {
	a, c, _ := newAccounts(t)
	r := rand.New(rand.NewPCG(4, 2027))
	type said struct {
		product string
		turn    int
	}
	model := map[Identity]map[string]said{}
	u := addUser(t, a, "하영")
	other := device(t, a, addUser(t, a, "Min"), "노트북")
	say(t, a, other, map[string]string{webRepo: "theirs"})
	keys := []string{webRepo, apiRepo, docRepo, "/home/ha/app", "C:/src"}
	for turn := range 300 {
		c.t = c.t.Add(time.Duration(r.IntN(5)-2) * time.Second)
		if len(model) < 3 {
			model[device(t, a, u, "컴퓨터")] = map[string]said{}
		}
		ids := slices.SortedFunc(maps.Keys(model), func(x, y Identity) int { return strings.Compare(x.Device, y.Device) })
		id := ids[r.IntN(len(ids))]
		if r.IntN(12) == 0 {
			if err := a.Revoke(u.ID, id.Device); err != nil {
				t.Fatal(err)
			}
			delete(model, id)
		} else {
			now, sent := map[string]said{}, map[string]string{}
			for _, key := range keys {
				if r.IntN(3) == 0 {
					continue
				}
				product := fmt.Sprintf("p%d", r.IntN(3))
				sent[key], now[key] = product, said{product, turn}
				if was := model[id][key]; was.product == product {
					now[key] = was
				}
			}
			say(t, a, id, sent)
			model[id] = now
		}
		want, turns := map[string]string{}, map[string]int{}
		for id, pairs := range model {
			for key, s := range pairs {
				if place.IsFolder(key) {
					key = place.DeviceKey(id.Device, key)
				}
				if at, ok := turns[key]; !ok || s.turn > at {
					want[key], turns[key] = s.product, s.turn
				}
			}
		}
		wantProducts(t, a, fmt.Sprintf("차례 %d", turn), u, want)
		if t.Failed() {
			return
		}
	}
}

func TestSetProducts_쓰는_컴퓨터가_아니면_아무것도_바꾸지_않는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	stopped := addUser(t, a, "Min")
	lowered, ended, off := device(t, a, u, "거실"), device(t, a, u, "옛 기기"), device(t, a, stopped, "노트북")
	for _, id := range []Identity{lowered, off} {
		say(t, a, id, map[string]string{webRepo: "shop"})
	}
	if err := errors.Join(a.SetAccess(u.ID, lowered.Device, AccessRead), a.Revoke(u.ID, ended.Device), a.SetDisabled(stopped.ID, true)); err != nil {
		t.Fatal(err)
	}
	app := connected(t, a, userWith(t, a, "Sol", goodPassword).Name, appGrant(AccessWrite))
	appID, err := a.AuthenticateApp(app.Access)
	if err != nil {
		t.Fatal(err)
	}
	mixed := device(t, a, u, "서재")
	mixed.User = stopped.ID
	before := rowsOf(t, a.db, nil)
	for name, c := range map[string]struct {
		id   Identity
		want error
	}{
		"토큰을 확인한 뒤 읽기 전용이 된 연결": {lowered, ErrReadOnly},
		"그사이 해제한 연결":            {ended, ErrUnauthorized},
		"그사이 멈춘 계정":             {off, ErrUnauthorized},
		"앱":                     {appID, ErrUnauthorized},
		"다른 계정의 연결":             {mixed, ErrUnauthorized},
	} {
		if err := a.SetProducts(c.id, pairsOf(map[string]string{apiRepo: "shop"})); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	sameRows(t, "거절한 짝", before, rowsOf(t, a.db, nil))
}

func manyPairs(n int) (out []cloudapi.ProductPair) {
	for i := range n {
		out = append(out, cloudapi.ProductPair{Key: fmt.Sprintf("github.com/acme/r%d", i), Product: "shop"})
	}
	return out
}

func TestProductsHTTP_거절하는_입력은_아무것도_바꾸지_않고_키를_남기지_않는다(t *testing.T) {
	w := newWeb(t)
	token, u, d := w.deviceOf("하영")
	put := func(token string, body any) (int, string) {
		t.Helper()
		return w.do("PUT", cloudapi.PathProducts, token, body, nil)
	}
	good := cloudapi.ProductPair{Key: webRepo, Product: "shop"}
	if st, code := put(token, cloudapi.ProductsIn{Pairs: []cloudapi.ProductPair{good}}); st != 200 {
		t.Fatal(st, code)
	}
	reader, _, rd := w.deviceOf("하영")
	w.lower(u, rd)
	const secret = "github.com/acme/secret-plan"
	before := w.accountRows(d.ID)
	in := func(pairs ...cloudapi.ProductPair) cloudapi.ProductsIn {
		return cloudapi.ProductsIn{Pairs: append([]cloudapi.ProductPair{{Key: secret, Product: "plan"}}, pairs...)}
	}
	for name, c := range map[string]struct {
		token  string
		body   any
		status int
		code   string
	}{
		"읽기 전용 연결":     {reader, in(), 403, cloudapi.CodeReadOnly},
		"토큰 없음":        {"", in(), 401, cloudapi.CodeUnauthorized},
		"너무 많은 짝":      {token, in(manyPairs(cloudapi.MaxProductPairs)...), 400, cloudapi.CodeBadRequest},
		"겹친 키":         {token, in(good, cloudapi.ProductPair{Key: webRepo, Product: "store"}), 400, cloudapi.CodeBadRequest},
		"똑같이 겹친 짝":     {token, in(good, good), 400, cloudapi.CodeBadRequest},
		"제품 이름이 아닌 글":  {token, in(cloudapi.ProductPair{Key: webRepo, Product: "secret plan"}), 400, cloudapi.CodeBadRequest},
		"다른 컴퓨터의 폴더":   {token, in(cloudapi.ProductPair{Key: "@" + rd.ID + "/home/ha/secret-plan", Product: "shop"}), 400, cloudapi.CodeBadRequest},
		"저장소도 폴더도 아니다": {token, in(cloudapi.ProductPair{Key: "secret-plan", Product: "shop"}), 400, cloudapi.CodeBadRequest},
		"JSON이 아닌 본문":  {token, `{"pairs":[{"key":"` + secret + `"`, 400, cloudapi.CodeBadRequest},
		"너무 큰 본문":      {token, in(cloudapi.ProductPair{Key: "/" + strings.Repeat("a", cloudapi.MaxBody), Product: "shop"}), 413, cloudapi.CodeTooLarge},
	} {
		if st, code := put(c.token, c.body); st != c.status || code != c.code {
			t.Errorf("%s: %d %s", name, st, code)
		}
	}
	sameRows(t, "거절한 요청", before, w.accountRows(d.ID))
	if strings.Contains(w.log.String(), "secret") || !strings.Contains(w.log.String(), "PUT "+cloudapi.PathProducts+" 400") {
		t.Errorf("기록:\n%s", w.log)
	}
	if st, code := put(token, cloudapi.ProductsIn{Pairs: manyPairs(cloudapi.MaxProductPairs)}); st != 200 {
		t.Errorf("가장 많은 짝: %d %s", st, code)
	}
	if got, err := w.accounts.ProductPairs(u.ID); err != nil || len(got) != cloudapi.MaxProductPairs {
		t.Errorf("%d %v", len(got), err)
	}
}

// 답의 글은 w.do가 버리므로 따로 읽는다.
func TestProductsHTTP_거절한_답에_키가_없다(t *testing.T) {
	w := newWeb(t)
	token, _, _ := w.deviceOf("하영")
	req, err := http.NewRequest("PUT", w.url+cloudapi.PathProducts, strings.NewReader(`{"pairs":[{"key":"secret-plan","product":"shop"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body bytes.Buffer
	if _, err := body.ReadFrom(res.Body); err != nil || res.StatusCode != 400 || strings.Contains(body.String(), "secret") {
		t.Errorf("%d %s %v", res.StatusCode, body.String(), err)
	}
}

// 컴퓨터는 제 짝의 해시와 견주어 다를 때만 보낸다. 다시 연결하면 빈 목록의 해시라 다시 보낸다.
func TestChanges_쓰는_연결에만_제_짝의_해시를_준다(t *testing.T) {
	w := newWeb(t)
	one, u, d := w.deviceOf("하영")
	two, _, _ := w.deviceOf("하영")
	reader, _, rd := w.deviceOf("하영")
	tag := func(what, token string, want *string) {
		t.Helper()
		var out cloudapi.ChangesOut
		if st, code := w.do("GET", cloudapi.PathChanges, token, nil, &out); st != 200 || (out.Products == nil) != (want == nil) || want != nil && *out.Products != *want {
			t.Errorf("%s: %d %s %v, 바라는 것 %v", what, st, code, out.Products, want)
		}
	}
	none := cloudapi.ProductsTag(nil)
	tag("아직 보내지 않은 연결", one, &none)
	pairs := []cloudapi.ProductPair{{Key: webRepo, Product: "shop"}, {Key: "/home/ha/app", Product: "app"}}
	if st, code := w.do("PUT", cloudapi.PathProducts, one, cloudapi.ProductsIn{Pairs: pairs}, nil); st != 200 {
		t.Fatal(st, code)
	}
	sent := cloudapi.ProductsTag(pairs)
	tag("보낸 연결", one, &sent)
	tag("보내지 않은 다른 연결", two, &none)
	w.do("PUT", cloudapi.PathProducts, reader, cloudapi.ProductsIn{Pairs: pairs}, nil)
	w.lower(u, rd)
	tag("읽기 전용이 된 연결", reader, nil)

	if err := w.accounts.Revoke(u.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	again, back, err := w.accounts.ConnectAgain(newCode(t, w.accounts, u.ID), "노트북", d.ID)
	if err != nil || back.ID != d.ID {
		t.Fatal(back, err)
	}
	tag("해제했다가 이어 쓰는 연결", again, &none)
}

func TestRevoke_해제한_연결의_짝은_지워지고_남은_줄도_읽지_않는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	keeper := device(t, a, u, "노트북")
	for name, end := range map[string]func(id Identity) error{
		"명령":   func(id Identity) error { return a.Revoke(u.ID, id.Device) },
		"다른 이": func(id Identity) error { return a.RevokeFrom(keeper, id.Device) },
		"스스로":  func(id Identity) error { return a.RevokeFrom(id, id.Device) },
	} {
		id := device(t, a, u, "옛 기기")
		say(t, a, id, map[string]string{webRepo: "shop"})
		if err := end(id); err != nil {
			t.Fatal(err)
		}
		if at := saidAt(t, a, id.Device); len(at) != 0 {
			t.Errorf("%s: 짝이 남았다 %v", name, at)
		}
		if _, err := a.db.Exec(`INSERT INTO product_pairs VALUES(?, ?, 'shop', 1)`, id.Device, webRepo); err != nil {
			t.Fatal(err)
		}
		wantProducts(t, a, name, u, map[string]string{})
	}
}

func TestDeleteUser_짝도_지우고_다른_계정의_짝은_남긴다(t *testing.T) {
	a, _, dir := newAccounts(t)
	stays, goes := addUser(t, a, "하영"), addUser(t, a, "Min")
	say(t, a, device(t, a, stays, "노트북"), map[string]string{webRepo: "shop"})
	say(t, a, device(t, a, goes, "노트북"), map[string]string{"github.com/acme/secret-plan": "plan"})
	say(t, a, device(t, a, goes, "데스크톱"), map[string]string{"/home/min/secret-plan": "plan"})
	if err := errors.Join(a.SetDisabled(goes.ID, true), a.DeleteUser(goes.ID)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM product_pairs`); n != 1 {
		t.Errorf("남은 짝 %d", n)
	}
	wantProducts(t, a, "남은 계정", stays, map[string]string{webRepo: "shop"})
	for _, file := range []string{"server.db", "server.db-wal"} { // 저장소의 이름이 파일의 빈 곳에도 남지 않는다
		if data, err := os.ReadFile(filepath.Join(dir, file)); err == nil && bytes.Contains(data, []byte("secret-plan")) {
			t.Errorf("%s에 키가 남았다", file)
		}
	}
}

// 다른 프로세스가 연결을 바꾸는 트랜잭션을 쥐고 있는 동안 짝이 온다. 짝은 그 커밋을 기다렸다가 바뀐 것을 보고 쓴다: 먼저 본 권한이나
// 먼저 읽은 짝으로 쓰면 해제한 연결의 짝이 남거나 두 번 보낸 것이 섞인다.
func TestSetProducts_기다리는_사이_바뀐_연결을_다시_본다(t *testing.T) {
	a, b, _ := twoAccounts(t)
	u := addUser(t, a, "하영")
	admin := addUser(t, a, "Sol")
	if err := errors.Join(a.SetAdmin(admin.ID, true), a.SetAdmin(u.ID, false)); err != nil {
		t.Fatal(err)
	}
	sent := map[string]string{webRepo: "shop"}
	for name, c := range map[string]struct {
		change func(tx *sql.Tx, device string) error
		err    error
		left   map[string]string
	}{
		"해제":     {func(tx *sql.Tx, device string) error { return b.revoke(tx, u.ID, device) }, ErrUnauthorized, map[string]string{}},
		"읽기 전용":  {func(tx *sql.Tx, device string) error { return b.setAccess(tx, u.ID, device, AccessRead) }, ErrReadOnly, map[string]string{apiRepo: "old"}},
		"계정을 멈춤": {func(tx *sql.Tx, _ string) error { return b.setStopped(tx, u.ID, true) }, ErrUnauthorized, map[string]string{apiRepo: "old"}},
		"다른 짝": {func(tx *sql.Tx, device string) error {
			_, err := tx.Exec(`INSERT INTO product_pairs VALUES(?, ?, 'docs', 1)`, device, docRepo)
			return err
		}, nil, sent},
	} {
		id := device(t, a, u, "노트북")
		say(t, a, id, map[string]string{apiRepo: "old"})
		got := make(chan error, 1)
		if err := b.inTx(func(tx *sql.Tx) error {
			if err := c.change(tx, id.Device); err != nil {
				return err
			}
			go func() { got <- a.SetProducts(id, pairsOf(sent)) }()
			select {
			case err := <-got:
				return fmt.Errorf("쓰기 차례를 기다리지 않았다: %v", err)
			case <-time.After(50 * time.Millisecond): // 트랜잭션 밖에서 먼저 읽는 잘못이 있으면 그사이 읽는다
				return nil
			}
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := <-got; !errors.Is(err, c.err) {
			t.Errorf("%s: %v, 바라는 것 %v", name, err, c.err)
		}
		left, err := productsOf(a.db, id.Device)
		if want := pairsOf(c.left); err != nil || !slices.Equal(left, want) {
			t.Errorf("%s: 남은 짝 %v %v, 바라는 것 %v", name, left, err, want)
		}
		if err := a.SetDisabled(u.ID, false); err != nil {
			t.Fatal(err)
		}
		_ = a.Revoke(u.ID, id.Device)
	}
}

// 한 연결이 두 번 보낸 것이 겹치면 하나가 통째로 남는다.
func TestSetProducts_함께_보낸_두_목록은_섞이지_않는다(t *testing.T) {
	a, b, _ := twoAccounts(t)
	u := addUser(t, a, "하영")
	id := device(t, a, u, "노트북")
	first, second := map[string]string{webRepo: "one", apiRepo: "one"}, map[string]string{webRepo: "two", docRepo: "two"}
	for range 25 {
		together(func() { say(t, a, id, first) }, func() { say(t, b, id, second) })
		if got, err := a.ProductPairs(u.ID); err != nil || !maps.Equal(got, first) && !maps.Equal(got, second) {
			t.Fatalf("섞였다: %v %v", got, err)
		}
	}
}
