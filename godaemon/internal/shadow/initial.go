package shadow

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
)

var initialValue = regexp.MustCompile(`\b(?:[0-7][0-9A-HJKMNP-TV-Z]{25}|\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d))`)

func initialValues(ctx context.Context, conn *sql.DB) (ids, stamps map[string]bool, err error) {
	ids, stamps = map[string]bool{}, map[string]bool{}
	tables, err := listTables(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	for _, table := range tables {
		if err := initialTableValues(ctx, conn, table, ids, stamps); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", table, err)
		}
	}
	return ids, stamps, nil
}

func initialTableValues(ctx context.Context, conn *sql.DB, table string, ids, stamps map[string]bool) error {
	cols, err := tableColumns(ctx, conn, table)
	if err != nil || len(cols) == 0 {
		return err
	}
	names := make([]string, len(cols))
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i, c := range cols {
		names[i] = "CAST(" + quoteIdent(c.Name) + " AS TEXT)"
		ptrs[i] = &vals[i]
	}
	rows, err := conn.QueryContext(ctx, "SELECT "+strings.Join(names, ", ")+" FROM "+quoteIdent(table))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		for _, v := range vals {
			for _, hit := range initialValue.FindAllString(v.String, -1) {
				if isULIDString(hit) {
					ids[hit] = true
				} else {
					stamps[hit] = true
				}
			}
		}
	}
	return rows.Err()
}
