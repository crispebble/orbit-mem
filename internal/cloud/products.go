package cloud

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// 제품과 저장소의 짝: 어느 저장소와 폴더가 어느 제품의 것인지는 이 컴퓨터의 설정에만 있어, 서버에 알려 준다(cloudapi.ProductsIn).
// 지키는 것:
//   - 사본에 나오는 저장소와 제 폴더만 말한다. 서버가 모르는 저장소와 폴더의 이름은 이 컴퓨터를 떠나지 않는다.
//   - 서버가 가진 짝의 해시를 받을 때마다 사본에 적는다(pull). 같으면 보내지 않는다. 적힌 것이 없으면 아무것도 보내지 않는다:
//     읽기 전용 연결이거나 짝을 모르는 서버거나 아직 받지 않은 연결이다. 사본은 연결이 바뀌면 지워지므로 해시도 함께 없어진다.

// metaProductsTag holds the ChangesOut.Products a replica was last given, "" when it was given none.
const metaProductsTag = "products.tag"

// productsLockWait is how long SendProducts waits for a sync of another process. What it could not send goes after the next.
const productsLockWait = time.Second

// SendProducts tells the server which product of m each repository and folder of the received memories belongs to, when that
// is not what the server last said it has of this connection. m must be the map of a configuration that was read: one with no
// products has the server forget the pairs of this computer. Nothing is sent, with no error, when the device is not connected,
// before a sync, on a read-only connection and to a server that takes no pairs. It changes neither State nor what the
// connection is known to be allowed. A sync of another process that does not end in a moment is ErrBusy.
func (d Dir) SendProducts(ctx context.Context, m place.Map) error {
	a, had, scopes, err := d.productsBasis()
	if err != nil || had == "" {
		return err
	}
	pairs := pairsOf(scopes, a.Device, m)
	tag := cloudapi.ProductsTag(pairs)
	if tag == had {
		return nil
	}
	// d.Client가 아니다: 짝을 거절당한 것으로 연결의 상태를 바꾸지 않는다
	if err := a.Client().do(ctx, http.MethodPut, cloudapi.PathProducts, cloudapi.ProductsIn{Pairs: pairs}, nil); err != nil {
		return err
	}
	return d.keepProductsTag(a, tag)
}

// productsBasis reads the connection, the tag of the server's pairs and the scopes of the memories, those of the memory that
// changed last first. tag is "" when there is nothing to send to or from.
//
// 한 잠금 안에서 읽는다: 따로 읽으면 그 사이 다른 계정으로 로그인했을 때 앞 계정의 저장소 이름이 뒤 계정의 토큰으로 간다.
func (d Dir) productsBasis() (a Account, tag string, scopes []string, err error) {
	unlock, err := d.lock(productsLockWait)
	if err != nil {
		return a, "", nil, err
	}
	defer unlock()
	a, ok, err := d.Account()
	if err != nil || !ok || !exists(d.DB()) {
		return a, "", nil, err
	}
	st, info, err := memory.OpenRead(d.DB())
	if err != nil {
		return a, "", nil, err
	}
	defer st.Close()
	if info.State != memory.SchemaOK {
		return a, "", nil, nil
	}
	if tag = st.StateMeta(metaProductsTag); tag == "" {
		return a, "", nil, nil
	}
	list, err := st.List() // 최근에 바뀐 것부터
	if err != nil {
		return a, "", nil, err
	}
	for _, m := range list {
		scopes = append(scopes, m.Scope)
	}
	return a, tag, scopes, nil
}

// keepProductsTag notes that the server has the pairs of tag now, unless the connection is no longer a.
func (d Dir) keepProductsTag(a Account, tag string) error {
	unlock, err := d.lock(productsLockWait)
	if err != nil {
		return err
	}
	defer unlock()
	if now, ok, err := d.Account(); err != nil || !ok || now.Token != a.Token {
		return err
	}
	st, _, err := memory.OpenWrite(d.DB())
	if err != nil {
		return err
	}
	defer st.Close()
	return st.SetStateMeta(metaProductsTag, tag)
}

// pairsOf are the pairs of the scopes that name a repository, or a folder of the computer device, to which m gives exactly
// one product and that the server takes (cloudapi.ValidPair): one pair it does not take has it refuse them all. Of more than
// cloudapi.MaxProductPairs the first in the order of scopes stay.
func pairsOf(scopes []string, device string, m place.Map) []cloudapi.ProductPair {
	var out []cloudapi.ProductPair
	seen := map[string]bool{}
	on := place.ThisMachine()
	for _, scope := range scopes {
		if len(out) == cloudapi.MaxProductPairs {
			break
		}
		if !strings.HasPrefix(scope, "project:") || seen[scope] {
			continue
		}
		seen[scope] = true
		plain, _, mine := place.FromDevice(scope, "", device)
		key := strings.TrimPrefix(plain, "project:")
		// 컴퓨터의 표시가 없는 폴더는 누구의 것인지 모른다: 보내면 서버가 이 컴퓨터의 폴더로 안다
		if !mine || place.DeviceOf(scope, "") == "" && place.IsFolder(key) {
			continue
		}
		pair := cloudapi.ProductPair{Key: key, Product: place.In(place.Folder{Scope: plain, Machine: on}, m).Product()}
		if cloudapi.ValidPair(pair) { // 제품이 없거나 둘 이상이면 이름이 비어 있다
			out = append(out, pair)
		}
	}
	return out
}
