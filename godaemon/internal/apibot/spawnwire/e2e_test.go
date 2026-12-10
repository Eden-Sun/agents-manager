package spawnwire

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
)

func TestSpawnPortsSQLMatchesTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../../daemon/src/api_bot/runtime.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for name, query := range map[string]string{
		"sqlPrompt": sqlPrompt, "sqlCacheTTL": sqlCacheTTL, "sqlQueueClass": sqlQueueClass, "sqlScheduled": sqlScheduled, "sqlAttachments": sqlAttachments,
		"sqlSameConversation": sqlSameConversation, "sqlSessionExists": sqlSessionExists, "sqlSessionOwner": sqlSessionOwner,
		"sqlAdmitDelivery": sqlAdmitDelivery, "sqlAdmitReadback": sqlAdmitReadback, "sqlFailPending": sqlFailPending,
	} {
		for _, part := range strings.Split(query, kinds.APISQLList) {
			if !strings.Contains(src, part) {
				t.Errorf("runtime.rs drifted: %s", name)
			}
		}
	}
	if !strings.Contains(src, "api_kinds_sql!()") {
		t.Error("runtime.rs no longer splices the API kinds")
	}
}

func isUnconfirmed(err error) bool {
	var ae *prompt.APIPromptError
	return errors.As(err, &ae) && ae.Kind == prompt.APIPromptUnconfirmed
}

func TestNativePromptDispatchesOnceAndCompletesTheTurn(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	run := g.startBot("api")
	out, err := g.prompt("api", "fixture prompt", "crid-1")
	if err != nil || out.Delivery != "ok" || out.SendNow != nil {
		t.Fatal(out, err)
	}
	g.waitFor("the turn to complete", func() bool { return g.turnStatus(out.TurnID) == "completed" })
	if g.calls.Load() != 1 || g.published.Load() != 1 {
		t.Fatal(g.calls.Load(), g.published.Load())
	}
	if got := g.text("SELECT run_id||'|'||delivery||'|'||delivery_verified||'|'||origin||'|'||prompt_text||'|'||cache_ttl_secs FROM turns WHERE id=?", out.TurnID); got != run+"|ok|1|web|fixture prompt|300" {
		t.Fatal(got)
	}
	if got := g.text("SELECT content||'|'||source FROM messages WHERE id=?", out.MessageID); got != "fixture prompt|web" {
		t.Fatal(got)
	}
	seen := g.http.Seen()
	if len(seen) != 1 || seen[0].Header.Get("x-api-key") != "synthetic-first" || !strings.Contains(string(seen[0].Body), "fixture system") {
		t.Fatal("the request carries the configured key and the system text")
	}
}

func TestNativePendingRealCommitSyntheticLostAckDoesNotDispatchOnRetry(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.startBot("api")
	g.pending.Store("crid", true)
	_, first := g.prompt("api", "fixture", "crid")
	_, retry := g.prompt("api", "fixture", "crid")
	if !isUnconfirmed(first) || !isUnconfirmed(retry) {
		t.Fatal(first, retry)
	}
	if g.count("SELECT count(*) FROM turns WHERE client_request_id='crid'") != 1 || g.text("SELECT delivery FROM turns WHERE client_request_id='crid'") != "pending" {
		t.Fatal("the real commit leaves exactly one pending turn")
	}
	if g.calls.Load() != 0 || g.rt.ControlCount() != 0 {
		t.Fatal("nothing is dispatched")
	}
}

func TestNativeDeliveryRealCommitSyntheticLostAckNeverReleasesRunner(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	run := g.startBot("api")
	reached, release := g.hold("api_native_prompt_after_pending_commit", "crid")
	first := make(chan error, 1)
	go func() {
		_, err := g.prompt("api", "fixture", "crid")
		first <- err
	}()
	g.await(reached, "the pending commit")
	turn := g.text("SELECT id FROM turns WHERE client_request_id='crid'")
	g.delivery.Store(turn, true)
	release()
	var firstErr error
	select {
	case firstErr = <-first:
	case <-g.t.Context().Done():
	}
	_, retry := g.prompt("api", "fixture", "crid")
	if !isUnconfirmed(firstErr) || !isUnconfirmed(retry) {
		t.Fatal(firstErr, retry)
	}
	if g.text("SELECT delivery FROM turns WHERE id=?", turn) != "ok" {
		t.Fatal("the real CAS committed before its synthetic lost acknowledgement")
	}
	if _, armed := g.delivery.Load(turn); armed {
		t.Fatal("the fault was consumed")
	}
	key := runtime.FullKey{BotID: "api", RunID: run, TurnID: turn}
	g.waitFor("the unreleased runner and owner to exit", func() bool { return !g.rt.RegistryActive(run) && !g.rt.Live(context.Background(), key) })
	if g.calls.Load() != 0 || g.tools.calls.Load() != 0 {
		t.Fatal("the runner was never released")
	}
}

func TestNativeCompletedCridReadbackAfterReceiptRemovalDoesNotDispatch(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	run := g.startBot("api")
	first, err := g.prompt("api", "fixture", "crid")
	if err != nil {
		t.Fatal(err)
	}
	key := runtime.FullKey{BotID: "api", RunID: run, TurnID: first.TurnID}
	g.waitFor("the turn to complete", func() bool { return g.turnStatus(first.TurnID) == "completed" })
	g.waitFor("the owner to exit", func() bool { return !g.rt.Live(context.Background(), key) })
	g.exec("DELETE FROM api_bot_join_receipts WHERE turn_id=?", first.TurnID)
	retry, err := g.prompt("api", "fixture", "crid")
	if err != nil || retry.TurnID != first.TurnID || retry.MessageID != first.MessageID {
		t.Fatal(retry, err)
	}
	_, mismatch := g.prompt("api", "different", "crid")
	conv := g.text("SELECT conversation_id FROM turns WHERE id=?", first.TurnID)
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('duplicate',?,?,'user','fixture','web',?)", conv, first.TurnID, db.Now())
	_, duplicate := g.prompt("api", "fixture", "crid")
	g.exec("DELETE FROM messages WHERE id IN ('duplicate',?)", first.MessageID)
	_, missing := g.prompt("api", "fixture", "crid")
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,prompt_text,created_at) VALUES('failed-turn',?,?,'web','failed','ok','failed-crid','fixture',?)", conv, run, db.Now())
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('failed-message',?,'failed-turn','user','fixture','web',?)", conv, db.Now())
	_, failed := g.prompt("api", "fixture", "failed-crid")
	if !isUnconfirmed(mismatch) || !isUnconfirmed(duplicate) || !isUnconfirmed(missing) || !isUnconfirmed(failed) {
		t.Fatal(mismatch, duplicate, missing, failed)
	}
	if g.calls.Load() != 1 {
		t.Fatal("a replayed request id never dispatches again", g.calls.Load())
	}
}

func TestNativeMaintenanceAndDeliveryAcceptanceAreSerialized(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	run := g.startBot("api")
	g.window.held.Store(true)
	_, blocked := g.prompt("api", "fixture", "first-crid")
	g.window.held.Store(false)
	reached, release := g.hold("api_native_prompt_after_pending_commit", "crid")
	result := make(chan error, 1)
	go func() {
		_, err := g.prompt("api", "fixture", "crid")
		result <- err
	}()
	g.await(reached, "the pending commit")
	turn := g.text("SELECT id FROM turns WHERE client_request_id='crid'")
	afterReached, afterRelease := g.hold("api_native_after_delivery_commit", turn)
	release()
	g.await(afterReached, "the delivery commit")
	if g.calls.Load() != 0 {
		t.Fatal("no request before the delivery is accepted")
	}
	afterRelease()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
	}
	g.waitFor("the turn to complete", func() bool { return g.turnStatus(turn) == "completed" })
	g.waitFor("the owner to exit", func() bool {
		return !g.rt.Live(context.Background(), runtime.FullKey{BotID: "api", RunID: run, TurnID: turn})
	})
	if !isUnconfirmed(blocked) || g.calls.Load() != 1 || g.count("SELECT count(*) FROM turns WHERE client_request_id='first-crid'") != 0 {
		t.Fatal(blocked, g.calls.Load())
	}
}

func TestNativePromptRefusedWhileTheWindowClosesAfterThePendingCommit(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.startBot("api")
	reached, release := g.hold("api_native_prompt_after_pending_commit", "crid")
	result := make(chan error, 1)
	go func() {
		_, err := g.prompt("api", "fixture", "crid")
		result <- err
	}()
	g.await(reached, "the pending commit")
	g.window.held.Store(true)
	release()
	if err := <-result; !isUnconfirmed(err) || g.calls.Load() != 0 || g.text("SELECT delivery FROM turns WHERE client_request_id='crid'") != "pending" {
		t.Fatal(err, g.calls.Load())
	}
}

func TestNativeKeySnapshotRotatesBetweenProviderCallsWithoutExposure(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.startBot("api")
	entered, release := make(chan struct{}), make(chan struct{})
	respond := func(n int32, _ *http.Request) string {
		if n == 1 {
			close(entered)
			<-release
			return toolReply
		}
		return textReply
	}
	g.respond.Store(&respond)
	out, err := g.prompt("api", "fixture", "crid")
	if err != nil {
		t.Fatal(err)
	}
	g.await(entered, "the first provider call")
	g.writeKey("synthetic-second")
	close(release)
	g.waitFor("the turn to complete", func() bool { return g.turnStatus(out.TurnID) == "completed" })
	seen := g.http.Seen()
	if len(seen) != 2 || seen[0].Header.Get("x-api-key") != "synthetic-first" || seen[1].Header.Get("x-api-key") != "synthetic-second" {
		t.Fatal("each provider call reads the key file again", len(seen))
	}
	if g.tools.calls.Load() != 1 {
		t.Fatal("the tool ran between the two calls")
	}
	for _, leak := range []string{"synthetic-first", "synthetic-second"} {
		if n := g.count("SELECT (SELECT count(*) FROM messages WHERE content LIKE '%'||?||'%')+(SELECT count(*) FROM api_bot_sessions WHERE checkpoint_json LIKE '%'||?||'%')+(SELECT count(*) FROM turns WHERE COALESCE(start_error,'') LIKE '%'||?||'%')", leak, leak, leak); n != 0 {
			t.Fatal("the key never reaches storage")
		}
	}
}

func TestNativeKeyReadFaultCausesNoReservationOrHTTP(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.startBot("api")
	if err := os.Remove(g.keyFile); err != nil {
		t.Fatal(err)
	}
	out, _ := g.prompt("api", "fixture", "crid")
	if out.TurnID != "" {
		g.waitFor("the turn to fail", func() bool { return g.turnStatus(out.TurnID) == "failed" })
	}
	if g.count("SELECT count(*) FROM api_bot_attempts WHERE bot_id='api'") != 0 || g.calls.Load() != 0 || g.tools.calls.Load() != 0 {
		t.Fatal("an unreadable key reserves nothing and sends nothing")
	}
}

func TestNativeKeyReadFailureDoesNotPoisonAnotherBotAfterRepair(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.startBot("a")
	g.startBot("b")
	if err := os.Remove(g.keyFile); err != nil {
		t.Fatal(err)
	}
	first, err := g.prompt("a", "fixture", "crid-a")
	if err != nil {
		t.Fatal(err)
	}
	g.waitFor("the first turn to fail", func() bool { return g.turnStatus(first.TurnID) == "failed" })
	g.writeKey("synthetic-repaired")
	second, err := g.prompt("b", "fixture", "crid-b")
	if err != nil {
		t.Fatal(err)
	}
	g.waitFor("the second turn to complete", func() bool { return g.turnStatus(second.TurnID) == "completed" })
	if a, b := g.count("SELECT count(*) FROM api_bot_attempts WHERE bot_id='a'"), g.count("SELECT count(*) FROM api_bot_attempts WHERE bot_id='b'"); a != 0 || b != 1 || g.calls.Load() != 1 {
		t.Fatal(a, b, g.calls.Load())
	}
}

func TestPlanRefusesWrongOwnershipAndDefersConfigurationErrors(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	run := g.startBot("api")
	g.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES('c','api',?)", db.Now())
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,prompt_text,created_at) VALUES('t','c',?,'web','in_flight','ok','fixture',?)", run, db.Now())
	key := runtime.FullKey{BotID: "api", RunID: run, TurnID: "t"}
	for _, wrong := range []runtime.FullKey{{BotID: "missing", RunID: run, TurnID: "t"}, {BotID: "api", RunID: "missing", TurnID: "t"}, {BotID: "api", RunID: run, TurnID: "missing"}} {
		if _, err := g.ports.Plan(context.Background(), wrong, false); err == nil || err.Error() != "identity_mismatch" {
			t.Fatal(wrong, err)
		}
	}
	plan, err := g.ports.Plan(context.Background(), key, false)
	if err != nil || plan.Deferred != nil || plan.Prompt != "fixture" || plan.SystemText != "fixture system" || plan.Model != "claude-opus-5-5" || plan.MaxCalls != 20 || plan.TurnTimeoutSecs != 1800 ||
		plan.Limits.MaxTurnMicrousd != 5_000_000 || plan.Limits.MaxCheckpointBytes != 8_388_608 || plan.HTTP.MaxResponseBytes != 8*1024*1024 {
		t.Fatalf("%v %v", plan, err)
	}
	cfg := *g.cfg.Load()
	cfg.ClaudeAPI.Enabled = false
	g.cfg.Store(&cfg)
	plan, err = g.ports.Plan(context.Background(), key, false)
	if err != nil || plan.Deferred == nil || plan.Deferred.Error() != "upstream" {
		t.Fatal(plan.Deferred, err)
	}
	if secret, err := (runtime.ConfigKeySource{Valid: func(context.Context) bool { _, ok := g.ports.keyFile(context.Background(), kinds.ClaudeAPI); return ok }}).Snapshot(context.Background()); err == nil || secret != nil {
		t.Fatal("a disabled configuration yields no key")
	}
}

func TestNativePromptCacheTTLReachesTheProviderRequest(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.startBot("api")
	long, err := PromptAPI{Native: g.native}.APINativePromptTTL(context.Background(), "api", "fixture", "long", 3600, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	g.waitFor("the long turn to complete", func() bool { return g.turnStatus(long.TurnID) == "completed" })
	short, err := g.prompt("api", "fixture", "short")
	if err != nil {
		t.Fatal(err)
	}
	g.waitFor("the short turn to complete", func() bool { return g.turnStatus(short.TurnID) == "completed" })
	seen := g.http.Seen()
	if len(seen) != 2 || !strings.Contains(string(seen[0].Body), `"ttl":"1h"`) || strings.Contains(string(seen[1].Body), `"ttl":"1h"`) {
		t.Fatal("only a 3600 s turn asks for the one-hour cache")
	}
}
