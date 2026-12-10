package recheck

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	SampleGap    = 1250 * time.Millisecond
	ReadDeadline = 20 * time.Second
)

const (
	sqlHookPending = "SELECT EXISTS(SELECT 1 FROM hook_events WHERE bot_id=? AND processed_at IS NULL)"
	sqlLastHook    = "SELECT rowid,id FROM hook_events WHERE bot_id=? ORDER BY rowid DESC LIMIT 1"
	sqlRunByID     = "SELECT id,bot_id,state,agent_status,pane_id,terminal_id,native_session_id,status_json FROM runs WHERE id = ?"
)

type Client interface {
	PaneGet(ctx context.Context, pane string) (*herdr.PaneInfo, error)
	AgentGet(ctx context.Context, pane string) (*herdr.AgentInfo, error)
	ReadStyledSnapshot(ctx context.Context, pane, source string, lines uint32) (herdr.PaneRead, error)
	FenceIsCurrentNow() bool
}

type Clients interface {
	ClientForRun(ctx context.Context, run db.Run) (Client, error)
}

type Agy interface {
	LiveState(run ports.RunID) (agybusy.LiveState, bool)
	IsHeldStored(ctx context.Context, run db.Run, turn ports.TurnID) (bool, error)
}

type Jobs interface {
	Known(run string) (uint32, bool)
	HookJobs(run string) uint32
}

type Observer struct {
	Store            *db.CoreStore
	Clients          Clients
	Agy              Agy
	Jobs             Jobs
	Screens          Screens
	SampleGap        time.Duration
	ReadDeadline     time.Duration
	AfterFirstSample func(ctx context.Context, run string)
}

type Bot struct {
	ID   string
	Kind string
}

func HookPending(ctx context.Context, store *db.CoreStore, bot string) (bool, error) {
	var pending bool
	err := store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, sqlHookPending, []any{bot}, &pending)
	})
	return pending, err
}

type hookMark struct {
	rowid int64
	id    string
}

func lastHook(ctx context.Context, store *db.CoreStore, bot string) (*hookMark, error) {
	var m hookMark
	err := store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, sqlLastHook, []any{bot}, &m.rowid, &m.id)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func RunByID(ctx context.Context, store *db.CoreStore, id string) (*db.Run, error) {
	var r db.Run
	err := store.Read(func(q db.CoreConn) error {
		return queryRow(ctx, q, sqlRunByID, []any{id}, &r.ID, &r.BotID, &r.State, &r.AgentStatus, &r.PaneID, &r.TerminalID, &r.NativeSessionID, &r.StatusJSON)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func InFlightTurn(ctx context.Context, store *db.CoreStore, run string) (*db.Turn, error) {
	var t *db.Turn
	err := store.Read(func(q db.CoreConn) error {
		var err error
		t, err = db.InFlightTurn(ctx, q, run)
		return err
	})
	return t, err
}

func up(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

type observation struct {
	sample   Sample
	paneGone bool
	reason   string
}

func (o *Observer) sample(ctx context.Context, c Client, run db.Run, pane string) (observation, error) {
	info, err := c.PaneGet(ctx, pane)
	if err != nil {
		return observation{}, err
	}
	if info == nil {
		return observation{paneGone: true}, nil
	}
	agent, err := c.AgentGet(ctx, pane)
	if err != nil {
		return observation{}, err
	}
	if !identityMatches(agent, run, pane) || info.PaneID != pane {
		return observation{reason: "pane_identity_unconfirmed"}, nil
	}
	screen, err := c.ReadStyledSnapshot(ctx, pane, "visible", 200)
	if err != nil {
		return observation{}, err
	}
	if screen.PaneID != pane || screen.Source != "visible" || screen.Truncated || (screen.Format != "ansi" && screen.Format != "text") {
		return observation{reason: "incomplete_screen"}, nil
	}
	s := Sample{Screen: screen}
	if info.AgentStatus != nil {
		st := info.AgentStatus.Normalized()
		s.Status = &st
	}
	if live, ok := o.Agy.LiveState(run.ID); ok {
		s.AgyLive = &live
	}
	return observation{sample: s}, nil
}

func identityMatches(agent *herdr.AgentInfo, run db.Run, pane string) bool {
	if agent == nil {
		return false
	}
	session := lcaux.HerdrSessionID(*agent)
	terminalMatches := run.TerminalID != nil && agent.TerminalID != nil && *agent.TerminalID == *run.TerminalID
	sessionMatches := run.NativeSessionID != nil && session != nil && *session == *run.NativeSessionID
	if agent.PaneID != pane {
		return false
	}
	if run.TerminalID != nil {
		return terminalMatches && (run.NativeSessionID == nil || session == nil || sessionMatches)
	}
	return sessionMatches
}

func (o *Observer) Observe(ctx context.Context, bot Bot, run db.Run) (Observed, error) {
	if run.PaneID == nil || *run.PaneID == "" {
		return FromFinding(found(PaneGone, "pane_gone")), nil
	}
	pane := *run.PaneID
	turn, err := InFlightTurn(ctx, o.Store, run.ID)
	if err != nil {
		return Observed{}, up(err)
	}
	hook, err := lastHook(ctx, o.Store, bot.ID)
	if err != nil {
		return Observed{}, up(err)
	}
	client, first, last, err := o.readTwice(ctx, run, pane)
	if err != nil {
		return Observed{}, err
	}
	fresh, err := RunByID(ctx, o.Store, run.ID)
	if err != nil {
		return Observed{}, up(err)
	}
	if !client.FenceIsCurrentNow() || fresh == nil || fresh.State != "running" || !eqPtr(fresh.PaneID, run.PaneID) || !eqPtr(fresh.TerminalID, run.TerminalID) {
		return Observed{}, TargetChanged()
	}
	pending, err := HookPending(ctx, o.Store, bot.ID)
	if err != nil {
		return Observed{}, up(err)
	}
	now, err := lastHook(ctx, o.Store, bot.ID)
	if err != nil {
		return Observed{}, up(err)
	}
	if pending || !eqPtr(now, hook) {
		return FromFinding(found(Working, "hook_activity")), nil
	}
	switch {
	case first.reason == "" && !first.paneGone && last.reason == "" && !last.paneGone:
	case first.paneGone && last.paneGone:
		return FromFinding(found(PaneGone, "pane_gone")), nil
	case first.reason != "":
		return FromFinding(found(Unreadable, first.reason)), nil
	case last.reason != "":
		return FromFinding(found(Unreadable, last.reason)), nil
	default:
		return FromFinding(found(Working, "activity_changed")), nil
	}
	plain := composer.StripANSI(last.sample.Screen.Text)
	background := max(lcaux.ParseBackgroundJobs(bot.Kind, plain), o.backgroundCount(run.ID))
	if last.sample.AgyLive != nil {
		background = max(background, last.sample.AgyLive.TaskCount)
	}
	agyHeld := false
	if turn != nil && bot.Kind == "agy" {
		if agyHeld, err = o.Agy.IsHeldStored(ctx, run, ports.TurnID(turn.ID)); err != nil {
			return Observed{}, up(err)
		}
	}
	cx := Context{RunID: run.ID, Kind: bot.Kind, Background: background, AgyHeld: agyHeld}
	if turn != nil {
		cx.Turn = &turn.ID
	}
	if n, ok := o.Jobs.Known(run.ID); ok {
		cx.KnownJobs = &n
	}
	finding := Diagnose(cx, first.sample, last.sample, plain, o.Screens)
	out := Observed{Finding: finding}
	if finding.Outcome == Background {
		out.BackgroundJobs = background
	}
	if finding.Reason == "missing_composer" {
		out.ScreenSummary = TailSummary(plain)
	}
	return out, nil
}

func (o *Observer) backgroundCount(run string) uint32 {
	n, _ := o.Jobs.Known(run)
	return max(n, o.Jobs.HookJobs(run))
}

func (o *Observer) readTwice(ctx context.Context, run db.Run, pane string) (Client, observation, observation, error) {
	deadline := o.ReadDeadline
	if deadline == 0 {
		deadline = ReadDeadline
	}
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	client, err := o.Clients.ClientForRun(ctx, run)
	if err != nil {
		var lc *ports.LcError
		if errors.As(err, &lc) && (lc.Kind == ports.LcConflict || lc.Kind == ports.LcForbidden) {
			return nil, observation{}, observation{}, err
		}
		return nil, observation{}, observation{}, HostUnavailable()
	}
	first, err := o.sample(ctx, client, run, pane)
	if err != nil {
		return nil, observation{}, observation{}, HostUnavailable()
	}
	if o.AfterFirstSample != nil {
		o.AfterFirstSample(ctx, run.ID)
	}
	gap := o.SampleGap
	if gap == 0 {
		gap = SampleGap
	}
	select {
	case <-time.After(gap):
	case <-ctx.Done():
		return nil, observation{}, observation{}, HostUnavailable()
	}
	last, err := o.sample(ctx, client, run, pane)
	if err != nil || ctx.Err() != nil {
		return nil, observation{}, observation{}, HostUnavailable()
	}
	return client, first, last, nil
}

func queryRow(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	return rows.Close()
}
