package schemaguard

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

type ColDef struct {
	Name    string
	Type    string
	NotNull int64
	Default sql.NullString
	PK      int64
}

type Object struct {
	Kind    string
	Name    string
	Table   string
	SQL     string
	Columns []string
	ColDefs []ColDef
}

func ReadObjects(ctx context.Context, db *sql.DB) ([]Object, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT type, name, tbl_name, sql FROM sqlite_master
		  WHERE sql IS NOT NULL AND substr(name, 1, 7) != 'sqlite_'
		  ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	type raw struct{ kind, name, table, sql string }
	var found []raw
	for rows.Next() {
		var r raw
		if err := rows.Scan(&r.kind, &r.name, &r.table, &r.sql); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	columns, err := allTableColumns(ctx, db)
	if err != nil {
		return nil, err
	}
	out := make([]Object, 0, len(found))
	for _, r := range found {
		var defs []ColDef
		if r.kind == "table" {
			defs = columns[r.name]
		}
		cols := make([]string, 0, len(defs))
		for _, c := range defs {
			cols = append(cols, c.Name)
		}
		out = append(out, Object{Kind: r.kind, Name: r.name, Table: r.table, SQL: NormalizeSQL(r.sql), Columns: cols, ColDefs: defs})
	}
	return out, nil
}

func allTableColumns(ctx context.Context, db *sql.DB) (map[string][]ColDef, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT m.name, c.name, c.type, c."notnull", c.dflt_value, c.pk
		   FROM sqlite_master m JOIN pragma_table_info(m.name) c
		  WHERE m.type = 'table' AND m.sql IS NOT NULL AND substr(m.name, 1, 7) != 'sqlite_'
		  ORDER BY m.name, c.cid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]ColDef{}
	for rows.Next() {
		var table string
		var c ColDef
		var typ sql.NullString
		if err := rows.Scan(&table, &c.Name, &typ, &c.NotNull, &c.Default, &c.PK); err != nil {
			return nil, err
		}
		c.Type = typ.String
		out[table] = append(out[table], c)
	}
	return out, rows.Err()
}

func NormalizeSQL(sql string) string {
	rs := []rune(sql)
	var out []rune
	space := false
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		if c == '-' && i+1 < len(rs) && rs[i+1] == '-' {
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			space = true
			continue
		}
		if unicode.IsSpace(c) {
			space = true
			continue
		}
		if space && len(out) > 0 && !isTight(out[len(out)-1]) && !isTight(c) {
			out = append(out, ' ')
		}
		space = false
		out = append(out, c)
		if c == '\'' || c == '"' {
			for i+1 < len(rs) {
				i++
				q := rs[i]
				out = append(out, q)
				if q != c {
					continue
				}
				if i+1 < len(rs) && rs[i+1] == c {
					i++
					out = append(out, c)
					continue
				}
				break
			}
		}
	}
	return string(out)
}

func isTight(c rune) bool {
	return strings.ContainsRune("(),;=<>!", c)
}

var constraintKeywords = []string{"CHECK", "UNIQUE(", "FOREIGN KEY(", "REFERENCES"}

func ConstraintDefs(sql string) []string {
	open := strings.IndexByte(sql, '(')
	if open < 0 {
		return nil
	}
	body := sql[open+1:]
	var defs []string
	depth := 0
	start := 0
	var quote byte
scan:
	for i := 0; i < len(body); i++ {
		c := body[i]
		if quote != 0 {
			if c == quote {
				if i+1 < len(body) && body[i+1] == quote {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '(':
			depth++
		case ')':
			if depth == 0 {
				defs = append(defs, body[start:i])
				break scan
			}
			depth--
		case ',':
			if depth == 0 {
				defs = append(defs, body[start:i])
				start = i + 1
			}
		}
	}
	var out []string
	for _, d := range defs {
		d = strings.TrimSpace(d)
		upper := strings.ToUpper(d)
		for _, k := range constraintKeywords {
			if strings.Contains(upper, k) {
				out = append(out, d)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

func Dump(objects []Object) string {
	var b strings.Builder
	for _, o := range objects {
		fmt.Fprintf(&b, "%s %s ON %s: %s\n", o.Kind, o.Name, o.Table, o.SQL)
	}
	return b.String()
}

func Fingerprint(objects []Object) string {
	h := uint64(0xcbf29ce484222325)
	for _, b := range []byte(Dump(objects)) {
		h ^= uint64(b)
		h *= 0x100000001b3
	}
	return fmt.Sprintf("%016x", h)
}
