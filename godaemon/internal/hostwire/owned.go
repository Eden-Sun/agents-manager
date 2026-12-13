package hostwire

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const ownedRefusalAction = "有東西要刪 AGM 的 bot，daemon 已擋下、什麼都沒刪：查 detail 裡的呼叫端與 config.toml 寫入紀錄（daemon.log 搜 `config.toml written`），確認是不是該刪；真的要刪就 `agm bot delete <id> --confirm-supervisor`"

type SupervisorOwned struct {
	Store *db.CoreStore
	Now   func() string
}

var _ projection.OwnedSource = SupervisorOwned{}

type supervisorSet struct {
	bots     map[string]bool
	projects map[string]bool
}

func (o supervisorSet) Owns(b db.Bot) bool {
	return o.bots[b.ID] || (b.ParentBotID != nil && o.bots[*b.ParentBotID]) || o.projects[b.ProjectID]
}

func (s SupervisorOwned) LoadOwned(ctx context.Context) (projection.Owned, error) {
	o := supervisorSet{bots: map[string]bool{}, projects: map[string]bool{}}
	err := s.Store.Read(func(q db.CoreConn) error {
		for _, query := range []string{"SELECT bot_id, project_id FROM supervisors", "SELECT bot_id, project_id FROM supervisor_roles"} {
			rows, err := q.QueryContext(ctx, query)
			if err != nil {
				return err
			}
			for rows.Next() {
				var bot, project sql.NullString
				if err := rows.Scan(db.StrictDests(&bot, &project)...); err != nil {
					rows.Close()
					return err
				}
				if bot.String != "" {
					o.bots[bot.String] = true
				}
				if project.String != "" {
					o.projects[project.String] = true
				}
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return o, nil
}

func (s SupervisorOwned) OpsAlert(ctx context.Context, reason, subject, detail string) {
	now := db.Now
	if s.Now != nil {
		now = s.Now
	}
	hour := now()
	if len(hour) > 13 {
		hour = hour[:13]
	}
	var b strings.Builder
	n := 0
	for _, r := range subject {
		if n == 80 {
			break
		}
		if unicode.IsControl(r) || r == ':' {
			continue
		}
		b.WriteRune(r)
		n++
	}
	subject = b.String()
	key := "ops_alert:daemon:" + reason + ":" + subject + ":" + hour
	payload := supervisorinbox.OpsAlertPayload(reason, subject, map[string]any{}, detail, ownedRefusalAction)
	if _, _, err := supervisorinbox.PushOpsAlert(ctx, s.Store, key, nil, payload); err != nil {
		slog.Error("refused to delete an AGM bot; ops_alert could not be queued", "reason", reason, "subject", subject, "detail", detail, "error", err)
		return
	}
	slog.Warn("refused to delete an AGM bot; ops_alert queued", "reason", reason, "subject", subject, "detail", detail)
}
