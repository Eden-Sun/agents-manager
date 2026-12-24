package shadow_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c7"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/drafts"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/readmarks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func copySQLiteFile(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeJSONL(t *testing.T, path string, lines []any) {
	t.Helper()
	var b strings.Builder
	for _, line := range lines {
		raw, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadBundleResolvesCurrentAndSortsTraceBySeq(t *testing.T) {
	root := t.TempDir()
	bootName := "boot-1796723600000-123-0"
	bootDir := filepath.Join(root, bootName)
	if err := os.MkdirAll(bootDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, shadow.CurrentFile), []byte(bootName+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, shadow.InitDBFile), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, shadow.FinalDBFile), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeJSONL(t, filepath.Join(bootDir, shadow.TraceFile), []any{
		map[string]any{"seq": 3, "kind": "ws_out", "ts_ms": 1003, "pid": 1, "ws_seq": 1, "event_kind": "draft_updated", "data": map[string]any{"key": "bot:b1"}},
		map[string]any{"seq": 1, "kind": "http", "ts_ms": 1001, "pid": 1, "method": "GET", "path": "/api/state", "status": 200},
		map[string]any{"seq": 2, "kind": "herdr_read", "ts_ms": 1002, "pid": 1, "socket": "/s", "method": "ping", "params": map[string]any{}, "is_write": false, "ok": true, "result": map[string]any{"version": "1.0"}},
	})
	writeJSONL(t, filepath.Join(bootDir, shadow.HookFile), []any{
		map[string]any{"seq": 1, "kind": "hook", "provider": "claude", "event": "Stop", "bot": "b1", "exit_code": 0},
	})

	b, err := shadow.LoadBundle(root)
	if err != nil {
		t.Fatalf("LoadBundle failed: %v", err)
	}
	if b.BootName != bootName {
		t.Fatalf("got boot %q, want %q", b.BootName, bootName)
	}
	if len(b.Trace) != 3 || b.Trace[0].Seq != 1 || b.Trace[1].Seq != 2 || b.Trace[2].Seq != 3 {
		t.Fatalf("trace not sorted by seq: %+v", b.Trace)
	}
	if len(b.Hooks) != 1 {
		t.Fatalf("got %d hooks, want 1", len(b.Hooks))
	}

	if err := os.WriteFile(filepath.Join(root, shadow.CurrentFile), []byte("../escape"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.LoadBundle(root); err == nil {
		t.Fatal("expected invalid current pointer to fail")
	}

	writeJSONL(t, filepath.Join(bootDir, shadow.TraceFile), []any{
		map[string]any{"seq": 1, "kind": "http", "method": "GET", "path": "/a", "status": 200},
		map[string]any{"seq": 1, "kind": "http", "method": "GET", "path": "/b", "status": 200},
	})
	if _, err := shadow.LoadBundle(bootDir); err == nil {
		t.Fatal("expected duplicate seq to fail")
	}
}

func TestReplayClockDeterministicAdvanceAndTimers(t *testing.T) {
	start := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	clk := shadow.NewReplayClock(start)
	if clk.PortMode() != ports.ModeReplay {
		t.Fatalf("got mode %v, want replay", clk.PortMode())
	}

	ticks := make(chan time.Time, 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for i := 0; i < 3; i++ {
			if err := clk.Sleep(ctx, time.Second); err != nil {
				return
			}
			ticks <- clk.Now()
		}
	}()

	clk.BlockUntilWaiters(1)
	clk.AdvanceWithWaiters(3*time.Second, 1)
	for i := 1; i <= 3; i++ {
		got := <-ticks
		want := start.Add(time.Duration(i) * time.Second)
		if !got.Equal(want) {
			t.Fatalf("tick %d: got %v, want %v", i, got, want)
		}
	}

	tm := clk.NewTimer(2 * time.Second)
	clk.Advance(2 * time.Second)
	if tm.Stop() {
		t.Fatal("Stop on fired timer should return false")
	}
	select {
	case <-tm.C():
		t.Fatal("Stop should drain fired timer channel")
	default:
	}

	targetMs := start.Add(10 * time.Second).UnixMilli()
	clk.AdvanceToTSMs(targetMs)
	if clk.Now().UnixMilli() != targetMs {
		t.Fatalf("got %d, want %d", clk.Now().UnixMilli(), targetMs)
	}
}

func TestReplayHerdrReadsWritesAndEvents(t *testing.T) {
	reads := []shadow.HerdrRPCEntry{
		{Method: "ping", OK: true, Result: json.RawMessage(`{"version":"0.9.99"}`)},
		{Method: "pane.read", OK: true, Result: json.RawMessage(`{"text":"hello screen"}`)},
		{Method: "pane.get", OK: false, Error: "pane gone"},
	}
	writes := []shadow.HerdrRPCEntry{
		{Method: "workspace.create", IsWrite: true, OK: true, Result: json.RawMessage(`{"workspace_id":"ws1","pane_id":"p1","label":"main"}`)},
		{Method: "pane.send_keys", IsWrite: true, OK: true, Result: json.RawMessage(`{"ok":true}`)},
	}
	h := shadow.NewReplayHerdr(reads, writes)
	if h.PortMode() != ports.ModeReplay {
		t.Fatalf("got mode %v, want replay", h.PortMode())
	}

	ctx := context.Background()
	fence := ports.HostFence{HostID: "local", Generation: 1}

	pong, err := h.Ping(ctx, fence)
	if err != nil || !pong.OK || pong.Version != "0.9.99" {
		t.Fatalf("unexpected pong: %+v err=%v", pong, err)
	}
	pr, err := h.PaneRead(ctx, fence, "s1", "p1", ports.PaneReadVisible, 50)
	if err != nil || pr.Text != "hello screen" {
		t.Fatalf("unexpected pane read: %+v err=%v", pr, err)
	}
	if _, err := h.PaneGet(ctx, fence, "s1", "p1"); err == nil {
		t.Fatal("expected recorded error from pane.get")
	}

	ws, pane, err := h.WorkspaceCreate(ctx, fence, "s1", "/tmp", "main", nil)
	if err != nil || ws.ID != "ws1" || pane.ID != "p1" {
		t.Fatalf("unexpected workspace create: ws=%+v pane=%+v err=%v", ws, pane, err)
	}
	if err := h.PaneSendKeys(ctx, fence, "s1", "p1", []string{"Enter"}); err != nil {
		t.Fatalf("PaneSendKeys failed: %v", err)
	}
	intents := h.Intents()
	if len(intents) != 2 || intents[0].Method != "workspace.create" || intents[1].Method != "pane.send_keys" {
		t.Fatalf("unexpected intents: %+v", intents)
	}

	sub, err := h.Subscribe(ctx, fence, "s1", nil)
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	defer sub.Close()
	h.PushRecordedEvent(shadow.HerdrEventEntry{
		Event: "pane.exited",
		Data:  json.RawMessage(`{"pane_id":"p1","status":"exited"}`),
	})
	select {
	case ev := <-sub.Events():
		if ev.Event != "pane.exited" || ev.PaneID != "p1" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for herdr event")
	}
}

func TestReplayLLMQueueAndRecording(t *testing.T) {
	llm := shadow.NewReplayLLM(
		shadow.ReplayLLMEntry{Kind: "judge", Response: ports.JudgeResponse{Body: []byte("DONE")}},
		shadow.ReplayLLMEntry{Response: ports.JudgeResponse{Body: []byte("FALLBACK")}},
	)
	if llm.PortMode() != ports.ModeReplay {
		t.Fatalf("got mode %v, want replay", llm.PortMode())
	}
	ctx := context.Background()
	r1, err := llm.Evaluate(ctx, ports.JudgeRequest{Kind: "judge", Body: []byte("check")})
	if err != nil || string(r1.Body) != "DONE" {
		t.Fatalf("unexpected r1: %+v err=%v", r1, err)
	}
	r2, err := llm.Evaluate(ctx, ports.JudgeRequest{Kind: "other", Body: []byte("check2")})
	if err != nil || string(r2.Body) != "FALLBACK" {
		t.Fatalf("unexpected r2: %+v err=%v", r2, err)
	}
	if _, err := llm.Evaluate(ctx, ports.JudgeRequest{Kind: "other"}); err == nil {
		t.Fatal("expected error when queue is empty")
	}
	if len(llm.Calls()) != 3 {
		t.Fatalf("got %d calls, want 3", len(llm.Calls()))
	}
}

func TestDiffDBMissingExtraRowsAndJSONMasking(t *testing.T) {
	expSeed := `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'p1', '2026-12-08T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('b1', 'p1', 'bot1', 'claude', '["--a"]', '{"MY_API_KEY":"[REDACTED]","SAFE":"1"}', '<sha256:0000000000000000000000000000000000000000000000000000000000000000>', '2026-12-08T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('b2', 'p1', 'bot2', 'claude', '[]', '{}', '<sha256:1111111111111111111111111111111111111111111111111111111111111111>', '2026-12-08T00:00:00Z');
`
	actSeed := `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'p1', '2026-12-08T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('b1', 'p1', 'bot1', 'claude', '["--a"]', '{"SAFE":"1","MY_API_KEY":"plain-secret"}', '<sha256:0000000000000000000000000000000000000000000000000000000000000000>', '2026-12-08T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('b3', 'p1', 'bot3', 'claude', '[]', '{}', '<sha256:2222222222222222222222222222222222222222222222222222222222222222>', '2026-12-08T00:00:00Z');
`
	_, expDB := testdb.Fresh(t, expSeed)
	_, actDB := testdb.Fresh(t, actSeed)

	rep, err := shadow.DiffDB(context.Background(), nil, expDB, actDB, shadow.DiffOptions{
		RedactContent: true,
		MaskActualDB:  true,
	})
	if err != nil {
		t.Fatalf("DiffDB failed: %v", err)
	}
	if rep.RowsDiff != 2 {
		t.Fatalf("expected 2 diff rows (b2 missing, b3 extra; b1 should match after JSON masking), got %d: %+v", rep.RowsDiff, rep.Diffs)
	}
	var sawMissing, sawExtra bool
	for _, d := range rep.Diffs {
		if d.Kind == "missing_row" && strings.Contains(d.RowKey, "b2") {
			sawMissing = true
		}
		if d.Kind == "extra_row" && strings.Contains(d.RowKey, "b3") {
			sawExtra = true
		}
	}
	if !sawMissing || !sawExtra {
		t.Fatalf("expected both missing_row(b2) and extra_row(b3), got %+v", rep.Diffs)
	}
}

func TestDiffDBRemapsNewULIDsAndDetectsUnexpectedSkipInGate(t *testing.T) {
	initSeed := `INSERT INTO projects (id, path, label, created_at) VALUES ('01M9AH6YTQB8PAERQ0Y7WVK300', '/tmp/p', 'p', '2026-12-08T00:00:00Z');`
	expSeed := initSeed + `INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at) VALUES ('01M9AH6YTQB8PAERQ0Y7WVK3AA', '01M9AH6YTQB8PAERQ0Y7WVK300', 'newbot', 'claude', '[]', '{}', '<sha256:0000000000000000000000000000000000000000000000000000000000000000>', '2026-12-08T00:00:01Z');`
	actSeed := initSeed + `INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at) VALUES ('01M9AH6YTQB8PAERQ0Y7WVK3BB', '01M9AH6YTQB8PAERQ0Y7WVK300', 'newbot', 'claude', '[]', '{}', '<sha256:0000000000000000000000000000000000000000000000000000000000000000>', '2026-12-08T00:00:02Z');`

	_, initDB := testdb.Fresh(t, initSeed)
	_, expDB := testdb.Fresh(t, expSeed)
	_, actDB := testdb.Fresh(t, actSeed)

	ulidCounts := make(map[string]int)
	var appliedTS []shadow.AppliedTimestampWindow
	win := shadow.TimeWindow{
		Seq:     1,
		StartMS: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC).UnixMilli(),
		EndMS:   time.Date(2026, 12, 8, 0, 0, 3, 0, time.UTC).UnixMilli(),
		Source:  "prev_trace",
	}
	dbRep, err := shadow.DiffDB(context.Background(), initDB, expDB, actDB, shadow.DiffOptions{
		RedactContent:     true,
		MaskActualDB:      true,
		HandledWindows:    []shadow.TimeWindow{win},
		NormalizeNewULIDs: true,
		AppliedTSWindows:  &appliedTS,
		NormalizedULIDs:   ulidCounts,
	})
	if err != nil {
		t.Fatalf("DiffDB failed: %v", err)
	}
	if dbRep.RowsCompared != 1 || dbRep.RowsMatched != 1 || dbRep.RowsDiff != 0 || dbRep.RowsUntouched != 1 {
		t.Fatalf("expected 1 remapped matched row and 1 untouched row, got %+v", dbRep)
	}
	if ulidCounts["bots"] != 1 || len(appliedTS) != 1 || appliedTS[0].Scope != "bots" || appliedTS[0].Field != "created_at" {
		t.Fatalf("expected transparency counts recorded, got ulids=%+v appliedTS=%+v", ulidCounts, appliedTS)
	}

	httpRep := shadow.DiffHTTP([]shadow.CapturedHTTP{
		{Seq: 1, Method: "PUT", Path: "/api/drafts/bot:x", RouteOwnedByGo: true, RouteGroup: "drafts", Skipped: true, SkipReason: "fallback_to_upstream_on_go_owned_route", ExpectedStatus: 200},
		{Seq: 2, Method: "GET", Path: "/api/drafts", RouteOwnedByGo: true, ExpectedStatus: 200, ActualStatus: 200, ExpectedBody: json.RawMessage(`{"drafts":{}}`), ActualBody: []byte(`{"drafts":{"k":{"text":"x"}}}`)},
	}, shadow.DiffOptions{RedactContent: true})
	if httpRep.UnexpectedSkipped != 1 || httpRep.Diff != 2 || httpRep.CoverageRate != 0.5 {
		t.Fatalf("expected 1 unexpected skip + 1 body mismatch, got %+v", httpRep)
	}

	var rep shadow.Report
	rep.HTTP = httpRep
	shadow.FinalizeReport(&rep, 0.05)
	if rep.Gate1Passed || len(rep.Gate1Reasons) == 0 {
		t.Fatalf("expected Gate 1 to fail on unexpected skip + body mismatch, got %+v", rep)
	}
}
