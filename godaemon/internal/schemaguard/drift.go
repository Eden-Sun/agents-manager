package schemaguard

import (
	"fmt"
	"slices"
	"strings"
)

func Drift(want, have []Object) []string {
	var problems []string
	for _, w := range want {
		h, ok := findObject(have, w.Kind, w.Name)
		if !ok {
			problems = append(problems, fmt.Sprintf("程式會建 %s %s，這個資料庫卻沒有：`%s`", w.Kind, w.Name, w.SQL))
			continue
		}
		if w.Kind != "table" {
			if h.SQL != w.SQL {
				problems = append(problems, fmt.Sprintf(
					"%s %s 的定義跟程式不同——這個資料庫：`%s`；程式：`%s`。`CREATE … IF NOT EXISTS` 不會換掉既有的定義，要在 migrate 裡明確換掉。",
					w.Kind, w.Name, h.SQL, w.SQL))
			}
			continue
		}
		problems = append(problems, tableDrift(w, h)...)
	}
	return problems
}

func findObject(objects []Object, kind, name string) (Object, bool) {
	for _, o := range objects {
		if o.Kind == kind && o.Name == name {
			return o, true
		}
	}
	return Object{}, false
}

func tableDrift(w, h Object) []string {
	var problems []string
	var missing []string
	for _, c := range w.Columns {
		if !containsFold(h.Columns, c) {
			missing = append(missing, w.Name+"."+c)
		}
	}
	for _, wc := range w.ColDefs {
		hc, ok := findCol(h.ColDefs, wc.Name)
		if !ok {
			continue
		}
		wt, ht := strings.ToUpper(wc.Type), strings.ToUpper(hc.Type)
		if wt != ht || wc.NotNull != hc.NotNull || !sameDefault(wc, hc) || wc.PK != hc.PK {
			problems = append(problems, fmt.Sprintf(
				"表 %s 的欄位 %s 定義跟程式不同——這個資料庫：型別 `%s`、NOT NULL %d、預設 %s、主鍵序 %d；程式：型別 `%s`、NOT NULL %d、預設 %s、主鍵序 %d。改型別／預設值要重建表，是非 additive 的 migration，請在 migrate 明確處理。",
				w.Name, wc.Name, hc.Type, hc.NotNull, showDefault(hc), hc.PK, wc.Type, wc.NotNull, showDefault(wc), wc.PK))
		}
	}
	if len(missing) > 0 {
		problems = append(problems, fmt.Sprintf(
			"程式建的表有 %s 但這個資料庫沒有。CREATE TABLE IF NOT EXISTS 對既有 DB 不做事，請在建 %s 的那個 migrate 補一條 `ALTER TABLE %s ADD COLUMN …`（既有列要能留白）。",
			strings.Join(missing, "、"), w.Name, w.Name))
	}
	wantC, haveC := ConstraintDefs(w.SQL), ConstraintDefs(h.SQL)
	if !slices.Equal(wantC, haveC) {
		problems = append(problems, fmt.Sprintf(
			"表 %s 的約束跟程式不同——這個資料庫少了：%s；多了：%s。CHECK 沒辦法用 ALTER TABLE 改：要在建 %s 的那個 migrate 裡重建表。",
			w.Name, onlyIn(wantC, haveC), onlyIn(haveC, wantC), w.Name))
	}
	return problems
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

func findCol(defs []ColDef, name string) (ColDef, bool) {
	for _, d := range defs {
		if strings.EqualFold(d.Name, name) {
			return d, true
		}
	}
	return ColDef{}, false
}

func sameDefault(a, b ColDef) bool {
	if a.Default.Valid != b.Default.Valid {
		return false
	}
	return strings.TrimSpace(a.Default.String) == strings.TrimSpace(b.Default.String)
}

func showDefault(c ColDef) string {
	if !c.Default.Valid {
		return "（無）"
	}
	return "`" + strings.TrimSpace(c.Default.String) + "`"
}

func onlyIn(a, b []string) string {
	var miss []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			miss = append(miss, x)
		}
	}
	if len(miss) == 0 {
		return "（沒有）"
	}
	return strings.Join(miss, "；")
}
