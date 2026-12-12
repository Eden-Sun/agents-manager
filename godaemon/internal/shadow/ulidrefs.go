package shadow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
)

const ulidRefPasses = 3

type ulidRefs struct {
	exp map[string]string
	act map[string]string
}

type refTable struct {
	name    string
	cols    []dbColumn
	pk      string
	initIDs map[string]bool
	exp     []map[string]sql.NullString
	act     []map[string]sql.NullString
}

func buildULIDRefs(ctx context.Context, initDB, expectedDB, actualDB *sql.DB, tables []string, ignoreColSet, ignoreTblSet, tsSet map[string]bool, actualIDs map[string]string) (*ulidRefs, error) {
	fixed := httpIDs(actualIDs)
	var work []refTable
	for _, table := range tables {
		if ignoreTblSet[strings.ToLower(table)] {
			continue
		}
		t, ok, err := loadRefTable(ctx, initDB, expectedDB, actualDB, table, actualIDs, fixed)
		if err != nil {
			return nil, err
		}
		if ok {
			work = append(work, t)
		}
	}
	fresh := &ulidRefs{exp: map[string]string{}, act: map[string]string{}}
	for _, t := range work {
		for _, r := range t.exp {
			fresh.exp[r[t.pk].String] = "<NEW>"
		}
		for _, r := range t.act {
			fresh.act[r[t.pk].String] = "<NEW>"
		}
	}
	refs := &ulidRefs{exp: map[string]string{}, act: map[string]string{}}
	for pass := 0; pass < ulidRefPasses; pass++ {
		next := &ulidRefs{exp: map[string]string{}, act: map[string]string{}}
		for _, t := range work {
			pairRefTable(t, refs, fresh, next, ignoreColSet, tsSet)
		}
		refs = next
	}
	return refs, nil
}

func loadRefTable(ctx context.Context, initDB, expectedDB, actualDB *sql.DB, table string, actualIDs map[string]string, fixed map[string]bool) (refTable, bool, error) {
	cols, err := tableColumns(ctx, expectedDB, table)
	if err != nil {
		return refTable{}, false, nil
	}
	actCols, err := tableColumns(ctx, actualDB, table)
	if err != nil {
		return refTable{}, false, nil
	}
	cols, _ = alignColumns(table, cols, actCols)
	var pks []dbColumn
	for _, c := range cols {
		if c.PK > 0 {
			pks = append(pks, c)
		}
	}
	if len(pks) != 1 {
		return refTable{}, false, nil
	}
	t := refTable{name: table, cols: cols, pk: pks[0].Name, initIDs: map[string]bool{}}
	if initDB != nil {
		if rows, err := readTableRows(ctx, initDB, table, cols, false, false, nil, nil); err == nil {
			for _, r := range rows {
				t.initIDs[r[t.pk].String] = true
			}
		}
	}
	for _, side := range []struct {
		conn *sql.DB
		dst  *[]map[string]sql.NullString
		ids  map[string]string
	}{{expectedDB, &t.exp, nil}, {actualDB, &t.act, actualIDs}} {
		rows, err := readTableRows(ctx, side.conn, table, cols, false, false, nil, side.ids)
		if err != nil {
			return refTable{}, false, fmt.Errorf("read %s for ulid refs: %w", table, err)
		}
		for _, r := range rows {
			if id := r[t.pk]; id.Valid && isULIDString(id.String) && !t.initIDs[id.String] && !fixed[id.String] {
				*side.dst = append(*side.dst, r)
			}
		}
	}
	return t, len(t.exp) > 0 && len(t.act) > 0, nil
}

func pairRefTable(t refTable, refs, fresh, next *ulidRefs, ignoreColSet, tsSet map[string]bool) {
	sig := func(row map[string]sql.NullString, side, unpaired map[string]string) string {
		parts := make([]string, 0, len(t.cols))
		for _, c := range t.cols {
			if c.Name == t.pk || isColumnIgnored(ignoreColSet, t.name, c.Name) {
				continue
			}
			v := row[c.Name]
			val := canonicalCell(formatCell(v))
			if ph, ok := side[val]; ok && v.Valid && !strings.HasPrefix(ph, "<UNPAIRED_") {
				val = ph
			} else if ph, ok := unpaired[val]; ok && v.Valid {
				val = ph
			} else if isWriteTSWhitelisted(tsSet, t.name, c.Name) && v.Valid && isRFC3339Timestamp(v.String) {
				val = "<TS>"
			}
			parts = append(parts, c.Name+"="+val)
		}
		return strings.Join(parts, "|")
	}
	type keyed struct{ id, sig string }
	collect := func(rows []map[string]sql.NullString, side, unpaired map[string]string) []keyed {
		out := make([]keyed, 0, len(rows))
		for _, r := range rows {
			out = append(out, keyed{id: r[t.pk].String, sig: sig(r, side, unpaired)})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
		return out
	}
	exp := collect(t.exp, refs.exp, fresh.exp)
	act := collect(t.act, refs.act, fresh.act)
	n := 0
	assign := func(e, a string) {
		n++
		ph := fmt.Sprintf("<NEW_ULID:%s:%d>", t.name, n)
		next.exp[e] = ph
		next.act[a] = ph
	}
	usedAct := make([]bool, len(act))
	var restExp []keyed
	var open []keyed
	for _, e := range exp {
		j := slices.IndexFunc(act, func(a keyed) bool { return a.id == e.id })
		if j < 0 {
			open = append(open, e)
			continue
		}
		usedAct[j] = true
		assign(e.id, e.id)
	}
	for _, e := range open {
		found := false
		for j, a := range act {
			if !usedAct[j] && a.sig == e.sig {
				usedAct[j] = true
				assign(e.id, a.id)
				found = true
				break
			}
		}
		if !found {
			restExp = append(restExp, e)
		}
	}
	var restAct []keyed
	for j, a := range act {
		if !usedAct[j] {
			restAct = append(restAct, a)
		}
	}
	if len(restExp) == 1 && len(restAct) == 1 {
		assign(restExp[0].id, restAct[0].id)
		return
	}
	for i, e := range restExp {
		next.exp[e.id] = fmt.Sprintf("<UNPAIRED_EXPECTED:%s:%d>", t.name, i+1)
	}
	for i, a := range restAct {
		next.act[a.id] = fmt.Sprintf("<UNPAIRED_ACTUAL:%s:%d>", t.name, i+1)
	}
}

func (r *ulidRefs) apply(table string, cols []dbColumn, rows map[string]map[string]sql.NullString, expected bool) map[string]map[string]sql.NullString {
	if r == nil {
		return rows
	}
	side := r.act
	if expected {
		side = r.exp
	}
	var pkCols []dbColumn
	for _, c := range cols {
		if c.PK > 0 {
			pkCols = append(pkCols, c)
		}
	}
	sort.Slice(pkCols, func(i, j int) bool { return pkCols[i].PK < pkCols[j].PK })
	out := make(map[string]map[string]sql.NullString, len(rows))
	for key, row := range rows {
		changed := false
		c := cloneRow(row)
		for name, v := range c {
			if ph, ok := side[v.String]; ok && v.Valid {
				c[name] = sql.NullString{String: ph, Valid: true}
				changed = true
			}
		}
		if changed {
			key = buildRowKey(c, pkCols, cols)
		}
		out[key] = c
	}
	return out
}

func withinSlack(exp, act string, slackMS int64) bool {
	if slackMS <= 0 {
		return false
	}
	te, err := time.Parse(time.RFC3339Nano, exp)
	if err != nil {
		return false
	}
	ta, err := time.Parse(time.RFC3339Nano, act)
	if err != nil {
		return false
	}
	return math.Abs(float64(te.Sub(ta).Milliseconds())) <= float64(slackMS)
}

func canonicalCell(v string) string {
	if !strings.HasPrefix(v, "{") && !strings.HasPrefix(v, "[") {
		return v
	}
	var parsed any
	if json.Unmarshal([]byte(v), &parsed) != nil {
		return v
	}
	out, err := json.Marshal(parsed)
	if err != nil {
		return v
	}
	return string(out)
}

type DerivedTimestamp struct {
	Path    string
	From    string
	Offsets []time.Duration
}

type slackRules struct {
	initial map[string]bool
	ms      int64
	allow   map[string]bool
	derived map[string]DerivedTimestamp
}

func (o DiffOptions) slackRules(allow map[string]bool) slackRules {
	r := slackRules{initial: o.InitialTimestamps, ms: o.TimestampSlackMS, allow: allow, derived: map[string]DerivedTimestamp{}}
	for _, d := range o.DerivedTimestamps {
		r.derived[strings.ToLower(d.Path)] = d
	}
	return r
}

func (r slackRules) within(exp, act string) bool {
	return !r.initial[exp] && !r.initial[act] && withinSlack(exp, act, r.ms)
}

func (r slackRules) leaf(path, exp, act string) bool {
	return r.allow[strings.ToLower(path)] && r.within(exp, act)
}

func (r slackRules) derivedLeaf(path, key string, exp, act map[string]any) bool {
	d, ok := r.derived[strings.ToLower(path)]
	if !ok {
		return false
	}
	offset := func(side map[string]any) (time.Duration, bool) {
		v, ok1 := side[key].(string)
		from, ok2 := side[d.From].(string)
		if !ok1 || !ok2 {
			return 0, false
		}
		tv, err1 := time.Parse(time.RFC3339Nano, v)
		tf, err2 := time.Parse(time.RFC3339Nano, from)
		if err1 != nil || err2 != nil {
			return 0, false
		}
		return tv.Sub(tf), true
	}
	eo, ok1 := offset(exp)
	ao, ok2 := offset(act)
	if !ok1 || !ok2 || eo != ao || !slices.Contains(d.Offsets, eo) {
		return false
	}
	return r.within(exp[key].(string), act[key].(string))
}

func cellWithinSlack(exp, act string, path string, r slackRules) bool {
	if r.ms <= 0 {
		return false
	}
	if r.leaf(path, exp, act) {
		return true
	}
	var ej, aj any
	if json.Unmarshal([]byte(exp), &ej) != nil || json.Unmarshal([]byte(act), &aj) != nil {
		return false
	}
	switch ej.(type) {
	case map[string]any, []any:
		return jsonWithinSlack(ej, aj, path, r)
	}
	return false
}

func jsonWithinSlack(exp, act any, path string, r slackRules) bool {
	switch e := exp.(type) {
	case map[string]any:
		a, ok := act.(map[string]any)
		if !ok || len(a) != len(e) {
			return false
		}
		for k, ev := range e {
			av, ok := a[k]
			if !ok {
				return false
			}
			child := path + "." + k
			es, eStr := ev.(string)
			as, aStr := av.(string)
			if eStr && aStr && es != as {
				if !r.leaf(child, es, as) && !r.derivedLeaf(child, k, e, a) &&
					!(strings.HasSuffix(k, "_json") && cellWithinSlack(es, as, child, r)) {
					return false
				}
				continue
			}
			if !jsonWithinSlack(ev, av, child, r) {
				return false
			}
		}
		return true
	case []any:
		a, ok := act.([]any)
		if !ok || len(a) != len(e) {
			return false
		}
		for i := range e {
			if !jsonWithinSlack(e[i], a[i], path, r) {
				return false
			}
		}
		return true
	case string:
		a, ok := act.(string)
		return ok && (a == e || r.leaf(path, e, a))
	default:
		return reflect.DeepEqual(exp, act)
	}
}

func prepareULIDRefs(ctx context.Context, initDB, expectedDB, actualDB *sql.DB, opts DiffOptions) (*ulidRefs, error) {
	expTables, err := listTables(ctx, expectedDB)
	if err != nil {
		return nil, err
	}
	actTables, err := listTables(ctx, actualDB)
	if err != nil {
		return nil, err
	}
	return buildULIDRefs(ctx, initDB, expectedDB, actualDB, mergeSortedStrings(expTables, actTables),
		buildIgnoreSet(normalizeList(opts.IgnoreDBColumns)), buildIgnoreSet(normalizeList(opts.IgnoreDBTables)), opts.tsWhitelist(), opts.ActualIDs)
}

func (r *ulidRefs) substitute(v any, expected bool) any {
	if r == nil {
		return v
	}
	side := r.act
	if expected {
		side = r.exp
	}
	var walk func(any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case map[string]any:
			out := make(map[string]any, len(t))
			for k, x := range t {
				out[k] = walk(x)
			}
			return out
		case []any:
			out := make([]any, len(t))
			for i, x := range t {
				out[i] = walk(x)
			}
			return out
		case string:
			if ph, ok := side[t]; ok {
				return ph
			}
		}
		return v
	}
	return walk(v)
}
