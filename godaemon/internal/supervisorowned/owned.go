package supervisorowned

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	Confirm = "supervisor"

	SupervisorsSQL = "SELECT bot_id, project_id FROM supervisors"
	RolesSQL       = "SELECT bot_id, project_id, role FROM supervisor_roles"
	liveBotsSQL    = "SELECT id, project_id, parent_bot_id FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at"

	RefusedReason = "supervisor_bot_delete_refused"
	AlertAction   = "有東西要刪 AGM 的 bot，daemon 已擋下、什麼都沒刪：查 detail 裡的呼叫端與 config.toml 寫入紀錄（daemon.log 搜 `config.toml written`），確認是不是該刪；真的要刪就 `agm bot delete <id> --confirm-supervisor`"

	roleResponder = "AGM 協調者"
	rolePatrol    = "AGM 總管（巡檢）"
	roleChild     = "AGM 開出去的子 agent"
	roleWorker    = "AGM 專案裡的常駐工人"
)

var ErrMissingDeps = errors.New("supervisorowned: missing deps")

type Owned struct {
	botIDs     map[string]struct{}
	projectIDs map[string]struct{}
	roles      map[string]string
}

func NewOwned() *Owned {
	return &Owned{botIDs: map[string]struct{}{}, projectIDs: map[string]struct{}{}, roles: map[string]string{}}
}

func (o *Owned) parentOwned(b db.Bot) bool {
	if b.ParentBotID == nil {
		return false
	}
	_, ok := o.botIDs[*b.ParentBotID]
	return ok
}

func (o *Owned) Owns(b db.Bot) bool {
	if _, ok := o.botIDs[b.ID]; ok {
		return true
	}
	return o.parentOwned(b) || o.OwnsProjectID(b.ProjectID)
}

func (o *Owned) Role(b db.Bot) string {
	if r, ok := o.roles[b.ID]; ok {
		return r
	}
	if o.parentOwned(b) {
		return roleChild
	}
	return roleWorker
}

func (o *Owned) AddBot(id, role string) {
	if _, ok := o.roles[id]; !ok {
		o.roles[id] = role
	}
	o.botIDs[id] = struct{}{}
}

func (o *Owned) AddProject(id string) { o.projectIDs[id] = struct{}{} }

func (o *Owned) OwnsProjectID(id string) bool {
	_, ok := o.projectIDs[id]
	return ok
}

func Load(ctx context.Context, q db.CoreConn) (*Owned, error) {
	o := NewOwned()
	add := func(bot, project *string, role string) {
		if bot != nil && *bot != "" {
			label := rolePatrol
			if role == "responder" {
				label = roleResponder
			}
			o.AddBot(*bot, label)
		}
		if project != nil && *project != "" {
			o.AddProject(*project)
		}
	}
	sup, err := q.QueryContext(ctx, SupervisorsSQL)
	if err != nil {
		return nil, err
	}
	defer sup.Close()
	for sup.Next() {
		var bot, project *string
		if err := sup.Scan(db.StrictDests(&bot, &project)...); err != nil {
			return nil, err
		}
		add(bot, project, "patrol")
	}
	if err := sup.Err(); err != nil {
		return nil, err
	}
	roles, err := q.QueryContext(ctx, RolesSQL)
	if err != nil {
		return nil, err
	}
	defer roles.Close()
	for roles.Next() {
		var bot, project *string
		var role string
		if err := roles.Scan(db.StrictDests(&bot, &project, &role)...); err != nil {
			return nil, err
		}
		add(bot, project, role)
	}
	return o, roles.Err()
}

type Deps struct {
	Store  *db.CoreStore
	Caller func(ctx context.Context) string
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Store == nil {
		return nil, ErrMissingDeps
	}
	return &Service{d: d}, nil
}

func (s *Service) caller(ctx context.Context) string {
	if s.d.Caller != nil {
		if by := s.d.Caller(ctx); by != "" {
			return by
		}
	}
	return "-"
}

func (s *Service) Load(ctx context.Context) (*Owned, error) {
	var o *Owned
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		o, err = Load(ctx, q)
		return err
	})
	return o, err
}

func (s *Service) Alert(ctx context.Context, reason, subject, detail string) {
	hour := db.Now()
	if len(hour) > 13 {
		hour = hour[:13]
	}
	var b strings.Builder
	n := 0
	for _, c := range subject {
		if n == 80 {
			break
		}
		if unicode.IsControl(c) || c == ':' {
			continue
		}
		b.WriteRune(c)
		n++
	}
	subject = b.String()
	key := fmt.Sprintf("ops_alert:daemon:%s:%s:%s", reason, subject, hour)
	payload := supervisorinbox.OpsAlertPayload(reason, subject, map[string]any{}, detail, AlertAction)
	if _, _, err := supervisorinbox.PushOpsAlert(ctx, s.d.Store, key, nil, payload); err != nil {
		slog.Error("refused to delete an AGM bot; ops_alert could not be queued", "reason", reason, "subject", subject, "detail", detail, "error", err)
		return
	}
	slog.Warn("refused to delete an AGM bot; ops_alert queued", "reason", reason, "subject", subject, "detail", detail)
}

func upstream(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func (s *Service) GuardBotDelete(ctx context.Context, botID string, confirm *string) error {
	var bot *db.Bot
	var owned *Owned
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil || bot == nil {
			return err
		}
		owned, err = Load(ctx, q)
		return err
	})
	if err != nil {
		return upstream(err)
	}
	if bot == nil || bot.DeletedAt != nil || !owned.Owns(*bot) {
		return nil
	}
	role := owned.Role(*bot)
	return s.refuseUnlessConfirmed(ctx, confirm, bot.ID, fmt.Sprintf("bot `%s`（%s，%s）", bot.Name, bot.ID, role),
		map[string]any{"bot_id": bot.ID, "name": bot.Name, "role": role})
}

func (s *Service) GuardProjectDelete(ctx context.Context, projectID string, confirm *string) error {
	owns := false
	err := s.d.Store.Read(func(q db.CoreConn) error {
		owned, err := Load(ctx, q)
		if err != nil {
			return err
		}
		if owns = owned.OwnsProjectID(projectID); owns {
			return nil
		}
		rows, err := q.QueryContext(ctx, liveBotsSQL)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var b db.Bot
			if err := rows.Scan(db.StrictDests(&b.ID, &b.ProjectID, &b.ParentBotID)...); err != nil {
				return err
			}
			if b.ProjectID == projectID && owned.Owns(b) {
				owns = true
			}
		}
		return rows.Err()
	})
	if err != nil {
		return upstream(err)
	}
	if !owns {
		return nil
	}
	return s.refuseUnlessConfirmed(ctx, confirm, projectID, fmt.Sprintf("專案 `%s`", projectID), map[string]any{"project_id": projectID})
}

func (s *Service) refuseUnlessConfirmed(ctx context.Context, confirm *string, subject, what string, extra map[string]any) error {
	by := s.caller(ctx)
	if confirm != nil && *confirm == Confirm {
		slog.Warn("deleting an AGM bot/project with confirm=supervisor", "what", what, "http", by)
		return nil
	}
	s.Alert(ctx, RefusedReason, subject, fmt.Sprintf("刪除 API 要刪 AGM 的 %s，沒帶 confirm=%s，已拒絕；呼叫端：%s", what, Confirm, by))
	extra["message"] = fmt.Sprintf("%s 屬於 AGM（總管／角色本身、它們的 child、或在總管專案裡）；確定要刪請帶 ?confirm=%s", what, Confirm)
	return ports.NewLcConflict("supervisor_owned", extra)
}
