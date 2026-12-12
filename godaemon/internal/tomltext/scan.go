package tomltext

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

var ErrUnsupported = errors.New("tomltext: unsupported layout; fall back to a full rewrite")

type entry struct {
	key                string
	prefixStart        int
	lineStart, lineEnd int
	valStart, valEnd   int
}

type table struct {
	name        string
	keys        []string
	aot         bool
	root        bool
	parent      *table
	prefixStart int
	headerStart int
	headerEnd   int
	bodyEnd     int
	entries     []entry
}

type doc struct {
	src    string
	tables []*table
	elems  map[string][]*table
	order  []*table
}

func (d *doc) children(t *table) []*table {
	var out []*table
	for _, c := range d.tables {
		if c.parent == t {
			out = append(out, c)
		}
	}
	return out
}

func (d *doc) elemEnd(t *table) int {
	end := t.bodyEnd
	for _, c := range d.children(t) {
		end = max(end, d.elemEnd(c))
	}
	return end
}

func (d *doc) block(t *table) string {
	b := d.src[t.prefixStart:d.elemEnd(t)]
	if !strings.HasSuffix(b, "\n") {
		b += "\n"
	}
	return b
}

func (d *doc) find(path []string) *table {
	for _, t := range d.tables {
		if !t.root && !t.aot && t.parent == nil && slices.Equal(t.keys, path) {
			return t
		}
	}
	return nil
}

func (d *doc) hasRootEntry(path []string) bool {
	if len(path) != 1 {
		return false
	}
	_, ok := d.tables[0].lookup(path[0])
	return ok
}

func (t *table) lookup(key string) (entry, bool) {
	for _, e := range t.entries {
		if e.key == key {
			return e, true
		}
	}
	return entry{}, false
}

func scan(src string) (*doc, error) {
	if strings.HasPrefix(src, "\xef\xbb\xbf") {
		return nil, ErrUnsupported
	}
	d := &doc{src: src, elems: map[string][]*table{}}
	root := &table{name: "", root: true, headerStart: -1, headerEnd: 0, bodyEnd: 0}
	d.tables = append(d.tables, root)
	cur := root
	prevEnd := 0
	lastElem := map[string]*table{}
	p := 0
	for p < len(src) {
		lineStart := p
		q := skipBlanks(src, p)
		switch {
		case q >= len(src):
			p = len(src)
		case src[q] == '\n':
			p = q + 1
		case src[q] == '\r' || src[q] == '#':
			p = lineEnd(src, q)
		case src[q] == '[':
			t, end, err := parseHeader(src, lineStart, q)
			if err != nil {
				return nil, err
			}
			t.prefixStart = prevEnd
			if t.aot {
				if outer := nearestElement(lastElem, t.keys); outer != nil {
					t.parent = outer
				} else {
					if _, ok := d.elems[t.name]; !ok {
						d.order = append(d.order, t)
					}
					d.elems[t.name] = append(d.elems[t.name], t)
				}
				for name, element := range lastElem {
					if descendantOf(element.keys, t.keys) {
						delete(lastElem, name)
					}
				}
				lastElem[t.name] = t
			} else {
				t.parent = nearestElement(lastElem, t.keys)
			}
			cur = t
			d.tables = append(d.tables, t)
			prevEnd = end
			p = end
		default:
			key, after, err := parseKey(src, q)
			if err != nil {
				return nil, err
			}
			eq := skipBlanks(src, after)
			if eq >= len(src) || src[eq] != '=' {
				return nil, ErrUnsupported
			}
			valStart, valEnd, err := parseValue(src, skipBlanks(src, eq+1))
			if err != nil {
				return nil, err
			}
			end, err := endOfLine(src, valEnd)
			if err != nil {
				return nil, err
			}
			cur.entries = append(cur.entries, entry{key: key, prefixStart: prevEnd, lineStart: lineStart, lineEnd: end, valStart: valStart, valEnd: valEnd})
			cur.bodyEnd = end
			prevEnd = end
			p = end
		}
	}
	return d, nil
}

func skipBlanks(s string, p int) int {
	for p < len(s) && (s[p] == ' ' || s[p] == '\t') {
		p++
	}
	return p
}

func lineEnd(s string, p int) int {
	for p < len(s) && s[p] != '\n' {
		p++
	}
	if p < len(s) {
		p++
	}
	return p
}

func endOfLine(s string, p int) (int, error) {
	p = skipBlanks(s, p)
	if p < len(s) && s[p] == '#' {
		p = lineEnd(s, p)
		return p, nil
	}
	if p >= len(s) {
		return len(s), nil
	}
	if s[p] == '\r' && p+1 < len(s) && s[p+1] == '\n' {
		return p + 2, nil
	}
	if s[p] == '\n' {
		return p + 1, nil
	}
	return 0, fmt.Errorf("tomltext: unexpected %q after value", s[p])
}

func parseHeader(src string, lineStart, q int) (*table, int, error) {
	aot := strings.HasPrefix(src[q:], "[[")
	open := 1
	if aot {
		open = 2
	}
	keys, after, err := parseKeyPath(src, q+open)
	if err != nil {
		return nil, 0, err
	}
	closing := "]"
	if aot {
		closing = "]]"
	}
	p := skipBlanks(src, after)
	if !strings.HasPrefix(src[p:], closing) {
		return nil, 0, fmt.Errorf("tomltext: malformed table header")
	}
	end, err := endOfLine(src, p+len(closing))
	if err != nil {
		return nil, 0, err
	}
	return &table{name: joinKey(keys), keys: keys, aot: aot, headerStart: lineStart, headerEnd: end, bodyEnd: end}, end, nil
}

func parseKeyPath(src string, p int) ([]string, int, error) {
	var keys []string
	p = skipBlanks(src, p)
	for {
		key, after, err := parseKey(src, p)
		if err != nil {
			return nil, 0, err
		}
		keys = append(keys, key)
		p = skipBlanks(src, after)
		if p < len(src) && src[p] == '.' {
			p = skipBlanks(src, p+1)
			continue
		}
		return keys, p, nil
	}
}

func parseKey(src string, p int) (string, int, error) {
	if p >= len(src) {
		return "", 0, fmt.Errorf("tomltext: key expected")
	}
	if src[p] == '"' || src[p] == '\'' {
		end, err := quotedEnd(src, p)
		if err != nil {
			return "", 0, err
		}
		inner := src[p+1 : end-1]
		if src[p] == '"' {
			unescaped, ok := unescapeBasic(inner)
			if !ok {
				return "", 0, fmt.Errorf("tomltext: malformed quoted key")
			}
			return unescaped, end, nil
		}
		return inner, end, nil
	}
	start := p
	for p < len(src) && isBare(src[p]) {
		p++
	}
	if p == start {
		return "", 0, ErrUnsupported
	}
	return src[start:p], p, nil
}

func isBare(c byte) bool {
	return c == '_' || c == '-' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
}

func quotedEnd(src string, p int) (int, error) {
	q := src[p]
	for i := p + 1; i < len(src); i++ {
		switch {
		case src[i] == '\n':
			return 0, fmt.Errorf("tomltext: newline in quoted key")
		case q == '"' && src[i] == '\\':
			i++
		case src[i] == q:
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("tomltext: unterminated quoted key")
}

func descendantOf(path, parent []string) bool {
	return len(path) > len(parent) && slices.Equal(path[:len(parent)], parent)
}

func nearestElement(lastElem map[string]*table, path []string) *table {
	for i := len(path) - 1; i > 0; i-- {
		if e, ok := lastElem[joinKey(path[:i])]; ok {
			return e
		}
	}
	return nil
}
