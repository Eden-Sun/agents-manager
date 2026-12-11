package sendwire

import (
	"context"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lateproof"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	scanSource = delivery.ScanSource
	scanLines  = delivery.DeliverScanLines

	PaneTypedSQL    = "SELECT pane_typed FROM runs WHERE id = ?"
	SetPaneTypedSQL = "UPDATE runs SET pane_typed = 1 WHERE id = ?"
)

type typedMemo struct {
	mu   sync.Mutex
	runs map[ports.RunID]struct{}
}

func (m *typedMemo) RememberPaneTyped(run ports.RunID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs[run] = struct{}{}
}

func (m *typedMemo) has(run ports.RunID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.runs[run]
	return ok
}

func (m *typedMemo) RetainRuns(active []ports.RunID) {
	keep := make(map[ports.RunID]struct{}, len(active))
	for _, id := range active {
		keep[id] = struct{}{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.runs {
		if _, ok := keep[id]; !ok {
			delete(m.runs, id)
		}
	}
}

type deliveryHost struct{ w *Wiring }

func (h deliveryHost) PaneFor(ctx context.Context, run db.Run) (delivery.Pane, error) {
	return h.w.clientForRun(ctx, run)
}

func (h deliveryHost) PaneTypedMemo(run ports.RunID) bool { return h.w.memo.has(run) }

func (h deliveryHost) PaneTyped(ctx context.Context, run ports.RunID) (bool, error) {
	var typed int64
	err := h.w.env.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, PaneTypedSQL, run)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&typed); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return typed != 0, err
}

func (h deliveryHost) ProjectHostIsLocal(ctx context.Context, projectID string) (bool, error) {
	var p *db.Project
	err := h.w.env.Store.Read(func(q db.CoreConn) (err error) {
		p, err = db.ProjectByID(ctx, q, projectID)
		return err
	})
	return err == nil && p != nil && p.Host == hosts.LocalHost, err
}

func (h deliveryHost) LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	allowed := h.w.ext().LocalTranscriptAllowed
	return allowed != nil && allowed(ctx, bot, path)
}

func (h deliveryHost) CodexHome(ctx context.Context, bot db.Bot) (string, bool) {
	home := h.w.ext().CodexHome
	if home == nil {
		return "", false
	}
	return home(ctx, bot)
}

type deadPanes struct{ w *Wiring }

func (d deadPanes) PaneTargetStale(ctx context.Context, p delivery.Pane, run db.Run) bool {
	c, err := d.w.own(p)
	return err != nil || c.targetStale(ctx, run)
}

type agyScreen struct{ w *Wiring }

func (a agyScreen) BlockingDialog(screen string) (string, bool) {
	dialog := a.w.ext().AgyDialog
	if dialog == nil {
		return "agy_dialog_unreadable", true
	}
	reason, _, ok := dialog(screen)
	return reason, ok
}

type deliveryResume struct{ w *Wiring }

func (r deliveryResume) AcceptIfShown(ctx context.Context, run db.Run) error {
	_, err := r.w.Resume.AcceptIfShown(ctx, run)
	return err
}

type cwdPrompt struct{ w *Wiring }

func (p cwdPrompt) AnswerIfShown(ctx context.Context, run db.Run) (bool, error) {
	answer := p.w.ext().CodexCwdPrompt
	if answer == nil {
		return false, unwired("codex cwd prompt")
	}
	return answer.AnswerIfShown(ctx, run)
}

type codexNotices struct{ w *Wiring }

func (n codexNotices) ObserveHookReview(ctx context.Context, run db.Run, screen string) {
	if notices := n.w.ext().CodexNotices; notices != nil {
		notices.ObserveHookReview(ctx, run, screen)
	}
}

func (n codexNotices) ObserveBanner(ctx context.Context, run db.Run, shown bool) {
	if notices := n.w.ext().CodexNotices; notices != nil {
		notices.ObserveBanner(ctx, run, shown)
	}
}

type paneMarker struct{ w *Wiring }

func (m paneMarker) RememberPaneTyped(run ports.RunID) { m.w.memo.RememberPaneTyped(run) }

func (m paneMarker) SetPaneTyped(ctx context.Context, run ports.RunID) error {
	return m.w.env.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, SetPaneTypedSQL, run)
		return err
	})
}

type promptGuard struct{ w *Wiring }

func (g promptGuard) FinalAgentPromptGuard(ctx context.Context, p delivery.Typist, run db.Run, bot db.Bot, target string) (string, bool) {
	c, err := g.w.own(p)
	if err != nil {
		return "host_changed", true
	}
	reason, ok := g.w.Guards.FinalAgentPromptGuard(ctx, c, run, bot, target)
	return reason, !ok
}

type lateBridge struct{ w *Wiring }

func (l lateBridge) Clear(run ports.RunID) { l.w.Late.Clear(run) }

func (l lateBridge) Remember(ctx context.Context, run ports.RunID, p delivery.LatePending) error {
	pending := lateproof.NewPending(p.Kind, p.Pane, p.Proof, p.Offset, p.Baseline, p.Text, p.Since, l.w.env.RT.Clock.MonoNow())
	l.w.Late.Note(run, pending)
	return l.w.Late.PersistPending(ctx, run, pending)
}

type codexHistory struct{ w *Wiring }

func (h codexHistory) Mark(ctx context.Context, bot db.Bot, run db.Run) (any, bool) {
	history := h.w.ext().CodexHistory
	if history == nil {
		return nil, false
	}
	return history.Mark(ctx, bot, run)
}

func (h codexHistory) Landed(ctx context.Context, mark any, text string) bool {
	history := h.w.ext().CodexHistory
	return history != nil && history.Landed(ctx, mark, text)
}

type lateHost struct{ w *Wiring }

func (h lateHost) ClientFor(ctx context.Context, run db.Run) (lateproof.Client, error) {
	return h.w.clientForRun(ctx, run)
}

func (h lateHost) Evidence(ctx context.Context, kind string, proof delivery.Proof, offset uint64, screen, text string) (int, error) {
	return h.w.Delivery.Evidence(ctx, kind, proof, offset, screen, text)
}

func (h lateHost) BoxEmpty(kind, screen, text string) bool {
	return h.w.recognizers().BoxStateWithin(kind, screen, composer.TypedTail(text)) == composer.BoxEmpty
}

func (h lateHost) HasHookActivity(ctx context.Context, bot ports.BotID, since string, turn ports.TurnID) bool {
	seen := h.w.ext().HasHookActivity
	return seen != nil && seen(ctx, bot, since, turn)
}

func (h lateHost) IsScreenBusy(text string) bool {
	parser := h.w.env.RT.CaptureParser
	return parser != nil && poller.IsScreenBusy(parser, text)
}

func (h lateHost) EmitTurn(ctx context.Context, turn ports.TurnID) { h.w.emitTurn(ctx, turn) }

func (h lateHost) ArmStall(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	h.w.armStall(ctx, run, bot, turn)
}

func (h lateHost) ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	h.w.armProgress(ctx, run, bot, turn)
}

func (w *Wiring) recognizers() delivery.Recognizers {
	return delivery.Recognizers{AgyBlockingDialog: func(screen string) bool {
		_, blocked := agyScreen{w}.BlockingDialog(screen)
		return blocked
	}}
}
