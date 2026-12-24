package lcaux

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestAnAgentThatMatchesTwoBotsDoesNotStopTheRestOfTheSyncPass(t *testing.T) {
	ctx := context.Background()
	store := openTestCoreStore(t, "")
	projDir := t.TempDir()
	now := "2026-10-02T08:00:00.000Z"
	if err := store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1', ?, 'proj1', 'local', ?)`, projDir, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent := func(name, session, pane string) herdr.AgentInfo {
		return herdr.AgentInfo{Name: strPtr(name), Agent: strPtr("claude"), AgentSession: json.RawMessage(`{"kind":"id","value":"` + session + `"}`),
			AgentStatus: herdr.AgentStatus("idle"), WorkspaceID: "w1", TabID: "t1", PaneID: pane, Cwd: strPtr(projDir)}
	}
	first := agent("alpha", "sess-alpha", "pane-a")
	hStub := &stubDefaultHerdr{agents: []herdr.AgentInfo{first}, byPane: map[string]*herdr.AgentInfo{"pane-a": &first}}
	deps := DefaultSessionDeps{
		DefaultSync: appstate.NewMutex(), BotLock: appstate.NewBotLocks(), Store: store,
		Clock: portstest.NewFakeClock(time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC).UnixMilli()), Herdr: hStub,
		Projection: &stubDefaultProjection{store: store, used: map[string]struct{}{}}, Host: &workingReportHost{report: ClaudeWorkingIdle},
		Sink: portstest.NewFakeEventSink(nil),
	}
	if err := SyncDefaultSession(ctx, deps); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, `UPDATE runs SET state='exited'`); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO bots (id, project_id, name, kind, hook_token, herdr_session, created_at) VALUES ('twin','p1','twin','claude','h',?,?)`, DefaultSessionName, now); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `INSERT INTO runs (id, bot_id, state, agent_status, herdr_session, pane_id, started_at) VALUES ('rtwin','twin','running','idle',?,'pane-b',?)`, DefaultSessionName, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	both := agent("alpha", "sess-alpha", "pane-b")
	later := agent("zulu", "sess-zulu", "pane-z")
	hStub.agents = []herdr.AgentInfo{both, later}
	hStub.byPane = map[string]*herdr.AgentInfo{"pane-b": &both, "pane-z": &later}
	if err := SyncDefaultSession(ctx, deps); err != nil {
		t.Fatalf("one ambiguous agent failed the whole pass: %v", err)
	}
	bots, err := liveDefaultSessionBots(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range bots {
		found = found || b.Name == "zulu"
	}
	if !found {
		t.Fatalf("the agent listed after the ambiguous one was not imported: %+v", bots)
	}
}
