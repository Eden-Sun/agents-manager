package statuslinemodel

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/childruntime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	sqlClaudeAdopt = `UPDATE runs SET runtime_model = ? WHERE id = ? AND state IN ('starting','running') AND COALESCE(runtime_model, '') <> ?`
	sqlAgyRecord   = "UPDATE runs SET runtime_model = ? WHERE id = ?"
)

type Deps struct {
	Store         *db.CoreStore
	EmitBotStatus func(ctx context.Context, bot ports.BotID)
	Emit          childruntime.Emitter
}

type Service struct{ d Deps }

func New(d Deps) *Service { return &Service{d: d} }

func (s *Service) fetchBot(ctx context.Context, id string) *db.Bot {
	var bot *db.Bot
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	}); err != nil {
		return nil
	}
	return bot
}

func (s *Service) AdoptStatuslineModel(ctx context.Context, run db.Run, payload any) {
	if b := s.fetchBot(ctx, run.BotID); b != nil && b.Kind == "agy" {
		s.AdoptAgy(ctx, run, payload)
		return
	}
	s.AdoptClaude(ctx, run, payload)
}

func base(model string) string {
	m, _, _ := strings.Cut(model, "[")
	return strings.TrimSpace(m)
}

func isFamily(alias, full string) bool {
	a := strings.ToLower(alias)
	switch a {
	case "opus", "sonnet", "haiku", "fable":
		return strings.HasPrefix(strings.ToLower(full), "claude-"+a+"-")
	}
	return false
}

func (s *Service) AdoptClaude(ctx context.Context, run db.Run, payload any) {
	p, _ := payload.(map[string]any)
	m, _ := p["model"].(map[string]any)
	raw, _ := m["id"].(string)
	id := strings.TrimSpace(raw)
	if id == "" {
		return
	}
	if run.RuntimeModel != nil {
		cur, next := base(*run.RuntimeModel), base(id)
		if strings.EqualFold(cur, next) || isFamily(cur, next) || isFamily(next, cur) {
			return
		}
	}
	var n int64
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		r, err := q.ExecContext(ctx, sqlClaudeAdopt, id, run.ID, id)
		if err != nil {
			return err
		}
		n, err = r.RowsAffected()
		return err
	})
	switch {
	case err != nil:
		slog.Warn("could not record the statusLine model, keeping the old value", "run", run.ID, "error", err)
	case n > 0:
		slog.Info("statusLine reports a different model than the run's recorded one", "run", run.ID, "from", run.RuntimeModel, "to", id)
		s.d.EmitBotStatus(ctx, ports.BotID(run.BotID))
	}
}

func moved(seen string, child bool, cur *string) (string, bool) {
	if (child || cur != nil) && (cur == nil || *cur != seen) {
		return seen, true
	}
	return "", false
}

func (s *Service) AdoptAgy(ctx context.Context, run db.Run, payload any) bool {
	seen, ok := statusline.ModelSlugFromStatusline(payload)
	if !ok {
		return false
	}
	return s.RecordAgy(ctx, run.ID, seen)
}

func (s *Service) RecordAgy(ctx context.Context, runID, seen string) bool {
	var run *db.Run
	var bot *db.Bot
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		if run, err = db.Fetch[db.Run](ctx, q, runID); err != nil || run == nil {
			return err
		}
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	}); err != nil || run == nil || bot == nil {
		return false
	}
	child := bot.ManagedBy == "child"
	model, ok := moved(seen, child, run.RuntimeModel)
	if !ok {
		return false
	}
	if child {
		if err := childruntime.Follow(ctx, s.d.Store, s.d.Emit, bot.ID, &model, nil); err != nil {
			slog.Warn("could not follow the agy model in the child's settings, retrying next sweep", "run", runID, "bot", bot.Name, "error", err)
			return false
		}
	}
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlAgyRecord, model, runID)
		return err
	}); err != nil {
		slog.Warn("could not record the agy runtime model, retrying next sweep", "run", runID, "bot", bot.Name, "error", err)
		return false
	}
	slog.Info("agy runtime corrected", "run", runID, "bot", bot.Name, "model", model, "child", child)
	s.d.EmitBotStatus(ctx, ports.BotID(bot.ID))
	return true
}
