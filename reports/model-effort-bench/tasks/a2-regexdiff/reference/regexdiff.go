package regexdiff

import (
	"sort"
	"strconv"
	"strings"
)

type ast struct {
	op   byte
	mask uint32
	kids []*ast
	min  int
	max  int
}

type parser struct {
	s string
	i int
}

func parse(s string) *ast {
	p := &parser{s: s}
	n := p.expr()
	if p.i != len(s) {
		panic("trailing input in " + s)
	}
	return n
}

func (p *parser) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

func (p *parser) expr() *ast {
	kids := []*ast{p.inter()}
	for p.peek() == '|' {
		p.i++
		kids = append(kids, p.inter())
	}
	if len(kids) == 1 {
		return kids[0]
	}
	return &ast{op: '|', kids: kids}
}

func (p *parser) inter() *ast {
	kids := []*ast{p.concat()}
	for p.peek() == '&' {
		p.i++
		kids = append(kids, p.concat())
	}
	if len(kids) == 1 {
		return kids[0]
	}
	return &ast{op: '&', kids: kids}
}

func (p *parser) concat() *ast {
	var kids []*ast
	for c := p.peek(); c != 0 && c != '|' && c != '&' && c != ')'; c = p.peek() {
		kids = append(kids, p.item())
	}
	return &ast{op: '.', kids: kids}
}

func (p *parser) item() *ast {
	if p.peek() == '!' {
		p.i++
		return &ast{op: '!', kids: []*ast{p.item()}}
	}
	a := p.atom()
	switch p.peek() {
	case '*':
		p.i++
		return &ast{op: 'r', kids: []*ast{a}, min: 0, max: -1}
	case '+':
		p.i++
		return &ast{op: 'r', kids: []*ast{a}, min: 1, max: -1}
	case '?':
		p.i++
		return &ast{op: 'r', kids: []*ast{a}, min: 0, max: 1}
	case '{':
		end := strings.IndexByte(p.s[p.i:], '}') + p.i
		body := p.s[p.i+1 : end]
		p.i = end + 1
		lo, hi, comma := strings.Cut(body, ",")
		m, err := strconv.Atoi(lo)
		if err != nil {
			panic(err)
		}
		n := m
		if comma {
			n = -1
			if hi != "" {
				if n, err = strconv.Atoi(hi); err != nil {
					panic(err)
				}
			}
		}
		return &ast{op: 'r', kids: []*ast{a}, min: m, max: n}
	}
	return a
}

func (p *parser) atom() *ast {
	c := p.peek()
	p.i++
	switch {
	case c >= 'a' && c <= 'z':
		return &ast{op: 'c', mask: 1 << (c - 'a')}
	case c == '.':
		return &ast{op: 'c', mask: 1<<26 - 1}
	case c == '(':
		n := p.expr()
		if p.peek() != ')' {
			panic("missing ) in " + p.s)
		}
		p.i++
		return n
	case c == '[':
		neg := p.peek() == '^'
		if neg {
			p.i++
		}
		var mask uint32
		for p.peek() != ']' {
			lo := p.peek()
			hi := lo
			p.i++
			if p.peek() == '-' {
				p.i++
				hi = p.peek()
				p.i++
			}
			for x := lo; x <= hi; x++ {
				mask |= 1 << (x - 'a')
			}
		}
		p.i++
		if neg {
			mask = ^mask & (1<<26 - 1)
		}
		return &ast{op: 'c', mask: mask}
	}
	panic("unexpected " + string(c) + " in " + p.s)
}

const (
	kEmpty = iota
	kEps
	kClass
	kCat
	kAlt
	kAnd
	kNot
	kStar
	kRep
)

type node struct {
	kind     int
	mask     uint32
	a, b     int
	set      []int
	min, max int
	nullable bool
}

type engine struct {
	nodes []node
	index map[string]int
	deriv map[[2]int]int
}

func newEngine() *engine {
	e := &engine{index: map[string]int{}, deriv: map[[2]int]int{}}
	e.intern(node{kind: kEmpty})
	e.intern(node{kind: kEps, nullable: true})
	return e
}

const (
	idEmpty = 0
	idEps   = 1
)

func (e *engine) intern(n node) int {
	var sb strings.Builder
	sb.WriteString(strconv.Itoa(n.kind))
	sb.WriteByte(':')
	sb.WriteString(strconv.FormatUint(uint64(n.mask), 10))
	for _, v := range []int{n.a, n.b, n.min, n.max} {
		sb.WriteByte(',')
		sb.WriteString(strconv.Itoa(v))
	}
	for _, v := range n.set {
		sb.WriteByte(';')
		sb.WriteString(strconv.Itoa(v))
	}
	key := sb.String()
	if id, ok := e.index[key]; ok {
		return id
	}
	e.nodes = append(e.nodes, n)
	e.index[key] = len(e.nodes) - 1
	return len(e.nodes) - 1
}

func (e *engine) class(mask uint32) int {
	if mask == 0 {
		return idEmpty
	}
	return e.intern(node{kind: kClass, mask: mask})
}

func (e *engine) all() int { return e.not(idEmpty) }

func (e *engine) cat(a, b int) int {
	switch {
	case a == idEmpty || b == idEmpty:
		return idEmpty
	case a == idEps:
		return b
	case b == idEps:
		return a
	}
	if n := e.nodes[a]; n.kind == kCat {
		return e.cat(n.a, e.cat(n.b, b))
	}
	return e.intern(node{kind: kCat, a: a, b: b, nullable: e.nodes[a].nullable && e.nodes[b].nullable})
}

func (e *engine) combine(kind int, ids []int) int {
	all := e.all()
	absorb, unit := all, idEmpty
	if kind == kAnd {
		absorb, unit = idEmpty, all
	}
	seen := map[int]bool{}
	var flat []int
	var mask uint32
	haveMask := false
	var add func(id int) bool
	add = func(id int) bool {
		n := e.nodes[id]
		switch {
		case id == absorb:
			return false
		case id == unit:
			return true
		case n.kind == kind:
			for _, k := range n.set {
				if !add(k) {
					return false
				}
			}
			return true
		case n.kind == kClass:
			if !haveMask {
				mask, haveMask = n.mask, true
			} else if kind == kAlt {
				mask |= n.mask
			} else {
				mask &= n.mask
			}
			return true
		}
		if !seen[id] {
			seen[id] = true
			flat = append(flat, id)
		}
		return true
	}
	for _, id := range ids {
		if !add(id) {
			return absorb
		}
	}
	if haveMask {
		c := e.class(mask)
		if c == absorb {
			return absorb
		}
		if c != unit && !seen[c] {
			flat = append(flat, c)
		}
	}
	if len(flat) == 0 {
		return unit
	}
	if len(flat) == 1 {
		return flat[0]
	}
	sort.Ints(flat)
	nullable := kind == kAnd
	for _, id := range flat {
		if kind == kAlt {
			nullable = nullable || e.nodes[id].nullable
		} else {
			nullable = nullable && e.nodes[id].nullable
		}
	}
	return e.intern(node{kind: kind, set: flat, nullable: nullable})
}

func (e *engine) not(a int) int {
	if n := e.nodes[a]; n.kind == kNot {
		return n.a
	}
	return e.intern(node{kind: kNot, a: a, nullable: !e.nodes[a].nullable})
}

func (e *engine) star(a int) int {
	if a == idEmpty || a == idEps {
		return idEps
	}
	if e.nodes[a].kind == kStar {
		return a
	}
	return e.intern(node{kind: kStar, a: a, nullable: true})
}

func (e *engine) rep(a, m, n int) int {
	switch {
	case n == 0 || a == idEps:
		return idEps
	case a == idEmpty:
		if m == 0 {
			return idEps
		}
		return idEmpty
	case m == 1 && n == 1:
		return a
	}
	return e.intern(node{kind: kRep, a: a, min: m, max: n, nullable: m == 0 || e.nodes[a].nullable})
}

func (e *engine) build(t *ast) int {
	switch t.op {
	case 'c':
		return e.class(t.mask)
	case '.':
		out := idEps
		for i := len(t.kids) - 1; i >= 0; i-- {
			out = e.cat(e.build(t.kids[i]), out)
		}
		return out
	case '|', '&':
		ids := make([]int, len(t.kids))
		for i, k := range t.kids {
			ids[i] = e.build(k)
		}
		if t.op == '|' {
			return e.combine(kAlt, ids)
		}
		return e.combine(kAnd, ids)
	case '!':
		return e.not(e.build(t.kids[0]))
	}
	a := e.build(t.kids[0])
	if t.max < 0 {
		return e.cat(e.rep(a, t.min, t.min), e.star(a))
	}
	return e.rep(a, t.min, t.max)
}

func (e *engine) d(id, c int) int {
	key := [2]int{id, c}
	if v, ok := e.deriv[key]; ok {
		return v
	}
	n := e.nodes[id]
	out := idEmpty
	switch n.kind {
	case kClass:
		if n.mask>>uint(c)&1 == 1 {
			out = idEps
		}
	case kCat:
		out = e.cat(e.d(n.a, c), n.b)
		if e.nodes[n.a].nullable {
			out = e.combine(kAlt, []int{out, e.d(n.b, c)})
		}
	case kAlt, kAnd:
		ids := make([]int, len(n.set))
		for i, k := range n.set {
			ids[i] = e.d(k, c)
		}
		out = e.combine(n.kind, ids)
	case kNot:
		out = e.not(e.d(n.a, c))
	case kStar:
		out = e.cat(e.d(n.a, c), id)
	case kRep:
		out = e.cat(e.d(n.a, c), e.rep(n.a, max(n.min-1, 0), n.max-1))
	}
	e.deriv[key] = out
	return out
}

var (
	nodeBudget int
	lastNodes  int
	lastStates int
	gaveUp     bool
)

func Distinguish(a, b string) (string, bool) {
	e := newEngine()
	gaveUp = false
	defer func() { lastNodes, lastStates = len(e.nodes), len(e.deriv) }()
	type state struct{ a, b int }
	type step struct {
		prev int
		c    byte
	}
	start := state{e.build(parse(a)), e.build(parse(b))}
	if e.nodes[start.a].nullable != e.nodes[start.b].nullable {
		return "", true
	}
	queue := []state{start}
	from := []step{{-1, 0}}
	seen := map[state]bool{start: true}
	for i := 0; i < len(queue); i++ {
		cur := queue[i]
		if nodeBudget > 0 && len(e.nodes) > nodeBudget {
			gaveUp = true
			return "", false
		}
		for c := 0; c < 26; c++ {
			next := state{e.d(cur.a, c), e.d(cur.b, c)}
			if seen[next] {
				continue
			}
			seen[next] = true
			queue = append(queue, next)
			from = append(from, step{i, byte('a' + c)})
			if e.nodes[next.a].nullable != e.nodes[next.b].nullable {
				var out []byte
				for j := len(queue) - 1; j > 0; j = from[j].prev {
					out = append(out, from[j].c)
				}
				for l, r := 0, len(out)-1; l < r; l, r = l+1, r-1 {
					out[l], out[r] = out[r], out[l]
				}
				return string(out), true
			}
		}
	}
	return "", false
}
