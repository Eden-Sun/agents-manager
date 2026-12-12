package config

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

type undoKey int

const (
	undoProject undoKey = iota
	undoBot
	undoHost
	undoIdentity
	undoBuildHost
)

func undoKeyFor(path string) (undoKey, bool) {
	switch path {
	case "projects":
		return undoProject, true
	case "hosts":
		return undoHost, true
	case "identities":
		return undoIdentity, true
	case "build.remote.hosts":
		return undoBuildHost, true
	}
	if tail, ok := strings.CutPrefix(path, "projects["); ok {
		if index, ok := strings.CutSuffix(tail, "].bots"); ok {
			if _, err := strconv.ParseUint(index, 10, 0); err == nil {
				return undoBot, true
			}
		}
	}
	return 0, false
}

func undoJoin(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func undoTable(latest, before, applied map[string]any, path string) error {
	keys := make([]string, 0, len(before)+len(applied))
	for k := range before {
		keys = append(keys, k)
	}
	for k := range applied {
		if _, ok := before[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		old, written := before[key], applied[key]
		if reflect.DeepEqual(old, written) {
			continue
		}
		field := undoJoin(path, key)
		restored, err := undoValue(latest[key], old, written, field)
		if err != nil {
			return err
		}
		if restored == nil {
			delete(latest, key)
		} else {
			latest[key] = restored
		}
	}
	return nil
}

func undoEqual(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	empty := func(v any) bool {
		switch x := v.(type) {
		case nil:
			return true
		case []any:
			return len(x) == 0
		case map[string]any:
			return len(x) == 0
		}
		return false
	}
	return empty(a) && empty(b)
}

func undoValue(latest, before, applied any, path string) (any, error) {
	equal := undoEqual
	if undoFreeform(path) {
		equal = reflect.DeepEqual
	}
	if equal(before, applied) || equal(latest, before) {
		return latest, nil
	}
	if equal(latest, applied) {
		return before, nil
	}
	lt, lok := latest.(map[string]any)
	bt, bok := before.(map[string]any)
	at, aok := applied.(map[string]any)
	if lok && bok && aok {
		merged := make(map[string]any, len(lt))
		for k, v := range lt {
			merged[k] = v
		}
		if err := undoTable(merged, bt, at, path); err != nil {
			return nil, err
		}
		return merged, nil
	}
	if key, ok := undoKeyFor(path); ok {
		l, lok := undoRows(latest)
		b, bok := undoRows(before)
		a, aok := undoRows(applied)
		if lok && bok && aok {
			return undoArray(l, b, a, key, path)
		}
	}
	return nil, fmt.Errorf("config rollback conflicts with a concurrent edit at %s", path)
}

func undoFreeform(path string) bool {
	if strings.HasPrefix(path, "agents.projects.") {
		return true
	}
	project, ok := strings.CutPrefix(path, "projects[")
	if !ok {
		return false
	}
	index, tail, ok := strings.Cut(project, "]")
	if !ok {
		return false
	}
	if _, err := strconv.ParseUint(index, 10, 0); err != nil {
		return false
	}
	under := func(tail, field string) bool { return tail == field || strings.HasPrefix(tail, field+".") }
	if under(tail, ".role_policy") {
		return true
	}
	bot, ok := strings.CutPrefix(tail, ".bots[")
	if !ok {
		return false
	}
	index, tail, ok = strings.Cut(bot, "]")
	if !ok {
		return false
	}
	if _, err := strconv.ParseUint(index, 10, 0); err != nil {
		return false
	}
	return under(tail, ".runtime_override")
}

func undoRows(v any) ([]any, bool) {
	switch rows := v.(type) {
	case nil:
		return nil, true
	case []any:
		return rows, true
	}
	return nil, false
}

func undoRowMatches(key undoKey, left, right any) bool {
	l, _ := left.(map[string]any)
	r, _ := right.(map[string]any)
	if key == undoProject || key == undoBot {
		lid, lok := undoField(l, "id")
		rid, rok := undoField(r, "id")
		if lok && rok {
			return lid == rid
		}
	}
	same := func(name string) bool {
		a, aok := undoField(l, name)
		b, bok := undoField(r, name)
		return aok && bok && a == b
	}
	switch key {
	case undoProject:
		path := func(row map[string]any) (string, bool) {
			host, hok := undoField(row, "host")
			p, pok := undoField(row, "path")
			if !hok || !pok {
				return "", false
			}
			return ProjectedPath(host, p), true
		}
		lp, lok := path(l)
		rp, rok := path(r)
		return same("host") && lok && rok && lp == rp
	case undoBot, undoHost:
		return same("name")
	case undoIdentity:
		return same("name") && undoSameField(l, r, "host")
	case undoBuildHost:
		return same("host") && undoSameField(l, r, "user")
	}
	return false
}

func undoField(row map[string]any, name string) (string, bool) {
	s, ok := row[name].(string)
	return s, ok
}

func undoSameField(l, r map[string]any, name string) bool {
	a, aok := undoField(l, name)
	b, bok := undoField(r, name)
	return aok == bok && a == b
}

func undoFind(key undoKey, value any, rows []any, path string) (int, bool, error) {
	first, found := 0, false
	for i, row := range rows {
		if !undoRowMatches(key, value, row) {
			continue
		}
		if found {
			return 0, false, fmt.Errorf("config rollback has an ambiguous row key at %s", path)
		}
		first, found = i, true
	}
	return first, found, nil
}

type undoCommon struct {
	index, written, slot int
}

func undoArray(latest, before, applied []any, key undoKey, path string) ([]any, error) {
	slots := make([]any, len(latest))
	copy(slots, latest)
	beforeSlots := make([]int, len(before))
	for i := range beforeSlots {
		beforeSlots[i] = -1
	}
	type insert struct {
		index int
		value any
	}
	var inserts []insert
	usedApplied := map[int]bool{}
	usedLatest := map[int]bool{}
	var common []undoCommon
	ambiguous := fmt.Errorf("config rollback has an ambiguous row key at %s", path)

	for index, old := range before {
		wi, wok, err := undoFind(key, old, applied, path)
		if err != nil {
			return nil, err
		}
		var written any
		if wok {
			written = applied[wi]
		}
		probe := old
		if wok {
			probe = written
		}
		slot, sok, err := undoFind(key, probe, latest, path)
		if err != nil {
			return nil, err
		}
		if wok {
			if usedApplied[wi] {
				return nil, ambiguous
			}
			usedApplied[wi] = true
		}
		var latestRow any
		if sok {
			latestRow = latest[slot]
		}
		restored, err := undoValue(latestRow, old, written, fmt.Sprintf("%s[%d]", path, index))
		if err != nil {
			return nil, err
		}
		if sok {
			if usedLatest[slot] {
				return nil, ambiguous
			}
			usedLatest[slot] = true
			if restored != nil {
				beforeSlots[index] = slot
				if wok {
					common = append(common, undoCommon{index, wi, slot})
				}
			}
			slots[slot] = restored
		} else if restored != nil {
			inserts = append(inserts, insert{index, restored})
		}
	}
	for wi, written := range applied {
		if usedApplied[wi] {
			continue
		}
		slot, ok, err := undoFind(key, written, latest, path)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if usedLatest[slot] {
			return nil, ambiguous
		}
		usedLatest[slot] = true
		restored, err := undoValue(latest[slot], nil, written, fmt.Sprintf("%s[%d]", path, wi))
		if err != nil {
			return nil, err
		}
		slots[slot] = restored
	}

	if !isSortedBy(common, func(c undoCommon) int { return c.written }) &&
		!isSortedBy(common, func(c undoCommon) int { return c.slot }) {
		appliedOrder := append([]undoCommon(nil), common...)
		sort.Slice(appliedOrder, func(i, j int) bool { return appliedOrder[i].written < appliedOrder[j].written })
		if !isSortedBy(appliedOrder, func(c undoCommon) int { return c.slot }) {
			return nil, fmt.Errorf("config rollback conflicts with a concurrent reorder at %s", path)
		}
		values := make([]any, len(common))
		for i, c := range common {
			values[i] = slots[c.slot]
			slots[c.slot] = nil
		}
		for i, c := range common {
			slots[appliedOrder[i].slot] = values[i]
			beforeSlots[c.index] = appliedOrder[i].slot
		}
	}

	at := make([][]any, len(slots)+1)
	for _, ins := range inserts {
		slot := len(slots)
		found := false
		for _, s := range beforeSlots[ins.index+1:] {
			if s >= 0 {
				slot, found = s, true
				break
			}
		}
		if !found {
			for _, s := range beforeSlots[:ins.index] {
				if s >= 0 {
					slot = s + 1
				}
			}
		}
		at[slot] = append(at[slot], ins.value)
	}
	tail := at[len(slots)]
	merged := make([]any, 0, len(latest)+len(inserts))
	for i, value := range slots {
		merged = append(merged, at[i]...)
		if value != nil {
			merged = append(merged, value)
		}
	}
	merged = append(merged, tail...)

	if key == undoBot {
		last := undoBotNameCounts(latest)
		old := undoBotNameCounts(before)
		for name, count := range undoBotNameCounts(merged) {
			existing := max(last[name], old[name])
			if count > 1 && count > existing {
				return nil, fmt.Errorf("config rollback would duplicate a bot name at %s", path)
			}
		}
	}
	return merged, nil
}

func isSortedBy(cs []undoCommon, f func(undoCommon) int) bool {
	for i := 1; i < len(cs); i++ {
		if f(cs[i-1]) > f(cs[i]) {
			return false
		}
	}
	return true
}

func undoBotNameCounts(rows []any) map[string]int {
	counts := map[string]int{}
	for _, row := range rows {
		m, _ := row.(map[string]any)
		if name, ok := undoField(m, "name"); ok {
			counts[name]++
		}
	}
	return counts
}

func undoEnsureNoNewDuplicates(merged, latest, before map[string]any) error {
	check := func(what string, keys func(map[string]any) []string) error {
		lc, bc := countStrings(keys(latest)), countStrings(keys(before))
		for key, count := range countStrings(keys(merged)) {
			existing := max(lc[key], bc[key])
			if count > 1 && count > existing {
				return fmt.Errorf("config rollback would duplicate a %s", what)
			}
		}
		return nil
	}
	if err := check("host name", func(t map[string]any) []string {
		return undoStrings(t, "hosts", "name")
	}); err != nil {
		return err
	}
	if err := check("project id", func(t map[string]any) []string {
		return undoStrings(t, "projects", "id")
	}); err != nil {
		return err
	}
	if err := check("project path", func(t map[string]any) []string {
		var out []string
		for _, p := range undoRowList(t, "projects") {
			host, ok := undoField(p, "host")
			if !ok {
				host = projectionLocalHost
			}
			if path, ok := undoField(p, "path"); ok {
				out = append(out, host+"\x00"+ProjectedPath(host, path))
			}
		}
		return out
	}); err != nil {
		return err
	}
	return check("bot id", func(t map[string]any) []string {
		var out []string
		for _, p := range undoRowList(t, "projects") {
			for _, b := range undoRowList(p, "bots") {
				if id, ok := undoField(b, "id"); ok {
					out = append(out, id)
				}
			}
		}
		return out
	})
}

func undoRowList(t map[string]any, name string) []map[string]any {
	rows, _ := t[name].([]any)
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		if m, ok := r.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func undoStrings(t map[string]any, table, field string) []string {
	var out []string
	for _, row := range undoRowList(t, table) {
		if s, ok := undoField(row, field); ok {
			out = append(out, s)
		}
	}
	return out
}

func countStrings(keys []string) map[string]int {
	counts := make(map[string]int, len(keys))
	for _, k := range keys {
		counts[k]++
	}
	return counts
}
