package cloudapi

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/place"
)

// PathProducts takes the product pairs of a computer (ProductsIn). A server of before it answers with 404.
const PathProducts = "/v1/products"

// MaxProductPairs is how many pairs one ProductsIn may have.
const MaxProductPairs = 2000

// ProductPair says that the repository or folder Key belongs to Product.
type ProductPair struct {
	// Key is what a scope has after "project:" on the computer that sends it: a git remote key, or the path of a folder of
	// that computer with forward slashes. The server tells the folders of two computers apart by who sent them.
	Key     string `json:"key"`
	Product string `json:"product"`
}

// ProductsIn is every pair the computer knows, in place of all it sent before: one that is not among them is gone, and with
// none the computer has no pairs. The pairs other connections sent stay. It is taken whole or, with status 400, not at all:
// when there are more than MaxProductPairs, two of one Key, or one that is not ValidPair.
type ProductsIn struct {
	Pairs []ProductPair `json:"pairs"`
}

// ProductsTag stands for the whole of pairs, in whatever order they are; no pairs have one too. Both sides work it out with
// this and with nothing else: another way to write the same pairs down would have a computer send them again at every sync.
func ProductsTag(pairs []ProductPair) string {
	sorted := slices.SortedFunc(slices.Values(pairs), func(a, b ProductPair) int {
		return cmp.Or(strings.Compare(a.Key, b.Key), strings.Compare(a.Product, b.Product))
	})
	h := sha256.New()
	for _, p := range sorted { // 길이를 함께 적어, 이어 붙인 글이 같은 다른 짝과 가린다
		fmt.Fprintf(h, "%d:%s%d:%s", len(p.Key), p.Key, len(p.Product), p.Product)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// ValidPair says whether the server takes p: the name of a product, with a git remote key or a folder. The computer leaves
// the others out before it sends, as one of them has the server refuse them all.
//
// 두 쪽의 답이 늘 같아야 한다. 그래서 서버와 컴퓨터의 운영체제에 따라 폴더인지가 갈리는 \\서버\공유 꼴과, JSON을 지나면 다른 글이 되는
// 깨진 글자를 받지 않는다. 범위의 키에는 둘 다 없다. 다른 컴퓨터의 폴더(place.DeviceKey의 @)는 원격 키도 폴더도 아니라 걸린다.
func ValidPair(p ProductPair) bool {
	folder := place.IsFolder(p.Key) && !strings.HasPrefix(p.Key, `\`)
	return place.ValidName(p.Product) && utf8.ValidString(p.Key) && (folder || place.IsRemote(p.Key))
}
