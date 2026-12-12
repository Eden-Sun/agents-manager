package shadow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

const DefaultGate1Threshold = 0.05

var DefaultWriteTimestampFields = []string{
	"bots.created_at",
	"composer_drafts.updated_at",
	"http.GET /api/drafts.updated_at",
	"http.GET /api/projects/{id}/ledger.created_at",
	"http.GET /api/projects/{id}/ledger.updated_at",
	"http.GET /api/projects/{id}/lineage.created_at",
	"http.GET /api/projects/{id}/lineage.updated_at",
	"http.PATCH /api/projects/{id}/ledger/{item_id}.created_at",
	"http.PATCH /api/projects/{id}/ledger/{item_id}.updated_at",
	"http.PATCH /api/projects/{id}/lineage/claim/{claim_id}.created_at",
	"http.PATCH /api/projects/{id}/lineage/claim/{claim_id}.updated_at",
	"http.POST /api/projects/{id}/ledger.created_at",
	"http.POST /api/projects/{id}/ledger.updated_at",
	"http.POST /api/projects/{id}/lineage.created_at",
	"http.POST /api/projects/{id}/lineage.updated_at",
	"http.POST /api/projects/{id}/lineage/advance.created_at",
	"http.POST /api/projects/{id}/lineage/advance.updated_at",
	"http.POST /api/projects/{id}/lineage/claim.created_at",
	"http.POST /api/projects/{id}/lineage/claim.updated_at",
	"http.POST /api/projects/{id}/lineage/claim/{claim_id}/abandon.created_at",
	"http.POST /api/projects/{id}/lineage/claim/{claim_id}/abandon.updated_at",
	"http.POST /api/projects/{id}/lineage/retire.created_at",
	"http.POST /api/projects/{id}/lineage/retire.updated_at",
	"http.PUT /api/drafts/{key}.updated_at",
	"http.PUT /api/identities/{name}/agy-kickstart.updated_at",
	"http.PUT /api/identities/{name}/disabled.updated_at",
	"http.PUT /api/kinds/{kind}/disabled.updated_at",
	"identity_prefs.updated_at",
	"kind_prefs.updated_at",
	"ledger_events.created_at",
	"ledger_items.created_at",
	"ledger_items.updated_at",
	"lineage_claims.created_at",
	"lineage_claims.updated_at",
	"lineage_sessions.created_at",
	"lineage_sessions.updated_at",
	"projects.created_at",
	"ws.agy_kickstart_prefs_changed.updated_at",
	"ws.draft_updated.updated_at",
	"ws.identity_prefs_changed.updated_at",
	"ws.kind_prefs_changed.updated_at",
	"ws.ledger_updated.updated_at",
}

var DefaultBackgroundWSEvents = []string{
	"mem_updated",
	"upstream_update",
	"codex_reset_updated",
	"build_slots_updated",
	"quota_updated",
	"daemon_status",
	"deploy_wait",
	"host_changed",
	"herdr_recovery_done",
	"panes_changed",
	"capability_probe",
	"base_snapshot_progress",
	"cli_update_progress",
	"cli_update_done",
	"herdr_update_progress",
	"herdr_update_done",
	"herdr_integration_auto_install",
	"bots_restart_progress",
	"bots_restart_done",
}

type TimeWindow struct {
	Seq     uint64 `json:"seq"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Source  string `json:"source"`
}

type AppliedTimestampWindow struct {
	Scope         string `json:"scope"`
	Field         string `json:"field"`
	Expected      string `json:"expected"`
	Actual        string `json:"actual"`
	WindowStartMS int64  `json:"window_start_ms"`
	WindowEndMS   int64  `json:"window_end_ms"`
	WindowSource  string `json:"window_source"`
}

type CapturedHTTP struct {
	Seq            uint64          `json:"seq"`
	StartedMS      int64           `json:"started_ms,omitempty"`
	TSMs           int64           `json:"ts_ms,omitempty"`
	Window         TimeWindow      `json:"window"`
	Method         string          `json:"method"`
	Path           string          `json:"path"`
	Query          string          `json:"query,omitempty"`
	RouteOwnedByGo bool            `json:"route_owned_by_go"`
	RouteGroup     string          `json:"route_group,omitempty"`
	RoutePattern   string          `json:"route_pattern,omitempty"`
	Skipped        bool            `json:"skipped"`
	SkipReason     string          `json:"skip_reason,omitempty"`
	ExpectedStatus int             `json:"expected_status"`
	ActualStatus   int             `json:"actual_status"`
	ExpectedBody   json.RawMessage `json:"expected_body,omitempty"`
	ActualBody     []byte          `json:"-"`
}

type CapturedSideEffect struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type HTTPDiffEntry struct {
	Seq            uint64 `json:"seq"`
	Method         string `json:"method"`
	Path           string `json:"path"`
	Kind           string `json:"kind"`
	RouteGroup     string `json:"route_group,omitempty"`
	SkipReason     string `json:"skip_reason,omitempty"`
	ExpectedStatus int    `json:"expected_status,omitempty"`
	ActualStatus   int    `json:"actual_status,omitempty"`
	ExpectedBody   string `json:"expected_body,omitempty"`
	ActualBody     string `json:"actual_body,omitempty"`
}

type HTTPDiffReport struct {
	TotalRequests     int             `json:"total_requests"`
	GoOwned           int             `json:"go_owned"`
	Handled           int             `json:"handled"`
	UnexpectedSkipped int             `json:"unexpected_skipped"`
	NonGoSkipped      int             `json:"non_go_skipped"`
	CoverageRate      float64         `json:"coverage_rate"`
	TotalCompared     int             `json:"total_compared"`
	Matched           int             `json:"matched"`
	Diff              int             `json:"diff"`
	Diffs             []HTTPDiffEntry `json:"diffs,omitempty"`
}

type DBDiffEntry struct {
	Table    string `json:"table"`
	RowKey   string `json:"row_key"`
	Kind     string `json:"kind"`
	Column   string `json:"column,omitempty"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

type DBDiffReport struct {
	TablesCompared   int           `json:"tables_compared"`
	RowsUntouched    int           `json:"rows_untouched"`
	RowsCompared     int           `json:"rows_compared"`
	RowsMatched      int           `json:"rows_matched"`
	RowsDiff         int           `json:"rows_diff"`
	IgnoredColumns   []string      `json:"ignored_columns,omitempty"`
	IgnoredCells     int           `json:"ignored_cells"`
	IgnoredTables    []string      `json:"ignored_tables,omitempty"`
	IgnoredTableRows int           `json:"ignored_table_rows"`
	Diffs            []DBDiffEntry `json:"diffs,omitempty"`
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
	Expected             int            `json:"expected"`
	Actual               int            `json:"actual"`
	BackgroundFiltered   int            `json:"background_filtered"`
	BackgroundKinds      map[string]int `json:"background_kinds,omitempty"`
	ActualBackground     int            `json:"actual_background_filtered"`
	UnattributedFiltered int            `json:"unattributed_filtered"`
	UnattributedKinds    map[string]int `json:"unattributed_kinds,omitempty"`
	TotalCompared        int            `json:"total_compared"`
	Matched              int            `json:"matched"`
	Diff                 int            `json:"diff"`
	IgnoredFields        []string       `json:"ignored_fields,omitempty"`
	Diffs                []WSDiffEntry  `json:"diffs,omitempty"`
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

type TransparencyReport struct {
	RedactContent           bool                     `json:"redact_content"`
	WriteTimestampWhitelist []string                 `json:"write_timestamp_whitelist,omitempty"`
	AppliedTimestampWindows []AppliedTimestampWindow `json:"applied_timestamp_windows,omitempty"`
	NormalizeNewULIDs       bool                     `json:"normalize_new_ulids"`
	MaskedDBColumns         []string                 `json:"masked_db_columns,omitempty"`
	MaskedJSONKeys          []string                 `json:"masked_json_keys,omitempty"`
	NormalizedNewULIDs      map[string]int           `json:"normalized_new_ulids,omitempty"`
	Notes                   []string                 `json:"notes,omitempty"`
}

type Report struct {
	BundleDir      string             `json:"bundle_dir"`
	BootName       string             `json:"boot_name"`
	TraceTotal     int                `json:"trace_total"`
	TraceHandled   int                `json:"trace_handled"`
	TraceSkipped   int                `json:"trace_skipped"`
	HTTP           HTTPDiffReport     `json:"http"`
	DB             DBDiffReport       `json:"db"`
	WS             WSDiffReport       `json:"ws"`
	Herdr          HerdrDiffReport    `json:"herdr"`
	SideEffects    map[string]int     `json:"side_effects,omitempty"`
	Transparency   TransparencyReport `json:"transparency"`
	TotalUnits     int                `json:"total_units"`
	DiffUnits      int                `json:"diff_units"`
	DiffRate       float64            `json:"diff_rate"`
	Gate1Threshold float64            `json:"gate1_threshold"`
	Gate1Passed    bool               `json:"gate1_passed"`
	Gate1Reasons   []string           `json:"gate1_reasons,omitempty"`
	ZeroDiff       bool               `json:"zero_diff"`
}

type DiffOptions struct {
	IgnoreDBColumns         []string
	IgnoreDBTables          []string
	IgnoreWSFields          []string
	BackgroundWSEvents      []string
	FilterUnattributedWS    bool
	HTTPRecords             []CapturedHTTP
	HandledWindows          []TimeWindow
	RedactContent           bool
	MaskActualDB            bool
	WriteTimestampWhitelist []string
	DisableTimestampWindows bool
	NormalizeNewULIDs       bool
	Tracker                 *MaskTracker
	AppliedTSWindows        *[]AppliedTimestampWindow
	NormalizedULIDs         map[string]int
	RemapULIDRefs           bool
	TimestampSlackMS        int64
	DerivedTimestamps       []DerivedTimestamp
	refs                    *ulidRefs
	ActualIDs               map[string]string
	InitialTimestamps       map[string]bool
}

type dbColumn struct {
	Name string
	PK   int
}

func (o DiffOptions) tsWhitelist() map[string]bool {
	if o.DisableTimestampWindows {
		return nil
	}
	list := o.WriteTimestampWhitelist
	if len(list) == 0 {
		list = DefaultWriteTimestampFields
	}
	return buildExactSet(normalizeList(list))
}

func buildExactSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[strings.ToLower(item)] = true
	}
	return out
}

func isWriteTSWhitelisted(set map[string]bool, scope, field string) bool {
	if len(set) == 0 {
		return false
	}
	return set[strings.ToLower(scope+"."+field)]
}

func matchTimeWindows(expStr, actStr string, windows []TimeWindow, initial map[string]bool) (TimeWindow, bool) {
	if len(windows) == 0 || initial[expStr] || initial[actStr] {
		return TimeWindow{}, false
	}
	tExp, errE := time.Parse(time.RFC3339Nano, expStr)
	if errE != nil {
		return TimeWindow{}, false
	}
	tAct, errA := time.Parse(time.RFC3339Nano, actStr)
	if errA != nil {
		return TimeWindow{}, false
	}
	expMS := tExp.UTC().UnixMilli()
	actMS := tAct.UTC().UnixMilli()
	for _, w := range windows {
		if w.EndMS <= 0 {
			continue
		}
		start := w.StartMS
		if start <= 0 || start > w.EndMS {
			start = w.EndMS
		}
		if expMS >= start && expMS <= w.EndMS && actMS >= start && actMS <= w.EndMS {
			return TimeWindow{Seq: w.Seq, StartMS: start, EndMS: w.EndMS, Source: w.Source}, true
		}
	}
	return TimeWindow{}, false
}

func recordAppliedWindow(dst *[]AppliedTimestampWindow, scope, field, exp, act string, w TimeWindow) {
	if dst == nil {
		return
	}
	*dst = append(*dst, AppliedTimestampWindow{
		Scope:         scope,
		Field:         field,
		Expected:      exp,
		Actual:        act,
		WindowStartMS: w.StartMS,
		WindowEndMS:   w.EndMS,
		WindowSource:  w.Source,
	})
}

func DiffHTTP(records []CapturedHTTP, opts DiffOptions) HTTPDiffReport {
	rep := HTTPDiffReport{TotalRequests: len(records)}
	ignoreMap := toStringSet(normalizeList(opts.IgnoreWSFields))
	tsSet := opts.tsWhitelist()
	var seenWindows []TimeWindow
	for _, r := range records {
		if !r.RouteOwnedByGo {
			if r.Skipped {
				rep.NonGoSkipped++
				continue
			}
		} else {
			rep.GoOwned++
		}
		if r.Skipped {
			rep.UnexpectedSkipped++
			rep.TotalCompared++
			rep.Diff++
			rep.Diffs = append(rep.Diffs, HTTPDiffEntry{
				Seq:            r.Seq,
				Method:         r.Method,
				Path:           r.Path,
				Kind:           "unexpected_skip",
				RouteGroup:     r.RouteGroup,
				SkipReason:     r.SkipReason,
				ExpectedStatus: r.ExpectedStatus,
			})
			continue
		}
		if r.Window.EndMS > 0 {
			seenWindows = append(seenWindows, r.Window)
		}
		rep.Handled++
		rep.TotalCompared++
		if r.ExpectedStatus != r.ActualStatus {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, HTTPDiffEntry{
				Seq:            r.Seq,
				Method:         r.Method,
				Path:           r.Path,
				Kind:           "status_mismatch",
				RouteGroup:     r.RouteGroup,
				ExpectedStatus: r.ExpectedStatus,
				ActualStatus:   r.ActualStatus,
				ExpectedBody:   string(r.ExpectedBody),
				ActualBody:     string(r.ActualBody),
			})
			continue
		}
		if isOmittedBody(r.ExpectedBody) {
			rep.Matched++
			continue
		}
		expNorm, expStr := prepareJSON(r.ExpectedBody, false, opts.RedactContent, ignoreMap, nil)
		actNorm, actStr := prepareJSON([]byte(replaceIDs(string(r.ActualBody), opts.ActualIDs)), true, opts.RedactContent, ignoreMap, opts.Tracker)
		scope := "http." + r.RoutePattern
		if r.RoutePattern == "" {
			scope = "http." + r.Method + " " + r.Path
		}
		if !jsonValuesEqual(expNorm, actNorm, scope, tsSet, seenWindows, opts.InitialTimestamps, opts.AppliedTSWindows) {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, HTTPDiffEntry{
				Seq:            r.Seq,
				Method:         r.Method,
				Path:           r.Path,
				Kind:           "body_mismatch",
				RouteGroup:     r.RouteGroup,
				ExpectedStatus: r.ExpectedStatus,
				ActualStatus:   r.ActualStatus,
				ExpectedBody:   expStr,
				ActualBody:     actStr,
			})
			continue
		}
		rep.Matched++
	}
	if rep.GoOwned > 0 {
		rep.CoverageRate = float64(rep.Handled) / float64(rep.GoOwned)
	}
	return rep
}

func isOmittedBody(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var obj struct {
		Omitted bool `json:"omitted"`
	}
	return json.Unmarshal(raw, &obj) == nil && obj.Omitted
}

func DiffDB(ctx context.Context, initDB, expectedDB, actualDB *sql.DB, opts DiffOptions) (DBDiffReport, error) {
	rep := DBDiffReport{
		IgnoredColumns: normalizeList(opts.IgnoreDBColumns),
		IgnoredTables:  normalizeList(opts.IgnoreDBTables),
	}
	ignoreColSet := buildIgnoreSet(rep.IgnoredColumns)
	ignoreTblSet := buildIgnoreSet(rep.IgnoredTables)
	tsSet := opts.tsWhitelist()

	expTables, err := listTables(ctx, expectedDB)
	if err != nil {
		return rep, fmt.Errorf("list expected tables: %w", err)
	}
	actTables, err := listTables(ctx, actualDB)
	if err != nil {
		return rep, fmt.Errorf("list actual tables: %w", err)
	}
	var initTables []string
	if initDB != nil {
		initTables, err = listTables(ctx, initDB)
		if err != nil {
			return rep, fmt.Errorf("list init tables: %w", err)
		}
	}
	allTables := mergeSortedStrings(expTables, actTables)
	expSet := toStringSet(expTables)
	actSet := toStringSet(actTables)
	initSet := toStringSet(initTables)

	fixed := httpIDs(opts.ActualIDs)
	refs := opts.refs
	if refs == nil && opts.RemapULIDRefs && opts.NormalizeNewULIDs && initDB != nil {
		refs, err = buildULIDRefs(ctx, initDB, expectedDB, actualDB, allTables, ignoreColSet, ignoreTblSet, tsSet, opts.ActualIDs)
		if err != nil {
			return rep, err
		}
	}

	for _, table := range allTables {
		if ignoreTblSet[strings.ToLower(table)] {
			if expSet[table] {
				if cnt, cErr := countTableRows(ctx, expectedDB, table); cErr == nil {
					rep.IgnoredTableRows += cnt
				}
			}
			continue
		}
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
		expCols, err := tableColumns(ctx, expectedDB, table)
		if err != nil {
			return rep, fmt.Errorf("expected table %s columns: %w", table, err)
		}
		actCols, err := tableColumns(ctx, actualDB, table)
		if err != nil {
			return rep, fmt.Errorf("actual table %s columns: %w", table, err)
		}
		commonCols, schemaDiffs := alignColumns(table, expCols, actCols)
		if len(schemaDiffs) > 0 {
			rep.RowsCompared += len(schemaDiffs)
			rep.RowsDiff += len(schemaDiffs)
			rep.Diffs = append(rep.Diffs, schemaDiffs...)
		}
		if len(commonCols) == 0 {
			continue
		}

		expRows, err := readTableRows(ctx, expectedDB, table, commonCols, false, opts.RedactContent, nil, nil)
		if err != nil {
			return rep, fmt.Errorf("read expected %s: %w", table, err)
		}
		actRows, err := readTableRows(ctx, actualDB, table, commonCols, opts.MaskActualDB, opts.RedactContent, opts.Tracker, opts.ActualIDs)
		if err != nil {
			return rep, fmt.Errorf("read actual %s: %w", table, err)
		}
		var initRows map[string]map[string]sql.NullString
		if initDB != nil && initSet[table] {
			initRows, err = readTableRows(ctx, initDB, table, commonCols, false, opts.RedactContent, nil, nil)
			if err != nil {
				return rep, fmt.Errorf("read init %s: %w", table, err)
			}
		}

		expRows = refs.apply(table, commonCols, expRows, true)
		actRows = refs.apply(table, commonCols, actRows, false)
		if opts.NormalizeNewULIDs && initRows != nil {
			expRows, actRows = remapNewULIDRows(table, commonCols, initRows, expRows, actRows, ignoreColSet, tsSet, fixed, opts.NormalizedULIDs)
		}

		keys := mergeSortedStrings(mapKeys(expRows), mapKeys(actRows))
		for _, rk := range keys {
			er, hasExp := expRows[rk]
			ar, hasAct := actRows[rk]
			if initRows != nil {
				ir, hasInit := initRows[rk]
				expUnchanged := hasInit == hasExp && (!hasInit || rowsStrictlyEqual(table, commonCols, ir, er, ignoreColSet))
				actUnchanged := hasInit == hasAct && (!hasInit || rowsStrictlyEqual(table, commonCols, ir, ar, ignoreColSet))
				if expUnchanged && actUnchanged {
					rep.RowsUntouched++
					continue
				}
			}
			rep.RowsCompared++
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
			for _, col := range commonCols {
				if isColumnIgnored(ignoreColSet, table, col.Name) {
					rep.IgnoredCells++
					continue
				}
				ev := er[col.Name]
				av := ar[col.Name]
				if !cellValuesEqual(table, col.Name, ev, av, tsSet, opts.HandledWindows, opts.InitialTimestamps, opts.AppliedTSWindows) &&
					!(ev.Valid && av.Valid && cellWithinSlack(ev.String, av.String, table+"."+col.Name, opts.slackRules(tsSet))) {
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

func alignColumns(table string, expCols, actCols []dbColumn) ([]dbColumn, []DBDiffEntry) {
	expMap := make(map[string]dbColumn, len(expCols))
	for _, c := range expCols {
		expMap[c.Name] = c
	}
	actMap := make(map[string]dbColumn, len(actCols))
	for _, c := range actCols {
		actMap[c.Name] = c
	}
	var common []dbColumn
	var diffs []DBDiffEntry
	for _, c := range expCols {
		if _, ok := actMap[c.Name]; ok {
			common = append(common, c)
		} else {
			diffs = append(diffs, DBDiffEntry{Table: table, Column: c.Name, Kind: "column_schema_mismatch", Expected: "present", Actual: "missing"})
		}
	}
	for _, c := range actCols {
		if _, ok := expMap[c.Name]; !ok {
			diffs = append(diffs, DBDiffEntry{Table: table, Column: c.Name, Kind: "column_schema_mismatch", Expected: "missing", Actual: "present"})
		}
	}
	return common, diffs
}

func httpIDs(actualIDs map[string]string) map[string]bool {
	fixed := make(map[string]bool, len(actualIDs))
	for _, expected := range actualIDs {
		fixed[expected] = true
	}
	return fixed
}

func remapNewULIDRows(
	table string,
	cols []dbColumn,
	initRows, expRows, actRows map[string]map[string]sql.NullString,
	ignoreColSet map[string]bool,
	tsSet map[string]bool,
	fixed map[string]bool,
	ulidCounts map[string]int,
) (map[string]map[string]sql.NullString, map[string]map[string]sql.NullString) {
	var pkCols []dbColumn
	for _, c := range cols {
		if c.PK > 0 {
			pkCols = append(pkCols, c)
		}
	}
	if len(pkCols) != 1 {
		return expRows, actRows
	}
	pkName := pkCols[0].Name

	isNewULIDRow := func(rk string, row map[string]sql.NullString) bool {
		if _, existed := initRows[rk]; existed {
			return false
		}
		v := row[pkName]
		return v.Valid && isULIDString(v.String) && !fixed[v.String]
	}

	type keyedRow struct {
		origKey string
		sig     string
		row     map[string]sql.NullString
	}
	rowSig := func(row map[string]sql.NullString) string {
		parts := make([]string, 0, len(cols))
		for _, c := range cols {
			if c.Name == pkName || isColumnIgnored(ignoreColSet, table, c.Name) {
				continue
			}
			v := row[c.Name]
			val := formatCell(v)
			if isWriteTSWhitelisted(tsSet, table, c.Name) && v.Valid && isRFC3339Timestamp(v.String) {
				val = "<TS>"
			}
			parts = append(parts, c.Name+"="+val)
		}
		return strings.Join(parts, "|")
	}

	var newExp, newAct []keyedRow
	for rk, r := range expRows {
		if _, paired := actRows[rk]; !paired && isNewULIDRow(rk, r) {
			newExp = append(newExp, keyedRow{origKey: rk, sig: rowSig(r), row: r})
		}
	}
	for rk, r := range actRows {
		if _, paired := expRows[rk]; !paired && isNewULIDRow(rk, r) {
			newAct = append(newAct, keyedRow{origKey: rk, sig: rowSig(r), row: r})
		}
	}
	if len(newExp) == 0 || len(newAct) == 0 {
		return expRows, actRows
	}

	sort.Slice(newExp, func(i, j int) bool {
		if newExp[i].sig != newExp[j].sig {
			return newExp[i].sig < newExp[j].sig
		}
		return newExp[i].origKey < newExp[j].origKey
	})
	sort.Slice(newAct, func(i, j int) bool {
		if newAct[i].sig != newAct[j].sig {
			return newAct[i].sig < newAct[j].sig
		}
		return newAct[i].origKey < newAct[j].origKey
	})

	nextExp := make(map[string]map[string]sql.NullString, len(expRows))
	for k, v := range expRows {
		nextExp[k] = v
	}
	nextAct := make(map[string]map[string]sql.NullString, len(actRows))
	for k, v := range actRows {
		nextAct[k] = v
	}

	n := len(newExp)
	if len(newAct) < n {
		n = len(newAct)
	}
	for i := 0; i < n; i++ {
		placeholder := fmt.Sprintf("<NEW_ULID_%d>", i+1)
		newKey := pkName + "=" + placeholder
		delete(nextExp, newExp[i].origKey)
		delete(nextAct, newAct[i].origKey)
		ec := cloneRow(newExp[i].row)
		ec[pkName] = sql.NullString{String: placeholder, Valid: true}
		ac := cloneRow(newAct[i].row)
		ac[pkName] = sql.NullString{String: placeholder, Valid: true}
		nextExp[newKey] = ec
		nextAct[newKey] = ac
		if ulidCounts != nil {
			ulidCounts[table]++
		}
	}
	return nextExp, nextAct
}

func cloneRow(r map[string]sql.NullString) map[string]sql.NullString {
	out := make(map[string]sql.NullString, len(r))
	for k, v := range r {
		out[k] = v
	}
	return out
}

func rowsStrictlyEqual(table string, cols []dbColumn, a, b map[string]sql.NullString, ignoreSet map[string]bool) bool {
	for _, c := range cols {
		if isColumnIgnored(ignoreSet, table, c.Name) {
			continue
		}
		if !cellValuesEqual(table, c.Name, a[c.Name], b[c.Name], nil, nil, nil, nil) {
			return false
		}
	}
	return true
}

func attributedHTTPWindow(ev WSOutEntry, httpRecords []CapturedHTTP) (TimeWindow, bool) {
	if len(httpRecords) == 0 || ev.TraceSeq == 0 {
		return TimeWindow{}, true
	}
	if ev.TSMs > 0 {
		var best *CapturedHTTP
		covered := false
		for i := range httpRecords {
			h := &httpRecords[i]
			if h.Seq == 0 || h.StartedMS <= 0 || ev.TSMs < h.StartedMS || ev.TSMs > h.TSMs {
				continue
			}
			covered = true
			if !h.Skipped && (best == nil || h.TSMs < best.TSMs) {
				best = h
			}
		}
		if best != nil {
			return best.Window, true
		}
		if covered {
			return TimeWindow{}, false
		}
	}
	for i, h := range httpRecords {
		if h.Seq == 0 {
			continue
		}
		var prevSeq uint64
		if i > 0 {
			prevSeq = httpRecords[i-1].Seq
		}
		if ev.TraceSeq > prevSeq && ev.TraceSeq < h.Seq {
			if h.Skipped || h.StartedMS > 0 && ev.TSMs > 0 || ev.Reconcile {
				return TimeWindow{}, false
			}
			if h.TSMs > 0 && ev.TSMs > 0 {
				delta := h.TSMs - ev.TSMs
				if delta < -200 || delta > 5000 {
					return TimeWindow{}, false
				}
			}
			return h.Window, true
		}
	}
	return TimeWindow{}, false
}

func DiffWSEvents(expected []WSOutEntry, actual []CapturedWSEvent, opts DiffOptions) WSDiffReport {
	ignored := normalizeList(opts.IgnoreWSFields)
	ignoreMap := toStringSet(ignored)
	bgList := opts.BackgroundWSEvents
	if len(bgList) == 0 {
		bgList = DefaultBackgroundWSEvents
	}
	bgSet := toStringSet(bgList)
	tsSet := opts.tsWhitelist()

	rep := WSDiffReport{
		Actual:        len(actual),
		IgnoredFields: ignored,
	}

	type expWithWin struct {
		ev  WSOutEntry
		win TimeWindow
	}
	var filteredExp []expWithWin
	for _, ev := range expected {
		lowerKind := strings.ToLower(ev.EventKind)
		if bgSet[lowerKind] {
			rep.BackgroundFiltered++
			if rep.BackgroundKinds == nil {
				rep.BackgroundKinds = make(map[string]int)
			}
			rep.BackgroundKinds[ev.EventKind]++
			continue
		}
		win, ok := attributedHTTPWindow(ev, opts.HTTPRecords)
		if opts.FilterUnattributedWS && !ok {
			rep.UnattributedFiltered++
			if rep.UnattributedKinds == nil {
				rep.UnattributedKinds = make(map[string]int)
			}
			rep.UnattributedKinds[ev.EventKind]++
			continue
		}
		filteredExp = append(filteredExp, expWithWin{ev: ev, win: win})
	}
	rep.Expected = len(filteredExp)
	var keptAct []CapturedWSEvent
	for _, a := range actual {
		if bgSet[strings.ToLower(a.EventKind)] {
			rep.ActualBackground++
			continue
		}
		keptAct = append(keptAct, a)
	}
	actual = keptAct

	type normWS struct {
		kind string
		norm any
		str  string
		win  TimeWindow
	}
	expNorms := make([]normWS, len(filteredExp))
	for i, item := range filteredExp {
		n, s := prepareJSON(item.ev.Data, false, opts.RedactContent, ignoreMap, nil)
		n = opts.refs.substitute(n, true)
		expNorms[i] = normWS{kind: item.ev.EventKind, norm: n, str: s, win: item.win}
	}
	actNorms := make([]normWS, len(actual))
	for i, a := range actual {
		n, s := prepareJSON([]byte(replaceIDs(string(a.Data), opts.ActualIDs)), opts.MaskActualDB, opts.RedactContent, ignoreMap, opts.Tracker)
		n = opts.refs.substitute(n, false)
		actNorms[i] = normWS{kind: a.EventKind, norm: n, str: s}
	}

	wsEqual := func(e, a normWS, recordTS bool) bool {
		if e.kind != a.kind {
			return false
		}
		var windows []TimeWindow
		if e.win.EndMS > 0 {
			windows = []TimeWindow{e.win}
		} else {
			windows = opts.HandledWindows
		}
		var applied *[]AppliedTimestampWindow
		if recordTS {
			applied = opts.AppliedTSWindows
		}
		return jsonValuesEqual(e.norm, a.norm, "ws."+e.kind, tsSet, windows, opts.InitialTimestamps, applied) ||
			opts.TimestampSlackMS > 0 && jsonWithinSlack(e.norm, a.norm, "ws."+e.kind, opts.slackRules(tsSet))
	}

	m, n := len(expNorms), len(actNorms)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if wsEqual(expNorms[i], actNorms[j], false) {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	i, j := 0, 0
	for i < m && j < n {
		if wsEqual(expNorms[i], actNorms[j], true) {
			rep.Matched++
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, WSDiffEntry{
				Index:        i,
				Kind:         "missing_event",
				ExpectedKind: expNorms[i].kind,
				ExpectedData: expNorms[i].str,
			})
			i++
		} else {
			rep.Diff++
			rep.Diffs = append(rep.Diffs, WSDiffEntry{
				Index:      j,
				Kind:       "extra_event",
				ActualKind: actNorms[j].kind,
				ActualData: actNorms[j].str,
			})
			j++
		}
	}
	for ; i < m; i++ {
		rep.Diff++
		rep.Diffs = append(rep.Diffs, WSDiffEntry{
			Index:        i,
			Kind:         "missing_event",
			ExpectedKind: expNorms[i].kind,
			ExpectedData: expNorms[i].str,
		})
	}
	for ; j < n; j++ {
		rep.Diff++
		rep.Diffs = append(rep.Diffs, WSDiffEntry{
			Index:      j,
			Kind:       "extra_event",
			ActualKind: actNorms[j].kind,
			ActualData: actNorms[j].str,
		})
	}
	rep.TotalCompared = rep.Matched + rep.Diff
	return rep
}

func DiffHerdrWrites(expected []HerdrRPCEntry, actual []RecordedHerdrWrite, redactContent bool, tracker *MaskTracker) HerdrDiffReport {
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
		expNorm, expStr := prepareJSON(exp.Params, false, redactContent, nil, nil)
		actNorm, actStr := prepareJSON(act.Params, true, redactContent, nil, tracker)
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
	rep.TotalUnits = rep.HTTP.TotalCompared + rep.DB.RowsCompared + rep.WS.TotalCompared + rep.Herdr.TotalCompared
	rep.DiffUnits = rep.HTTP.Diff + rep.DB.RowsDiff + rep.WS.Diff + rep.Herdr.Diff
	if rep.TotalUnits > 0 {
		rep.DiffRate = float64(rep.DiffUnits) / float64(rep.TotalUnits)
	} else {
		rep.DiffRate = 0
	}
	rep.ZeroDiff = rep.DiffUnits == 0 && rep.TotalUnits > 0

	rep.Gate1Reasons = nil
	if rep.TotalUnits == 0 {
		rep.Gate1Reasons = append(rep.Gate1Reasons, "zero compared units (no effective replay coverage)")
	}
	if rep.HTTP.UnexpectedSkipped > 0 {
		rep.Gate1Reasons = append(rep.Gate1Reasons, fmt.Sprintf("%d Go-owned HTTP request(s) unexpectedly skipped", rep.HTTP.UnexpectedSkipped))
	}
	if rep.DiffRate > rep.Gate1Threshold {
		rep.Gate1Reasons = append(rep.Gate1Reasons, fmt.Sprintf("diff_rate %.4f%% exceeds gate1 threshold %.2f%%", rep.DiffRate*100, rep.Gate1Threshold*100))
	}
	rep.Gate1Passed = len(rep.Gate1Reasons) == 0
}

func FormatSummary(rep Report) string {
	var b strings.Builder
	status := "PASS"
	if !rep.Gate1Passed {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "shadow-replay [%s] boot=%s diff_rate=%.4f%% (%d/%d, gate1<=%.2f%%)\n",
		status, rep.BootName, rep.DiffRate*100, rep.DiffUnits, rep.TotalUnits, rep.Gate1Threshold*100)
	for _, r := range rep.Gate1Reasons {
		fmt.Fprintf(&b, "  gate1_fail: %s\n", r)
	}
	fmt.Fprintf(&b, "  trace: total=%d handled=%d skipped=%d\n", rep.TraceTotal, rep.TraceHandled, rep.TraceSkipped)
	fmt.Fprintf(&b, "  http:  total=%d go_owned=%d handled=%d unexpected_skipped=%d non_go_skipped=%d coverage=%.1f%% matched=%d diff=%d\n",
		rep.HTTP.TotalRequests, rep.HTTP.GoOwned, rep.HTTP.Handled, rep.HTTP.UnexpectedSkipped, rep.HTTP.NonGoSkipped,
		rep.HTTP.CoverageRate*100, rep.HTTP.Matched, rep.HTTP.Diff)
	fmt.Fprintf(&b, "  db:    tables=%d changed_rows=%d matched=%d diff=%d untouched=%d ignored_cells=%d ignored_table_rows=%d\n",
		rep.DB.TablesCompared, rep.DB.RowsCompared, rep.DB.RowsMatched, rep.DB.RowsDiff, rep.DB.RowsUntouched,
		rep.DB.IgnoredCells, rep.DB.IgnoredTableRows)
	if len(rep.DB.IgnoredColumns) > 0 {
		fmt.Fprintf(&b, "  db_ignored_columns: %s\n", strings.Join(rep.DB.IgnoredColumns, ", "))
	}
	if len(rep.DB.IgnoredTables) > 0 {
		fmt.Fprintf(&b, "  db_ignored_tables: %s\n", strings.Join(rep.DB.IgnoredTables, ", "))
	}
	fmt.Fprintf(&b, "  ws:    expected=%d actual=%d matched=%d diff=%d background_filtered=%d actual_background_filtered=%d unattributed_filtered=%d\n",
		rep.WS.Expected, rep.WS.Actual, rep.WS.Matched, rep.WS.Diff, rep.WS.BackgroundFiltered, rep.WS.ActualBackground, rep.WS.UnattributedFiltered)
	if len(rep.WS.BackgroundKinds) > 0 {
		fmt.Fprintf(&b, "  ws_background_kinds: %s\n", formatCountMap(rep.WS.BackgroundKinds))
	}
	if len(rep.WS.UnattributedKinds) > 0 {
		fmt.Fprintf(&b, "  ws_unattributed_kinds: %s\n", formatCountMap(rep.WS.UnattributedKinds))
	}
	if len(rep.WS.IgnoredFields) > 0 {
		fmt.Fprintf(&b, "  ws_ignored_fields: %s\n", strings.Join(rep.WS.IgnoredFields, ", "))
	}
	if len(rep.SideEffects) > 0 {
		fmt.Fprintf(&b, "  side_effects: %s\n", formatCountMap(rep.SideEffects))
	}
	fmt.Fprintf(&b, "  herdr: expected=%d actual=%d matched=%d diff=%d\n",
		rep.Herdr.Expected, rep.Herdr.Actual, rep.Herdr.Matched, rep.Herdr.Diff)
	if len(rep.Transparency.MaskedDBColumns) > 0 {
		fmt.Fprintf(&b, "  masked_db_columns: %s\n", strings.Join(rep.Transparency.MaskedDBColumns, ", "))
	}
	if len(rep.Transparency.MaskedJSONKeys) > 0 {
		fmt.Fprintf(&b, "  masked_json_keys: %s\n", strings.Join(rep.Transparency.MaskedJSONKeys, ", "))
	}
	if len(rep.Transparency.WriteTimestampWhitelist) > 0 {
		fmt.Fprintf(&b, "  write_timestamp_whitelist: %s\n", strings.Join(rep.Transparency.WriteTimestampWhitelist, ", "))
	}
	if len(rep.Transparency.AppliedTimestampWindows) > 0 {
		fmt.Fprintf(&b, "  applied_timestamp_windows (%d):\n", len(rep.Transparency.AppliedTimestampWindows))
		for _, aw := range rep.Transparency.AppliedTimestampWindows {
			fmt.Fprintf(&b, "    - %s.%s [%d..%d] (%s): exp=%s act=%s\n",
				aw.Scope, aw.Field, aw.WindowStartMS, aw.WindowEndMS, aw.WindowSource, aw.Expected, aw.Actual)
		}
	}
	if len(rep.Transparency.NormalizedNewULIDs) > 0 {
		fmt.Fprintf(&b, "  normalized_new_ulids: %s\n", formatCountMap(rep.Transparency.NormalizedNewULIDs))
	}
	for _, note := range rep.Transparency.Notes {
		fmt.Fprintf(&b, "  note: %s\n", note)
	}
	return b.String()
}

func formatCountMap(m map[string]int) string {
	keys := sortedMapKeys(m)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, ", ")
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

func countTableRows(ctx context.Context, conn *sql.DB, table string) (int, error) {
	var n int
	err := conn.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s", quoteIdent(table))).Scan(&n)
	return n, err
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

func readTableRows(ctx context.Context, conn *sql.DB, table string, cols []dbColumn, applyMask, redactContent bool, tracker *MaskTracker, ids map[string]string) (map[string]map[string]sql.NullString, error) {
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
			if v.Valid {
				v.String = replaceIDs(v.String, ids)
			}
			if applyMask && v.Valid {
				v.String = maskDBColumnValue(table, c.Name, v.String, redactContent, tracker)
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

func cellValuesEqual(table, column string, exp, act sql.NullString, tsSet map[string]bool, windows []TimeWindow, initial map[string]bool, applied *[]AppliedTimestampWindow) bool {
	if exp.Valid != act.Valid {
		return false
	}
	if !exp.Valid {
		return true
	}
	if exp.String == act.String {
		return true
	}
	if isWriteTSWhitelisted(tsSet, table, column) {
		if w, ok := matchTimeWindows(exp.String, act.String, windows, initial); ok {
			recordAppliedWindow(applied, table, column, exp.String, act.String, w)
			return true
		}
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

func prepareJSON(raw []byte, applyMask, redactContent bool, ignoreFields map[string]bool, tracker *MaskTracker) (any, string) {
	if len(raw) == 0 {
		return nil, "null"
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return string(raw), string(raw)
	}
	if applyMask {
		parsed = maskJSONValueTracked(parsed, redactContent, tracker)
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

func jsonValuesEqual(exp, act any, scope string, tsSet map[string]bool, windows []TimeWindow, initial map[string]bool, applied *[]AppliedTimestampWindow) bool {
	if reflect.DeepEqual(exp, act) {
		return true
	}
	if len(tsSet) == 0 || len(windows) == 0 {
		return false
	}
	switch e := exp.(type) {
	case map[string]any:
		a, ok := act.(map[string]any)
		if !ok || len(e) != len(a) {
			return false
		}
		for k, ev := range e {
			av, exists := a[k]
			if !exists {
				return false
			}
			es, eStr := ev.(string)
			as, aStr := av.(string)
			if eStr && aStr && es != as && isWriteTSWhitelisted(tsSet, scope, k) {
				if w, ok := matchTimeWindows(es, as, windows, initial); ok {
					recordAppliedWindow(applied, scope, k, es, as, w)
					continue
				}
			}
			if !jsonValuesEqual(ev, av, scope, tsSet, windows, initial, applied) {
				return false
			}
		}
		return true
	case []any:
		a, ok := act.([]any)
		if !ok || len(e) != len(a) {
			return false
		}
		for i := range e {
			if !jsonValuesEqual(e[i], a[i], scope, tsSet, windows, initial, applied) {
				return false
			}
		}
		return true
	default:
		return false
	}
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
