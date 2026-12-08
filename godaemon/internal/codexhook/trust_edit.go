package codexhook

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

const utf8BOM = "\xef\xbb\xbf"

type tomlEntry struct {
	prefix        string
	keys          []string
	rawKeys       []string
	dotPrefixes   []string
	fullKeys      []string
	beforeEq      string
	afterEq       string
	newline       string
	isInlineTable bool
}

type tomlSection struct {
	prefix     string
	headerLine string
	path       []string
	rawPath    []string
	isArray    bool
	entries    []tomlEntry
}

type tomlDoc struct {
	rootEntries []tomlEntry
	sections    []tomlSection
	trailing    string
}

func TrustEdit(configText, key, hash string) (string, bool, error) {
	trimmed := strings.TrimPrefix(configText, utf8BOM)
	var decoded map[string]any
	if _, err := toml.Decode(trimmed, &decoded); err != nil {
		return "", false, errors.New("config.toml is not valid TOML")
	}
	if hooksVal, ok := decoded["hooks"]; ok {
		hooksMap, ok := hooksVal.(map[string]any)
		if !ok {
			return "", false, errors.New("`hooks` in config.toml is not a table")
		}
		if stateVal, ok := hooksMap["state"]; ok {
			stateMap, ok := stateVal.(map[string]any)
			if !ok {
				return "", false, errors.New("`state` in config.toml is not a table")
			}
			if entryVal, ok := stateMap[key]; ok {
				if _, ok := entryVal.(map[string]any); !ok {
					return "", false, fmt.Errorf("`%s` in config.toml is not a table", key)
				}
			}
		}
	}

	doc := parseTOMLDoc(trimmed)
	if doc.isNonStandardTable([]string{"hooks"}) {
		return "", false, errors.New("`hooks` in config.toml is not a table")
	}
	if doc.isNonStandardTable([]string{"hooks", "state"}) {
		return "", false, errors.New("`state` in config.toml is not a table")
	}
	if doc.isNonStandardTable([]string{"hooks", "state", key}) {
		return "", false, fmt.Errorf("`%s` in config.toml is not a table", key)
	}

	if existing, ok := decodedTrustedHash(decoded, key); ok && existing == hash {
		return "", false, nil
	}

	targetHashPath := []string{"hooks", "state", key, "trusted_hash"}
	formattedVal := " " + formatTOMLString(hash)
	if doc.replaceEntryValue(targetHashPath, formattedVal) {
		return finalizeTOMLEdit(doc.render())
	}

	targetSectionPath := []string{"hooks", "state", key}
	for i := range doc.sections {
		sec := &doc.sections[i]
		if !sec.isArray && equalPath(sec.path, targetSectionPath) {
			if len(sec.entries) > 0 {
				if sec.entries[len(sec.entries)-1].newline == "" {
					sec.entries[len(sec.entries)-1].newline = "\n"
				}
			} else if !strings.HasSuffix(sec.headerLine, "\n") {
				sec.headerLine += "\n"
			}
			sec.entries = append(sec.entries, tomlEntry{
				keys:     []string{"trusted_hash"},
				rawKeys:  []string{"trusted_hash"},
				fullKeys: targetHashPath,
				beforeEq: "trusted_hash =",
				afterEq:  formattedVal,
				newline:  "\n",
			})
			return finalizeTOMLEdit(doc.render())
		}
	}

	if doc.insertDottedTrustedHash(targetSectionPath, formattedVal) {
		return finalizeTOMLEdit(doc.render())
	}

	insertIdx := -1
	for i, sec := range doc.sections {
		if len(sec.path) > 2 && hasPathPrefix(sec.path, []string{"hooks", "state"}) {
			insertIdx = i + 1
		}
	}
	if insertIdx < 0 {
		for i, sec := range doc.sections {
			if hasPathPrefix(sec.path, []string{"hooks", "state"}) {
				insertIdx = i + 1
			}
		}
	}
	if insertIdx < 0 {
		for i, sec := range doc.sections {
			if hasPathPrefix(sec.path, []string{"hooks"}) {
				insertIdx = i + 1
			}
		}
	}
	if insertIdx < 0 {
		insertIdx = len(doc.sections)
	}

	prefix := ""
	if insertIdx > 0 {
		ensureSectionEndsWithNewline(&doc.sections[insertIdx-1])
		prefix = "\n"
	} else if len(doc.rootEntries) > 0 {
		if doc.rootEntries[len(doc.rootEntries)-1].newline == "" {
			doc.rootEntries[len(doc.rootEntries)-1].newline = "\n"
		}
		prefix = "\n"
	}

	hooksRaw := doc.rawSegmentFor([]string{"hooks"}, "hooks")
	stateRaw := doc.rawSegmentFor([]string{"hooks", "state"}, "state")
	keyRaw := formatTOMLKey(key)

	newSec := tomlSection{
		prefix:     prefix,
		headerLine: "[" + hooksRaw + "." + stateRaw + "." + keyRaw + "]\n",
		path:       targetSectionPath,
		rawPath:    []string{hooksRaw, stateRaw, keyRaw},
		entries: []tomlEntry{
			{
				keys:     []string{"trusted_hash"},
				rawKeys:  []string{"trusted_hash"},
				fullKeys: targetHashPath,
				beforeEq: "trusted_hash =",
				afterEq:  formattedVal,
				newline:  "\n",
			},
		},
	}
	doc.sections = append(doc.sections, tomlSection{})
	copy(doc.sections[insertIdx+1:], doc.sections[insertIdx:])
	doc.sections[insertIdx] = newSec
	return finalizeTOMLEdit(doc.render())
}

func TrustRemoveEdit(configText, key string) (string, bool, error) {
	trimmed := strings.TrimPrefix(configText, utf8BOM)
	var decoded map[string]any
	if _, err := toml.Decode(trimmed, &decoded); err != nil {
		return "", false, errors.New("config.toml is not valid TOML")
	}
	hooksMap, ok := decoded["hooks"].(map[string]any)
	if !ok {
		return "", false, nil
	}
	stateMap, ok := hooksMap["state"].(map[string]any)
	if !ok {
		return "", false, nil
	}
	if _, present := stateMap[key]; !present {
		return "", false, nil
	}

	doc := parseTOMLDoc(trimmed)
	if doc.isNonStandardTable([]string{"hooks"}) || doc.isNonStandardTable([]string{"hooks", "state"}) {
		return "", false, nil
	}

	target := []string{"hooks", "state", key}
	removed := false

	filteredRoot := doc.rootEntries[:0]
	for _, e := range doc.rootEntries {
		if hasPathPrefix(e.fullKeys, target) {
			removed = true
			continue
		}
		filteredRoot = append(filteredRoot, e)
	}
	doc.rootEntries = filteredRoot

	filteredSections := doc.sections[:0]
	for _, sec := range doc.sections {
		if hasPathPrefix(sec.path, target) {
			removed = true
			continue
		}
		kept := sec.entries[:0]
		for _, e := range sec.entries {
			if hasPathPrefix(e.fullKeys, target) {
				removed = true
				continue
			}
			kept = append(kept, e)
		}
		sec.entries = kept
		filteredSections = append(filteredSections, sec)
	}
	doc.sections = filteredSections

	if !removed {
		return "", false, nil
	}
	return finalizeTOMLEdit(doc.render())
}

func ObservationTrust(existing, hooksPath, command string, positions []int, force bool) (string, bool, error) {
	result := existing
	for i, ev := range observeEvents {
		if i >= len(positions) {
			break
		}
		key := StateKey(hooksPath, ev.key, positions[i])
		wantHash := TrustHash(ev.key, command)
		if !force {
			if recorded, ok := RecordedTrustedHash(result, key); ok && recorded != wantHash {
				return "", false, fmt.Errorf("%s trust differs", ev.key)
			}
		}
		updated, changed, err := TrustEdit(result, key, wantHash)
		if err != nil {
			return "", false, err
		}
		if changed {
			result = updated
		}
	}
	if result == existing {
		return "", false, nil
	}
	return result, true, nil
}

func ObservationRemoveTrust(existing, hooksPath string, positions []ObservedSlot) (string, bool, error) {
	result := existing
	for _, slot := range positions {
		updated, changed, err := TrustRemoveEdit(result, StateKey(hooksPath, slot.Event, slot.Index))
		if err != nil {
			return "", false, err
		}
		if changed {
			result = updated
		}
	}
	if result == existing {
		return "", false, nil
	}
	return result, true, nil
}

func decodedTrustedHash(decoded map[string]any, key string) (string, bool) {
	hooksMap, ok := decoded["hooks"].(map[string]any)
	if !ok {
		return "", false
	}
	stateMap, ok := hooksMap["state"].(map[string]any)
	if !ok {
		return "", false
	}
	entryMap, ok := stateMap[key].(map[string]any)
	if !ok {
		return "", false
	}
	h, ok := entryMap["trusted_hash"].(string)
	return h, ok
}

func (d *tomlDoc) isNonStandardTable(path []string) bool {
	for _, e := range d.rootEntries {
		if e.isInlineTable && equalPath(e.fullKeys, path) {
			return true
		}
	}
	for _, sec := range d.sections {
		if sec.isArray && equalPath(sec.path, path) {
			return true
		}
		for _, e := range sec.entries {
			if e.isInlineTable && equalPath(e.fullKeys, path) {
				return true
			}
		}
	}
	return false
}

func (d *tomlDoc) replaceEntryValue(fullPath []string, afterEq string) bool {
	for i := range d.rootEntries {
		if equalPath(d.rootEntries[i].fullKeys, fullPath) {
			d.rootEntries[i].afterEq = afterEq
			d.rootEntries[i].newline = "\n"
			return true
		}
	}
	for i := range d.sections {
		for j := range d.sections[i].entries {
			if equalPath(d.sections[i].entries[j].fullKeys, fullPath) {
				d.sections[i].entries[j].afterEq = afterEq
				d.sections[i].entries[j].newline = "\n"
				return true
			}
		}
	}
	return false
}

func (d *tomlDoc) insertDottedTrustedHash(targetPath []string, formattedVal string) bool {
	lastRoot := -1
	for i, e := range d.rootEntries {
		if hasPathPrefix(e.fullKeys, targetPath) && len(e.fullKeys) > len(targetPath) {
			lastRoot = i
		}
	}
	lastSec, lastEntry := -1, -1
	for i, sec := range d.sections {
		if sec.isArray || len(sec.path) >= len(targetPath) {
			continue
		}
		for j, e := range sec.entries {
			if hasPathPrefix(e.fullKeys, targetPath) && len(e.fullKeys) > len(targetPath) {
				lastSec = i
				lastEntry = j
			}
		}
	}
	if lastSec >= 0 {
		sec := &d.sections[lastSec]
		ref := &sec.entries[lastEntry]
		prefixCount := len(targetPath) - len(sec.path)
		if prefixCount <= 0 || prefixCount > len(ref.rawKeys) {
			return false
		}
		if ref.newline == "" {
			ref.newline = "\n"
		}
		rawPrefix := append([]string(nil), ref.rawKeys[:prefixCount]...)
		keyPrefix := append([]string(nil), ref.keys[:prefixCount]...)
		beforePrefix := strings.Join(rawPrefix, ".")
		if prefixCount-1 < len(ref.dotPrefixes) && ref.dotPrefixes[prefixCount-1] != "" {
			beforePrefix = ref.dotPrefixes[prefixCount-1]
		}
		full := append(append([]string(nil), targetPath...), "trusted_hash")
		newEntry := tomlEntry{
			keys:     append(keyPrefix, "trusted_hash"),
			rawKeys:  append(rawPrefix, "trusted_hash"),
			fullKeys: full,
			beforeEq: beforePrefix + ".trusted_hash =",
			afterEq:  formattedVal,
			newline:  "\n",
		}
		idx := lastEntry + 1
		sec.entries = append(sec.entries, tomlEntry{})
		copy(sec.entries[idx+1:], sec.entries[idx:])
		sec.entries[idx] = newEntry
		return true
	}
	if lastRoot >= 0 {
		ref := &d.rootEntries[lastRoot]
		prefixCount := len(targetPath)
		if prefixCount > len(ref.rawKeys) {
			return false
		}
		if ref.newline == "" {
			ref.newline = "\n"
		}
		rawPrefix := append([]string(nil), ref.rawKeys[:prefixCount]...)
		keyPrefix := append([]string(nil), ref.keys[:prefixCount]...)
		beforePrefix := strings.Join(rawPrefix, ".")
		if prefixCount-1 < len(ref.dotPrefixes) && ref.dotPrefixes[prefixCount-1] != "" {
			beforePrefix = ref.dotPrefixes[prefixCount-1]
		}
		full := append(append([]string(nil), targetPath...), "trusted_hash")
		newEntry := tomlEntry{
			keys:     append(keyPrefix, "trusted_hash"),
			rawKeys:  append(rawPrefix, "trusted_hash"),
			fullKeys: full,
			beforeEq: beforePrefix + ".trusted_hash =",
			afterEq:  formattedVal,
			newline:  "\n",
		}
		idx := lastRoot + 1
		d.rootEntries = append(d.rootEntries, tomlEntry{})
		copy(d.rootEntries[idx+1:], d.rootEntries[idx:])
		d.rootEntries[idx] = newEntry
		return true
	}
	return false
}

func (d *tomlDoc) rawSegmentFor(path []string, fallback string) string {
	idx := len(path) - 1
	for _, e := range d.rootEntries {
		if hasPathPrefix(e.fullKeys, path) && idx < len(e.rawKeys) {
			return e.rawKeys[idx]
		}
	}
	for _, sec := range d.sections {
		if hasPathPrefix(sec.path, path) && idx < len(sec.rawPath) {
			return sec.rawPath[idx]
		}
		for _, e := range sec.entries {
			if hasPathPrefix(e.fullKeys, path) {
				if idx < len(sec.rawPath) {
					return sec.rawPath[idx]
				}
				localIdx := idx - len(sec.path)
				if localIdx >= 0 && localIdx < len(e.rawKeys) {
					return e.rawKeys[localIdx]
				}
			}
		}
	}
	return fallback
}

func finalizeTOMLEdit(out string) (string, bool, error) {
	if err := validateTOML10Output(out); err != nil {
		return "", false, err
	}
	return out, true, nil
}

func pathMapKey(path []string) string {
	var b strings.Builder
	for i, p := range path {
		if i > 0 {
			b.WriteByte(0)
		}
		b.WriteString(strconv.Itoa(len(p)))
		b.WriteByte(':')
		b.WriteString(p)
	}
	return b.String()
}

func clearPathSubtree(m map[string][]string, prefix []string) {
	for k, p := range m {
		if len(p) > len(prefix) && hasPathPrefix(p, prefix) {
			delete(m, k)
		}
	}
}

func validateTOML10Output(out string) error {
	var check map[string]any
	if _, err := toml.Decode(out, &check); err != nil {
		return fmt.Errorf("edited config.toml is not valid TOML: %w", err)
	}
	doc := parseTOMLDoc(out)
	explicitTables := map[string][]string{}
	dottedTables := map[string][]string{}
	arrayTables := map[string][]string{}
	leafKeys := map[string][]string{}

	recordEntry := func(secPath []string, e tomlEntry) error {
		if len(e.fullKeys) == 0 {
			return errors.New("edited config.toml has empty key")
		}
		fullKey := pathMapKey(e.fullKeys)
		if _, exists := leafKeys[fullKey]; exists {
			return fmt.Errorf("edited config.toml has duplicate key %q", strings.Join(e.fullKeys, "."))
		}
		for k := len(secPath) + 1; k < len(e.fullKeys); k++ {
			prefix := append([]string(nil), e.fullKeys[:k]...)
			pk := pathMapKey(prefix)
			if _, exists := leafKeys[pk]; exists {
				return fmt.Errorf("edited config.toml redefines non-table key %q", strings.Join(prefix, "."))
			}
			if _, exists := explicitTables[pk]; !exists {
				dottedTables[pk] = prefix
			}
		}
		leafKeys[fullKey] = append([]string(nil), e.fullKeys...)
		return nil
	}

	for _, e := range doc.rootEntries {
		if err := recordEntry(nil, e); err != nil {
			return err
		}
	}
	for _, sec := range doc.sections {
		if len(sec.path) == 0 {
			return errors.New("edited config.toml has empty table header")
		}
		pk := pathMapKey(sec.path)
		if sec.isArray {
			if _, ok := explicitTables[pk]; ok {
				return fmt.Errorf("edited config.toml redefines table %q as array of tables", strings.Join(sec.path, "."))
			}
			if _, ok := leafKeys[pk]; ok {
				return fmt.Errorf("edited config.toml redefines table %q as array of tables", strings.Join(sec.path, "."))
			}
			if _, ok := dottedTables[pk]; ok {
				return fmt.Errorf("edited config.toml redefines table %q as array of tables", strings.Join(sec.path, "."))
			}
			clearPathSubtree(explicitTables, sec.path)
			clearPathSubtree(dottedTables, sec.path)
			clearPathSubtree(arrayTables, sec.path)
			clearPathSubtree(leafKeys, sec.path)
			arrayTables[pk] = append([]string(nil), sec.path...)
			for _, e := range sec.entries {
				if err := recordEntry(sec.path, e); err != nil {
					return err
				}
			}
			continue
		}
		if _, ok := explicitTables[pk]; ok {
			return fmt.Errorf("edited config.toml has duplicate table [%s]", strings.Join(sec.path, "."))
		}
		if _, ok := dottedTables[pk]; ok {
			return fmt.Errorf("edited config.toml redefines dotted table [%s]", strings.Join(sec.path, "."))
		}
		if _, ok := leafKeys[pk]; ok {
			return fmt.Errorf("edited config.toml redefines key [%s] as table", strings.Join(sec.path, "."))
		}
		if _, ok := arrayTables[pk]; ok {
			return fmt.Errorf("edited config.toml redefines key [%s] as table", strings.Join(sec.path, "."))
		}
		explicitTables[pk] = append([]string(nil), sec.path...)
		for _, e := range sec.entries {
			if err := recordEntry(sec.path, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *tomlDoc) render() string {
	var b strings.Builder
	for _, e := range d.rootEntries {
		b.WriteString(e.prefix)
		b.WriteString(e.beforeEq)
		b.WriteString(e.afterEq)
		b.WriteString(e.newline)
	}
	for _, sec := range d.sections {
		b.WriteString(sec.prefix)
		b.WriteString(sec.headerLine)
		for _, e := range sec.entries {
			b.WriteString(e.prefix)
			b.WriteString(e.beforeEq)
			b.WriteString(e.afterEq)
			b.WriteString(e.newline)
		}
	}
	b.WriteString(d.trailing)
	return b.String()
}

func ensureSectionEndsWithNewline(sec *tomlSection) {
	if len(sec.entries) > 0 {
		if sec.entries[len(sec.entries)-1].newline == "" {
			sec.entries[len(sec.entries)-1].newline = "\n"
		}
		return
	}
	if !strings.HasSuffix(sec.headerLine, "\n") {
		sec.headerLine += "\n"
	}
}

func equalPath(a, b []string) bool {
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

func hasPathPrefix(path, prefix []string) bool {
	if len(path) < len(prefix) {
		return false
	}
	for i := range prefix {
		if path[i] != prefix[i] {
			return false
		}
	}
	return true
}

func isBareTOMLKey(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func formatTOMLKey(s string) string {
	if isBareTOMLKey(s) {
		return s
	}
	return formatTOMLString(s)
}

func canUseLiteralTOMLString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' || c == 0x7f || (c < 0x20 && c != '\t') {
			return false
		}
	}
	return true
}

func formatTOMLString(s string) string {
	if (strings.ContainsRune(s, '"') || strings.ContainsRune(s, '\\')) && canUseLiteralTOMLString(s) {
		return "'" + s + "'"
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func parseTOMLDoc(src string) tomlDoc {
	var doc tomlDoc
	var pending strings.Builder
	i := 0
	n := len(src)
	for i < n {
		lineStart := i
		j := skipHorizWS(src, i)
		if j >= n {
			pending.WriteString(src[lineStart:n])
			i = n
			break
		}
		if src[j] == '\n' {
			pending.WriteString(src[lineStart : j+1])
			i = j + 1
			continue
		}
		if src[j] == '\r' && j+1 < n && src[j+1] == '\n' {
			pending.WriteString(src[lineStart:j])
			pending.WriteByte('\n')
			i = j + 2
			continue
		}
		if src[j] == '#' {
			end, nlLen := scanToLineEnd(src, j)
			pending.WriteString(src[lineStart:end])
			if nlLen > 0 {
				pending.WriteByte('\n')
			}
			i = end + nlLen
			continue
		}
		if src[j] == '[' {
			isArr := j+1 < n && src[j+1] == '['
			p := j + 1
			if isArr {
				p++
			}
			path, rawPath, _, next := parseDottedKey(src, p)
			_ = next
			end, nlLen := scanToLineEnd(src, j)
			hdr := src[lineStart:end]
			if nlLen > 0 {
				hdr += "\n"
			}
			doc.sections = append(doc.sections, tomlSection{
				prefix:     pending.String(),
				headerLine: hdr,
				path:       path,
				rawPath:    rawPath,
				isArray:    isArr,
			})
			pending.Reset()
			i = end + nlLen
			continue
		}

		keys, rawKeys, dotPrefixes, eqPos := parseDottedKey(src, j)
		eqPos = skipHorizWS(src, eqPos)
		if eqPos < n && src[eqPos] == '=' {
			eqPos++
		}
		beforeEq := src[lineStart:eqPos]
		valStart := skipHorizWS(src, eqPos)
		isInline := valStart < n && src[valStart] == '{'
		afterEq, nextIdx, nl := scanValueAndLineRest(src, eqPos)
		var full []string
		if len(doc.sections) > 0 {
			secPath := doc.sections[len(doc.sections)-1].path
			full = make([]string, 0, len(secPath)+len(keys))
			full = append(full, secPath...)
			full = append(full, keys...)
		} else {
			full = append([]string(nil), keys...)
		}
		entry := tomlEntry{
			prefix:        pending.String(),
			keys:          keys,
			rawKeys:       rawKeys,
			dotPrefixes:   dotPrefixes,
			fullKeys:      full,
			beforeEq:      beforeEq,
			afterEq:       afterEq,
			newline:       nl,
			isInlineTable: isInline,
		}
		pending.Reset()
		if len(doc.sections) > 0 {
			sec := &doc.sections[len(doc.sections)-1]
			sec.entries = append(sec.entries, entry)
		} else {
			doc.rootEntries = append(doc.rootEntries, entry)
		}
		i = nextIdx
	}
	doc.trailing = pending.String()
	return doc
}

func skipHorizWS(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

func scanToLineEnd(s string, i int) (int, int) {
	for i < len(s) {
		if s[i] == '\n' {
			return i, 1
		}
		if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
			return i, 2
		}
		i++
	}
	return i, 0
}

func parseDottedKey(s string, i int) ([]string, []string, []string, int) {
	var parts []string
	var rawParts []string
	var dotPrefixes []string
	keyStart := skipHorizWS(s, i)
	for i < len(s) {
		i = skipHorizWS(s, i)
		if i >= len(s) {
			break
		}
		segStart := i
		var part string
		switch s[i] {
		case '"':
			part, i = parseBasicString(s, i)
		case '\'':
			part, i = parseLiteralString(s, i)
		default:
			start := i
			for i < len(s) && isBareKeyByte(s[i]) {
				i++
			}
			part = s[start:i]
		}
		parts = append(parts, part)
		rawParts = append(rawParts, s[segStart:i])
		i = skipHorizWS(s, i)
		if i < len(s) && s[i] == '.' {
			dotPrefixes = append(dotPrefixes, s[keyStart:i])
			i++
			continue
		}
		dotPrefixes = append(dotPrefixes, s[keyStart:i])
		break
	}
	return parts, rawParts, dotPrefixes, i
}

func isBareKeyByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}

func parseBasicString(s string, i int) (string, int) {
	i++
	var b strings.Builder
	for i < len(s) {
		c := s[i]
		if c == '"' {
			return b.String(), i + 1
		}
		if c == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case '"', '\\':
				b.WriteByte(s[i])
				i++
			case 'b':
				b.WriteByte('\b')
				i++
			case 'f':
				b.WriteByte('\f')
				i++
			case 'n':
				b.WriteByte('\n')
				i++
			case 'r':
				b.WriteByte('\r')
				i++
			case 't':
				b.WriteByte('\t')
				i++
			case 'u':
				if i+5 <= len(s) {
					if v, err := strconv.ParseUint(s[i+1:i+5], 16, 32); err == nil {
						b.WriteRune(rune(v))
						i += 5
						continue
					}
				}
				i++
			case 'U':
				if i+9 <= len(s) {
					if v, err := strconv.ParseUint(s[i+1:i+9], 16, 32); err == nil {
						b.WriteRune(rune(v))
						i += 9
						continue
					}
				}
				i++
			default:
				b.WriteByte(s[i])
				i++
			}
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		b.WriteString(s[i : i+size])
		i += size
	}
	return b.String(), i
}

func parseLiteralString(s string, i int) (string, int) {
	i++
	start := i
	for i < len(s) && s[i] != '\'' {
		i++
	}
	val := s[start:i]
	if i < len(s) && s[i] == '\'' {
		i++
	}
	return val, i
}

func scanValueAndLineRest(s string, i int) (string, int, string) {
	var out strings.Builder
	n := len(s)
	arrayDepth := 0
	braceDepth := 0
	for i < n {
		c := s[i]
		if c == '"' {
			end := scanTOMLStringToken(s, i, '"')
			out.WriteString(s[i:end])
			i = end
			continue
		}
		if c == '\'' {
			end := scanTOMLStringToken(s, i, '\'')
			out.WriteString(s[i:end])
			i = end
			continue
		}
		if c == '#' {
			end, nlLen := scanToLineEnd(s, i)
			out.WriteString(s[i:end])
			i = end + nlLen
			if arrayDepth == 0 && braceDepth == 0 {
				if nlLen > 0 {
					return out.String(), i, "\n"
				}
				return out.String(), i, ""
			}
			if nlLen > 0 {
				out.WriteByte('\n')
			}
			continue
		}
		if c == '[' {
			arrayDepth++
			out.WriteByte(c)
			i++
			continue
		}
		if c == ']' && arrayDepth > 0 {
			arrayDepth--
			out.WriteByte(c)
			i++
			continue
		}
		if c == '{' {
			braceDepth++
			out.WriteByte(c)
			i++
			continue
		}
		if c == '}' && braceDepth > 0 {
			braceDepth--
			out.WriteByte(c)
			i++
			continue
		}
		if c == '\n' {
			i++
			if arrayDepth == 0 && braceDepth == 0 {
				return out.String(), i, "\n"
			}
			out.WriteByte('\n')
			continue
		}
		if c == '\r' && i+1 < n && s[i+1] == '\n' {
			i += 2
			if arrayDepth == 0 && braceDepth == 0 {
				return out.String(), i, "\n"
			}
			out.WriteByte('\n')
			continue
		}
		out.WriteByte(c)
		i++
	}
	return out.String(), i, ""
}

func scanTOMLStringToken(s string, i int, quote byte) int {
	n := len(s)
	if i+2 < n && s[i+1] == quote && s[i+2] == quote {
		i += 3
		for i < n {
			if quote == '"' && s[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if s[i] == quote && i+2 < n && s[i+1] == quote && s[i+2] == quote {
				i += 3
				for i < n && s[i] == quote {
					i++
				}
				return i
			}
			i++
		}
		return n
	}
	i++
	for i < n {
		if quote == '"' && s[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if s[i] == quote {
			return i + 1
		}
		i++
	}
	return n
}
