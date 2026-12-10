package shadow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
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

func buildULIDRefs(ctx context.Context, initDB, expectedDB, actualDB *sql.DB, tables []string, ignoreColSet, ignoreTblSet, tsSet map[string]bool, ids map[string]string) (*ulidRefs, error) {
	var work []refTable
	for _, table := range tables {
		if ignoreTblSet[strings.ToLower(table)] {
			continue
		}
		t, ok, err := loadRefTable(ctx, initDB, expectedDB, actualDB, table, ids)
		if err != nil {
			return nil, err
		}
		if ok {
			work = append(work, t)
		}
	}
	refs := &ulidRefs{exp: map[string]string{}, act: map[string]string{}}
	for pass := 0; pass < ulidRefPasses; pass++ {
		next := &ulidRefs{exp: map[string]string{}, act: map[string]string{}}
		for _, t := range work {
			pairRefTable(t, refs, next, ignoreColSet, tsSet)
		}
		refs = next
	}
	return refs, nil
}

func loadRefTable(ctx context.Context, initDB, expectedDB, actualDB *sql.DB, table string, ids map[string]string) (refTable, bool, error) {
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
	sides := make([]map[string]map[string]sql.NullString, 2)
	for i, side := range []struct {
		conn *sql.DB
		ids  map[string]string
	}{{expectedDB, nil}, {actualDB, ids}} {
		rows, err := readTableRows(ctx, side.conn, table, cols, false, false, nil, side.ids)
		if err != nil {
			return refTable{}, false, fmt.Errorf("read %s for ulid refs: %w", table, err)
		}
		sides[i] = rows
	}
	paired := map[string]bool{}
	for _, v := range ids {
		paired[v] = true
	}
	for i, dst := range []*[]map[string]sql.NullString{&t.exp, &t.act} {
		for _, r := range sides[i] {
			if id := r[t.pk]; id.Valid && isULIDString(id.String) && !t.initIDs[id.String] && !paired[id.String] {
				*dst = append(*dst, r)
			}
		}
	}
	return t, len(t.exp) > 0 && len(t.act) > 0, nil
}

func pairRefTable(t refTable, refs, next *ulidRefs, ignoreColSet, tsSet map[string]bool) {
	sig := func(row map[string]sql.NullString, side map[string]string) string {
		parts := make([]string, 0, len(t.cols))
		for _, c := range t.cols {
			if c.Name == t.pk || isColumnIgnored(ignoreColSet, t.name, c.Name) {
				continue
			}
			v := row[c.Name]
			val := formatCell(v)
			if ph, ok := side[val]; ok && v.Valid {
				val = ph
			} else if isWriteTSWhitelisted(tsSet, t.name, c.Name) && v.Valid && isRFC3339Timestamp(v.String) {
				val = "<TS>"
			}
			parts = append(parts, c.Name+"="+val)
		}
		return strings.Join(parts, "|")
	}
	type keyed struct{ id, sig string }
	collect := func(rows []map[string]sql.NullString, side map[string]string) []keyed {
		out := make([]keyed, 0, len(rows))
		for _, r := range rows {
			out = append(out, keyed{id: r[t.pk].String, sig: sig(r, side)})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
		return out
	}
	exp := collect(t.exp, refs.exp)
	act := collect(t.act, refs.act)
	n := 0
	assign := func(e, a string) {
		n++
		ph := fmt.Sprintf("<NEW_ULID:%s:%d>", t.name, n)
		next.exp[e] = ph
		next.act[a] = ph
	}
	usedAct := make([]bool, len(act))
	var restExp []keyed
	for _, e := range exp {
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
	j := 0
	for _, e := range restExp {
		for j < len(act) && usedAct[j] {
			j++
		}
		if j == len(act) {
			return
		}
		usedAct[j] = true
		assign(e.id, act[j].id)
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

func cellWithinSlack(exp, act string, slackMS int64) bool {
	if withinSlack(exp, act, slackMS) {
		return true
	}
	var ej, aj any
	if json.Unmarshal([]byte(exp), &ej) != nil || json.Unmarshal([]byte(act), &aj) != nil {
		return false
	}
	return jsonWithinSlack(ej, aj, slackMS)
}

func jsonWithinSlack(exp, act any, slackMS int64) bool {
	switch e := exp.(type) {
	case map[string]any:
		a, ok := act.(map[string]any)
		if !ok || len(a) != len(e) {
			return false
		}
		for k, ev := range e {
			av, ok := a[k]
			if !ok || !jsonWithinSlack(ev, av, slackMS) {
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
			if !jsonWithinSlack(e[i], a[i], slackMS) {
				return false
			}
		}
		return true
	case string:
		a, ok := act.(string)
		return ok && (a == e || isRFC3339Timestamp(e) && isRFC3339Timestamp(a) && withinSlack(e, a, slackMS))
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
