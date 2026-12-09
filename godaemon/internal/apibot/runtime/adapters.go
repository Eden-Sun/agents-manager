package runtime

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type MessageEmitter interface {
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
}

type Events struct {
	Messages MessageEmitter
	Turns    ports.TurnEvents
	Sink     ports.EventSink
}

var _ runner.Events = Events{}

func (e Events) EmitMessageAdded(ctx context.Context, bot string, m db.Message) {
	e.Messages.EmitMessageAdded(ctx, bot, m)
}

func (e Events) EmitTurn(ctx context.Context, turnID string) {
	if err := e.Turns.TurnChanged(ctx, turnID); err != nil {
		slog.Warn("turn event not emitted", "turn", turnID, "error_code", "api_turn_event")
	}
}

func (e Events) BotStatusChanged(ctx context.Context, bot string) error {
	return e.Sink.BotStatusChanged(ctx, bot)
}

func (e Events) String() string { return "Events(<ports>)" }

func (e Events) GoString() string { return "runtime.Events(<ports>)" }

func (e Events) LogValue() slog.Value { return slog.StringValue("Events(<ports>)") }

type SweeperEnv struct {
	Runtime     *Runtime
	TurnTimeout func(ctx context.Context) uint64
}

var _ runner.SweeperEnv = SweeperEnv{}

func (s SweeperEnv) ShuttingDown() bool { return s.Runtime.ShuttingDown() }

func (s SweeperEnv) HasLiveTurn(bot string) bool { return s.Runtime.HasLiveTurn(bot) }

func (s SweeperEnv) RemoveSessionCursor(bot, session string) {
	s.Runtime.RemoveSessionCursor(bot, session)
}

func (s SweeperEnv) TurnTimeoutSecs(ctx context.Context) uint64 { return s.TurnTimeout(ctx) }

func (s SweeperEnv) StartupGateReady() bool { return s.Runtime.Ready() }

func (s SweeperEnv) ExplicitRetireQuarantined(bot string) bool {
	return s.Runtime.ExplicitRetireQuarantined(bot)
}

func (s SweeperEnv) String() string { return "SweeperEnv(<runtime>)" }

func (s SweeperEnv) GoString() string { return "runtime.SweeperEnv(<runtime>)" }

func (s SweeperEnv) LogValue() slog.Value { return slog.StringValue("SweeperEnv(<runtime>)") }

type ConfigKeySource struct {
	Valid   func(ctx context.Context) bool
	KeyFile func(ctx context.Context) string
	Read    func(ctx context.Context, path string) (string, error)
}

var _ runner.KeySource = ConfigKeySource{}

func (k ConfigKeySource) Snapshot(ctx context.Context) (*runner.Secret, error) {
	if k.Valid == nil || k.KeyFile == nil || k.Read == nil || !k.Valid(ctx) {
		return nil, errKeyUnavailable
	}
	key, err := k.Read(ctx, k.KeyFile(ctx))
	if err != nil {
		return nil, errKeyUnavailable
	}
	return runner.NewSecret(key), nil
}

func (k ConfigKeySource) String() string { return "ConfigKeySource(<redacted>)" }

func (k ConfigKeySource) GoString() string { return "runtime.ConfigKeySource(<redacted>)" }

func (k ConfigKeySource) LogValue() slog.Value {
	return slog.StringValue("ConfigKeySource(<redacted>)")
}

type keyError struct{}

func (keyError) Error() string { return "api_bot_key_unavailable" }

var errKeyUnavailable error = keyError{}

type BeginStopFunc func(ctx context.Context, key stop.APIRunKey, mode stop.APIBeginStopMode, shutdown <-chan struct{}) (stop.APIBeginStopResult, error)

type APIBots struct {
	Runtime *Runtime
	BeginTx BeginStopFunc
	Recover func(ctx context.Context, run ports.RunID) error
}

var _ stop.APIBots = APIBots{}

func (a APIBots) RecoveryReady() bool { return a.Runtime.Ready() }

func (a APIBots) BeginStop(ctx context.Context, key stop.APIRunKey, mode stop.APIBeginStopMode) (stop.APIBeginStopResult, error) {
	rk := RunKey{BotID: key.BotID, RunID: key.RunID}
	r := a.Runtime
	if r.ShuttingDown() {
		return stop.APIBeginStopResult{}, stop.APIBusy
	}
	merged, cancel := r.withShutdown(ctx)
	defer cancel()
	release, err := r.bothGates(merged, rk)
	if err != nil {
		return stop.APIBeginStopResult{}, stop.APIBusy
	}
	defer release()
	if r.ShuttingDown() {
		return stop.APIBeginStopResult{}, stop.APIBusy
	}
	return a.BeginTx(ctx, key, mode, r.shutdown.Done())
}

func (a APIBots) StopProof(ctx context.Context, key stop.APIRunKey) (stop.APIRunKey, error) {
	if _, err := a.Runtime.StopProof(ctx, RunKey{BotID: key.BotID, RunID: key.RunID}); err != nil {
		return stop.APIRunKey{}, err
	}
	return key, nil
}

func (a APIBots) CancelAndJoin(ctx context.Context, key stop.APITurnKey) error {
	_, err := a.Runtime.CancelAndJoin(ctx, FullKey{BotID: key.BotID, RunID: key.RunID, TurnID: key.TurnID})
	return err
}

func (a APIBots) InterruptTurn(ctx context.Context, key stop.APITurnKey) (bool, error) {
	c, err := a.Runtime.InterruptTurn(ctx, FullKey{BotID: key.BotID, RunID: key.RunID, TurnID: key.TurnID})
	return c == CompletionCompleted, err
}

func (a APIBots) RecoverUnknown(ctx context.Context, run ports.RunID) error {
	if a.Recover == nil {
		return stop.APIUpstream
	}
	return a.Recover(ctx, run)
}
