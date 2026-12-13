package live

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	NudgeAfter   = 4 * time.Second
	MaxNudges    = 2
	GiveUpAfter  = 90 * time.Second
	RelayPoll    = 2 * time.Second
	RelayTask    = "relay-watch"
	relayNoTurn  = ""
	giveUpReason = "別的 agent 交辦的這句話沒有被收下：字沒進輸入列，或補了 Enter 也沒有反應（畫面沒有重繪），agent 沒有接手，這一回合不會有回覆。"
)

type StepKind int

const (
	StepWaiting StepKind = iota
	StepNudged
	StepDone
	StepGaveUp
)

type Watch struct {
	RunID           string
	BotID           string
	Text            string
	TurnID          string
	Started         time.Time
	MayFail         bool
	HeldSince       *time.Time
	Nudges          int
	SnapshotAtNudge *Snapshot
	nudgedPane      string
	claim           *watchClaim
}

type watchClaim struct {
	registry *watchRegistry
	turnID   string
}

type watchRegistry struct {
	mu   sync.Mutex
	open map[string]struct{}
}

func newWatchRegistry() *watchRegistry {
	return &watchRegistry{open: map[string]struct{}{}}
}

func (r *watchRegistry) claim(turnID string) (*watchClaim, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.open[turnID]; ok {
		return nil, false
	}
	r.open[turnID] = struct{}{}
	return &watchClaim{registry: r, turnID: turnID}, true
}

func (c *watchClaim) release() {
	c.registry.mu.Lock()
	defer c.registry.mu.Unlock()
	delete(c.registry.open, c.turnID)
}

type RelayHooks interface {
	LockBot(ctx context.Context, botID string) (unlock func())
	EmitMessageAdded(ctx context.Context, botID string, m db.Message)
	TurnChanged(ctx context.Context, turnID string)
	ArmProgress(ctx context.Context, runID, botID, turnID string)
	MarkRunExited(ctx context.Context, runID, reason string)
	SweepDeadPanes(ctx context.Context)
	PaneGone(ctx context.Context, run db.Run) bool
	ScreensFor(ctx context.Context, run db.Run) (Screens, string, bool)
	DismissCompletion(ctx context.Context, screens Screens, pane, kind, screen, text string) (bool, error)
	SessionForHost(ctx context.Context, host string) (string, bool)
	IsSlashCommand(text string) bool
}

type Relay struct {
	store    *db.CoreStore
	hooks    RelayHooks
	tasks    ports.BgTasks
	registry *watchRegistry
}

func NewRelay(store *db.CoreStore, hooks RelayHooks, tasks ports.BgTasks) *Relay {
	return &Relay{store: store, hooks: hooks, tasks: tasks, registry: newWatchRegistry()}
}

func (r *Relay) Resolve(ctx context.Context, fromBot, toRunID string) (*db.Run, error) {
	to := strings.TrimSpace(toRunID)
	if to == "" {
		return nil, nil
	}
	var out *db.Run
	err := r.store.Read(func(q db.CoreConn) error {
		host, err := db.BotHost(ctx, q, fromBot)
		if err != nil {
			return err
		}
		fallback, ok := r.hooks.SessionForHost(ctx, host)
		if !ok {
			return nil
		}
		sender, err := db.ActiveRun(ctx, q, fromBot)
		if err != nil {
			return err
		}
		session := fallback
		if sender != nil && sender.HerdrSession != nil && strings.TrimSpace(*sender.HerdrSession) != "" {
			session = *sender.HerdrSession
		}
		rows, err := q.QueryContext(ctx, `SELECT r.id FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
          WHERE r.state = 'running' AND b.deleted_at IS NULL AND p.handed_off_to IS NULL AND p.host = ?1
            AND COALESCE(r.herdr_session, ?2) = ?3 AND r.id = ?4 LIMIT 2`, host, fallback, session, to)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ids) != 1 {
			return nil
		}
		run, err := db.Fetch[db.Run](ctx, q, ids[0])
		out = run
		return err
	})
	return out, err
}

func (r *Relay) HandedOffTarget(ctx context.Context, fromBot, toRunID string) (bool, error) {
	to := strings.TrimSpace(toRunID)
	if to == "" {
		return false, nil
	}
	var n int64
	err := r.store.Read(func(q db.CoreConn) error {
		host, err := db.BotHost(ctx, q, fromBot)
		if err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, `SELECT COUNT(*) FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
          WHERE r.state = 'running' AND b.deleted_at IS NULL AND p.handed_off_to IS NOT NULL AND p.host = ?1 AND r.id = ?2`, host, to)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&n)...)
		}
		return rows.Err()
	})
	return n > 0, err
}

func (r *Relay) NoteHandoffDirect(ctx context.Context, fromBot, toRunID string) {
	handed, err := r.HandedOffTarget(ctx, fromBot, toRunID)
	switch {
	case err != nil:
		slog.Debug("could not check whether a relay target was handed off", "bot", fromBot, "to", toRunID, "error", err)
	case handed:
		slog.Info("relay announce to an agent whose project was handed off: the shim delivers it directly; no turn is recorded on either daemon (SPEC §6.5d)", "event", "relay_handoff_direct", "bot", fromBot, "to", toRunID)
	}
}

func (r *Relay) SenderTurnAt(ctx context.Context, botID, at string) (string, bool, error) {
	var id string
	var found bool
	err := r.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT t.id FROM turns t
           JOIN conversations c ON c.id = t.conversation_id
          WHERE c.bot_id = ?1
            AND t.status <> 'queued'
            AND julianday(COALESCE(t.delivered_at, t.created_at)) <= julianday(?2)
            AND (t.completed_at IS NULL OR julianday(t.completed_at) >= julianday(?2))
          ORDER BY COALESCE(t.delivered_at, t.created_at) DESC, t.rowid DESC LIMIT 1`, botID, at)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			return rows.Scan(db.StrictDests(&id)...)
		}
		return rows.Err()
	})
	return id, found, err
}

func (r *Relay) openTurn(ctx context.Context, run db.Run, fromBot, fromTurn, text string) string {
	tid, err := r.tryOpenTurn(ctx, run, fromBot, fromTurn, text)
	if err != nil {
		slog.Warn("agent-to-agent prompt: could not open a turn", "error", err, "run", run.ID)
		return relayNoTurn
	}
	return tid
}

func (r *Relay) tryOpenTurn(ctx context.Context, run db.Run, fromBot, fromTurn, text string) (string, error) {
	unlock := r.hooks.LockBot(ctx, run.BotID)
	defer unlock()
	conv, err := db.EnsureConversationID(ctx, r.store, run.BotID)
	if err != nil {
		return relayNoTurn, err
	}
	var out string
	var emit []db.Message
	err = r.store.Write(ctx, func(q db.CoreConn) error {
		cur, err := db.Fetch[db.Run](ctx, q, run.ID)
		if err != nil || cur == nil || cur.State != "running" {
			return err
		}
		bot, err := db.Fetch[db.Bot](ctx, q, run.BotID)
		if err != nil {
			return err
		}
		transcript := cur.Adopted != 0 && bot != nil && (bot.Kind == "grok" || bot.Kind == "agy") && bot.InjectHooks == 0
		if transcript && r.hooks.IsSlashCommand(text) {
			return nil
		}
		busy, err := db.InFlightTurn(ctx, q, run.ID)
		if err != nil {
			return err
		}
		if busy != nil {
			if transcript {
				msg, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, Role: "user", Content: text, Source: "hook", RelayFrom: &fromBot})
				if err != nil {
					return err
				}
				if err := messages.MarkRelayTurn(ctx, q, msg.ID, turnPtr(fromTurn)); err != nil {
					return err
				}
				emit = append(emit, msg)
			}
			return nil
		}
		tid := db.NewULID()
		if _, err := q.ExecContext(ctx, `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES (?,?,?,'external','in_flight','ok',?)`,
			tid, conv, run.ID, db.Now()); err != nil {
			return err
		}
		msg, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, TurnID: &tid, Role: "user", Content: text, Source: "hook", RelayFrom: &fromBot})
		if err != nil {
			return err
		}
		if err := messages.MarkRelayTurn(ctx, q, msg.ID, turnPtr(fromTurn)); err != nil {
			return err
		}
		emit = append(emit, msg)
		out = tid
		return nil
	})
	if err != nil {
		return relayNoTurn, err
	}
	for _, m := range emit {
		r.hooks.EmitMessageAdded(ctx, run.BotID, m)
	}
	if out == relayNoTurn {
		return relayNoTurn, nil
	}
	r.hooks.TurnChanged(ctx, out)
	r.hooks.ArmProgress(ctx, run.ID, run.BotID, out)
	slog.Info("agent-to-agent prompt: opened an in-flight turn", "run", run.ID, "turn", out, "from", fromBot)
	return out, nil
}

func turnPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (r *Relay) Step(ctx context.Context, w *Watch, now time.Time) StepKind {
	run, err := fetchRun(ctx, r.store, w.RunID)
	if err != nil {
		slog.Warn("relay watch could not read run; retrying next poll", "error", err, "run", w.RunID)
		return StepWaiting
	}
	if run == nil || run.State != "running" {
		return StepDone
	}
	if w.TurnID != relayNoTurn {
		cur, err := r.inFlight(ctx, w.RunID)
		if err != nil {
			slog.Warn("relay watch could not read in-flight turn; retrying next poll", "error", err, "run", w.RunID)
			return StepWaiting
		}
		if cur == nil || cur.ID != w.TurnID {
			return StepDone
		}
	}
	if run.AgentStatus == "working" || run.AgentStatus == "blocked" {
		return StepDone
	}
	if r.hooks.PaneGone(ctx, *run) {
		r.hooks.MarkRunExited(ctx, w.RunID, "pane gone")
		return StepDone
	}
	bot, err := fetchBot(ctx, r.store, w.BotID)
	if err != nil {
		slog.Warn("relay watch could not read bot; retrying next poll", "error", err, "bot", w.BotID)
		return StepWaiting
	}
	if bot == nil {
		return StepDone
	}
	screens, pane, ok := r.hooks.ScreensFor(ctx, *run)
	var read *Snapshot
	if ok {
		if snap, err := screens.ReadStyled(ctx, pane); err == nil {
			read = &snap
		}
	}
	held := read != nil && composer.HoldsPrompt(bot.Kind, read.Text, w.Text)
	if !held {
		w.HeldSince = nil
		if now.Sub(w.Started) >= GiveUpAfter {
			return r.giveUp(ctx, w)
		}
		return StepWaiting
	}
	if w.HeldSince == nil {
		t := now
		w.HeldSince = &t
	}
	since := *w.HeldSince
	if w.SnapshotAtNudge != nil && w.nudgedPane == pane && sameSnapshot(bot.Kind, *w.SnapshotAtNudge, *read) {
		slog.Warn("relayed composer unchanged after Enter; not retrying", "run", w.RunID)
		w.Nudges = MaxNudges
	}
	if now.Sub(since) < NudgeAfter || w.Nudges >= MaxNudges {
		if w.Nudges >= MaxNudges && now.Sub(w.Started) >= GiveUpAfter {
			return r.giveUp(ctx, w)
		}
		return StepWaiting
	}
	candidate := *read
	fresh, err := screens.ReadStyled(ctx, pane)
	if err != nil {
		return StepWaiting
	}
	if !sameSnapshot(bot.Kind, candidate, fresh) || !composer.HoldsPrompt(bot.Kind, fresh.Text, w.Text) {
		w.HeldSince = nil
		return StepWaiting
	}
	current, err := r.activeRun(ctx, w.BotID)
	if err != nil {
		return StepWaiting
	}
	if current == nil {
		return StepDone
	}
	if current.ID != run.ID || current.State != "running" || !sameOptStr(current.PaneID, run.PaneID) ||
		!sameOptStr(current.HerdrSession, run.HerdrSession) || !sameOptStr(current.NativeSessionID, run.NativeSessionID) ||
		current.AgentStatus != run.AgentStatus {
		return StepDone
	}
	if w.TurnID != relayNoTurn {
		cur, err := r.inFlight(ctx, w.RunID)
		if err != nil {
			return StepWaiting
		}
		if cur == nil || cur.ID != w.TurnID {
			return StepDone
		}
	}
	dismissed, err := r.hooks.DismissCompletion(ctx, screens, pane, bot.Kind, fresh.Text, w.Text)
	if err != nil {
		slog.Warn("could not dismiss the Codex completion before nudging a relayed prompt", "error", err, "run", w.RunID)
		return StepWaiting
	}
	if !dismissed {
		return StepWaiting
	}
	if err := screens.SendKey(ctx, pane, "Enter"); err != nil {
		slog.Warn("could not re-send Enter for a relayed prompt", "error", err, "run", w.RunID)
		return StepWaiting
	}
	w.SnapshotAtNudge, w.nudgedPane = &fresh, pane
	w.Nudges++
	t := now
	w.HeldSince = &t
	slog.Warn("relayed prompt was still in the composer; re-sent Enter", "run", w.RunID, "bot", w.BotID)
	return StepNudged
}

func sameSnapshot(kind string, before, after Snapshot) bool {
	return before.Format == after.Format && composer.SameFrame(kind, before.Text, after.Text)
}

func (r *Relay) inFlight(ctx context.Context, runID string) (*db.Turn, error) {
	var out *db.Turn
	err := r.store.Read(func(q db.CoreConn) error {
		t, err := db.InFlightTurn(ctx, q, runID)
		out = t
		return err
	})
	return out, err
}

func (r *Relay) activeRun(ctx context.Context, botID string) (*db.Run, error) {
	var out *db.Run
	err := r.store.Read(func(q db.CoreConn) error {
		run, err := db.ActiveRun(ctx, q, botID)
		out = run
		return err
	})
	return out, err
}

func (r *Relay) giveUp(ctx context.Context, w *Watch) StepKind {
	if w.TurnID == relayNoTurn || !w.MayFail {
		return StepDone
	}
	var emit *db.Message
	var conv string
	err := r.store.Write(ctx, func(q db.CoreConn) error {
		out, err := turnctl.FailOn(ctx, q, w.TurnID, turnctl.DeliveryFailed, "交辦沒有送達")
		if err != nil {
			return err
		}
		if out.Kind != turnctl.Applied {
			return nil
		}
		rows, err := q.QueryContext(ctx, "SELECT conversation_id FROM turns WHERE id=?", w.TurnID)
		if err != nil {
			return err
		}
		if rows.Next() {
			err = rows.Scan(db.StrictDests(&conv)...)
		} else {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		turn := w.TurnID
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, TurnID: &turn, Role: "system", Content: giveUpReason, Source: "system"})
		if err != nil {
			return err
		}
		emit = &m
		return nil
	})
	if err != nil {
		slog.Warn("could not fail an undelivered relayed turn", "error", err, "turn", w.TurnID)
		return StepGaveUp
	}
	if emit != nil {
		r.hooks.EmitMessageAdded(ctx, w.BotID, *emit)
		r.hooks.TurnChanged(ctx, w.TurnID)
	}
	return StepGaveUp
}

func (r *Relay) OnResolvedAnnounce(ctx context.Context, fromBot, fromTurn, text string, run *db.Run) {
	if strings.TrimSpace(text) == "" || run == nil || run.BotID == fromBot {
		return
	}
	if r.hooks.PaneGone(ctx, *run) {
		r.hooks.SweepDeadPanes(ctx)
		return
	}
	turn := r.openTurn(ctx, *run, fromBot, fromTurn, text)
	r.spawn(ctx, &Watch{RunID: run.ID, BotID: run.BotID, Text: text, TurnID: turn, Started: time.Now(), MayFail: true})
}

func (r *Relay) RearmHost(ctx context.Context, host string) {
	watches, err := r.restoreOpenWatches(ctx, host)
	if err != nil {
		slog.Warn("could not restore open relay delivery watchers", "error", err, "host", host)
		return
	}
	for i := range watches {
		r.spawn(ctx, &watches[i])
	}
}

func (r *Relay) restoreOpenWatches(ctx context.Context, host string) ([]Watch, error) {
	type row struct{ turn, run, bot, text, created string }
	var rows []row
	err := r.store.Read(func(q db.CoreConn) error {
		rs, err := q.QueryContext(ctx, `SELECT t.id, r.id, r.bot_id, m.content, t.created_at
           FROM turns t
           JOIN runs r ON r.id = t.run_id
           JOIN bots b ON b.id = r.bot_id
           JOIN projects p ON p.id = b.project_id
           JOIN messages m ON m.turn_id = t.id AND m.role = 'user' AND m.relay_from IS NOT NULL
          WHERE t.origin = 'external' AND t.status = 'in_flight'
            AND r.state = 'running' AND b.deleted_at IS NULL AND p.host = ?1`, host)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var x row
			if err := rs.Scan(db.StrictDests(&x.turn, &x.run, &x.bot, &x.text, &x.created)...); err != nil {
				return err
			}
			rows = append(rows, x)
		}
		return rs.Err()
	})
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]Watch, 0, len(rows))
	for _, x := range rows {
		age := GiveUpAfter
		if t, perr := time.Parse(time.RFC3339Nano, x.created); perr == nil {
			age = max(now.Sub(t), 0)
		}
		mayFail := age < GiveUpAfter
		started := now
		if mayFail {
			started = now.Add(-age)
		}
		out = append(out, Watch{RunID: x.run, BotID: x.bot, Text: x.text, TurnID: x.turn, Started: started, MayFail: mayFail})
	}
	return out, nil
}

func (r *Relay) spawn(ctx context.Context, w *Watch) {
	if w.TurnID != relayNoTurn {
		claim, ok := r.registry.claim(w.TurnID)
		if !ok {
			return
		}
		w.claim = claim
	}
	r.tasks.Go(ctx, RelayTask, func(task context.Context) { r.run(task, w) })
}

func (r *Relay) run(ctx context.Context, w *Watch) {
	if w.claim != nil {
		defer w.claim.release()
	}
	timer := time.NewTimer(RelayPoll)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if r.Step(ctx, w, time.Now()) == StepDone {
			return
		}
		timer.Reset(RelayPoll)
	}
}

func sameOptStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
