package memory

import (
	_ "embed"
	"strconv"
	"strings"
	"sync"
)

// 이 실행 파일이 만드는 DB의 꼴. 훅은 호출마다 새 프로세스라, 열 때마다 메모리 DB를 이전해 꼴을 읽으면 그 비용을 매번 낸다. 그래서
// 꼴을 글 파일로 담는다. 파일이 이전 결과와 같은지는 시험이 본다(schema_shape_test.go). 해시가 아니라 목록인 까닭: 옛 판이 만든 DB는
// 표가 더 남아 있어, 담긴 것이 빠졌는지만 볼 수 있다(lacks).

// schemaShapeText is the shape migrate gives: a version= line, then one sorted line per object (type:name) and
// column (table.column).
//
//go:embed schema_shape.txt
var schemaShapeText string

// wantShape is schemaShapeText read once. The caller does not change its maps.
var wantShape = sync.OnceValue(func() schemaShape {
	sh := schemaShape{objects: map[string]bool{}, columns: map[string]bool{}}
	for line := range strings.Lines(schemaShapeText) {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "version="); ok {
			sh.version, _ = strconv.Atoi(v)
		} else if strings.Contains(line, ":") {
			sh.objects[line] = true
		} else if line != "" {
			sh.columns[line] = true
		}
	}
	return sh
})
