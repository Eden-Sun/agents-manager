package statuslinemodel

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agylive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const sqlClaudeAdopt = `UPDATE runs SET runtime_model = ? WHERE id = ? AND state IN ('starting','running') AND COALESCE(runtime_model, '') <> ?`

type Deps struct {
	Store         *db.CoreStore
	EmitBotStatus func(ctx context.Context, bot ports.BotID)
	Agy           agylive.Deps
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
		if seen, ok := statusline.ModelSlugFromStatusline(payload); ok {
			agylive.Record(ctx, s.d.Agy, run.ID, seen)
		}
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

func ClaudeModelID(payload any) (string, bool) {
	p, _ := payload.(map[string]any)
	if raw, ok := p["model"].(string); ok {
		id := strings.TrimSpace(raw)
		return id, id != "" && !strings.ContainsAny(id, " \t")
	}
	m, _ := p["model"].(map[string]any)
	raw, _ := m["id"].(string)
	id := strings.TrimSpace(raw)
	return id, id != ""
}

func (s *Service) AdoptClaude(ctx context.Context, run db.Run, payload any) {
	id, ok := ClaudeModelID(payload)
	if !ok {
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
		slog.Info("claude reports a different model than the run's recorded one", "run", run.ID, "from", run.RuntimeModel, "to", id)
		s.d.EmitBotStatus(ctx, ports.BotID(run.BotID))
	}
}
