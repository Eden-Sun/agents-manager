package poller

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type PaneRead struct {
	Text     string
	Format   string
	Revision uint64
}

type Pane interface {
	Read(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (PaneRead, error)
	ReadStyled(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (PaneRead, error)
}

type State interface {
	InFlightTurn(ctx context.Context, run ports.RunID) (*db.Turn, error)
	Run(ctx context.Context, run ports.RunID) (*db.Run, error)
	Bot(ctx context.Context, bot ports.BotID) (*db.Bot, error)
	EchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error)
}

type Screen interface {
	LiveReply(kind, text string) string
	LiveActivity(kind, text string) string
	LiveAlert(kind, text string) string
	LiveRetry(kind, text string) (classify.UpstreamRetry, bool)
	StripEchoedPrompt(text, prompt string) string
	AwaitsInput(kind, text string) bool
	NeedsStyledRead(kind, text string) bool
	HasGrokLimitNotice(text string) bool
}

type Observed interface {
	Begin(ctx context.Context, run db.Run, turn ports.TurnID) any
	Observe(ctx context.Context, token any, turn ports.TurnID, kind, text string) error
	Finish(ctx context.Context, run ports.RunID, turn ports.TurnID) (bool, error)
}

type Fallback interface {
	TryFallback(ctx context.Context, run ports.RunID, expectedTurn *ports.TurnID) (bool, error)
}

type Effects interface {
	ClearTurnError(ctx context.Context, run ports.RunID, bot ports.BotID) error
	ClientFor(ctx context.Context, run db.Run) (Pane, error)
	ObserveClaudeScreen(bot ports.BotID, text string)
	ObserveCompaction(ctx context.Context, run ports.RunID, text string) bool
	UpstreamOutage(ctx context.Context, bot db.Bot, run ports.RunID, turn ports.TurnID, retry classify.UpstreamRetry)
	UpstreamOutageCleared(ctx context.Context, bot db.Bot, run ports.RunID, turn ports.TurnID)
	BotStatusChanged(ctx context.Context, bot ports.BotID)
	CaptureUsageNotices(ctx context.Context, bot ports.BotID, run ports.RunID) error
	Emit(ctx context.Context, kind string, payload map[string]any) error
}

type Deps struct {
	Clock    ports.Clock
	Locks    ports.BotLock
	Tasks    ports.BgTasks
	State    State
	Screen   Screen
	Observed Observed
	Fallback Fallback
	Effects  Effects

	Pollers   *ProgressPollers
	Emitted   *ProgressEmitted
	Interval  func(run ports.RunID) time.Duration
	CodexIdle *CodexIdleBinds
}

type Service struct{ d Deps }

func New(d Deps) *Service {
	if d.Pollers == nil {
		d.Pollers = NewProgressPollers()
	}
	if d.Emitted == nil {
		d.Emitted = NewProgressEmitted()
	}
	if d.Interval == nil {
		d.Interval = func(ports.RunID) time.Duration { return ProgressInterval }
	}
	return &Service{d: d}
}

func (s *Service) Pollers() *ProgressPollers { return s.d.Pollers }

type frame struct {
	bot, run, turn, text, activity, alert string
	revision                              uint64
}

func (f frame) payload() map[string]any {
	return map[string]any{
		"bot_id": f.bot, "run_id": f.run, "turn_id": f.turn,
		"text": f.text, "activity": f.activity, "alert": f.alert, "revision": f.revision,
	}
}

func (s *Service) flush(ctx context.Context, run ports.RunID, pending **frame, force bool) {
	f := *pending
	if f == nil {
		return
	}
	*pending = nil
	if !s.d.Emitted.Allow(s.d.Clock, run, force) {
		*pending = f
		return
	}
	if err := s.d.Effects.Emit(ctx, "turn_progress", f.payload()); err != nil {
		slog.Debug("turn_progress not emitted", "run", run, "error", err)
	}
}

type poll struct {
	run, bot, turn string
	bot_           *db.Bot
	sent           []string
	sentRead       bool
	errorCleared   bool
	failures       uint32
	last           [3]string
	quiet          uint32
	pending        *frame
	grokScanned    bool
	outage         bool
}

func (s *Service) stillOurs(ctx context.Context, p *poll) (*db.Run, error) {
	turn, err := s.d.State.InFlightTurn(ctx, p.run)
	if err != nil {
		return nil, err
	}
	if turn == nil || turn.ID != p.turn {
		return nil, nil
	}
	run, err := s.d.State.Run(ctx, p.run)
	if err != nil || run == nil {
		return nil, err
	}
	if p.bot_ == nil {
		bot, err := s.d.State.Bot(ctx, p.bot)
		if err != nil || bot == nil {
			return nil, err
		}
		p.bot_ = bot
	}
	if !p.sentRead {
		sent, err := s.d.State.EchoTexts(ctx, p.turn)
		if err != nil {
			return nil, err
		}
		p.sent, p.sentRead = sent, true
	}
	return run, nil
}

func (p *poll) unreadable(err error) {
	if p.failures == 0 {
		slog.Warn("progress poller cannot read the turn's state; retrying, not giving up the turn", "turn", p.turn, "error", err)
	} else {
		slog.Debug("progress poller still cannot read the turn's state", "turn", p.turn, "failures", p.failures, "error", err)
	}
	if p.failures < ^uint32(0) {
		p.failures++
	}
}

func (s *Service) ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	if b, err := s.d.State.Bot(ctx, bot); err == nil && b != nil && kinds.IsAPI(b.Kind) {
		return
	}
	if s.d.CodexIdle != nil {
		s.d.CodexIdle.Reset(string(run))
	}
	cleared := s.d.Effects.ClearTurnError(ctx, run, bot) == nil
	pctx, gen := s.d.Pollers.Replace(run)
	p := &poll{run: run, bot: bot, turn: turn, errorCleared: cleared}
	s.d.Tasks.Go(context.Background(), "progress-poller", func(life context.Context) {
		defer s.d.Pollers.Finish(run, gen)
		stop := context.AfterFunc(life, func() { s.d.Pollers.Finish(run, gen) })
		defer stop()
		if !s.loop(pctx, p) || pctx.Err() != nil {
			return
		}
		tail := context.WithoutCancel(pctx)
		if _, err := s.d.Observed.Finish(tail, run, turn); err != nil {
			slog.Debug("could not restore observed pane status", "run", run, "turn", turn, "error", err)
		}
		s.flush(tail, run, &p.pending, true)
	})
}

func (s *Service) loop(ctx context.Context, p *poll) (finished bool) {
	started := s.d.Clock.MonoNow()
	interval := s.d.Interval(p.run)
	for {
		if err := s.d.Clock.Sleep(ctx, ProgressBackoff(interval, p.failures)); err != nil {
			return false
		}
		if s.d.Clock.Since(started) > ProgressMax {
			return true
		}
		run, err := s.stillOurs(ctx, p)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			p.unreadable(err)
			continue
		}
		if run == nil {
			done, err := s.d.Observed.Finish(ctx, p.run, p.turn)
			switch {
			case ctx.Err() != nil:
				return false
			case err != nil:
				p.unreadable(err)
			case done:
				return true
			default:
				p.failures = 0
			}
			continue
		}
		p.failures = 0
		switch s.step(ctx, p, *run) {
		case stepDone:
			return true
		case stepCancelled:
			return false
		case stepContinue:
		}
	}
}

type stepResult int

const (
	stepContinue stepResult = iota
	stepDone
	stepCancelled
)

func (s *Service) step(ctx context.Context, p *poll, run db.Run) stepResult {
	if !p.errorCleared {
		p.errorCleared = s.d.Effects.ClearTurnError(ctx, p.run, p.bot) == nil
	}
	if run.PaneID == nil {
		return stepContinue
	}
	client, err := s.d.Effects.ClientFor(ctx, run)
	if err != nil {
		return stepContinue
	}
	token := s.d.Observed.Begin(ctx, run, p.turn)
	read, err := client.Read(ctx, *run.PaneID, ports.PaneReadRecentUnwrapped, 160)
	if err != nil {
		return stepContinue
	}
	kind := p.bot_.Kind
	if kinds.Harness(kind) == "claude" {
		s.d.Effects.ObserveClaudeScreen(p.bot, read.Text)
	}
	if token != nil {
		if err := s.d.Observed.Observe(ctx, token, p.turn, kind, read.Text); err != nil {
			slog.Debug("could not reconcile observed pane status", "run", p.run, "turn", p.turn, "error", err)
		}
	}
	live := s.d.Screen.LiveReply(kind, read.Text)
	for _, sent := range p.sent {
		live = s.d.Screen.StripEchoedPrompt(live, sent)
	}
	activity := s.d.Screen.LiveActivity(kind, read.Text)
	alert := s.d.Screen.LiveAlert(kind, read.Text)
	retry, retrying := s.d.Screen.LiveRetry(kind, read.Text)
	s.trackOutage(ctx, p, retry, retrying)
	if s.d.Effects.ObserveCompaction(ctx, p.run, read.Text) {
		s.d.Effects.BotStatusChanged(ctx, p.bot)
	}
	if now := [3]string{live, activity, alert}; now != p.last {
		p.last = now
		p.quiet = 0
		p.pending = &frame{bot: p.bot, run: p.run, turn: p.turn, text: live, activity: activity, alert: alert, revision: read.Revision}
		s.flush(ctx, p.run, &p.pending, false)
		return stepContinue
	}
	s.flush(ctx, p.run, &p.pending, false)
	fresh, err := s.d.State.Run(ctx, p.run)
	if ctx.Err() != nil {
		return stepCancelled
	}
	if err != nil {
		p.unreadable(err)
		return stepContinue
	}
	if fresh == nil {
		return stepDone
	}
	status := fresh.AgentStatus
	if status == "blocked" && kind == "grok" && !p.grokScanned && s.d.Screen.HasGrokLimitNotice(read.Text) {
		p.grokScanned = true
		if !s.captureUnderLock(ctx, p) {
			p.grokScanned = false
		}
	}
	if status != "blocked" {
		p.grokScanned = false
	}
	if status == "blocked" || !(s.d.Screen.AwaitsInput(kind, read.Text) || s.styledAwaitsInput(ctx, client, kind, *run.PaneID, read.Text)) {
		p.quiet = 0
		return stepContinue
	}
	p.quiet++
	said := p.last != [3]string{}
	if p.quiet < IdleThreshold(said, status) {
		return stepContinue
	}
	done, err := s.fallbackUnderLock(ctx, p)
	switch {
	case ctx.Err() != nil:
		return stepCancelled
	case err != nil:
		slog.Debug("idle-prompt fallback failed; keeping the poller", "turn", p.turn, "error", err)
		p.quiet = 0
	case done:
		slog.Info("pane idle at an empty prompt; completed via fallback", "turn", p.turn)
		return stepDone
	default:
		slog.Debug("idle-prompt fallback left the turn in flight", "turn", p.turn)
		p.quiet = 0
	}
	return stepContinue
}

func (s *Service) trackOutage(ctx context.Context, p *poll, retry classify.UpstreamRetry, retrying bool) {
	sustained := retrying && retry.Sustained()
	switch {
	case sustained && !p.outage:
		p.outage = true
		slog.Warn("upstream API outage: the CLI keeps retrying a 5xx mid-turn", "bot", p.bot, "kind", p.bot_.Kind, "run", p.run, "turn", p.turn, "status", retry.Status, "attempt", retry.Attempt, "max", retry.Max, "row", retry.Row)
		s.d.Effects.UpstreamOutage(ctx, *p.bot_, p.run, p.turn, retry)
	case !sustained && p.outage:
		p.outage = false
		slog.Info("upstream API outage cleared: the retry row is gone", "bot", p.bot, "run", p.run, "turn", p.turn)
		s.d.Effects.UpstreamOutageCleared(ctx, *p.bot_, p.run, p.turn)
	}
}

func (s *Service) styledAwaitsInput(ctx context.Context, client Pane, kind, pane, plain string) bool {
	if !s.d.Screen.NeedsStyledRead(kind, plain) {
		return false
	}
	read, err := client.ReadStyled(ctx, pane, ports.PaneReadRecentUnwrapped, 160)
	return err == nil && read.Format == "ansi" && s.d.Screen.AwaitsInput(kind, read.Text)
}

func (s *Service) captureUnderLock(ctx context.Context, p *poll) bool {
	guard, err := s.d.Locks.LockBot(ctx, p.bot)
	if err != nil {
		return false
	}
	defer guard.Unlock()
	if err := s.d.Effects.CaptureUsageNotices(ctx, p.bot, p.run); err != nil {
		slog.Debug("grok limit screen capture failed; keeping the poller", "turn", p.turn, "error", err)
		return false
	}
	return true
}

func (s *Service) fallbackUnderLock(ctx context.Context, p *poll) (bool, error) {
	guard, err := s.d.Locks.LockBot(ctx, p.bot)
	if err != nil {
		return false, err
	}
	defer guard.Unlock()
	turn := p.turn
	return s.d.Fallback.TryFallback(ctx, p.run, &turn)
}
