package codexhook

import (
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"
)

type TableKey struct {
	Key   string
	Value string
}

func TOMLString(s string) string { return formatTOMLString(s) }

func MergeTables(existing, file, root string, names []string, missing func(entry map[string]any) []TableKey) (string, bool, error) {
	text := strings.TrimPrefix(existing, utf8BOM)
	if strings.TrimSpace(text) == "" {
		text = ""
	}
	var decoded map[string]any
	if _, err := toml.Decode(text, &decoded); err != nil {
		return "", false, fmt.Errorf("%s is not valid TOML: %w", file, err)
	}
	doc := parseTOMLDoc(text)
	tables, err := subTable(doc, decoded, []string{root}, root, file)
	if err != nil {
		return "", false, err
	}
	changed := false
	for _, name := range names {
		path := []string{root, name}
		entry, err := subTable(doc, tables, path, root+"."+name, file)
		if err != nil {
			return "", false, err
		}
		for _, kv := range missing(entry) {
			doc.setTableKey(path, kv)
			changed = true
		}
	}
	if !changed {
		return "", false, nil
	}
	return finalizeTOMLEdit(doc.render())
}

func subTable(doc tomlDoc, parent map[string]any, path []string, shown, file string) (map[string]any, error) {
	v, ok := parent[path[len(path)-1]]
	if !ok {
		return nil, nil
	}
	table, ok := v.(map[string]any)
	if !ok || doc.isNonStandardTable(path) {
		return nil, fmt.Errorf("`%s` in %s is not a table", shown, file)
	}
	return table, nil
}

func (d *tomlDoc) setTableKey(path []string, kv TableKey) {
	full := append(append([]string(nil), path...), kv.Key)
	value := " " + kv.Value
	if d.replaceEntryValue(full, value) {
		return
	}
	entry := tomlEntry{
		keys:     []string{kv.Key},
		rawKeys:  []string{kv.Key},
		fullKeys: full,
		beforeEq: kv.Key + " =",
		afterEq:  value,
		newline:  "\n",
	}
	for i := range d.sections {
		sec := &d.sections[i]
		if !sec.isArray && equalPath(sec.path, path) {
			ensureSectionEndsWithNewline(sec)
			sec.entries = append(sec.entries, entry)
			return
		}
	}
	if d.insertDottedKey(path, kv.Key, value) {
		return
	}
	at := len(d.sections)
	for i, sec := range d.sections {
		if hasPathPrefix(sec.path, path[:1]) {
			at = i + 1
		}
	}
	prefix := ""
	if at > 0 {
		ensureSectionEndsWithNewline(&d.sections[at-1])
		prefix = "\n"
	} else if n := len(d.rootEntries); n > 0 {
		if d.rootEntries[n-1].newline == "" {
			d.rootEntries[n-1].newline = "\n"
		}
		prefix = "\n"
	}
	raw := []string{d.rawSegmentFor(path[:1], formatTOMLKey(path[0])), formatTOMLKey(path[1])}
	sec := tomlSection{
		prefix:     prefix,
		headerLine: "[" + strings.Join(raw, ".") + "]\n",
		path:       path,
		rawPath:    raw,
		entries:    []tomlEntry{entry},
	}
	d.sections = append(d.sections, tomlSection{})
	copy(d.sections[at+1:], d.sections[at:])
	d.sections[at] = sec
}
