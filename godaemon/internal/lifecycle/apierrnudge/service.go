package apierrnudge

import (
	"context"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"
	"time"
)

type ArmFacts struct {
	BotKind   string
	BotName   string
	TurnError *string
	TurnID    string
	CRID      *string
}

type Deps struct {
	State        *State
	Lifetime     context.Context
	Sleep        func(ctx context.Context, d time.Duration) bool
	Now          func() time.Time
	LockBot      func(ctx context.Context, bot string) (unlock func(), err error)
	Capture      func(ctx context.Context, bot, run string) (bool, error)
	ArmFacts     func(ctx context.Context, bot, run string) (*ArmFacts, error)
	VerdictInput func(ctx context.Context, bot string, a Armed) (VerdictInput, error)
	QueueNudge   func(ctx context.Context, bot, text, crid string) (turn string, err error)
	FlushQueue   func(bot string)
	Go           func(fn func())
}

type Service struct{ d Deps }

func NewService(d Deps) *Service { return &Service{d: d} }

func (s *Service) background(ctx context.Context) context.Context {
	if s.d.Lifetime != nil {
		return s.d.Lifetime
	}
	return ctx
}

func (s *Service) AfterStopFailure(ctx context.Context, bot, run string) {
	s.d.State.MarkPending(bot, run)
	if s.d.Go == nil {
		return
	}
	ctx = s.background(ctx)
	s.d.Go(func() { s.CaptureAfterStopFailure(ctx, bot, run, CaptureDelays[:]) })
}

func (s *Service) CaptureAfterStopFailure(ctx context.Context, bot, run string, delays []time.Duration) bool {
	for _, delay := range delays {
		if !s.d.Sleep(ctx, delay) {
			return false
		}
		done, captured := s.captureOnce(ctx, bot, run)
		if done {
			return captured
		}
	}
	s.d.State.ClearPending(bot, run)
	slog.Info("StopFailure left no API error line on screen; no continue nudge", "bot", bot, "run", run)
	return false
}

func (s *Service) captureOnce(ctx context.Context, bot, run string) (done, captured bool) {
	unlock, err := s.d.LockBot(ctx, bot)
	if err != nil {
		return true, false
	}
	defer unlock()
	if !s.d.State.StillPending(bot, run) {
		return true, false
	}
	ok, err := s.d.Capture(ctx, bot, run)
	if err != nil {
		slog.Debug("turn error capture after StopFailure failed", "bot", bot, "run", run, "error", err)
		return false, false
	}
	if !ok {
		return false, false
	}
	s.d.State.ClearPending(bot, run)
	s.Arm(ctx, bot, run)
	return true, true
}

func (s *Service) Arm(ctx context.Context, bot, run string) {
	f, err := s.d.ArmFacts(ctx, bot, run)
	if err != nil || f == nil || kinds.Harness(f.BotKind) != "claude" || f.TurnError == nil || !IsTransient(*f.TurnError) || f.TurnID == "" {
		return
	}
	switch s.d.State.Arm(bot, run, f.TurnID, f.CRID, *f.TurnError, s.d.Now()) {
	case ArmSkipped:
	case ArmSelfCut:
		slog.Info("the nudge itself was cut short by an API error; not nudging again", "bot", f.BotName, "run", run, "turn", f.TurnID)
	case ArmArmed:
		slog.Info("transient API error; a continue nudge follows if the bot sits idle", "bot", f.BotName, "run", run, "turn", f.TurnID, "error", *f.TurnError)
		s.schedule(ctx, bot, f.TurnID)
	}
}

func (s *Service) schedule(ctx context.Context, bot, turn string) {
	if s.d.Go == nil {
		return
	}
	ctx = s.background(ctx)
	s.d.Go(func() {
		if !s.d.Sleep(ctx, Wait) {
			return
		}
		unlock, err := s.d.LockBot(ctx, bot)
		if err != nil {
			return
		}
		defer unlock()
		if s.d.State.StillArmed(bot, turn) {
			s.Check(ctx, bot)
		}
	})
}

func (s *Service) Cancel(bot string) { s.d.State.Cancel(bot) }

func (s *Service) RetainBots(live []string) { s.d.State.RetainBots(live) }

func (s *Service) Check(ctx context.Context, bot string) bool {
	a, ok := s.d.State.Take(bot)
	if !ok {
		return false
	}
	in, err := s.d.VerdictInput(ctx, bot, a)
	if err != nil {
		slog.Info("api error nudge cancelled", "bot", bot, "run", a.RunID, "why", "db error")
		return false
	}
	if err := Verdict(a, in); err != nil {
		slog.Info("api error nudge cancelled", "bot", bot, "run", a.RunID, "why", err.Error())
		return false
	}
	turn, err := s.d.QueueNudge(ctx, bot, NudgeText(a.Reason), CRIDPrefix+a.TurnID)
	if err != nil {
		slog.Info("api error nudge not queued", "bot", bot, "run", a.RunID, "error", err)
		return false
	}
	slog.Info("queued a continue nudge after a transient API error", "bot", bot, "run", a.RunID, "turn", turn)
	s.d.FlushQueue(bot)
	return true
}
