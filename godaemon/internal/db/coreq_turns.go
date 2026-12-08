package db

import (
	"context"
	"fmt"
	"reflect"
)

func TurnWithOwner(ctx context.Context, q CoreConn, turnID string) (*Turn, string, error) {
	stmt := "SELECT " + columnsOf[Turn]("t") + ", c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE t.id = ?"
	rows, err := q.QueryContext(ctx, stmt, turnID)
	if err != nil {
		return nil, "", fmt.Errorf("query turns：%w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, "", rows.Err()
	}
	var t Turn
	var botID string
	rv := reflect.ValueOf(&t).Elem()
	var ptrs []any
	for _, f := range fieldsOf[Turn]() {
		ptrs = append(ptrs, rv.Field(f.index).Addr().Interface())
	}
	if err := rows.Scan(append(ptrs, &botID)...); err != nil {
		return nil, "", fmt.Errorf("query turns：%w", err)
	}
	return &t, botID, nil
}

func ActiveRunsForPane(ctx context.Context, q CoreConn, host, paneID, session, fallbackSession string) ([]Run, error) {
	return queryRecords[Run](ctx, q, "SELECT "+columnsOf[Run]("r")+" FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id WHERE r.pane_id = ? AND p.host = ? AND r.state IN ('starting','running','stopping') AND COALESCE(r.herdr_session, ?) = ?", paneID, host, fallbackSession, session)
}
