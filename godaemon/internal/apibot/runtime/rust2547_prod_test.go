package runtime

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const prodTextReply47 = `{"id":"fake-text","model":"claude-opus-5-5","content":[{"type":"text","text":"fixture"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"speed":"standard"}}`

type prod47 struct {
	*rig16
	http *portstest.FakeAPIHTTP
	pr   *prompter16
}

func newProd47(t *testing.T) *prod47 {
	t.Helper()
	g := newRig16(t, seedNoAPI16)
	g.promptSeed()
	g.exec("UPDATE bots SET model='claude-opus-5-5' WHERE id='api'")
	fake := &portstest.FakeAPIHTTP{Handle: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(prodTextReply47))}, nil
	}}
	out := &prod47{rig16: g, http: fake}
	out.wire()
	return out
}

func (g *prod47) wire() {
	g.t.Helper()
	prod, err := NewProduction(ProductionDeps{Runtime: g.rt, Store: g.store, Clock: portstest.NewFakeClock(1_700_000_000_000), HTTP: g.http,
		Events: &eventLog{}, Sink: portstest.NewFakeEventSink(nil), Env: &fakeEnv{limits: testLimits(), key: runner.FixedKey("synthetic-first")}})
	if err != nil {
		g.t.Fatal(err)
	}
	g.pr = g.prompterOn(prod)
}

func (g *prod47) completed(turn string) {
	g.t.Helper()
	waitFor(g.t, "the turn to complete", func() bool { return g.text("SELECT status FROM turns WHERE id=?", turn) == "completed" })
	waitFor(g.t, "the owner to exit", func() bool {
		return !g.rt.Live(context.Background(), FullKey{BotID: "api", RunID: "run", TurnID: turn}) && !g.rt.RegistryActive("run")
	})
	waitFor(g.t, "the run to be handed over", func() bool {
		prior, err := g.rt.PriorFor(FullKey{BotID: "api", RunID: "run", TurnID: "next"})
		return err == nil && prior != nil && prior.Key.TurnID == turn
	})
}

func TestProductionNativePromptDispatchesOnceAndCompletesTheTurn(t *testing.T) {
	t.Parallel()
	g := newProd47(t)
	out, err := g.pr.send("api", "fixture prompt", "crid-1")
	if err != nil || out.Delivery != "ok" || out.SendNow != nil {
		t.Fatal(out, err)
	}
	g.completed(out.TurnID)
	if got := g.text("SELECT run_id||'|'||delivery||'|'||delivery_verified||'|'||origin||'|'||prompt_text||'|'||cache_ttl_secs FROM turns WHERE id=?", out.TurnID); got != "run|ok|1|web|fixture prompt|300" {
		t.Fatal(got)
	}
	if got := g.text("SELECT content||'|'||source FROM messages WHERE id=?", out.MessageID); got != "fixture prompt|web" {
		t.Fatal(got)
	}
	seen := g.http.Seen()
	if len(seen) != 1 || seen[0].Header.Get("x-api-key") != "synthetic-first" || g.pr.published.Load() != 1 {
		t.Fatal("one request with the key from the production key source", len(seen), g.pr.published.Load())
	}
}

func TestProductionNativePendingLostAckDoesNotDispatchOnRetry(t *testing.T) {
	t.Parallel()
	g := newProd47(t)
	g.pr.lostAck.Store("crid", true)
	_, first := g.pr.send("api", "fixture", "crid")
	_, retry := g.pr.send("api", "fixture", "crid")
	if promptRefusal(first) != "api_spawn_failed" || promptRefusal(retry) != "api_spawn_failed" {
		t.Fatal(first, retry)
	}
	if g.count("SELECT count(*) FROM turns WHERE client_request_id='crid'") != 1 || g.text("SELECT status||'|'||delivery FROM turns WHERE client_request_id='crid'") != "failed|failed" {
		t.Fatal("the real commit leaves exactly one refused turn")
	}
	if len(g.http.Seen()) != 0 || g.rt.ControlCount() != 0 {
		t.Fatal("nothing is dispatched")
	}
}

func TestProductionNativeCompletedCridReadbackAfterReceiptRemovalDoesNotDispatch(t *testing.T) {
	t.Parallel()
	g := newProd47(t)
	first, err := g.pr.send("api", "fixture", "crid")
	if err != nil {
		t.Fatal(err)
	}
	g.completed(first.TurnID)
	g.exec("DELETE FROM api_bot_join_receipts WHERE turn_id=?", first.TurnID)
	retry, err := g.pr.send("api", "fixture", "crid")
	if err != nil || retry.TurnID != first.TurnID || retry.MessageID != first.MessageID {
		t.Fatal(retry, err)
	}
	_, mismatch := g.pr.send("api", "different", "crid")
	conv := g.text("SELECT conversation_id FROM turns WHERE id=?", first.TurnID)
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('duplicate',?,?,'user','fixture','web',?)", conv, first.TurnID, db.Now())
	_, duplicate := g.pr.send("api", "fixture", "crid")
	g.exec("DELETE FROM messages WHERE id IN ('duplicate',?)", first.MessageID)
	_, missing := g.pr.send("api", "fixture", "crid")
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,prompt_text,created_at) VALUES('failed-turn',?,'run','web','failed','ok','failed-crid','fixture',?)", conv, db.Now())
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('failed-message',?,'failed-turn','user','fixture','web',?)", conv, db.Now())
	_, failed := g.pr.send("api", "fixture", "failed-crid")
	if !isPromptUnconfirmed(mismatch) || !isPromptUnconfirmed(duplicate) || !isPromptUnconfirmed(missing) || !isPromptUnconfirmed(failed) {
		t.Fatal(mismatch, duplicate, missing, failed)
	}
	if len(g.http.Seen()) != 1 {
		t.Fatal("a replayed request id never dispatches again", len(g.http.Seen()))
	}
}

func TestProductionNativeMaintenanceAndDeliveryAcceptanceAreSerialized(t *testing.T) {
	t.Parallel()
	g := newProd47(t)
	g.pr.window.held.Store(true)
	_, blocked := g.pr.send("api", "fixture", "first-crid")
	g.pr.window.held.Store(false)
	reached, release := make(chan struct{}), make(chan struct{})
	var turn string
	g.arm("api_native_prompt_after_pending_commit", "crid", func() {
		turn = g.text("SELECT id FROM turns WHERE client_request_id='crid'")
		g.arm("api_native_after_delivery_commit", turn, func() {
			close(reached)
			<-release
		})
	})
	result := make(chan error, 1)
	go func() {
		_, err := g.pr.send("api", "fixture", "crid")
		result <- err
	}()
	await16(t, reached, "the delivery commit")
	if len(g.http.Seen()) != 0 {
		t.Fatal("no request before the delivery is accepted")
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	g.completed(turn)
	if promptRefusal(blocked) != "api_bot_maintenance" || len(g.http.Seen()) != 1 || g.count("SELECT count(*) FROM turns WHERE client_request_id='first-crid'") != 0 {
		t.Fatal(blocked, len(g.http.Seen()))
	}
}

func TestProductionNativePromptCacheTTLReachesTheProviderRequest(t *testing.T) {
	t.Parallel()
	g := newProd47(t)
	long, err := g.pr.Prompt(context.Background(), "api", "fixture", "long", 3600, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	g.completed(long.TurnID)
	short, err := g.pr.send("api", "fixture", "short")
	if err != nil {
		t.Fatal(err)
	}
	g.completed(short.TurnID)
	seen := g.http.Seen()
	if len(seen) != 2 || !strings.Contains(string(seen[0].Body), `"ttl":"1h"`) || strings.Contains(string(seen[1].Body), `"ttl":"1h"`) {
		t.Fatal("only a 3600 s turn asks for the one-hour cache")
	}
}

func TestTheNextPromptIsSentOnlyAfterTheCompletedTurnHandsTheRunOver(t *testing.T) {
	t.Parallel()
	g := newProd47(t)
	g.arm("api_same_run_owner_before_exit", "run", func() { time.Sleep(300 * time.Millisecond) })
	first, err := g.pr.send("api", "fixture", "first")
	if err != nil {
		t.Fatal(err)
	}
	g.completed(first.TurnID)
	second, err := g.pr.send("api", "fixture", "second")
	if err != nil {
		t.Fatal("a prompt sent once the run is handed over must be admitted:", err)
	}
	g.completed(second.TurnID)
	if len(g.http.Seen()) != 2 {
		t.Fatal("both prompts reach the provider", len(g.http.Seen()))
	}
}

func isPromptUnconfirmed(err error) bool {
	pe, ok := err.(*PromptError)
	return ok && pe.Kind == PromptUnconfirmed
}
