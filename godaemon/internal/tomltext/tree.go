package tomltext

import (
	"fmt"
	"slices"
	"strings"
)

type treeKey struct {
	name, repr string
	pre, suf   *string
	dotPre     string
	dotSuf     string
}

type treeValue struct {
	text     string
	pre, suf string
}

type treeItem struct {
	val  *treeValue
	tbl  *treeTable
	rows []*treeTable
}

type treeSlot struct {
	key  treeKey
	item treeItem
}

type treeTable struct {
	implicit, dotted bool
	pos              int
	pre, suf         *string
	slots            []*treeSlot
}

type treeDoc struct {
	root    *treeTable
	trailer string
}

func (t *treeTable) slot(name string) *treeSlot {
	for _, s := range t.slots {
		if s.key.name == name {
			return s
		}
	}
	return nil
}

func (t *treeTable) str(name string) (string, bool) {
	s := t.slot(name)
	if s == nil || s.item.val == nil {
		return "", false
	}
	v, ok := decodeScalar(s.item.val.text)
	out, isStr := v.(string)
	return out, ok && isStr
}

func parseTree(src string) (*treeDoc, error) {
	src = strings.TrimPrefix(src, "\xef\xbb\xbf")
	root := &treeTable{}
	cur, pos, start := root, 0, 0
	for p := start; p < len(src); {
		q := skipBlanks(src, p)
		if q >= len(src) {
			break
		}
		switch src[q] {
		case '\n':
			p = q + 1
			continue
		case '\r', '#':
			p = lineEnd(src, q)
			continue
		}
		lead := src[start:q]
		var err error
		if src[q] == '[' {
			pos++
			cur, p, err = root.parseHeader(src, q, pos, lead)
		} else {
			p, err = cur.parseEntry(src, q, lead)
		}
		if err != nil {
			return nil, err
		}
		start = p
	}
	return &treeDoc{root: root, trailer: src[start:]}, nil
}

func treeKeys(src string, p int) ([]treeKey, int, error) {
	var keys []treeKey
	for {
		q := skipBlanks(src, p)
		_, after, err := parseKey(src, q)
		if err != nil {
			return nil, 0, err
		}
		repr := src[q:after]
		name := repr
		if repr[0] == '"' || repr[0] == '\'' {
			v, ok := decodeScalar(repr)
			if name, _ = v.(string); !ok {
				return nil, 0, fmt.Errorf("tomltext: malformed quoted key")
			}
		}
		end := skipBlanks(src, after)
		keys = append(keys, treeKey{name: name, repr: repr, dotPre: src[p:q], dotSuf: src[after:end]})
		if end >= len(src) || src[end] != '.' {
			first, last := &keys[0], &keys[len(keys)-1]
			pre, suf := first.dotPre, last.dotSuf
			first.dotPre, last.dotSuf = "", ""
			last.pre, last.suf = &pre, &suf
			return keys, end, nil
		}
		p = end + 1
	}
}

func restOfLine(src string, p int) (string, int, error) {
	end, next := len(src), len(src)
	if i := strings.IndexByte(src[p:], '\n'); i >= 0 {
		end, next = p+i, p+i+1
	}
	rest := strings.TrimSuffix(src[p:end], "\r")
	if t := strings.TrimLeft(rest, " \t"); t != "" && t[0] != '#' {
		return "", 0, fmt.Errorf("tomltext: unexpected %q at the end of a line", t)
	}
	return rest, next, nil
}

func (t *treeTable) descend(keys []treeKey, dotted bool) (*treeTable, error) {
	for _, k := range keys {
		s := t.slot(k.name)
		if s == nil {
			next := &treeTable{implicit: true, dotted: dotted}
			t.slots = append(t.slots, &treeSlot{key: k, item: treeItem{tbl: next}})
			t = next
			continue
		}
		switch {
		case s.item.val != nil:
			return nil, fmt.Errorf("tomltext: `%s` is not a table", k.name)
		case s.item.tbl == nil:
			t = s.item.rows[len(s.item.rows)-1]
		case dotted && !s.item.tbl.implicit:
			return nil, fmt.Errorf("tomltext: duplicate key `%s`", k.name)
		default:
			t = s.item.tbl
		}
	}
	return t, nil
}

func (t *treeTable) parseHeader(src string, q, pos int, lead string) (*treeTable, int, error) {
	open, closing := 1, "]"
	if strings.HasPrefix(src[q:], "[[") {
		open, closing = 2, "]]"
	}
	keys, after, err := treeKeys(src, q+open)
	if err != nil {
		return nil, 0, err
	}
	if !strings.HasPrefix(src[after:], closing) {
		return nil, 0, fmt.Errorf("tomltext: malformed table header")
	}
	suf, next, err := restOfLine(src, after+len(closing))
	if err != nil {
		return nil, 0, err
	}
	parent, err := t.descend(keys[:len(keys)-1], false)
	if err != nil {
		return nil, 0, err
	}
	key := keys[len(keys)-1]
	s := parent.slot(key.name)
	out := &treeTable{}
	if open == 2 {
		if s == nil {
			s = &treeSlot{key: key}
			parent.slots = append(parent.slots, s)
		} else if s.item.rows == nil {
			return nil, 0, fmt.Errorf("tomltext: duplicate key `%s`", key.name)
		}
		s.item.rows = append(s.item.rows, out)
	} else {
		if s != nil {
			if s.item.tbl == nil || !s.item.tbl.implicit || s.item.tbl.dotted {
				return nil, 0, fmt.Errorf("tomltext: duplicate key `%s`", key.name)
			}
			out = s.item.tbl
			parent.slots = slices.DeleteFunc(parent.slots, func(x *treeSlot) bool { return x == s })
		}
		parent.slots = append(parent.slots, &treeSlot{key: key, item: treeItem{tbl: out}})
	}
	out.implicit, out.pos, out.pre, out.suf = false, pos, &lead, &suf
	return out, next, nil
}

func (t *treeTable) parseEntry(src string, q int, lead string) (int, error) {
	keys, eq, err := treeKeys(src, q)
	if err != nil {
		return 0, err
	}
	if eq >= len(src) || src[eq] != '=' {
		return 0, fmt.Errorf("tomltext: `=` expected after a key")
	}
	from := skipBlanks(src, eq+1)
	_, to, err := parseValue(src, from)
	if err != nil {
		return 0, err
	}
	suf, next, err := restOfLine(src, to)
	if err != nil {
		return 0, err
	}
	path, key := keys[:len(keys)-1], keys[len(keys)-1]
	key.pre = &lead
	if t, err = t.descend(path, true); err != nil {
		return 0, err
	}
	if t.dotted != (len(path) > 0) || t.slot(key.name) != nil {
		return 0, fmt.Errorf("tomltext: duplicate key `%s`", key.name)
	}
	t.slots = append(t.slots, &treeSlot{key: key, item: treeItem{val: &treeValue{text: src[from:to], pre: src[eq+1 : from], suf: suf}}})
	return next, nil
}

type treeRow struct {
	pos  int
	tbl  *treeTable
	path []treeKey
	aot  bool
}

type treeEntry struct {
	path []treeKey
	val  *treeValue
}

func (t *treeTable) entries(parent []treeKey, out []treeEntry) []treeEntry {
	for _, s := range t.slots {
		path := append(slices.Clip(parent), s.key)
		if s.item.val != nil {
			out = append(out, treeEntry{path, s.item.val})
		} else if s.item.tbl != nil && s.item.tbl.dotted {
			out = s.item.tbl.entries(path, out)
		}
	}
	return out
}

func (d *treeDoc) String() string {
	var rows []treeRow
	last := 0
	var visit func(t *treeTable, path []treeKey, aot bool)
	visit = func(t *treeTable, path []treeKey, aot bool) {
		if !t.dotted {
			if t.pos != 0 {
				last = t.pos
			}
			rows = append(rows, treeRow{last, t, path, aot})
		}
		for _, s := range t.slots {
			next := append(slices.Clip(path), s.key)
			if s.item.tbl != nil {
				visit(s.item.tbl, next, false)
			}
			for _, r := range s.item.rows {
				visit(r, next, true)
			}
		}
	}
	visit(d.root, nil, false)
	slices.SortStableFunc(rows, func(a, b treeRow) int { return a.pos - b.pos })
	var out strings.Builder
	first := true
	for _, r := range rows {
		entries := r.tbl.entries(nil, nil)
		if len(r.path) == 0 {
			first = first && len(entries) == 0
		} else if r.aot || !r.tbl.implicit || len(entries) > 0 {
			open, closing, lead := "[", "]", "\n"
			if r.aot {
				open, closing = "[[", "]]"
			}
			if first {
				first, lead = false, ""
			}
			out.WriteString(orDefault(r.tbl.pre, lead) + open + renderKeys(r.path, "") + closing + orDefault(r.tbl.suf, "") + "\n")
		}
		for _, e := range entries {
			out.WriteString(renderKeys(e.path, " ") + "=" + e.val.pre + e.val.text + e.val.suf + "\n")
		}
	}
	return out.String() + d.trailer
}

func orDefault(s *string, def string) string {
	if s == nil {
		return def
	}
	return *s
}

func renderKeys(path []treeKey, suffix string) string {
	leaf := path[len(path)-1]
	var b strings.Builder
	b.WriteString(orDefault(leaf.pre, ""))
	for i, k := range path {
		if i > 0 {
			b.WriteString("." + k.dotPre)
		}
		b.WriteString(k.repr)
		if i+1 < len(path) {
			b.WriteString(k.dotSuf)
		}
	}
	b.WriteString(orDefault(leaf.suf, suffix))
	return b.String()
}
