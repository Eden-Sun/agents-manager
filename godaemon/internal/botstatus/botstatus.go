package botstatus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

const Kind = "bot_status"

type Reader interface {
	Read(fn func(q db.CoreConn) error) error
}

type LimitHits interface {
	TryLimitHitForBot(ctx context.Context, bot db.Bot) (*quota.LimitHit, error)
}

type SendNowFlags interface {
	SendNowFlags(ctx context.Context) (codexInstantInterrupt, agySendNowSteer bool)
}

type Emitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type Deps struct {
	Store      Reader
	Counts     *lcaux.BackgroundCounts
	Overlay    lcaux.RunOverlayProvider
	CacheClock *cacheclock.Clock
	Clock      ports.Clock
	Flags      SendNowFlags
	LimitHits  LimitHits
	Hosts      ports.HostRuntime
	Events     Emitter
	Turbo      TurboView
	VoiceCall  VoiceCallView
}

type TurboView func(ctx context.Context, bot db.Bot, run *db.Run) (effectiveModel, state any)

type VoiceCallView func(ctx context.Context, bot db.Bot, host string) (call any, known bool)

type Projector struct {
	d Deps
}

func New(d Deps) *Projector {
	return &Projector{d: d}
}

var (
	ErrBotUnreadable       = errors.New("bot_status not emitted: bot unreadable")
	ErrActiveRunUnreadable = errors.New("bot_status not emitted: active run unreadable")
	ErrBotHostUnreadable   = errors.New("bot_status not emitted: bot host unreadable")
)

type rows struct {
	bot       *db.Bot
	run       *db.Run
	host      string
	last      *cacheclock.LastTurn
	mode      string
	modeKnown bool
}

func (p *Projector) load(ctx context.Context, botID string) (rows, error) {
	var r rows
	var failed error
	err := p.d.Store.Read(func(q db.CoreConn) error {
		bot, err := db.Fetch[db.Bot](ctx, q, botID)
		if err != nil {
			failed = fmt.Errorf("%w: %w", ErrBotUnreadable, err)
			return nil
		}
		if bot == nil {
			return nil
		}
		r.bot = bot
		if r.run, err = db.ActiveRun(ctx, q, botID); err != nil {
			failed = fmt.Errorf("%w: %w", ErrActiveRunUnreadable, err)
			return nil
		}
		if r.host, err = db.BotHost(ctx, q, botID); err != nil {
			failed = fmt.Errorf("%w: %w", ErrBotHostUnreadable, err)
			return nil
		}
		if runtimepolicy.MayKeepWarmRounds("", bot) {
			project, err := db.ProjectByID(ctx, q, bot.ProjectID)
			if err != nil {
				slog.Warn("cannot read the project; keep-warm rounds are null", "bot_id", botID, "error", err)
			} else if project != nil {
				r.mode, r.modeKnown = project.Mode, true
			}
		}
		if last, err := cacheclock.LastTurnForBot(ctx, q, botID); err == nil {
			r.last = last
		}
		return nil
	})
	if err != nil {
		return rows{}, fmt.Errorf("%w: %w", ErrBotUnreadable, err)
	}
	return r, failed
}

func (p *Projector) Payload(ctx context.Context, botID ports.BotID) (map[string]any, bool, error) {
	r, err := p.load(ctx, botID)
	if err != nil || r.bot == nil {
		return nil, false, err
	}
	bot := *r.bot
	out := map[string]any{
		"bot_id":        bot.ID,
		"limit_hit":     LimitHitJSON(ctx, p.d.LimitHits, bot),
		"run":           p.runJSON(ctx, bot, r),
		"host":          r.host,
		"herdr_session": optional(bot.HerdrSession),
		"connected":     p.connected(ctx, bot, r.host),
	}
	out["keep_warm_rounds_max"], out["keep_warm_rounds_left"] = nil, nil
	if r.modeKnown {
		if err := p.d.Store.Read(func(q db.CoreConn) error {
			rounds, err := KeepWarmRoundsFields(ctx, q, r.mode, bot, out["run"], r.last, p.d.Clock.Now())
			for k, v := range rounds {
				out[k] = v
			}
			return err
		}); err != nil {
			slog.Warn("cannot count keep-warm rounds; the fields are null", "bot_id", bot.ID, "error", err)
		}
	}
	if p.d.Turbo != nil {
		out["effective_model"], out["turbo"] = p.d.Turbo(ctx, bot, r.run)
	}
	if p.d.VoiceCall != nil {
		if call, known := p.d.VoiceCall(ctx, bot, r.host); known {
			out["voice_call"] = call
		}
	}
	return out, true, nil
}

func (p *Projector) runJSON(ctx context.Context, bot db.Bot, r rows) any {
	return RunValue(ctx, p.d, bot, r.run, r.last)
}

func RunValue(ctx context.Context, d Deps, bot db.Bot, run *db.Run, last *cacheclock.LastTurn) any {
	if run == nil {
		return nil
	}
	out, err := lcaux.RunJSON(d.Counts, d.Clock, d.Overlay, run, &run.ID)
	if err != nil || out == nil {
		return nil
	}
	if d.CacheClock != nil {
		d.CacheClock.Annotate(out, bot.Kind, last, d.Clock.Now())
	}
	codexOn, agyOn := false, false
	if d.Flags != nil {
		codexOn, agyOn = d.Flags.SendNowFlags(ctx)
	}
	out["send_now_supported"] = SendNowSupported(bot.Kind, *run, codexOn, agyOn)
	return out
}

func SendNowSupported(kind string, run db.Run, codexOn, agyOn bool) bool {
	var running *string
	if v, ok := codexupdate.RunningVersionOr(run.ID, run.CliVersion); ok {
		running = &v
	}
	_, refusal := queue.GateForRun(kind, run, running, codexOn, agyOn)
	return refusal == queue.Allowed
}

func LimitHitJSON(ctx context.Context, hits LimitHits, bot db.Bot) any {
	if bot.ParentBotID != nil {
		return nil
	}
	hit, err := hits.TryLimitHitForBot(ctx, bot)
	if err != nil {
		slog.Debug("cannot tell whether this bot has hit its limit; limit_hit is null", "bot", bot.ID, "error", err)
		return nil
	}
	return LimitHitValue(bot, hit)
}

func LimitHitValue(bot db.Bot, hit *quota.LimitHit) any {
	if hit == nil || bot.ParentBotID != nil {
		return nil
	}
	return map[string]any{"until": optional(hit.Until), "message": hit.Message, "bucket": optional(hit.Bucket)}
}

func (p *Projector) connected(ctx context.Context, bot db.Bot, host string) bool {
	return Connected(ctx, p.d.Hosts, bot, host)
}

func Connected(ctx context.Context, hosts ports.HostRuntime, bot db.Bot, host string) bool {
	if hosts == nil {
		return false
	}
	session, err := hosts.SessionForBot(ctx, bot.ID, host)
	if err != nil || session == nil {
		return false
	}
	return ConnectedIn(ctx, hosts, *session, host)
}

func ConnectedIn(ctx context.Context, hosts ports.HostRuntime, session ports.SessionID, host string) bool {
	fence, err := hosts.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return false
	}
	ok, err := hosts.IsConnected(ctx, *fence, session)
	return err == nil && ok
}

func (p *Projector) Emit(ctx context.Context, botID ports.BotID) error {
	payload, found, err := p.Payload(ctx, botID)
	if err != nil {
		slog.Warn(warning(err), "bot_id", botID, "error", err)
		return nil
	}
	if !found {
		return nil
	}
	return p.d.Events.Emit(ctx, Kind, payload)
}

func warning(err error) string {
	for _, known := range []error{ErrBotUnreadable, ErrActiveRunUnreadable, ErrBotHostUnreadable} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return ErrBotUnreadable.Error()
}

func optional(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
