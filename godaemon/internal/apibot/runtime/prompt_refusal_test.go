package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

type admitting16 struct{ *dbPorts }

func (a admitting16) AdmitNativeDelivery(ctx context.Context, key FullKey) error {
	return a.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE turns SET delivery='ok' WHERE id=? AND delivery='pending'", key.TurnID)
		return err
	})
}

func (g *rig16) assertRefused(crid, reason string) {
	g.t.Helper()
	if got := g.text("SELECT status||'|'||delivery||'|'||COALESCE(start_error,'-') FROM turns WHERE client_request_id=?", crid); got != "failed|failed|"+reason {
		g.t.Fatal("the refused turn is settled at once", got)
	}
	if got := g.text("SELECT group_concat(m.content,'/') FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.client_request_id=? AND m.role='system'", crid); !strings.Contains(got, reason) || !strings.Contains(got, "沒有送出") || strings.Contains(got, "/") {
		g.t.Fatal("one notice tells the user it was not sent", got)
	}
}

func TestAPromptRefusedBeforeItStartsFailsWithItsReasonAndDoesNotBlockTheNextOne(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err    error
		reason string
	}{
		"busy":            {stop.APIBusy, "api_bot_busy"},
		"disabled":        {&spawnRefusal{code: "api_bot_disabled", error: stop.APIUpstream}, "api_bot_disabled"},
		"storage":         {stop.APIStorage, "api_spawn_failed"},
		"unconfirmed":     {stop.APIUnconfirmed, "api_spawn_failed"},
		"any other error": {errors.New("fixture"), "api_spawn_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seedNoAPI16)
			g.promptSeed()
			prov := answers("answer")
			p := g.ports(prov)
			p.planErr = c.err
			pr := g.prompter(admitting16{p})
			if _, err := pr.send("api", "fixture", "refused"); promptRefusal(err) != c.reason {
				t.Fatal(err)
			}
			g.assertRefused("refused", c.reason)
			if _, err := pr.send("api", "fixture", "refused"); promptRefusal(err) != c.reason {
				t.Fatal("the same request id gets the same answer", err)
			}
			if g.count("SELECT count(*) FROM turns") != 1 || prov.sends.Load() != 0 {
				t.Fatal("nothing is sent")
			}
			p.planErr = nil
			out, err := pr.send("api", "fixture", "resend")
			if err != nil {
				t.Fatal("the resend is accepted", err)
			}
			g.waitTurn(out.TurnID, "completed")
			if prov.sends.Load() != 1 {
				t.Fatal("one request", prov.sends.Load())
			}
		})
	}
}

func TestAProviderThatCannotBeBuiltRefusesThePrompt(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.promptSeed()
	prov := answers("unused")
	p := g.ports(prov)
	p.initErr = &runner.ProviderInitError{Reason: "unknown_provider", ID: "x"}
	if _, err := g.prompter(p).send("api", "fixture", "crid"); promptRefusal(err) != "api_provider_init_failed:unknown_provider" {
		t.Fatal(err)
	}
	g.assertRefused("crid", "api_provider_init_failed:unknown_provider")
}

func TestAPromptSentWhileATurnRunsIsRefusedAsBusyAndWritesNothing(t *testing.T) {
	t.Parallel()
	g := newRig16(t, seedNoAPI16)
	g.promptSeed()
	prov := held()
	pr := g.prompter(admitting16{g.heldPorts(prov)})
	first, err := pr.send("api", "fixture", "first")
	if err != nil {
		t.Fatal(err)
	}
	g.waitSends(prov, 1)
	if _, err := pr.send("api", "fixture", "second"); promptRefusal(err) != "api_bot_busy" {
		t.Fatal(err)
	}
	if got := g.text("SELECT status||'|'||delivery FROM turns WHERE id=?", first.TurnID); got != "in_flight|ok" || g.count("SELECT count(*) FROM turns") != 1 {
		t.Fatal("the running turn is left alone", got)
	}
	close(prov.gate)
}

func TestATurnTheProviderMayHaveSeenIsNeverRefused(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]string{
		"accepted":     "UPDATE turns SET delivery='ok' WHERE id='t'",
		"has attempts": "UPDATE turns SET delivery='pending' WHERE id='t'",
		"completed":    "UPDATE turns SET status='completed',completed_at='2026-01-01T00:00:00.000Z' WHERE id='t'",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig16(t, seed16)
			if name == "has attempts" {
				g.exec("INSERT INTO api_bot_attempts(id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('a','b','r','t',1,0,'h','standard','reserved',1,'v','2026-01-01T00:00:00.000Z')")
			}
			g.exec(change)
			before := g.text(turnRow, "t")
			if reason := g.rt.RefuseNative(t.Context(), &eventLog{}, key16, spawnBusyCode); reason != "" {
				t.Fatal("not refused", reason)
			}
			if got := g.text(turnRow, "t"); got != before {
				t.Fatal("the turn is unchanged", got)
			}
		})
	}
}

func TestTheRefusalReasonComesFromTheError(t *testing.T) {
	t.Parallel()
	for want, err := range map[string]error{
		"api_bot_busy":     stop.APIBusy,
		"api_spawn_failed": stop.APIUpstream,
		"x":                &spawnRefusal{code: "x", error: stop.APIBusy},
	} {
		if got := refusalCode(err); got != want {
			t.Fatal(got, want)
		}
	}
	for _, code := range []string{spawnUndoneCode, spawnBusyCode, spawnMaintenanceCode, providerInitCode + "init_error", "attachments_unsupported_for_kind", "api_bot_disabled", "openai_not_configured", "api_bot_config_invalid"} {
		if !strings.Contains(core.FailureExplanation(code), "沒有送出") {
			t.Fatal("no text for", code)
		}
	}
}
