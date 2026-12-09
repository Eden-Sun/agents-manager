package tomltext

import (
	"fmt"
	"sort"
	"strings"
)

type edit struct {
	start, end int
	text       string
}

var elementKeys = [][]string{{"id"}, {"name", "host"}, {"label", "path"}, {"name"}, {"label"}}

func Merge(old, next string, owned func(path string) bool) (string, error) {
	od, err := scan(old)
	if err != nil {
		return "", err
	}
	nd, err := scan(next)
	if err != nil {
		return "", err
	}
	var edits []edit
	if err := mergeTable(od, nd, od.tables[0], nd.tables[0], "", owned, &edits); err != nil {
		return "", err
	}
	for _, nt := range nd.tables[1:] {
		if nt.parent != nil || nt.aot {
			continue
		}
		if _, clash := od.tables[0].lookup(nt.name); clash {
			return "", ErrUnsupported
		}
		ot := od.find(nt.name)
		if ot == nil {
			if owned(nt.name) {
				edits = append(edits, edit{len(old), len(old), appendBlock(old, nd.src[nt.headerStart:nd.elemEnd(nt)])})
			}
			continue
		}
		if err := mergeElement(od, nd, ot, nt, nt.name, owned, &edits); err != nil {
			return "", err
		}
	}
	for _, ot := range od.tables[1:] {
		if ot.parent != nil || ot.aot {
			continue
		}
		if nd.find(ot.name) == nil && owned(ot.name) {
			edits = append(edits, edit{ot.prefixStart, od.elemEnd(ot), ""})
		}
	}
	for _, name := range groupNames(od, nd) {
		if err := mergeGroup(od, nd, name, owned, &edits); err != nil {
			return "", err
		}
	}
	return apply(old, edits)
}

func groupNames(od, nd *doc) []string {
	seen := map[string]bool{}
	var names []string
	for _, n := range append(append([]string{}, od.order...), nd.order...) {
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	return names
}

func mergeGroup(od, nd *doc, name string, owned func(string) bool, edits *[]edit) error {
	if !owned(name) {
		return nil
	}
	oe, ne := od.elems[name], nd.elems[name]
	if len(ne) == 0 {
		for _, e := range oe {
			*edits = append(*edits, edit{e.prefixStart, od.elemEnd(e), ""})
		}
		return nil
	}
	matched := make([]int, len(ne))
	used := make([]bool, len(oe))
	last := -1
	for k, n := range ne {
		matched[k] = matchElement(od.src, nd.src, oe, used, n)
		if matched[k] >= 0 {
			if matched[k] <= last {
				return ErrUnsupported
			}
			last = matched[k]
		}
	}
	for k, n := range ne {
		if matched[k] < 0 {
			continue
		}
		if err := mergeElement(od, nd, oe[matched[k]], n, name, owned, edits); err != nil {
			return err
		}
	}
	for i, e := range oe {
		if !used[i] {
			*edits = append(*edits, edit{e.prefixStart, od.elemEnd(e), ""})
		}
	}
	for k, n := range ne {
		if matched[k] >= 0 {
			continue
		}
		block := nd.src[n.headerStart:nd.elemEnd(n)]
		if !strings.HasSuffix(block, "\n") {
			block += "\n"
		}
		pos, after := anchorFor(od, oe, ne, matched, k)
		if after {
			*edits = append(*edits, edit{pos, pos, insertionFor(od.src, pos, block)})
		} else {
			*edits = append(*edits, edit{pos, pos, block})
		}
	}
	return nil
}

func anchorFor(od *doc, oe []*table, ne []*table, matched []int, k int) (int, bool) {
	for j := k - 1; j >= 0; j-- {
		if matched[j] >= 0 {
			return od.elemEnd(oe[matched[j]]), true
		}
	}
	for j := k + 1; j < len(ne); j++ {
		if matched[j] >= 0 {
			return oe[matched[j]].prefixStart, false
		}
	}
	if len(oe) > 0 {
		return oe[0].prefixStart, false
	}
	return len(od.src), true
}

func matchElement(oldSrc, nextSrc string, oe []*table, used []bool, n *table) int {
	for _, keys := range elementKeys {
		want, ok := fieldValues(nextSrc, n, keys)
		if !ok {
			continue
		}
		for i, t := range oe {
			if used[i] {
				continue
			}
			have, ok := fieldValues(oldSrc, t, keys)
			if ok && slicesEqual(have, want) {
				used[i] = true
				return i
			}
		}
	}
	return -1
}

func fieldValues(src string, t *table, keys []string) ([]string, bool) {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		e, ok := t.lookup(k)
		if !ok {
			return nil, false
		}
		v, ok := decodeScalar(src[e.valStart:e.valEnd])
		s, isStr := v.(string)
		if !ok || !isStr {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func mergeElement(od, nd *doc, ot, nt *table, path string, owned func(string) bool, edits *[]edit) error {
	if err := mergeTable(od, nd, ot, nt, path, owned, edits); err != nil {
		return err
	}
	oc, nc := od.children(ot), nd.children(nt)
	for _, c := range nc {
		var match *table
		for _, o := range oc {
			if o.name == c.name {
				match = o
			}
		}
		if match != nil {
			if err := mergeElement(od, nd, match, c, c.name, owned, edits); err != nil {
				return err
			}
			continue
		}
		if owned(c.name) {
			block := nd.src[c.headerStart:nd.elemEnd(c)]
			if !strings.HasSuffix(block, "\n") {
				block += "\n"
			}
			pos := od.elemEnd(ot)
			*edits = append(*edits, edit{pos, pos, insertionFor(od.src, pos, block)})
		}
	}
	for _, o := range oc {
		found := false
		for _, c := range nc {
			found = found || c.name == o.name
		}
		if !found && owned(o.name) {
			*edits = append(*edits, edit{o.prefixStart, od.elemEnd(o), ""})
		}
	}
	return nil
}

func mergeTable(od, nd *doc, ot, nt *table, path string, owned func(string) bool, edits *[]edit) error {
	for _, ne := range nt.entries {
		full := joinPath(path, ne.key)
		if od.find(full) != nil {
			return ErrUnsupported
		}
		oe, ok := ot.lookup(ne.key)
		if !ok {
			if owned(full) {
				*edits = append(*edits, insertEntry(ot, od, nd, ne))
			}
			continue
		}
		if owned(full) && !sameValue(od.src[oe.valStart:oe.valEnd], nd.src[ne.valStart:ne.valEnd]) {
			*edits = append(*edits, edit{oe.valStart, oe.valEnd, nd.src[ne.valStart:ne.valEnd]})
		}
	}
	for _, oe := range ot.entries {
		if _, ok := nt.lookup(oe.key); !ok && owned(joinPath(path, oe.key)) {
			*edits = append(*edits, edit{oe.prefixStart, oe.lineEnd, ""})
		}
	}
	return nil
}

func insertEntry(ot *table, od, nd *doc, ne entry) edit {
	line := nd.src[ne.lineStart:ne.lineEnd]
	if !strings.HasSuffix(line, "\n") {
		line += "\n"
	}
	if n := len(ot.entries); n > 0 {
		pos := ot.entries[n-1].lineEnd
		return edit{pos, pos, insertionFor(od.src, pos, line)}
	}
	if ot.root {
		return edit{0, 0, line}
	}
	return edit{ot.headerEnd, ot.headerEnd, line}
}

func appendBlock(old, block string) string {
	if old != "" && !strings.HasSuffix(old, "\n") {
		return "\n" + block
	}
	return block
}

func insertionFor(src string, pos int, line string) string {
	if pos > 0 && src[pos-1] != '\n' {
		return "\n" + line
	}
	return line
}

func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func apply(src string, edits []edit) (string, error) {
	sort.SliceStable(edits, func(i, j int) bool {
		if edits[i].start != edits[j].start {
			return edits[i].start < edits[j].start
		}
		return edits[i].end < edits[j].end
	})
	var b strings.Builder
	at := 0
	for _, e := range edits {
		if e.start < at {
			return "", fmt.Errorf("tomltext: overlapping edits")
		}
		b.WriteString(src[at:e.start])
		b.WriteString(e.text)
		at = e.end
	}
	b.WriteString(src[at:])
	out := b.String()
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, nil
}
