package shadow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

const DefaultGate1Threshold = 0.05

type DBDiffEntry struct {
	Table    string `json:"table"`
	RowKey   string `json:"row_key"`
	Kind     string `json:"kind"`
	Column   string `json:"column,omitempty"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

type DBDiffReport struct {
	TablesCompared int            `json:"tables_compared"`
	RowsCompared   int            `json:"rows_compared"`
	RowsMatched    int            `json:"rows_matched"`
	RowsDiff       int            `json:"rows_diff"`
	IgnoredColumns []string       `json:"ignored_columns,omitempty"`
	IgnoredCells   int            `json:"ignored_cells"`
	Diffs          []DBDiffEntry  `json:"diffs,omitempty"`
}

type WSDiffEntry struct {
	Index        int    `json:"index"`
	Kind         string `json:"kind"`
	ExpectedKind string `json:"expected_kind,omitempty"`
	ActualKind   string `json:"actual_kind,omitempty"`
	ExpectedData string `json:"expected_data,omitempty"`
	ActualData   string `json:"actual_data,omitempty"`
}

type WSDiffReport struct {
	Expected      int           `json:"expected"`
	Actual        int           `json:"actual"`
	TotalCompared int           `json:"total_compared"`
	Matched       int           `json:"matched"`
	Diff          int           `json:"diff"`
	IgnoredFields []string      `json:"ignored_fields,omitempty"`
	Diffs         []WSDiffEntry `json:"diffs,omitempty"`
}

type HerdrDiffEntry struct {
	Index          int    `json:"index"`
	Kind           string `json:"kind"`
	ExpectedMethod string `json:"expected_method,omitempty"`
	ActualMethod   string `json:"actual_method,omitempty"`
	ExpectedParams string `json:"expected_params,omitempty"`
	ActualParams   string `json:"actual_params,omitempty"`
}

type HerdrDiffReport struct {
	Expected      int              `json:"expected"`
	Actual        int              `json:"actual"`
	TotalCompared int              `json:"total_compared"`
	Matched       int              `json:"matched"`
	Diff          int              `json:"diff"`
	Diffs         []HerdrDiffEntry `json:"diffs,omitempty"`
}

type Report struct {
	BundleDir      string          `json:"bundle_dir"`
	BootName       string          `json:"boot_name"`
	TraceTotal     int             `json:"trace_total"`
	TraceHandled   int             `json:"trace_handled"`
	TraceSkipped   int             `json:"trace_skipped"`
	DB             DBDiffReport    `json:"db"`
	WS             WSDiffReport    `json:"ws"`
	Herdr          HerdrDiffReport `json:"herdr"`
	TotalUnits     int             `json:"total_units"`
	DiffUnits      int             `json:"diff_units"`
	DiffRate       float64         `json:"diff_rate"`
	Gate1Threshold float64         `json:"gate1_threshold"`
	Gate1Passed    bool            `json:"gate1_passed"`
	ZeroDiff       bool            `json:"zero_diff"`
}

type DiffOptions struct {
	IgnoreDBColumns []string
	IgnoreWSFields  []string
	RedactContent   bool
	MaskActualDB    bool
}

type dbColumn struct {
	Name string
	PK   int
}

func DiffDB(ctx context.Context, expectedDB, actualDB *sql.DB, opts DiffOptions) (DBDiffReport, error) {
	rep := DBDiffReport{
		IgnoredColumns: normalizeList(opts.IgnoreDBColumns),
	}
	ignoreSet := buildIgnoreSet(rep.IgnoredColumns)

	expTables, err := listTables(ctx, expectedDB)
	if err != nil {
		return rep, fmt.Errorf("list expected tables: %w", err)
	}
	actTables, err := listTables(ctx, actualDB)
	if err != nil {
		return rep, fmt.Errorf("list actual tables: %w", err)
	}
	allTables := mergeSortedStrings(expTables, actTables)
	expSet := toStringSet(expTables)
	actSet := toStringSet(actTables)

	for _, table := range allTables {
		rep.TablesCompared++
		if !expSet[table] {
			rep.RowsCompared++
			rep.RowsDiff++
			rep.Diffs = append(rep.Diffs, DBDiffEntry{Table: table, Kind: "extra_table"})
			continue
		}
		if !actSet[table] {
			rep.RowsCompared++
			rep.RowsDiff++
			rep.Diffs = append(rep.Diffs, DBDiffEntry{Table: table, Kind: "missing_table"})
			continue
		}
		cols, err := tableColumns(ctx, expectedDB, table)
		if err != nil {
			return rep, fmt.Errorf("table %s columns: %w", table, err)
		}
		expRows, err := readTableRows(ctx, expectedDB, table, cols, false, opts.RedactContent)
		if err != nil {
			return rep, fmt.Errorf("read expected %s: %w", table, err)
		}
		actRows, err := readTableRows(ctx, actualDB, table, cols, opts.MaskActualDB, opts.RedactContent)
		if err != nil {
			return rep, fmt.Errorf("read actual %s: %w", table, err)
		}
		keys := mergeSortedStrings(mapKeys(expRows), mapKeys(actRows))
		for _, rk := range keys {
			rep.RowsCompared++
			er, hasExp := expRows[rk]
			ar, hasAct := actRows[rk]
			if !hasAct {
				rep.RowsDiff++
				rep.Diffs = append(rep.Diffs, DBDiffEntry{Table: table, RowKey: rk, Kind: "missing_row"})
				continue
			}
			if !hasExp {
				rep.RowsDiff++
				rep.Diffs = append(rep.Diffs, DBDiffEntry{Table: table, RowKey: rk, Kind: "extra_row"})
				continue
			}
			rowDiff := false
			for _, col := range cols {
				if isColumnIgnored(ignoreSet, table, col.Name) {
					rep.IgnoredCells++
					continue
				}
				ev := er[col.Name]
				av := ar[col.Name]
				if !cellValuesEqual(col.Name, ev, av) {
					rowDiff = true
					rep.Diffs = append(rep.Diffs, DBDiffEntry{
						Table:    table,
						RowKey:   rk,
						Kind:     "column_mismatch",
						Column:   col.Name,
						Expected: formatCell(ev),
						Actual:   formatCell(av),
					})
				}
			}
			if rowDiff {
				rep.RowsDiff++
			} else {
				rep.RowsMatched++
			}
		}
	}
	return rep, nil
}

func DiffWSEvents(expected []WSOutEntry, actual []CapturedWSEvent, opts DiffOptions) WSDiffReport {
	ignored := normalizeList(opts.IgnoreWSFields)
	ignoreMap := toStringSet(ignored)
	total := len(expected)
	if len(actual) > total {
		total = len(actual)
	}
	rep := WSDiffReport{
		Expected:      len(expected),
		Actual:        len(actual),
		TotalCompared: total,
		IgnoredFields: ignored,
	}
	for i := 0; i < total; i++ {
		if i >= len(actual) {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, WSDiffEntry{
				Index:        i,
				Kind:         "missing_event",
				ExpectedKind: expected[i].EventKind,
				ExpectedData: string(expected[i].Data),
			})
			continue
		}
		if i >= len(expected) {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, WSDiffEntry{
				Index:      i,
				Kind:       "extra_event",
				ActualKind: actual[i].EventKind,
				ActualData: string(actual[i].Data),
			})
			continue
		}
		exp := expected[i]
		act := actual[i]
		if exp.EventKind != act.EventKind {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, WSDiffEntry{
				Index:        i,
				Kind:         "kind_mismatch",
				ExpectedKind: exp.EventKind,
				ActualKind:   act.EventKind,
			})
			continue
		}
		expNorm, expStr := normalizeJSONForCompare(exp.Data, false, opts.RedactContent, ignoreMap)
		actNorm, actStr := normalizeJSONForCompare(act.Data, true, opts.RedactContent, ignoreMap)
		if !reflect.DeepEqual(expNorm, actNorm) {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, WSDiffEntry{
				Index:        i,
				Kind:         "payload_mismatch",
				ExpectedKind: exp.EventKind,
				ActualKind:   act.EventKind,
				ExpectedData: expStr,
				ActualData:   actStr,
			})
			continue
		}
		rep.Matched++
	}
	return rep
}

func DiffHerdrWrites(expected []HerdrRPCEntry, actual []RecordedHerdrWrite, redactContent bool) HerdrDiffReport {
	total := len(expected)
	if len(actual) > total {
		total = len(actual)
	}
	rep := HerdrDiffReport{
		Expected:      len(expected),
		Actual:        len(actual),
		TotalCompared: total,
	}
	for i := 0; i < total; i++ {
		if i >= len(actual) {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, HerdrDiffEntry{
				Index:          i,
				Kind:           "missing_write",
				ExpectedMethod: expected[i].Method,
				ExpectedParams: string(expected[i].Params),
			})
			continue
		}
		if i >= len(expected) {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, HerdrDiffEntry{
				Index:        i,
				Kind:         "extra_write",
				ActualMethod: actual[i].Method,
				ActualParams: string(actual[i].Params),
			})
			continue
		}
		exp := expected[i]
		act := actual[i]
		if exp.Method != act.Method {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, HerdrDiffEntry{
				Index:          i,
				Kind:           "method_mismatch",
				ExpectedMethod: exp.Method,
				ActualMethod:   act.Method,
			})
			continue
		}
		expNorm, expStr := normalizeJSONForCompare(exp.Params, false, redactContent, nil)
		actNorm, actStr := normalizeJSONForCompare(act.Params, true, redactContent, nil)
		if !reflect.DeepEqual(expNorm, actNorm) {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, HerdrDiffEntry{
				Index:          i,
				Kind:           "params_mismatch",
				ExpectedMethod: exp.Method,
				ActualMethod:   act.Method,
				ExpectedParams: expStr,
				ActualParams:   actStr,
			})
			continue
		}
		rep.Matched++
	}
	return rep
}

func FinalizeReport(rep *Report, gate1Threshold float64) {
	if gate1Threshold <= 0 {
		gate1Threshold = DefaultGate1Threshold
	}
	rep.Gate1Threshold = gate1Threshold
	rep.TotalUnits = rep.DB.RowsCompared + rep.WS.TotalCompared + rep.Herdr.TotalCompared
	rep.DiffUnits = rep.DB.RowsDiff + rep.WS.Diff + rep.Herdr.Diff
	if rep.TotalUnits > 0 {
		rep.DiffRate = float64(rep.DiffUnits) / float64(rep.TotalUnits)
	} else {
		rep.DiffRate = 0
	}
	rep.ZeroDiff = rep.DiffUnits == 0
	rep.Gate1Passed = rep.DiffRate <= rep.Gate1Threshold
}

func FormatSummary(rep Report) string {
	var b strings.Builder
	status := "PASS"
	if !rep.Gate1Passed {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "shadow-replay [%s] boot=%s diff_rate=%.4f%% (%d/%d, gate1<=%.2f%%)\n",
		status, rep.BootName, rep.DiffRate*100, rep.DiffUnits, rep.TotalUnits, rep.Gate1Threshold*100)
	fmt.Fprintf(&b, "  trace: total=%d handled=%d skipped=%d\n", rep.TraceTotal, rep.TraceHandled, rep.TraceSkipped)
	fmt.Fprintf(&b, "  db:    tables=%d rows=%d matched=%d diff=%d ignored_cells=%d\n",
		rep.DB.TablesCompared, rep.DB.RowsCompared, rep.DB.RowsMatched, rep.DB.RowsDiff, rep.DB.IgnoredCells)
	if len(rep.DB.IgnoredColumns) > 0 {
		fmt.Fprintf(&b, "  db_ignored_columns: %s\n", strings.Join(rep.DB.IgnoredColumns, ", "))
	}
	fmt.Fprintf(&b, "  ws:    expected=%d actual=%d matched=%d diff=%d\n",
		rep.WS.Expected, rep.WS.Actual, rep.WS.Matched, rep.WS.Diff)
	if len(rep.WS.IgnoredFields) > 0 {
		fmt.Fprintf(&b, "  ws_ignored_fields: %s\n", strings.Join(rep.WS.IgnoredFields, ", "))
	}
	fmt.Fprintf(&b, "  herdr: expected=%d actual=%d matched=%d diff=%d\n",
		rep.Herdr.Expected, rep.Herdr.Actual, rep.Herdr.Matched, rep.Herdr.Diff)
	return b.String()
}

func listTables(ctx context.Context, conn *sql.DB) ([]string, error) {
	rows, err := conn.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func tableColumns(ctx context.Context, conn *sql.DB, table string) ([]dbColumn, error) {
	rows, err := conn.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", quoteIdent(table)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dbColumn
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		out = append(out, dbColumn{Name: name, PK: pk})
	}
	return out, rows.Err()
}

func readTableRows(ctx context.Context, conn *sql.DB, table string, cols []dbColumn, applyMask, redactContent bool) (map[string]map[string]sql.NullString, error) {
	selectCols := make([]string, len(cols))
	for i, c := range cols {
		selectCols[i] = fmt.Sprintf("CAST(%s AS TEXT)", quoteIdent(c.Name))
	}
	query := fmt.Sprintf("SELECT %s FROM %s", strings.Join(selectCols, ", "), quoteIdent(table))
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pkCols []dbColumn
	for _, c := range cols {
		if c.PK > 0 {
			pkCols = append(pkCols, c)
		}
	}
	sort.Slice(pkCols, func(i, j int) bool { return pkCols[i].PK < pkCols[j].PK })

	out := make(map[string]map[string]sql.NullString)
	rawRows := make([]map[string]sql.NullString, 0)
	for rows.Next() {
		dest := make([]any, len(cols))
		vals := make([]sql.NullString, len(cols))
		for i := range cols {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		rowMap := make(map[string]sql.NullString, len(cols))
		for i, c := range cols {
			v := vals[i]
			if applyMask && v.Valid {
				v.String = maskDBColumnValue(c.Name, v.String, redactContent)
			}
			rowMap[c.Name] = v
		}
		rawRows = append(rawRows, rowMap)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	dupCount := make(map[string]int, len(rawRows))
	for _, rowMap := range rawRows {
		baseKey := buildRowKey(rowMap, pkCols, cols)
		dupCount[baseKey]++
		key := baseKey
		if dupCount[baseKey] > 1 {
			key = fmt.Sprintf("%s#%d", baseKey, dupCount[baseKey])
		}
		out[key] = rowMap
	}
	return out, nil
}

func buildRowKey(row map[string]sql.NullString, pkCols, allCols []dbColumn) string {
	target := pkCols
	if len(target) == 0 {
		target = allCols
	}
	parts := make([]string, len(target))
	for i, c := range target {
		parts[i] = c.Name + "=" + formatCell(row[c.Name])
	}
	return strings.Join(parts, "|")
}

func cellValuesEqual(column string, exp, act sql.NullString) bool {
	if exp.Valid != act.Valid {
		return false
	}
	if !exp.Valid {
		return true
	}
	if exp.String == act.String {
		return true
	}
	if strings.HasSuffix(column, "_json") {
		var ej, aj any
		if json.Unmarshal([]byte(exp.String), &ej) == nil && json.Unmarshal([]byte(act.String), &aj) == nil {
			return reflect.DeepEqual(ej, aj)
		}
	}
	return false
}

func formatCell(v sql.NullString) string {
	if !v.Valid {
		return "<NULL>"
	}
	return v.String
}

func normalizeJSONForCompare(raw json.RawMessage, applyMask, redactContent bool, ignoreFields map[string]bool) (any, string) {
	if len(raw) == 0 {
		return nil, "null"
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return string(raw), string(raw)
	}
	if applyMask {
		parsed = maskJSONValue(parsed, redactContent)
	}
	if len(ignoreFields) > 0 {
		parsed = stripIgnoredFields(parsed, "", ignoreFields)
	}
	encoded, err := json.Marshal(parsed)
	if err != nil {
		return parsed, string(raw)
	}
	return parsed, string(encoded)
}

func stripIgnoredFields(v any, prefix string, ignore map[string]bool) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			path := k
			if prefix != "" {
				path = prefix + "." + k
			}
			if ignore[strings.ToLower(k)] || ignore[strings.ToLower(path)] {
				continue
			}
			out[k] = stripIgnoredFields(val, path, ignore)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = stripIgnoredFields(item, prefix, ignore)
		}
		return out
	default:
		return v
	}
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func normalizeList(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	var out []string
	for _, raw := range items {
		for _, part := range strings.Split(raw, ",") {
			t := strings.TrimSpace(part)
			if t == "" {
				continue
			}
			key := strings.ToLower(t)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

func buildIgnoreSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[strings.ToLower(item)] = true
	}
	return out
}

func isColumnIgnored(ignoreSet map[string]bool, table, column string) bool {
	if len(ignoreSet) == 0 {
		return false
	}
	t := strings.ToLower(table)
	c := strings.ToLower(column)
	return ignoreSet[t+"."+c] || ignoreSet["*."+c] || ignoreSet[c]
}

func toStringSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[strings.ToLower(item)] = true
		out[item] = true
	}
	return out
}

func mapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func mergeSortedStrings(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	var out []string
	for _, s := range a {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range b {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
