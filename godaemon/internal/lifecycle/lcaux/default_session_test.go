package lcaux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type stubDefaultHerdr struct {
	pingErr error
	agents  []herdr.AgentInfo
	byPane  map[string]*herdr.AgentInfo
	getErr  error
}

func (s *stubDefaultHerdr) Ping(context.Context) error { return s.pingErr }
func (s *stubDefaultHerdr) AgentList(context.Context) ([]herdr.AgentInfo, error) {
	return s.agents, nil
}
func (s *stubDefaultHerdr) AgentGet(_ context.Context, target string) (*herdr.AgentInfo, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	if a, ok := s.byPane[target]; ok {
		return a, nil
	}
	return nil, nil
}

type stubDefaultProjection struct {
	store *db.CoreStore
	used  map[string]struct{}
}

func (p *stubDefaultProjection) CreateImportedBot(ctx context.Context, projectID, botID, agentName, kind string, pickName func(used map[string]struct{}) string) (string, error) {
	name := pickName(p.used)
	p.used[name] = struct{}{}
	sess := DefaultSessionName
	err := p.store.Write(ctx, func(q db.CoreConn) error {
		b := db.NewBot(botID, projectID, name, kind, "tok-"+botID, "2026-10-02T09:00:00.000Z")
		b.HerdrSession = &sess
		return db.Insert(ctx, q, &b)
	})
	return name, err
}

type stubDefaultHost struct {
	connected []bool
	watched   []string
	unwatched []string
	exited    []string
}

func (h *stubDefaultHost) SetDefaultConnected(_ context.Context, c bool) {
	h.connected = append(h.connected, c)
}
func (h *stubDefaultHost) WatchPaneOnSession(_ context.Context, _, _, pane string) {
	h.watched = append(h.watched, pane)
}
func (h *stubDefaultHost) UnwatchPaneOnSession(_ context.Context, _, _, pane string) {
	h.unwatched = append(h.unwatched, pane)
}
func (h *stubDefaultHost) ScheduleCodexNoticeCapture(string, string) {}
func (h *stubDefaultHost) MarkRunExited(_ context.Context, runID, _ string) {
	h.exited = append(h.exited, runID)
}
func (h *stubDefaultHost) ClaudeWorkingReport(context.Context, db.Run) ClaudeWorkingState {
	return ClaudeWorkingWorking
}

func TestAMissingOrRefusedSocketIsAnAbsentSessionAndOtherErrorsAreNot(t *testing.T) {
	unreachable := func(err error) error {
		return &herdr.HerdrUnreachable{Socket: "/x/herdr.sock", Err: err}
	}
	if !SessionAbsent(unreachable(fs.ErrNotExist)) {
		t.Fatal("NotExist must be absent")
	}
	if !SessionAbsent(unreachable(syscall.ECONNREFUSED)) {
		t.Fatal("ECONNREFUSED must be absent")
	}
	if !SessionAbsent(fmt.Errorf("ping: %w", unreachable(fs.ErrNotExist))) {
		t.Fatal("wrapped NotExist must be absent")
	}
	if SessionAbsent(unreachable(fs.ErrPermission)) {
		t.Fatal("PermissionDenied must not be absent")
	}
	if SessionAbsent(errors.New("No such file or directory (os error 2)")) {
		t.Fatal("plain error must not be absent")
	}
	if SessionAbsent(fs.ErrNotExist) {
		t.Fatal("unwrapped fs.ErrNotExist without HerdrUnreachable must not be absent")
	}
}

func TestPingingASocketThatDoesNotExistReadsAsAnAbsentSession(t *testing.T) {
	c := herdr.NewClient("/nonexistent-am-default-session/herdr.sock")
	_, err := c.Ping()
	if err == nil {
		t.Fatal("expected error pinging missing socket")
	}
	if !SessionAbsent(err) {
		t.Fatalf("expected SessionAbsent=true, got err=%v", err)
	}
}

func TestMatchesOnlyTheSameDirectory(t *testing.T) {
	dir := t.TempDir()
	child := filepath.Join(dir, "child")
	if !SameWorkdir(dir, dir) {
		t.Fatal("same directory must match")
	}
	if SameWorkdir(child, dir) {
		t.Fatal("child directory must not match")
	}
}

func TestImportedNamesAreUniqueAndSafe(t *testing.T) {
	used := map[string]struct{}{"agent": {}}
	if got := ImportedName("agent", used); got != "agent-2" {
		t.Fatalf("got %q, want agent-2", got)
	}
	if got := ImportedName("agent bad", map[string]struct{}{}); got != "agentbad" {
		t.Fatalf("got %q, want agentbad", got)
	}
	if got := ImportedName("bad name", map[string]struct{}{"badname": {}}); got != "badname-2" {
		t.Fatalf("got %q, want badname-2", got)
	}
}

func TestRefuseDefaultSession(t *testing.T) {
	sess := DefaultSessionName
	err := RefuseDefaultSession(db.Bot{ID: "b-def", HerdrSession: &sess})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "default_session" || lc.Body["bot_id"] != "b-def" {
		t.Fatalf("unexpected err=%v", err)
	}
	if err := RefuseDefaultSession(db.Bot{ID: "b-own"}); err != nil {
		t.Fatalf("non-default bot must be allowed, got %v", err)
	}
}

func TestSyncDefaultSessionImportUpdateAndExit(t *testing.T) {
	ctx := context.Background()
	store := openTestCoreStore(t, "")
	projDir := t.TempDir()
	handedOffDir := t.TempDir()
	err := store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1', ?, 'proj1', 'local', '2026-10-02T08:00:00.000Z')`, projDir); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, handed_off_to, created_at) VALUES ('p2', ?, 'proj2', 'local', 'remote-box', '2026-10-02T08:00:00.000Z')`, handedOffDir)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	ag1 := herdr.AgentInfo{
		Name:         strPtr("my-claude"),
		Agent:        strPtr("claude"),
		AgentSession: json.RawMessage(`{"kind":"id","value":"sess-1"}`),
		AgentStatus:  herdr.AgentStatus("idle"),
		WorkspaceID:  "w1",
		TabID:        "t1",
		PaneID:       "pane-1",
		Cwd:          strPtr(projDir),
	}
	agHanded := herdr.AgentInfo{
		Name:         strPtr("handed-claude"),
		Agent:        strPtr("claude"),
		AgentSession: json.RawMessage(`{"kind":"id","value":"sess-handed"}`),
		AgentStatus:  herdr.AgentStatus("idle"),
		WorkspaceID:  "w2",
		TabID:        "t2",
		PaneID:       "pane-2",
		Cwd:          strPtr(handedOffDir),
	}
	hStub := &stubDefaultHerdr{
		agents: []herdr.AgentInfo{ag1, agHanded},
		byPane: map[string]*herdr.AgentInfo{"pane-1": &ag1, "pane-2": &agHanded},
	}
	proj := &stubDefaultProjection{store: store, used: map[string]struct{}{}}
	host := &stubDefaultHost{}
	sink := portstest.NewFakeEventSink(nil)
	clock := portstest.NewFakeClock(time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC).UnixMilli())
	deps := DefaultSessionDeps{
		DefaultSync: appstate.NewMutex(),
		BotLock:     appstate.NewBotLocks(),
		Store:       store,
		Clock:       clock,
		Herdr:       hStub,
		Projection:  proj,
		Host:        host,
		Sink:        sink,
	}

	if err := SyncDefaultSession(ctx, deps); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	bots, err := liveDefaultSessionBots(ctx, store)
	if err != nil || len(bots) != 1 || bots[0].ProjectID != "p1" {
		t.Fatalf("expected 1 imported bot in p1 (handed-off p2 skipped), got %+v err=%v", bots, err)
	}

	hStub.agents = nil
	if err := SyncDefaultSession(ctx, deps); err != nil {
		t.Fatalf("empty list sync: %v", err)
	}
	if len(host.exited) != 0 {
		t.Fatalf("empty agent.list while AgentGet still sees pane must not exit run: %v", host.exited)
	}

	delete(hStub.byPane, "pane-1")
	if err := SyncDefaultSession(ctx, deps); err != nil {
		t.Fatalf("gone sync: %v", err)
	}
	if len(host.exited) != 1 {
		t.Fatalf("confirmed gone must mark run exited once, got %v", host.exited)
	}
}
