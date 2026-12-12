package main

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type bp4Log struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *bp4Log) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *bp4Log) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

type bp4RelayAPI struct {
	e             *bp4Env
	starts, sends int
}

func (a *bp4RelayAPI) TotalCapReached(ctx context.Context, kind string) (bool, string, string, error) {
	return a.e.c.apibot.apiCap.TotalCapReached(ctx, kind)
}
func (a *bp4RelayAPI) NativeStart(context.Context, string) (*string, error) {
	a.starts++
	return nil, nil
}
func (a *bp4RelayAPI) NativePrompt(_ context.Context, bot, text, key string) (string, error) {
	a.sends++
	apibotExec(a.e.t, a.e.c, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,prompt_text) VALUES('bp4-delivered','bp4-conv','bp4-run-bp4-claude','web','queued','pending',?,'t',?)", key, text)
	return "bp4-delivered", nil
}

func TestUnreadableCapWaitLogsOnceAndAgainAfterRecovery(t *testing.T) {
	e := bp4Core(t)
	logs := &bp4Log{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	e.write(" ")
	code, reply := e.consult("bp4-claude", "bp4-warning")
	id, ok := reply["request_id"].(string)
	if code != http.StatusAccepted || !ok || id == "" {
		t.Fatalf("%d %v", code, reply)
	}
	api := &bp4RelayAPI{e: e}
	e.c.api.relay.deps.APIBots = api
	for range 2 {
		e.c.api.relay.deps.Sweep(context.Background())
	}
	if n := strings.Count(logs.String(), "API bot request is waiting because the spending cap configuration is unreadable"); n != 1 || !strings.Contains(logs.String(), id) || strings.Contains(logs.String(), "API bot dispatch refused: the total cap settings cannot be read") {
		t.Fatalf("count=%d logs=%s", n, logs.String())
	}
	e.write(bp4Roomy)
	e.c.api.relay.deps.Sweep(context.Background())
	e.write(" ")
	for range 2 {
		e.c.api.relay.deps.Sweep(context.Background())
	}
	if n := strings.Count(logs.String(), "API bot request is waiting because the spending cap configuration is unreadable"); n != 2 {
		t.Fatalf("count=%d logs=%s", n, logs.String())
	}
	if api.sends != 0 {
		t.Fatalf("sends=%d", api.sends)
	}
}

func TestUnreadableCapRecoveryDeliversTheSameRequestOnce(t *testing.T) {
	e := bp4Core(t)
	e.running("bp4-claude")
	e.write(" ")
	apibotExec(t, e.c, "INSERT INTO conversations(id,bot_id,created_at) VALUES('bp4-conv','bp4-claude','t')")
	code, reply := e.consult("bp4-claude", "bp4-recovery")
	id, ok := reply["request_id"].(string)
	if code != http.StatusAccepted || !ok || id == "" || reply["delivery"] != "pending" {
		t.Fatalf("%d %v", code, reply)
	}
	againCode, again := e.consult("bp4-claude", "bp4-recovery")
	if againCode != http.StatusOK || again["request_id"] != id || e.count("SELECT COUNT(*) FROM relay_requests WHERE client_request_id='bp4-recovery'") != 1 {
		t.Fatalf("%d %v", againCode, again)
	}
	api := &bp4RelayAPI{e: e}
	e.c.api.relay.deps.APIBots = api
	for range 2 {
		e.c.api.relay.deps.Sweep(context.Background())
	}
	if api.sends != 0 || api.starts != 0 {
		t.Fatalf("starts=%d sends=%d", api.starts, api.sends)
	}
	e.write(bp4Roomy)
	for range 2 {
		e.c.api.relay.deps.Sweep(context.Background())
	}
	if api.sends != 1 || api.starts != 0 || e.count("SELECT COUNT(*) FROM turns WHERE id='bp4-delivered'") != 1 {
		t.Fatalf("starts=%d sends=%d", api.starts, api.sends)
	}
}
