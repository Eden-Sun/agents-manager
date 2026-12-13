package msgtranslate

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	reportWindow      = 600 * time.Second
	reportMessageSQL  = "SELECT m.role, m.content, c.bot_id, b.project_id FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN bots b ON b.id = c.bot_id WHERE m.id = ?"
	projectManagerSQL = "SELECT id FROM bots WHERE project_id = ? AND role = 'manager' AND parent_bot_id IS NULL AND deleted_at IS NULL ORDER BY created_at, id LIMIT 1"
)

func (s *Service) row(ctx context.Context, query, arg string, dest ...any) (bool, error) {
	found := false
	err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, arg)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
				return err
			}
			found = true
		}
		return rows.Err()
	})
	return found, err
}

func (s *Service) PostTranslateReport(ctx context.Context, user bool, id string) (map[string]any, *apierr.Error) {
	if !user {
		return nil, userOnly()
	}
	var role, content, botID, projectID string
	found, err := s.row(ctx, reportMessageSQL, id, &role, &content, &botID, &projectID)
	if err != nil {
		return nil, apierr.Upstream(err)
	}
	if !found {
		return nil, &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "what": "message"}}
	}
	if role != "assistant" {
		return nil, bad("only assistant messages can be reported")
	}
	path := CachePath(s.DataDir, CacheKey(id, content))
	entry, _ := s.readEntry(ctx, path)
	if entry.Rejected == nil || strings.TrimSpace(entry.Translation) != "" {
		return nil, conflict("not_rejected", map[string]any{"message_id": id})
	}
	reason := *entry.Rejected
	if entry.ReportSentAt != nil {
		if sent, ok := rstime.ParseRFC3339(*entry.ReportSentAt); ok && s.Clock.Now().Sub(sent.Instant) < reportWindow {
			return map[string]any{"sent": false, "reason": "duplicate", "sent_at": *entry.ReportSentAt}, nil
		}
	}
	var managerID string
	found, err = s.row(ctx, projectManagerSQL, projectID, &managerID)
	if err != nil {
		return nil, apierr.Upstream(err)
	}
	if !found {
		return nil, conflict("no_manager", map[string]any{"project_id": projectID})
	}
	summary := "翻譯品質檢查未通過：" + reason
	var detail any
	if d := entry.RejectDetail; d != nil {
		detail = *d
		summary = fmt.Sprintf("翻譯品質檢查未通過：%s；原文拉丁 %d／CJK %d，譯文拉丁 %d／CJK %d，譯文與原文相同：%t，嘗試 %d 次，模型 %s",
			d.Check, d.SrcLatin, d.SrcCJK, d.ReplyLatin, d.ReplyCJK, d.Identical, d.Attempts, strings.Join(d.Models, " → "))
	}
	payload := map[string]any{
		"kind": "translate_report", "message_id": id, "bot_id": botID, "project_id": projectID, "reason": reason,
		"detail": detail, "summary": summary, "source_head": truncRunes(content, 200),
	}
	if s.Inbox == nil {
		return nil, upstream("supervisor inbox is not wired")
	}
	if err := s.Inbox(ctx, "translate-report:"+id+":"+db.NewULID(), managerID, payload); err != nil {
		return nil, apierr.Upstream(err)
	}
	sentAt := db.Now()
	entry.ReportSentAt = &sentAt
	if err := s.save(ctx, path, entry); err != nil {
		slog.Warn("message translate report marker write failed", "error", err)
	}
	return map[string]any{"sent": true, "manager_bot_id": managerID, "sent_at": sentAt, "kind": "translate_report"}, nil
}
