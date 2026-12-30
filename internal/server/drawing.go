package server

import (
	"math"
	"strings"
	"unicode"
)

// 화면 옆의 그림: Orbit 표식의 궤도로 무엇이 이 사람의 기억에 닿는지를 그린다. 가운데 고리가 기억이고, 오른쪽 위의 자리에
// 그 화면이 말하는 연결이 앉는다. 두 호는 권한이다: 오른쪽 아래의 호가 읽기, 왼쪽 위의 호가 쓰기다. 연결 목록은 안쪽 궤도에
// 쓰는 연결을, 바깥 궤도에 읽기만 하는 연결을 둔다.
//
// 그림은 꾸밈이다. 뜻은 모두 옆의 글에 있어서 읽어 주는 도구에는 숨긴다. CSP가 인라인 style을 막으므로 자리는 SVG의 속성으로 적고,
// 색과 굵기는 style.css가 정한다.

// drawing is what the page draws. The zero value is the mark alone.
type drawing struct {
	Link  string // 호의 모습(linkRead…). 비면 온전한 표식
	One   *node  // 연결 하나의 화면
	Map   bool   // 연결 목록
	Inner []node
	Outer []node
}

const (
	linkRead   = "read"
	linkWrite  = "write"
	linkNone   = "none"   // 아직 고르지 않았거나 이루어지지 않았다
	linkChoose = "choose" // 화면에서 고른 권한을 따른다(style.css의 :has)
	linkEnded  = "ended"  // 자리에서 떨어져 나간다
)

// node is a connection in the drawing.
type node struct {
	ID       string // 비면 목록에 그 줄이 없다
	Label    string
	Initial  string // 앱의 머리글자
	Computer bool
	X, Y     float64
	LabelY   float64 // 자리에서 이름까지. 가운데의 표식을 덮지 않게 바깥쪽에 적는다
	More     int     // 자리가 모자라 그리지 못한 연결의 수
}

const (
	innerOrbit, outerOrbit = 128.0, 232.0 // connections의 그림 안에서
	innerSeats, outerSeats = 5, 8         // 이름이 서로와 궤도의 이름을 덮지 않는 수
	labelColumns           = 14
)

func nodeOf(c connectionView) node {
	n := node{ID: c.ID, Label: cutLabel(c.Name), Computer: !c.App}
	if i := strings.IndexFunc(c.Name, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }); i >= 0 {
		n.Initial = strings.ToUpper(string([]rune(c.Name[i:])[0]))
	}
	return n
}

// cutLabel is name in the columns a seat has for it: a letter of Korean, Chinese or Japanese is as wide as two of the others.
func cutLabel(name string) string {
	columns, cut := 0, len(name)
	for i, r := range name {
		w := 1
		if r >= 0x1100 && unicode.IsLetter(r) {
			w = 2
		}
		if columns+w < labelColumns {
			cut = i + len(string(r))
		}
		columns += w
	}
	if columns <= labelColumns {
		return name
	}
	return name[:cut] + "…"
}

// drawConnections places the connections in use, in the order given.
func drawConnections(cs []connectionView) drawing {
	d := drawing{Map: true}
	for _, c := range cs {
		if c.Writes {
			d.Inner = append(d.Inner, nodeOf(c))
		} else {
			d.Outer = append(d.Outer, nodeOf(c))
		}
	}
	d.Inner = seat(d.Inner, innerSeats, innerOrbit, 0.62)
	d.Outer = seat(d.Outer, outerSeats, outerOrbit, 0.35)
	return d
}

// seat spreads the nodes over an orbit. shift is where the first one is between two seats, counted from the top: 맨 위에는 궤도의
// 이름이 있어 0이면 안 되고, 두 궤도가 다르면 연결이 한 줄로 서지 않는다. 자리가 모자라면 마지막 자리에 남은 수를 적는다.
func seat(nodes []node, seats int, radius, shift float64) []node {
	if len(nodes) > seats {
		nodes = append(nodes[:seats-1:seats-1], node{More: len(nodes) - seats + 1})
	}
	for i := range nodes {
		angle := (float64(i)+shift)/float64(len(nodes))*2*math.Pi - math.Pi/2
		nodes[i].X = math.Round(radius*math.Cos(angle)*10) / 10
		nodes[i].Y = math.Round(radius*math.Sin(angle)*10) / 10
		nodes[i].LabelY = 45
		if nodes[i].Y < 0 {
			nodes[i].LabelY = -34
		}
	}
	return nodes
}
