package ledgeringest

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keepwarm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	AccountableRole = "manager"
	titleChars      = 80

	BotProjectSQL = "SELECT project_id FROM bots WHERE id = ? AND deleted_at IS NULL"
	DeputySQL     = "SELECT 1 FROM projects WHERE id = ? AND deputy_bot_id = ? AND deleted_at IS NULL"
	TopSQL        = `SELECT 1 FROM bots b JOIN projects p ON p.id = b.project_id
         WHERE b.id = ? AND b.project_id = ? AND b.managed_by = 'user' AND b.parent_bot_id IS NULL AND b.deleted_at IS NULL AND p.deleted_at IS NULL
           AND ((p.mode = 'expert' AND b.role = 'manager') OR p.mode = 'parent_child')`
	NextCodeSQL = "SELECT COALESCE(MAX(code_no), 0) + 1 FROM ledger_items WHERE project_id = ?"
	InsertSQL   = `INSERT INTO ledger_items (id, project_id, code_no, source_message_id, source_turn_id, ordinal, title, status, accountable_role, owner_bot_id, version, created_at, updated_at)
         VALUES (?, ?, ?, ?, ?, 0, ?, 'untriaged', ?, ?, 1, ?, ?)
         ON CONFLICT(project_id, source_message_id, ordinal) WHERE source_message_id IS NOT NULL DO NOTHING`
	EventSQL = `INSERT INTO ledger_events (id, item_id, project_id, actor, action, from_owner, to_owner, from_status, to_status, version, detail_json, created_at)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '{}', ?)`
)

var ErrMissingDeps = errors.New("ledgeringest: missing deps")

type Item struct {
	ID              string
	ProjectID       string
	CodeNo          int64
	SourceMessageID string
	Title           string
	Status          string
}

type Emitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type Deps struct {
	Store      *db.CoreStore
	Events     Emitter
	AutoIngest func(ctx context.Context) bool
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Events == nil {
		return nil, ErrMissingDeps
	}
	return &Service{d: d}, nil
}

func TitleFrom(raw string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(raw), "\n")
	runes := []rune(strings.TrimSpace(strings.TrimSuffix(first, "\r")))
	if len(runes) > titleChars {
		runes = runes[:titleChars]
	}
	return string(runes)
}

func exists(ctx context.Context, q db.CoreConn, query string, args ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := rows.Next()
	return found, rows.Err()
}

func IsProjectManagementActor(ctx context.Context, q db.CoreConn, projectID, botID string) (bool, error) {
	if ok, err := exists(ctx, q, DeputySQL, projectID, botID); err != nil || ok {
		return ok, err
	}
	return exists(ctx, q, TopSQL, botID, projectID)
}

func IngestUserMessage(ctx context.Context, q db.CoreConn, projectID, ownerBotID, messageID string, turnID *string, rawText string) (*Item, error) {
	rows, err := q.QueryContext(ctx, NextCodeSQL, projectID)
	if err != nil {
		return nil, err
	}
	var code int64
	if rows.Next() {
		err = rows.Scan(&code)
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	id, now, title := db.NewULID(), db.Now(), TitleFrom(rawText)
	res, err := q.ExecContext(ctx, InsertSQL, id, projectID, code, messageID, turnID, title, AccountableRole, ownerBotID, now, now)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, err
	}
	if _, err := q.ExecContext(ctx, EventSQL, db.NewULID(), id, projectID, "daemon", "ingest", nil, ownerBotID, nil, "untriaged", 1, db.Now()); err != nil {
		return nil, err
	}
	return &Item{ID: id, ProjectID: projectID, CodeNo: code, SourceMessageID: messageID, Title: title, Status: "untriaged"}, nil
}

func (s *Service) IngestIfManagementMessage(ctx context.Context, botID, messageID string, turnID *string, text string) (*Item, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == keepwarm.KeepWarmText || strings.HasPrefix(trimmed, "/compact") {
		return nil, nil
	}
	var item *Item
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, BotProjectSQL, botID)
		if err != nil {
			return err
		}
		var project sql.NullString
		if rows.Next() {
			err = rows.Scan(&project)
		}
		rows.Close()
		if err != nil {
			return err
		}
		if err := rows.Err(); err != nil || !project.Valid {
			return err
		}
		if ok, err := IsProjectManagementActor(ctx, q, project.String, botID); err != nil || !ok {
			return err
		}
		item, err = IngestUserMessage(ctx, q, project.String, botID, messageID, turnID, text)
		return err
	})
	return item, err
}

func (s *Service) IngestUserPrompt(ctx context.Context, relay prompt.RelaySrc, bot ports.BotID, msgID, turnID, text string) {
	if s.d.AutoIngest == nil || !s.d.AutoIngest(ctx) {
		return
	}
	if relay.From != nil || relay.Unverified || relay.Daemon || relay.QueueClass != ports.QueueClassUser {
		return
	}
	item, err := s.IngestIfManagementMessage(ctx, string(bot), msgID, &turnID, text)
	if err != nil {
		slog.Warn("帳本收件失敗（訊息已經收下）", "bot", bot, "error", err)
		return
	}
	if item == nil {
		return
	}
	payload := map[string]any{"project_id": item.ProjectID, "source_message_id": item.SourceMessageID, "item_id": item.ID}
	if err := s.d.Events.Emit(ctx, "ledger_updated", payload); err != nil {
		slog.Warn("could not emit ledger_updated", "bot", bot, "error", err)
	}
}
