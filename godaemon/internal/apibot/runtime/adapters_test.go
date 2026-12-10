package runtime

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) add(s string) {
	r.mu.Lock()
	r.events = append(r.events, s)
	r.mu.Unlock()
}

func (r *recorder) EmitMessageAdded(_ context.Context, bot ports.BotID, m db.Message) {
	r.add("message:" + bot + ":" + m.ID)
}

type turnRecorder struct {
	*recorder
	err error
}

func (turnRecorder) PortMode() ports.Mode                           { return ports.ModeLive }
func (turnRecorder) Publish(context.Context, ports.TurnEvent) error { return nil }
func (t turnRecorder) TurnChanged(_ context.Context, turn ports.TurnID) error {
	t.add("turn:" + turn)
	return t.err
}

type statusRecorder struct {
	ports.EventSink
	*recorder
}

func (s statusRecorder) BotStatusChanged(_ context.Context, bot ports.BotID) error {
	s.add("status:" + bot)
	return nil
}

func TestEventsForwardsToTheThreePorts(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	e := Events{Messages: rec, Turns: turnRecorder{recorder: rec}, Sink: statusRecorder{recorder: rec}}
	e.EmitMessageAdded(context.Background(), "b", db.Message{ID: "m"})
	e.EmitTurn(context.Background(), "t")
	if err := e.BotStatusChanged(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	want := []string{"message:b:m", "turn:t", "status:b"}
	for i, w := range want {
		if rec.events[i] != w {
			t.Fatalf("%v", rec.events)
		}
	}
	failing := Events{Turns: turnRecorder{recorder: rec, err: errors.New("down")}}
	failing.EmitTurn(context.Background(), "t2")
}

func TestSweeperEnvReadsTheRuntime(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	env := SweeperEnv{Runtime: g.rt, TurnTimeout: func(context.Context) uint64 { return 1800 }}
	if env.ShuttingDown() || !env.StartupGateReady() || env.HasLiveTurn("b") || env.ExplicitRetireQuarantined("b") || env.TurnTimeoutSecs(context.Background()) != 1800 {
		t.Fatal("idle runtime")
	}
	g.rt.PutSessionCursor(cursorOf())
	env.RemoveSessionCursor("b", "s")
	if _, ok := g.rt.SessionCursorOf("b"); ok {
		t.Fatal("remove")
	}
	g.shutdown()
	if !env.ShuttingDown() {
		t.Fatal("shutdown")
	}
}

func TestConfigKeySourceNeverExposesWhyItFailed(t *testing.T) {
	t.Parallel()
	read := func(_ context.Context, path string) (string, error) {
		if path != "/key" {
			return "", errors.New("open /secret/path: denied SENTINEL")
		}
		return "sk-key", nil
	}
	ok := ConfigKeySource{Valid: func(context.Context) bool { return true }, KeyFile: func(context.Context) string { return "/key" }, Read: read}
	secret, err := ok.Snapshot(context.Background())
	if err != nil || secret.IsEmpty() {
		t.Fatalf("%v", err)
	}
	for name, src := range map[string]ConfigKeySource{
		"invalid config": {Valid: func(context.Context) bool { return false }, KeyFile: ok.KeyFile, Read: read},
		"unreadable":     {Valid: ok.Valid, KeyFile: func(context.Context) string { return "/nope" }, Read: read},
		"unwired":        {},
	} {
		_, err := src.Snapshot(context.Background())
		if err == nil || err.Error() != "api_bot_key_unavailable" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAPIBotsBeginStopRunsUnderBothGatesAndRefusesDuringShutdown(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	var held bool
	bots := APIBots{Runtime: g.rt, BeginTx: func(ctx context.Context, key stop.APIRunKey, mode stop.APIBeginStopMode, shutdown <-chan struct{}) (stop.APIBeginStopResult, error) {
		cctx, cancel := context.WithTimeout(ctx, 20*1e6)
		defer cancel()
		_, err := g.rt.AdmissionGate(cctx, RunKey{key.BotID, key.RunID})
		held = err != nil
		return stop.APIBeginStopResult{Applied: true}, nil
	}}
	res, err := bots.BeginStop(context.Background(), stop.APIRunKey{BotID: "b", RunID: "r"}, stop.APIBeginStopMode{})
	if err != nil || !res.Applied || !held {
		t.Fatalf("%v %v held=%v", res, err, held)
	}
	g.shutdown()
	if _, err := bots.BeginStop(context.Background(), stop.APIRunKey{BotID: "b", RunID: "r"}, stop.APIBeginStopMode{}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("%v", err)
	}
	if bots.RecoveryReady() != true {
		t.Fatal("ready")
	}
	if err := bots.RecoverUnknown(context.Background(), "r"); !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("%v", err)
	}
}

func TestAPIBotsStopProofAndCancelMapToTheRuntime(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	bots := APIBots{Runtime: g.rt}
	if _, err := bots.StopProof(context.Background(), stop.APIRunKey{BotID: "b", RunID: "r"}); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatalf("%v", err)
	}
	if err := bots.CancelAndJoin(context.Background(), stop.APITurnKey{BotID: "b", RunID: "r", TurnID: "t"}); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatalf("%v", err)
	}
	if _, err := bots.InterruptTurn(context.Background(), stop.APITurnKey{BotID: "b", RunID: "r", TurnID: "t"}); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatalf("%v", err)
	}
}
