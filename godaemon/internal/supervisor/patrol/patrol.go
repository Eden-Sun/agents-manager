package patrol

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	bootstrapRequestID = "agm-bootstrap-v1"
	bootstrapPrompt    = `這是 AGM 啟動握手，不是新的工作委派。

請先依你的恢復流程讀取 handoff.md、bin/agm assignments、bin/agm inbox，再用 bin/agm state 查即時狀態。確認你是 agents-manager 的總管，能協助使用者找回適合的既有 bot、提出有證據的分配建議，並在使用者明確交辦後透過 bin/agm 建立與追蹤 assignment。

請用繁體中文回覆一段簡短的「AGM 已就緒」訊息，說明使用者可以直接提出問題、要求尋找相關 bot，或說「交給你推薦的 bot」。不要自行建立工作，也不要把這段握手當成待辦。`
)

var ErrMissingDeps = errors.New("supervisor patrol: missing dependencies")

type Turns interface {
	StartBot(ctx context.Context, botID ports.BotID) (ports.RunID, error)
	StopBot(ctx context.Context, botID ports.BotID) (bool, error)
	PromptControlPlane(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string) (ports.PromptOut, error)
}

type Controller interface {
	ApplyQuotaPolicy(ctx context.Context) (bool, error)
	Reconcile(ctx context.Context)
	Dispatch(ctx context.Context, assignmentID string)
}

type Judge interface {
	ScheduleAssignment(ctx context.Context, assignmentID string) error
}

type OpMutex interface {
	Lock(ctx context.Context) (func(), error)
}

type Deps struct {
	Store           *db.CoreStore
	Lock            OpMutex
	Turns           Turns
	Controller      Controller
	Judge           Judge
	Emit            func(kind string, payload map[string]any)
	SpawnController func(generation int64)
	Faults          func(store.Role) *string
	Deploy          *Deploy
	HostConnected   func(ctx context.Context, host string) (bool, error)
	Lamp            func(ctx context.Context, botID string, run *db.Run) (string, error)
	StartTimeout    time.Duration
	StopTimeout     time.Duration
}

const (
	defaultStartTimeout = 300 * time.Second
	defaultStopTimeout  = 180 * time.Second
)

func (d Deps) startTimeout() time.Duration {
	if d.StartTimeout > 0 {
		return d.StartTimeout
	}
	return defaultStartTimeout
}

func (d Deps) stopTimeout() time.Duration {
	if d.StopTimeout > 0 {
		return d.StopTimeout
	}
	return defaultStopTimeout
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	var missing []string
	check := func(name string, absent bool) {
		if absent {
			missing = append(missing, name)
		}
	}
	check("Store", d.Store == nil)
	check("Lock", d.Lock == nil)
	check("Turns", d.Turns == nil)
	check("Controller", d.Controller == nil)
	check("Judge", d.Judge == nil)
	check("Emit", d.Emit == nil)
	check("SpawnController", d.SpawnController == nil)
	check("Faults", d.Faults == nil)
	check("Deploy", d.Deploy == nil)
	check("HostConnected", d.HostConnected == nil)
	check("Lamp", d.Lamp == nil)
	if len(missing) > 0 {
		return nil, errors.Join(ErrMissingDeps, errors.New(strings.Join(missing, ", ")))
	}
	return &Service{d: d}, nil
}

func up(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func bad(message string) error {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func botNotFound() error {
	return &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
}

func notConfigured() error {
	return ports.NewLcConflict("supervisor is not set up", map[string]any{"reason": "not_configured"})
}

func persistIntentFailed(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: "could not persist desired_running (nothing was started or stopped): " + err.Error(), Cause: err}
}

func (s *Service) bot(ctx context.Context, id string) (*db.Bot, error) {
	var b *db.Bot
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		b, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	if err != nil {
		return nil, up(err)
	}
	if b == nil || b.DeletedAt != nil {
		return nil, nil
	}
	return b, nil
}

func (s *Service) activeRun(ctx context.Context, botID string) (*db.Run, error) {
	var run *db.Run
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	if err != nil {
		return nil, up(err)
	}
	return run, nil
}

func (s *Service) ManagerBot(ctx context.Context) (*db.Bot, error) {
	sup, err := store.GetOrInit(ctx, s.d.Store)
	if err != nil {
		return nil, up(err)
	}
	if sup.BotID == nil {
		return nil, nil
	}
	return s.bot(ctx, *sup.BotID)
}

func (s *Service) StartRequested(ctx context.Context) error {
	if _, err := s.d.Controller.ApplyQuotaPolicy(ctx); err != nil {
		slog.Warn("quota policy during start failed", "error", err)
	}
	bot, err := s.ManagerBot(ctx)
	if err != nil {
		return err
	}
	if bot == nil {
		return notConfigured()
	}
	if err := store.SetDesiredRunning(ctx, s.d.Store, true); err != nil {
		return persistIntentFailed(err)
	}
	return s.StartManager(ctx, nil)
}

func (s *Service) StopRequested(ctx context.Context) error {
	bot, err := s.ManagerBot(ctx)
	if err != nil {
		return err
	}
	if bot == nil {
		return notConfigured()
	}
	if err := store.SetDesiredRunning(ctx, s.d.Store, false); err != nil {
		return persistIntentFailed(err)
	}
	sctx, cancel := context.WithTimeout(ctx, s.d.stopTimeout())
	_, err = s.d.Turns.StopBot(sctx, bot.ID)
	cancel()
	if err != nil {
		return err
	}
	s.d.Emit("supervisor_changed", map[string]any{"stopped": true})
	return nil
}

func (s *Service) StartManager(ctx context.Context, detail *string) error {
	bot, err := s.ManagerBot(ctx)
	if err != nil {
		return err
	}
	if bot == nil {
		return notConfigured()
	}
	run, err := s.activeRun(ctx, bot.ID)
	if err != nil {
		return err
	}
	switch {
	case run == nil:
		sctx, cancel := context.WithTimeout(ctx, s.d.startTimeout())
		_, err := s.d.Turns.StartBot(sctx, bot.ID)
		cancel()
		if err != nil {
			return err
		}
	case run.State == "stopping":
		return ports.NewLcConflict("run_stopping", map[string]any{
			"run_id": run.ID, "retryable": true, "message": "上一個 run 還在停止中，等它收掉再啟動",
		})
	}
	sender := responder.DaemonSender
	pctx, pcancel := context.WithTimeout(ctx, s.d.startTimeout())
	_, err = s.d.Turns.PromptControlPlane(pctx, bot.ID, bootstrapPrompt, bootstrapRequestID, &sender)
	pcancel()
	if err != nil {
		slog.Warn("AGM bootstrap prompt was not delivered", "error", err)
	}
	_ = store.SetStatus(ctx, s.d.Store, "", detail)
	sup, err := store.GetOrInit(ctx, s.d.Store)
	if err != nil {
		return up(err)
	}
	gen := sup.Generation
	if gen == 0 {
		if gen, err = store.BumpGeneration(ctx, s.d.Store); err != nil {
			return up(err)
		}
	}
	s.d.SpawnController(gen)
	s.d.Controller.Reconcile(ctx)
	s.d.Emit("supervisor_changed", map[string]any{"started": true})
	return nil
}

func (s *Service) StatusJSON(ctx context.Context) (map[string]any, error) {
	sup, err := store.GetOrInit(ctx, s.d.Store)
	if err != nil {
		return nil, up(err)
	}
	bot, err := s.ManagerBot(ctx)
	if err != nil {
		return nil, err
	}
	var botID, projectID any
	var status string
	switch {
	case bot == nil:
		status = "not_configured"
	case sup.Status != "":
		status = sup.Status
	default:
		if status, err = store.ManagerLiveness(ctx, s.d.Store, bot.ID); err != nil {
			return nil, up(err)
		}
	}
	if bot != nil {
		botID, projectID = bot.ID, bot.ProjectID
	}
	assignments, err := store.ListAssignmentsWithOpen(ctx, s.d.Store, 50)
	if err != nil {
		return nil, up(err)
	}
	pending, err := store.PendingCount(ctx, s.d.Store)
	if err != nil {
		return nil, up(err)
	}
	role, err := store.GetRole(ctx, s.d.Store, store.RolePatrol)
	if err != nil {
		return nil, up(err)
	}
	resp, err := responder.StatusJSON(ctx, responder.Deps{Store: s.d.Store, Faults: s.d.Faults})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"configured":      bot != nil,
		"bot_id":          botID,
		"project_id":      projectID,
		"model":           sup.ActiveModel,
		"model_arg":       runaux.CanonicalModel("claude", responder.Candidate(sup.ActiveModel)),
		"identity":        sup.Identity,
		"effort":          sup.Effort,
		"status":          status,
		"desired_running": sup.DesiredRunning != 0,
		"status_detail":   opt(sup.StatusDetail),
		"generation":      sup.Generation,
		"cwd":             opt(sup.Cwd),
		"quota_reset_at":  opt(sup.QuotaResetAt),
		"pending_count":   pending,
		"assignments":     assignmentsJSON(assignments),
		"role":            store.RolePatrol.AsStr(),
		"stats":           statsJSON(role),
		"responder":       resp,
		"last_deploy":     s.d.Deploy.JSON(),
	}, nil
}

func statsJSON(r *store.RoleRow) map[string]any {
	return map[string]any{
		"wakes":            r.Wakes,
		"events_delivered": r.EventsDelivered,
		"duplicates":       r.Duplicates,
		"merged":           r.Merged,
		"last_wake_at":     opt(r.LastWakeAt),
		"last_wake_reason": opt(r.LastWakeReason),
		"last_notify_at":   opt(r.LastNotifyAt),
		"notify_next_at":   opt(r.NotifyNextAt),
	}
}

func assignmentsJSON(rows []supervisorinbox.Assignment) []any {
	out := make([]any, 0, len(rows))
	for _, a := range rows {
		out = append(out, a.ToJSON())
	}
	return out
}

func opt[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
