package server

import (
	"database/sql"
	"errors"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/place"
)

// 제품과 저장소의 짝: 어느 저장소와 폴더가 어느 제품의 것인지는 컴퓨터의 설정에만 있어, 컴퓨터가 알려 준 것을 연결마다 둔다
// (product_pairs).
//
// 지키는 것:
//   - 연결은 제 짝만 바꾼다. 한 번에 통째로 바꾸고, 거절하면 하나도 바꾸지 않는다.
//   - 여러 연결이 한 저장소를 다르게 말하면 나중에 말한 것이 보인다. 같은 말을 다시 한 것은 새 말이 아니다: at을 그대로 둔다. 모두
//     새로 적으면, 짝 하나를 고친 컴퓨터의 옛 짝이 다른 컴퓨터가 그 뒤에 말한 것을 이긴다.
//   - at은 그 계정의 어느 줄보다도 크다. 시계가 뒤로 가거나 같은 때에 둘이 와도 온 차례대로다.
//   - 키는 온 그대로 두고 읽을 때 컴퓨터를 붙인다(place.DeviceKey). 그래야 컴퓨터가 보낸 것과 해시가 같다.
//   - 해제한 연결의 짝은 없다. 해제하는 트랜잭션이 지우고, 짝을 쓰는 트랜잭션은 해제됐는지를 그 안에서 본다.
//   - 키는 저장소의 이름과 폴더의 경로다. 오류와 기록에 싣지 않는다.

// errPairs refuses the pairs of a request that cannot be kept (cloudapi.ProductsIn). It does not say which one.
var errPairs = errors.New("the product pairs are not good")

// SetProducts has pairs be all that the connection id says of its products. Only a device that may write now says any:
// ErrReadOnly, ErrUnauthorized. errPairs when they are not as cloudapi.ProductsIn has them. With an error nothing was changed.
func (a *Accounts) SetProducts(id Identity, pairs []cloudapi.ProductPair) error {
	if len(pairs) > cloudapi.MaxProductPairs {
		return errPairs
	}
	said := make(map[string]string, len(pairs))
	for _, p := range pairs {
		if _, twice := said[p.Key]; twice || !cloudapi.ValidPair(p) {
			return errPairs
		}
		said[p.Key] = p.Product
	}
	return a.inTx(func(tx *sql.Tx) error {
		if err := mayManage(tx, id); err != nil {
			return err
		}
		before, err := productsOf(tx, id.Device)
		if err != nil {
			return err
		}
		was := make(map[string]string, len(before))
		for _, p := range before {
			was[p.Key] = p.Product
			if _, still := said[p.Key]; still {
				continue
			}
			if _, err := tx.Exec(`DELETE FROM product_pairs WHERE device_id=? AND key=?`, id.Device, p.Key); err != nil {
				return err
			}
		}
		var last int64
		if err := tx.QueryRow(`SELECT ifnull(max(p.at), 0) FROM product_pairs p JOIN devices d ON d.id=p.device_id WHERE d.user_id=?`, id.User).Scan(&last); err != nil {
			return err
		}
		at := max(a.Now().UnixMilli(), last+1)
		for key, product := range said {
			if was[key] == product {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO product_pairs(device_id, key, product, at) VALUES(?,?,?,?)
				ON CONFLICT(device_id, key) DO UPDATE SET product=excluded.product, at=excluded.at`, id.Device, key, product, at); err != nil {
				return err
			}
		}
		return nil
	})
}

// ProductsTag is the cloudapi.ProductsTag of what the connection id said last, that of no pairs when it said none.
func (a *Accounts) ProductsTag(id Identity) (string, error) {
	pairs, err := productsOf(a.db, id.Device)
	if err != nil {
		return "", err
	}
	return cloudapi.ProductsTag(pairs), nil
}

// ProductPairs are the products of the repositories and folders of the account user, as its connections say. A key is what the
// scope of a memory has after "project:": a git remote key, or the folder of one computer (place.DeviceKey). Of connections
// that say different products of one repository, the one that said so last is right. It checks no caller.
func (a *Accounts) ProductPairs(user string) (map[string]string, error) {
	rows, err := a.db.Query(`SELECT p.device_id, p.key, p.product FROM product_pairs p JOIN devices d ON d.id=p.device_id
		WHERE d.user_id=? AND d.revoked_at=0 ORDER BY p.at, p.device_id, p.key`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var device, key, product string
		if err := rows.Scan(&device, &key, &product); err != nil {
			return nil, err
		}
		if place.IsFolder(key) {
			key = place.DeviceKey(device, key)
		}
		out[key] = product // 나중 것이 앞의 것을 덮는다
	}
	return out, rows.Err()
}

// productsOf are the pairs of one connection as it sent them, by key.
func productsOf(q interface {
	Query(query string, args ...any) (*sql.Rows, error)
}, device string) ([]cloudapi.ProductPair, error) {
	rows, err := q.Query(`SELECT key, product FROM product_pairs WHERE device_id=? ORDER BY key`, device)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cloudapi.ProductPair
	for rows.Next() {
		var p cloudapi.ProductPair
		if err := rows.Scan(&p.Key, &p.Product); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// dropProducts forgets what the connection device said of its products.
func dropProducts(tx *sql.Tx, device string) error {
	_, err := tx.Exec(`DELETE FROM product_pairs WHERE device_id=?`, device)
	return err
}
