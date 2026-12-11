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
	var appended []string
	var heads []*table
	var headEdits, subs []edit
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
			if !owned(nt.name) {
				continue
			}
			text := nd.src[nt.headerStart:nd.elemEnd(nt)]
			if child := od.firstChild(nt.keys); child != nil {
				if !strings.HasSuffix(text, "\n") {
					text += "\n"
				}
				heads = append(heads, nt)
				headEdits = append(headEdits, edit{child.prefixStart, child.prefixStart, text})
				continue
			}
			if at, ok := od.subtreeEnd(nt.keys); ok {
				subs = append(subs, edit{at, at, insertionFor(od.src, at, nd.block(nt))})
				continue
			}
			appended = append(appended, nd.src[nt.prefixStart:nt.headerStart]+text)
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
	edits = append(edits, subs...)
	first := len(edits)
	for _, k := range byDepth(heads) {
		edits = append(edits, headEdits[k])
	}
	for i := first; i < len(edits); i++ {
		if rendersBefore(old, edits, i) {
			edits[i].text = "\n" + edits[i].text
		}
	}
	if len(appended) > 0 {
		edits = append(edits, appendTables(old, appended, edits))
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
	return mergeElems(od, nd, od.elems[name], nd.elems[name], name, len(od.src), owned, edits)
}

func mergeElems(od, nd *doc, oe, ne []*table, name string, emptyAnchor int, owned func(string) bool, edits *[]edit) error {
	if len(ne) == 0 {
		for _, e := range oe {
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
			*edits = append(*edits, edit{pos, pos, insertionFor(od.src, pos, block)})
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
			*edits = append(*edits, edit{o.prefixStart, od.elemEnd(o), ""})
		}
	}
	end := od.elemEnd(ot)
	for _, name := range order {
		if owned(name) && len(oGroups[name]) > 0 {
			if err := mergeElems(od, nd, oGroups[name], nGroups[name], name, end, owned, edits); err != nil {
				return err
			}
		}
	}
	for _, c := range inserts {
		pos := childAnchor(od, ot, oTabs, c.name)
		*edits = append(*edits, edit{pos, pos, insertionFor(od.src, pos, nd.block(c))})
	}
	for _, name := range order {
		if owned(name) && len(oGroups[name]) == 0 {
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

func trailerStart(src string) int {
	end := len(src)
	for end > 0 {
		start := strings.LastIndexByte(src[:end-1], '\n') + 1
		line := strings.TrimSpace(src[start:end])
		if line != "" && !strings.HasPrefix(line, "#") {
			return end
		}
		end = start
	}
	return 0
}

func appendTables(old string, blocks []string, edits []edit) edit {
	pos := trailerStart(old)
	for _, e := range edits {
		if e.start < pos && pos < e.end {
			pos = e.end
		}
	}
	var b strings.Builder
	if pos > 0 && old[pos-1] != '\n' {
		b.WriteString("\n")
	}
	for _, block := range blocks {
		b.WriteString(block)
		if !strings.HasSuffix(block, "\n") {
			b.WriteString("\n")
		}
	}
	return edit{pos, pos, b.String()}
}

func (d *doc) firstChild(keys []string) *table {
	for _, t := range d.tables[1:] {
		if t.parent == nil && len(t.keys) > len(keys) && slices.Equal(t.keys[:len(keys)], keys) {
			return t
		}
	}
	return nil
}

func (d *doc) subtreeEnd(keys []string) (int, bool) {
	for n := len(keys) - 1; n > 0; n-- {
		end := -1
		for _, t := range d.tables[1:] {
			if t.parent == nil && len(t.keys) >= n && slices.Equal(t.keys[:n], keys[:n]) {
				end = max(end, d.elemEnd(t))
			}
		}
		if end >= 0 {
			return end, true
		}
	}
	return 0, false
}

func byDepth(heads []*table) []int {
	order := make([]int, len(heads))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return len(heads[order[a]].keys) < len(heads[order[b]].keys) })
	return order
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
