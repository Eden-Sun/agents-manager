package tomltext

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

type edit struct {
	start, end int
	text       string
}

var elementKeys = [][]string{{"id"}, {"name", "host"}, {"label", "path"}, {"name"}, {"label"}}

func endWithNewline(src string) string {
	if src != "" && !strings.HasSuffix(src, "\n") {
		return src + "\n"
	}
	return src
}

func Merge(old, next string, owned func(path string) bool) (string, error) {
	old = endWithNewline(old)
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
		if nd.find(ot.name) != nil || !owned(ot.name) {
			continue
		}
		if !ot.holdsUnowned(owned) && !hasDescendant(nd, ot.name) {
			if od.rangeHasForeign(ot) {
				return "", ErrUnsupported
			}
			edits = append(edits, edit{ot.prefixStart, od.elemEnd(ot), ""})
			continue
		}
		if err := mergeElement(od, nd, ot, &table{name: ot.name}, ot.name, owned, &edits); err != nil {
			return "", err
		}
	}
	for _, name := range groupNames(od, nd) {
		if err := mergeGroup(od, nd, name, owned, &edits); err != nil {
			return "", err
		}
	}
	first := len(edits)
	pls, err := placements(od, nd, owned)
	if err != nil {
		return "", err
	}
	for _, pl := range pls {
		edits = append(edits, placeEdit(od, nd, pl))
	}
	for i, pl := range pls {
		if pl.head && rendersBefore(old, edits, first+i) {
			edits[first+i].text = "\n" + edits[first+i].text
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
	if _, wasEntry := od.tables[0].lookup(name); len(od.elems[name]) == 0 && !wasEntry {
		return nil
	}
	return mergeElems(od, nd, od.elems[name], nd.elems[name], name, od.tables[0].bodyEnd, owned, edits)
}

func mergeElems(od, nd *doc, oe, ne []*table, name string, emptyAnchor int, owned func(string) bool, edits *[]edit) error {
	if len(ne) == 0 {
		for _, e := range oe {
			if od.rangeHasForeign(e) {
				return ErrUnsupported
			}
			*edits = append(*edits, edit{e.prefixStart, od.elemEnd(e), ""})
		}
		return nil
	}
	matched := make([]int, len(ne))
	used := make([]bool, len(oe))
	last := -1
	reordered := false
	for k, n := range ne {
		matched[k] = matchElement(od.src, nd.src, oe, used, n)
		if matched[k] >= 0 {
			if matched[k] <= last {
				reordered = true
			}
			last = matched[k]
		}
	}
	if reordered {
		return reorderElems(od, nd, oe, ne, matched, name, owned, edits)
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
			if od.rangeHasForeign(e) {
				return ErrUnsupported
			}
			*edits = append(*edits, edit{e.prefixStart, od.elemEnd(e), ""})
		}
	}
	for k, n := range ne {
		if matched[k] >= 0 {
			continue
		}
		block := nd.block(n)
		pos, after := anchorFor(od, oe, ne, matched, k, emptyAnchor)
		if after {
			*edits = append(*edits, edit{pos, pos, block})
		} else {
			if pos == 0 {
				block = strings.TrimLeft(block, "\n")
			}
			*edits = append(*edits, edit{pos, pos, block})
		}
	}
	return nil
}

func reorderElems(od, nd *doc, oe, ne []*table, matched []int, name string, owned func(string) bool, edits *[]edit) error {
	for i := 0; i+1 < len(oe); i++ {
		if od.elemEnd(oe[i]) != oe[i+1].prefixStart {
			return ErrUnsupported
		}
	}
	start, end := oe[0].prefixStart, od.elemEnd(oe[len(oe)-1])
	var b strings.Builder
	for k, n := range ne {
		var piece string
		if matched[k] < 0 {
			piece = nd.block(n)
		} else {
			o := oe[matched[k]]
			var local []edit
			if err := mergeElement(od, nd, o, n, name, owned, &local); err != nil {
				return err
			}
			from, to := o.prefixStart, od.elemEnd(o)
			for i := range local {
				local[i].start -= from
				local[i].end -= from
			}
			text, err := applyRaw(od.src[from:to], local)
			if err != nil {
				return err
			}
			piece = text
		}
		if k == 0 && start == 0 {
			piece = strings.TrimLeft(piece, "\n")
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteString("\n")
		}
		b.WriteString(piece)
	}
	*edits = append(*edits, edit{start, end, b.String()})
	return nil
}

func anchorFor(od *doc, oe []*table, ne []*table, matched []int, k int, emptyAnchor int) (int, bool) {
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
	return emptyAnchor, true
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
	oTabs, oGroups, order := splitChildren(od.children(ot), nil)
	nTabs, nGroups, order := splitChildren(nd.children(nt), order)
	var inserts []*table
	for _, c := range nTabs {
		var match *table
		for _, o := range oTabs {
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
			inserts = append(inserts, c)
		}
	}
	for _, o := range oTabs {
		found := false
		for _, c := range nTabs {
			found = found || c.name == o.name
		}
		if !found && owned(o.name) {
			if hasDescendant(nd, o.name) {
				if err := mergeElement(od, nd, o, &table{name: o.name}, o.name, owned, edits); err != nil {
					return err
				}
				continue
			}
			if od.rangeHasForeign(o) {
				return ErrUnsupported
			}
			*edits = append(*edits, edit{o.prefixStart, od.elemEnd(o), ""})
		}
	}
	end := od.elemEnd(ot)
	wasEntry := func(name string) bool {
		_, ok := ot.lookup(strings.TrimPrefix(name, ot.name+"."))
		return ok
	}
	for _, name := range order {
		if owned(name) && (len(oGroups[name]) > 0 || wasEntry(name)) {
			if err := mergeElems(od, nd, oGroups[name], nGroups[name], name, ot.bodyEnd, owned, edits); err != nil {
				return err
			}
		}
	}
	for _, c := range inserts {
		pos := childAnchor(od, ot, oTabs, c.name)
		*edits = append(*edits, edit{pos, pos, nd.block(c)})
	}
	for _, name := range order {
		if owned(name) && len(oGroups[name]) == 0 && !wasEntry(name) {
			if err := mergeElems(od, nd, nil, nGroups[name], name, end, owned, edits); err != nil {
				return err
			}
		}
	}
	return nil
}

func splitChildren(children []*table, order []string) ([]*table, map[string][]*table, []string) {
	var tabs []*table
	groups := map[string][]*table{}
	for _, c := range children {
		if !c.aot {
			tabs = append(tabs, c)
			continue
		}
		if !slices.Contains(order, c.name) {
			order = append(order, c.name)
		}
		groups[c.name] = append(groups[c.name], c)
	}
	return tabs, groups, order
}

func childAnchor(od *doc, ot *table, siblings []*table, name string) int {
	for i := strings.LastIndex(name, "."); i > len(ot.name); i = strings.LastIndex(name[:i], ".") {
		prefix := name[:i]
		pos := -1
		for _, o := range siblings {
			if o.name == prefix || strings.HasPrefix(o.name, prefix+".") {
				pos = max(pos, od.elemEnd(o))
			}
		}
		if pos >= 0 {
			return pos
		}
	}
	return od.elemEnd(ot)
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
			full := joinPath(path, oe.key)
			if strings.Contains(od.src[oe.prefixStart:oe.lineStart], "#") && slices.ContainsFunc(nd.tables, func(t *table) bool { return t.name == full }) {
				return ErrUnsupported
			}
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
		return edit{pos, pos, line}
	}
	if ot.root {
		return edit{0, 0, line}
	}
	return edit{ot.headerEnd, ot.headerEnd, line}
}

func (t *table) holdsUnowned(owned func(string) bool) bool {
	for _, e := range t.entries {
		if !owned(joinPath(t.name, e.key)) {
			return true
		}
	}
	return false
}

func rendersBefore(src string, edits []edit, i int) bool {
	pos := edits[i].start
	var before []edit
	for j, e := range edits {
		if e.end <= pos && (e.start < pos || j < i) {
			before = append(before, e)
		}
	}
	text, err := applyRaw(src[:pos], before)
	return err != nil || strings.TrimSpace(text) != ""
}

func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func apply(src string, edits []edit) (string, error) {
	out, err := applyRaw(src, edits)
	if err != nil {
		return "", err
	}
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, nil
}

func applyRaw(src string, edits []edit) (string, error) {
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
	return b.String(), nil
}

func hasDescendant(d *doc, name string) bool {
	prefix := name + "."
	for _, t := range d.tables {
		if strings.HasPrefix(t.name, prefix) {
			return true
		}
	}
	return false
}

func (d *doc) rangeHasForeign(e *table) bool {
	end := d.elemEnd(e)
	for _, t := range d.tables {
		if t.root || t == e || t.prefixStart < e.prefixStart || t.prefixStart >= end {
			continue
		}
		if !d.inSubtree(t, e) {
			return true
		}
	}
	return false
}

func (d *doc) inSubtree(t, e *table) bool {
	for p := t; p != nil; p = p.parent {
		if p == e {
			return true
		}
	}
	return false
}
