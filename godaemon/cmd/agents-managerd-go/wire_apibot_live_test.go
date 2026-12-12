package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func apibotExec(t *testing.T, c *core, query string, args ...any) {
	t.Helper()
	if _, err := c.conn.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func apibotScalar(t *testing.T, c *core, query string, args ...any) string {
	t.Helper()
	var v string
	if err := c.conn.QueryRowContext(context.Background(), query, args...).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func apibotWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestAPIBotTurnsOfBothProvidersReachOnlyTheShadowDenyPort(t *testing.T) {
	for kind, model := range map[string]string{"claude-api": "claude-opus-5-5", "openai-api": "gpt-6.2-sol"} {
		t.Run(kind, func(t *testing.T) {
			c := shadowCore(t, nil)
			ctx := context.Background()
			dir := c.rt.RuntimeMeta.DataDir()
			keyPath := filepath.Join(dir, "api-key")
			if err := os.WriteFile(keyPath, []byte("fixture-not-a-real-key\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cost := uint64(5_000_000)
			if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
				cfg.ClaudeAPI.Enabled, cfg.ClaudeAPI.KeyFile = true, keyPath
				cfg.ClaudeAPI.APIBot.Enabled, cfg.ClaudeAPI.APIBot.MaxTurnCostMicrousd = true, &cost
				cfg.OpenAIAPI.Enabled, cfg.OpenAIAPI.KeyFile = true, keyPath
				cfg.OpenAIAPI.APIBot.MaxTurnCostMicrousd = &cost
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			c.state.Startup.SetReady(false)
			if err := apibotStep(t, c).run(ctx); err != nil || !c.apibot.gate.Ready() {
				t.Fatalf("barrier: %v ready=%v", err, c.apibot.gate.Ready())
			}
			now := "2026-12-10T00:00:00.000Z"
			apibotExec(t, c, "INSERT INTO projects(id,path,label,host,created_at) VALUES('p-net','/srv/p','net','m4p',?)", now)
			apibotExec(t, c, "INSERT INTO bots(id,project_id,name,kind,hook_token,effort,model,created_at) VALUES('b-net','p-net','net',?,'fixture','high',?,?)", kind, model, now)
			apibotExec(t, c, "INSERT INTO runs(id,bot_id,state,started_at) VALUES('r-net','b-net','running',?)", now)
			apibotExec(t, c, "INSERT INTO conversations(id,bot_id,created_at) VALUES('c-net','b-net',?)", now)
			apibotExec(t, c, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,prompt_text,created_at) VALUES('t-net','c-net','r-net','web','in_flight','ok','hello',?)", now)
			peers := c.apibot.peers
			peers.AgentMD = func(context.Context, db.Project) (string, error) { return "", nil }
			auth := &apibotFakeAuthority{known: true, current: true, connected: true}
			peers.Auth = func() apibotAuthority { return auth }
			before := c.deny.Calls()
			keysBefore, httpBefore := c.deny.CallsFor("讀金鑰檔"), c.deny.CallsFor("api http")
			if err := c.apibot.prod.Spawn(ctx, apibotrt.FullKey{BotID: "b-net", RunID: "r-net", TurnID: "t-net"}); err != nil {
				t.Fatalf("spawn: %v", err)
			}
			apibotWaitFor(t, "the turn to end", func() bool {
				return apibotScalar(t, c, "SELECT status FROM turns WHERE id='t-net'") != "in_flight"
			})
			if c.deny.Calls() == before {
				t.Fatal("the provider must be refused by the shadow deny port")
			}
			if c.deny.CallsFor("讀金鑰檔") != keysBefore+1 || c.deny.CallsFor("api http") != httpBefore {
				t.Fatal("shadow must deny the key read before any provider request")
			}

		})
	}
}

func TestAPIBotAssembledRetentionLoopPrunesAfterEachHour(t *testing.T) {
	c := shadowCore(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.state.Startup.SetReady(false)
	_ = apibotStep(t, c).run(ctx)
	clock := portstest.NewFakeClock(1_700_000_000_000)
	c.apibot.retention.Clock = clock
	var run func(context.Context)
	for _, l := range c.loops {
		if l.name == apibotRetentionLoopName {
			run = l.run
		}
	}
	if run == nil {
		t.Fatal("retention loop is not registered")
	}
	apibotExec(t, c, "INSERT INTO projects(id,path,label,created_at) VALUES('p-ret','/tmp/ret','ret',?)", db.Now())
	expired := func(n string) {
		now := db.Now()
		apibotExec(t, c, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES(?, 'p-ret', ?, 'claude-api','fixture',?)", "b"+n, "b"+n, now)
		apibotExec(t, c, "INSERT INTO runs(id,bot_id,state,started_at) VALUES(?,?,'exited',?)", "r"+n, "b"+n, now)
		apibotExec(t, c, "INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)", "c"+n, "b"+n, now)
		apibotExec(t, c, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'web','completed','ok',?)", "t"+n, "c"+n, "r"+n, now)
		apibotExec(t, c, "INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES(?,?,?,?,1,1,'{}',?,?,?)", "s"+n, "b"+n, "r"+n, "t"+n, now, now, db.IsoIn(-60))
		apibotExec(t, c, "INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at,processed_at) VALUES(?,?,?,?,1,1,'completed','fixture','applied',?,?)", "s"+n, "b"+n, "r"+n, "t"+n, now, now)
		apibotExec(t, c, "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'assistant','fixture','transcript',?)", "m"+n, "c"+n, "t"+n, now)
	}
	left := func(n string) string {
		return apibotScalar(t, c, "SELECT count(*) FROM api_bot_sessions WHERE id=?", "s"+n)
	}
	expired("1")
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	for i, n := range []string{"1", "2"} {
		if i > 0 {
			expired(n)
		}
		apibotWaitFor(t, "the retention loop to sleep on the injected clock", func() bool { return clock.Waiters() >= 1 })
		clock.Advance(time.Hour - time.Second)
		if left(n) != "1" {
			t.Fatalf("tick %d pruned before its hour was up", i+1)
		}
		clock.Advance(time.Second)
		apibotWaitFor(t, "the hourly retention scan", func() bool { return left(n) == "0" })
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the assembled retention loop must stop with its context")
	}
}
