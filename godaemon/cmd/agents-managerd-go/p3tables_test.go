//go:build p3report || p3soak

package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type p3TableSum struct {
	Rows     int64  `json:"rows"`
	MaxRowid *int64 `json:"max_rowid"`
	Hash     string `json:"hash"`
}

type p3TableChange struct {
	Table  string      `json:"table"`
	Before *p3TableSum `json:"before"`
	After  *p3TableSum `json:"after"`
}

type p3CoreTables struct {
	DB      string          `json:"db"`
	Tables  int             `json:"tables"`
	Changed []p3TableChange `json:"changed"`
	Error   string          `json:"error,omitempty"`
}

func p3Quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func p3TableSums(path string) (map[string]p3TableSum, error) {
	conn, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	rows, err := conn.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]p3TableSum, len(names))
	for _, n := range names {
		s, err := p3TableSum1(conn, n)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		out[n] = s
	}
	return out, nil
}

func p3TableSum1(conn *sql.DB, table string) (p3TableSum, error) {
	var s p3TableSum
	q := p3Quote(table)
	var maxRowid sql.NullInt64
	if err := conn.QueryRow("SELECT max(rowid) FROM " + q).Scan(&maxRowid); err == nil {
		if maxRowid.Valid {
			v := maxRowid.Int64
			s.MaxRowid = &v
		}
	}
	rows, err := conn.Query("SELECT * FROM " + q)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return s, err
	}
	var lines []string
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return s, err
		}
		var b strings.Builder
		for _, v := range vals {
			switch x := v.(type) {
			case []byte:
				fmt.Fprintf(&b, "b%d:%x|", len(x), x)
			case string:
				fmt.Fprintf(&b, "s%d:%s|", len(x), x)
			default:
				fmt.Fprintf(&b, "%T:%v|", x, x)
			}
		}
		lines = append(lines, b.String())
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	sort.Strings(lines)
	h := sha256.New()
	h.Write([]byte(strings.Join(cols, "\x00")))
	for _, l := range lines {
		h.Write([]byte{'\n'})
		h.Write([]byte(l))
	}
	s.Rows = int64(len(lines))
	s.Hash = hex.EncodeToString(h.Sum(nil))[:16]
	return s, nil
}

func p3CompareTables(label string, before map[string]p3TableSum, beforeErr error, path string) p3CoreTables {
	res := p3CoreTables{DB: label, Changed: []p3TableChange{}}
	if beforeErr != nil {
		res.Error = "before: " + beforeErr.Error()
		return res
	}
	after, err := p3TableSums(path)
	if err != nil {
		res.Error = "after: " + err.Error()
		return res
	}
	names := map[string]bool{}
	for n := range before {
		names[n] = true
	}
	for n := range after {
		names[n] = true
	}
	res.Tables = len(names)
	var sorted []string
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, n := range sorted {
		b, okB := before[n]
		a, okA := after[n]
		if okB && okA && b.Rows == a.Rows && b.Hash == a.Hash && ((b.MaxRowid == nil) == (a.MaxRowid == nil)) && (b.MaxRowid == nil || *b.MaxRowid == *a.MaxRowid) {
			continue
		}
		ch := p3TableChange{Table: n}
		if okB {
			ch.Before = &b
		}
		if okA {
			ch.After = &a
		}
		res.Changed = append(res.Changed, ch)
	}
	return res
}

func TestP3TableSumsDetectSameSizeUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	conn, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range []string{
		`CREATE TABLE bots (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT) WITHOUT ROWID`,
		`INSERT INTO bots VALUES ('a', 'aaaa'), ('b', 'bbbb')`,
		`INSERT INTO kv VALUES ('x', '1')`,
	} {
		if _, err := conn.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	before, err := p3TableSums(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := p3CompareTables("x", before, nil, path); len(got.Changed) != 0 || got.Tables != 2 || got.Error != "" {
		t.Fatalf("untouched db reported changes: %+v", got)
	}
	if _, err := conn.Exec(`UPDATE bots SET name = 'cccc' WHERE id = 'a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`UPDATE kv SET v = '2'`); err != nil {
		t.Fatal(err)
	}
	got := p3CompareTables("x", before, nil, path)
	if len(got.Changed) != 2 || got.Changed[0].Table != "bots" || got.Changed[1].Table != "kv" {
		t.Fatalf("same-size updates not detected: %+v", got)
	}
	if got.Changed[0].Before.Rows != got.Changed[0].After.Rows || *got.Changed[0].Before.MaxRowid != *got.Changed[0].After.MaxRowid {
		t.Fatalf("row count and max(rowid) should be unchanged, only the hash: %+v", got.Changed[0])
	}
}
