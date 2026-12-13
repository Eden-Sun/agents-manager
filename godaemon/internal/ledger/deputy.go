package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	openSQL = "('untriaged','following','clarifying')"

	sqlRedirectLinked = "SELECT 1 FROM ledger_items WHERE project_id = ? AND relay_request_id = ? LIMIT 1"
	sqlRedirectInsert = "INSERT INTO ledger_items (id, project_id, code_no, source_message_id, ordinal, title, status, accountable_role, owner_bot_id, deliverable, next_step, wait_for, due_at, relay_request_id, version, created_at, updated_at)\n             VALUES (?, ?, ?, NULL, 0, ?, 'untriaged', ?, ?, '', '', NULL, NULL, ?, 1, ?, ?)"
	sqlRedirectOpen   = "SELECT " + Columns + " FROM ledger_items WHERE project_id = ? AND relay_request_id = ? AND (owner_bot_id = ? OR owner_bot_id IS NULL) AND status IN " + openSQL + " ORDER BY ordinal, id"
	sqlRedirectUpdate = "UPDATE ledger_items SET owner_bot_id = ?, version = ?, updated_at = ? WHERE id = ? AND version = ?"
	sqlDigestGroups   = "SELECT " + Columns + " FROM ledger_items WHERE project_id = ? AND ((owner_bot_id = ? AND status IN ('answered','done','following','clarifying')) OR (owner_bot_id IS NULL AND status IN " + openSQL + ")) ORDER BY code_no"
	sqlNextCode       = "SELECT COALESCE(MAX(code_no), 0) + 1 FROM ledger_items WHERE project_id = ?"
	digestMax         = 10
	redirectFallback  = "代班請求"
	redirectActor     = "daemon"
	redirectAction    = "redirect"
	titleMaxRunes     = 80
)

func titleFrom(raw string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(raw), "\n")
	first = strings.TrimSpace(strings.TrimSuffix(first, "\r"))
	rs := []rune(first)
	if len(rs) > titleMaxRunes {
		rs = rs[:titleMaxRunes]
	}
	return string(rs)
}

func queryItems(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, stmt string, args ...any) ([]Item, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		it, err := Scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func str(s string) *string { return &s }

func RedirectToDeputyInTx(ctx context.Context, tx *sql.Tx, projectID, managerID, deputyID, relayRequestID, promptText string) ([]Item, error) {
	linked, err := exists(ctx, tx, sqlRedirectLinked, projectID, relayRequestID)
	if err != nil {
		return nil, err
	}
	now := db.Now()
	if !linked {
		var code int64
		if err := tx.QueryRowContext(ctx, sqlNextCode, projectID).Scan(db.StrictDests(&code)...); err != nil {
			return nil, err
		}
		id := db.NewULID()
		title := titleFrom(promptText)
		if title == "" {
			title = redirectFallback
		}
		if _, err := tx.ExecContext(ctx, sqlRedirectInsert, id, projectID, code, title, accountableRole, deputyID, relayRequestID, now, now); err != nil {
			return nil, err
		}
		if err := record(ctx, tx, event{itemID: id, projectID: projectID, actor: redirectActor, action: redirectAction, fromOwner: str(managerID), toOwner: str(deputyID), toStatus: str("untriaged"), version: 1}); err != nil {
			return nil, err
		}
		item, err := one(ctx, tx, "id = ?", id)
		if err != nil {
			return nil, err
		}
		return []Item{item}, nil
	}
	rows, err := queryItems(ctx, tx, sqlRedirectOpen, projectID, relayRequestID, managerID)
	if err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(rows))
	for _, cur := range rows {
		version := cur.Version + 1
		res, err := tx.ExecContext(ctx, sqlRedirectUpdate, deputyID, version, now, cur.ID, cur.Version)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if n != 1 {
			continue
		}
		status := cur.Status
		if err := record(ctx, tx, event{itemID: cur.ID, projectID: projectID, actor: redirectActor, action: redirectAction, fromOwner: cur.OwnerBotID, toOwner: str(deputyID), fromStatus: &status, toStatus: &status, version: version}); err != nil {
			return nil, err
		}
		item, err := one(ctx, tx, "id = ?", cur.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

type DigestGroups struct {
	DoneReplied   []Item
	StillDoing    []Item
	AwaitingClaim []Item
}

func LoadDigestGroups(ctx context.Context, q db.CoreConn, projectID, deputyID string) (DigestGroups, error) {
	rows, err := queryItems(ctx, q, sqlDigestGroups, projectID, deputyID)
	if err != nil {
		return DigestGroups{}, err
	}
	var g DigestGroups
	for _, it := range rows {
		switch {
		case it.OwnerBotID == nil:
			g.AwaitingClaim = append(g.AwaitingClaim, it)
		case it.Status == "answered" || it.Status == "done":
			g.DoneReplied = append(g.DoneReplied, it)
		default:
			g.StillDoing = append(g.StillDoing, it)
		}
	}
	return g, nil
}

func DigestLines(g DigestGroups) []string {
	out := []string{}
	section := func(head string, items []Item, line func(Item) string) {
		if len(items) == 0 {
			return
		}
		out = append(out, head)
		for i, it := range items {
			if i == digestMax {
				break
			}
			out = append(out, line(it))
		}
		if len(items) > digestMax {
			out = append(out, fmt.Sprintf("…另 %d 件", len(items)-digestMax))
		}
	}
	plain := func(it Item) string { return fmt.Sprintf("- L%d %s", it.CodeNo, it.Title) }
	section("【副已完成且已回覆】", g.DoneReplied, plain)
	section("【副仍在做（承辦仍為副手，主勿重做）】", g.StillDoing, plain)
	section("【待主接手（請用 agm ledger claim L<no> --expect-version <v> 認領）】", g.AwaitingClaim, func(it Item) string {
		next := ""
		if it.NextStep != "" {
			next = "，下一步：" + it.NextStep
		}
		return fmt.Sprintf("- L%d --expect-version %d：%s%s", it.CodeNo, it.Version, it.Title, next)
	})
	return out
}

var errNotTx = errors.New("ledger: the core store did not hand out a transaction")

type DeputyLedger struct {
	Store *db.CoreStore
}

func (l DeputyLedger) RedirectToDeputy(ctx context.Context, projectID, managerID, deputyID, requestID, promptText string) error {
	return l.Store.Write(ctx, func(q db.CoreConn) error {
		tx, ok := q.(*sql.Tx)
		if !ok {
			return errNotTx
		}
		_, err := RedirectToDeputyInTx(ctx, tx, projectID, managerID, deputyID, requestID, promptText)
		return err
	})
}

func (l DeputyLedger) DigestLines(ctx context.Context, projectID, deputyID string) ([]string, error) {
	var g DigestGroups
	err := l.Store.Read(func(q db.CoreConn) (err error) {
		g, err = LoadDigestGroups(ctx, q, projectID, deputyID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return DigestLines(g), nil
}
