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

func Merge(old, next string, owned func(path string) bool) (string, error) {
	od, err := scan(old)
	if err != nil {
		return "", err
	}
	nd, err := scan(next)
	if err != nil {
		return "", err
	}
	for _, t := range append(append([]*table{}, od.tables...), nd.tables...) {
		if t.aot {
			return "", ErrUnsupported
		}
	}
	var edits []edit
	if err := mergeTable(od, nd, od.tables[0], nd.tables[0], "", owned, &edits); err != nil {
		return "", err
	}
	for _, nt := range nd.tables[1:] {
		ot := od.find(nt.name)
		if ot == nil {
			if owned(nt.name) {
				edits = append(edits, edit{len(old), len(old), appendBlock(old, nd.src[nt.headerStart:nt.bodyEnd])})
			}
			continue
		}
		if err := mergeTable(od, nd, ot, nt, nt.name, owned, &edits); err != nil {
			return "", err
		}
	}
	for _, ot := range od.tables[1:] {
		if nd.find(ot.name) == nil && owned(ot.name) {
			edits = append(edits, edit{ot.prefixStart, ot.bodyEnd, ""})
		}
	}
	return apply(old, edits)
}

func appendBlock(old, block string) string {
	if old != "" && !strings.HasSuffix(old, "\n") {
		return "\n" + block
	}
	return block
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
