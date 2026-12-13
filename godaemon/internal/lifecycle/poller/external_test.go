package poller

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type extHost struct {
	turns []ports.TurnID
	armed int
	added []db.Message
}

func (h *extHost) LiveApply(ports.RunID, ports.MonoTime) LiveApply { return LiveApply{} }
func (h *extHost) StartedByCLI(context.Context, db.Bot, string) bool {
	return false
}
func (h *extHost) ReadPane(context.Context, db.Run, ports.PaneReadSource, uint32) (string, error) {
	return "", nil
}
func (h *extHost) ArmProgress(context.Context, ports.RunID, ports.BotID, ports.TurnID) {
	h.armed++
}
func (h *extHost) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	h.added = append(h.added, m)
}
func (h *extHost) EmitTurn(_ context.Context, turn ports.TurnID) { h.turns = append(h.turns, turn) }

func newExtTurns(t *testing.T, kind string, idle *bool) (*ExternalTurns, *extHost, *db.CoreStore) {
	t.Helper()
	seed := `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','k8','` + kind + `','h1','t');
INSERT INTO runs (id,bot_id,state,agent_status,pane_id,started_at,host) VALUES ('r','b','running','working','pane','t','local');
`
	store, _ := testdb.ShadowStore(t, seed)
	host := &extHost{}
	deps := ExternalDeps{
		DB: store, Clock: portstest.NewFakeClock(time.Now().UnixMilli()), Locks: appstate.NewBotLocks(),
		State: StoreState{Store: store}, Relays: func() *agentrelay.Store { return nil }, Host: host,
	}
	if idle != nil {
		deps.IdleEvidence = func(context.Context, db.Run) bool { return *idle }
	}
	return NewExternalTurns(deps), host, store
}

func extTurnCount(t *testing.T, store *db.CoreStore) int {
	t.Helper()
	var n int64
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT COUNT(*) FROM turns WHERE run_id='r'")
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(db.StrictDests(&n)...)
	})
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func TestExternalTurnNotOpenedWhenScreenProvesIdle(t *testing.T) {
	idle := true
	x, host, store := newExtTurns(t, "claude", &idle)
	x.Begin(context.Background(), db.Run{ID: "r", BotID: "b"})
	eq(t, extTurnCount(t, store), 0, "turns")
	eq(t, len(host.turns), 0, "emitted turns")
	eq(t, host.armed, 0, "armed")
}

func TestExternalTurnOpenedWhenScreenDoesNotProveIdle(t *testing.T) {
	idle := false
	x, host, store := newExtTurns(t, "claude", &idle)
	x.Begin(context.Background(), db.Run{ID: "r", BotID: "b"})
	eq(t, extTurnCount(t, store), 1, "turns")
	eq(t, len(host.turns), 1, "emitted turns")
	eq(t, host.armed, 1, "armed")
}

func TestExternalTurnOpenedWithoutIdleEvidenceHook(t *testing.T) {
	x, host, store := newExtTurns(t, "claude", nil)
	x.Begin(context.Background(), db.Run{ID: "r", BotID: "b"})
	eq(t, extTurnCount(t, store), 1, "turns")
	eq(t, len(host.turns), 1, "emitted turns")
}

func TestExternalTurnGateOnlyAppliesToClaudeHarness(t *testing.T) {
	idle := true
	x, host, store := newExtTurns(t, "grok", &idle)
	x.Begin(context.Background(), db.Run{ID: "r", BotID: "b"})
	eq(t, extTurnCount(t, store), 1, "turns")
	eq(t, len(host.turns), 1, "emitted turns")
}
