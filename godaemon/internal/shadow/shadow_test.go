package shadow_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c7"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/drafts"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/readmarks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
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
		{Method: "pane.read", OK: true, Result: json.RawMessage(`{"text":"hello screen","revision":7}`)},
		{Method: "pane.get", OK: false, Error: "pane gone"},
	}
	writes := []shadow.HerdrRPCEntry{
		{Method: "workspace.create", IsWrite: true, OK: true, Result: json.RawMessage(`{"workspace_id":"ws1","pane_id":"p1","label":"main"}`)},
		{Method: "pane.send_keys", IsWrite: true, OK: true, Result: json.RawMessage(`{"ok":true}`)},
		{Method: "agent.prompt", IsWrite: true, OK: true, Result: json.RawMessage(`{"ok":true}`)},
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
	if err != nil || pr.Text != "hello screen" || pr.Revision != 7 {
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
	if err := h.AgentPrompt(ctx, fence, "s1", "p1", "hello", time.Second); err != nil {
		t.Fatalf("AgentPrompt failed: %v", err)
	}
	intents := h.Intents()
	if len(intents) != 3 || intents[0].Method != "workspace.create" || intents[1].Method != "pane.send_keys" || intents[2].Method != "agent.prompt" {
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

func TestRunEndToEndZeroDiffAndIntentionalDiffs(t *testing.T) {
	const botID = "01M9AH6YTQB8PAERQ0Y7WVK3A4"
	const projID = "01M9AH6YTQB8PAERQ0Y7WVK3A0"
	const maskedHookTok = "<sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef>"
	const draftText = "hello shadow draft"
	const draftDigest = "<redacted:len=18:sha256=e90f0a4b2b7a98d4>"

	seedInit := `
INSERT INTO projects (id, path, label, created_at) VALUES ('` + projID + `', '/tmp/p1', 'p1', '2026-12-08T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('` + botID + `', '` + projID + `', 'b1', 'claude', '[]', '{}', '` + maskedHookTok + `', '2026-12-08T00:00:00Z');
`
	initDir, _ := testdb.Fresh(t, seedInit)

	draftHash := sha256Prefix16(draftText)
	expectedDigest := "<redacted:len=18:sha256=" + draftHash + ">"
	_ = draftDigest

	draftTS := time.UnixMilli(1796723701000).UTC().Format("2006-01-02T15:04:05.000Z")

	seedFinal := seedInit + `
UPDATE bots SET model = 'opus' WHERE id = '` + botID + `';
INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES ('bot:` + botID + `', '` + expectedDigest + `', 1, '` + draftTS + `');
`
	finalDir, _ := testdb.Fresh(t, seedFinal)

	bundleDir := filepath.Join(t.TempDir(), "boot-1796723700000-99-0")
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	copySQLiteFile(t, db.Path(initDir), filepath.Join(bundleDir, shadow.InitDBFile))
	copySQLiteFile(t, db.Path(finalDir), filepath.Join(bundleDir, shadow.FinalDBFile))

	writeJSONL(t, filepath.Join(bundleDir, shadow.TraceFile), []any{
		map[string]any{
			"seq":         1,
			"kind":        "http",
			"ts_ms":       1796723701000,
			"pid":         99,
			"method":      "PUT",
			"path":        "/api/drafts/bot:" + botID,
			"req_headers": map[string]any{"x-am-token": "[REDACTED]", "content-type": "application/json"},
			"req_body":    map[string]any{"text": draftText, "client_id": "c1"},
			"status":      200,
			"res_body":    map[string]any{"key": "[REDACTED]", "rev": 1, "updated_at": draftTS},
		},
		map[string]any{
			"seq":         2,
			"kind":        "http",
			"ts_ms":       1796723701050,
			"pid":         99,
			"method":      "GET",
			"path":        "/api/drafts",
			"req_headers": map[string]any{"x-am-token": "[REDACTED]"},
			"status":      200,
			"res_body": map[string]any{
				"drafts": []map[string]any{
					{
						"key":        "[REDACTED]",
						"text":       expectedDigest,
						"rev":        1,
						"updated_at": draftTS,
					},
				},
			},
		},
		map[string]any{
			"seq":        3,
			"kind":       "ws_out",
			"ts_ms":      1796723701080,
			"pid":        99,
			"ws_seq":     1,
			"event_kind": "mem_updated",
			"data":       map[string]any{"rss_mb": 120},
		},
		map[string]any{
			"seq":        4,
			"kind":       "ws_out",
			"ts_ms":      1796723701100,
			"pid":        99,
			"ws_seq":     2,
			"event_kind": "draft_updated",
			"data": map[string]any{
				"key":        "[REDACTED]",
				"text":       expectedDigest,
				"rev":        1,
				"client_id":  "c1",
				"updated_at": draftTS,
			},
		},
		map[string]any{
			"seq":       5,
			"kind":      "hook",
			"ts_ms":     1796723702000,
			"pid":       99,
			"provider":  "claude",
			"event":     "Start",
			"bot":       botID,
			"stdin":     map[string]any{},
			"stdout":    map[string]any{},
			"exit_code": 0,
		},
		map[string]any{
			"seq":      6,
			"kind":     "herdr_write_intent",
			"ts_ms":    1796723702100,
			"pid":      99,
			"socket":   "/run/herdr.sock",
			"method":   "pane.send_keys",
			"params":   map[string]any{"pane_id": "p1", "keys": []string{"Enter"}},
			"is_write": true,
			"ok":       true,
			"result":   map[string]any{"ok": true},
		},
	})

	stateMachine := shadow.DriverFunc(func(ctx context.Context, env *shadow.Env, entry shadow.TraceEntry) (bool, error) {
		if entry.Kind != "hook" {
			return false, nil
		}
		if err := env.Core.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, "UPDATE bots SET model = 'opus' WHERE id = ?", botID)
			return err
		}); err != nil {
			return false, err
		}
		if err := env.Herdr.PaneSendKeys(ctx, ports.HostFence{HostID: "local", Generation: 1}, "s1", "p1", []string{"Enter"}); err != nil {
			return false, err
		}
		return true, nil
	})

	driver := shadow.NewP2HTTPDriver(shadow.P2HTTPDriverOptions{
		P2Groups:     "drafts",
		StateMachine: stateMachine,
	})
	rep, err := shadow.Run(context.Background(), shadow.RunOptions{
		BundleDir:       bundleDir,
		Driver:          driver,
		IgnoreDBColumns: []string{"composer_drafts.updated_at"},
		IgnoreWSFields:  []string{"updated_at"},
		RedactContent:   true,
	})
	if err != nil {
		t.Fatalf("shadow.Run zero-diff failed: %v", err)
	}
	if !rep.ZeroDiff || rep.DiffRate != 0 || !rep.Gate1Passed {
		t.Fatalf("expected 0-diff pass, got report:\n%s\ndiffs: http=%+v db=%+v ws=%+v herdr=%+v",
			shadow.FormatSummary(rep), rep.HTTP.Diffs, rep.DB.Diffs, rep.WS.Diffs, rep.Herdr.Diffs)
	}
	if rep.HTTP.GoOwned != 2 || rep.HTTP.Handled != 2 || rep.HTTP.Matched != 2 || rep.HTTP.CoverageRate != 1.0 {
		t.Fatalf("expected 2/2 Go-owned HTTP matched, got %+v", rep.HTTP)
	}
	if rep.DB.RowsCompared != 2 || rep.DB.RowsUntouched == 0 {
		t.Fatalf("expected only changed DB rows counted (2) and untouched separated, got %+v", rep.DB)
	}
	if rep.DB.IgnoredCells == 0 || len(rep.DB.IgnoredColumns) != 1 || rep.DB.IgnoredColumns[0] != "composer_drafts.updated_at" {
		t.Fatalf("expected ignored column reported, got %+v", rep.DB)
	}
	if rep.WS.Matched != 1 || rep.WS.BackgroundFiltered != 1 || rep.Herdr.Matched != 1 {
		t.Fatalf("expected ws=1 bg=1 herdr=1, got ws=%+v herdr=%+v", rep.WS, rep.Herdr)
	}
	summary := shadow.FormatSummary(rep)
	if !strings.Contains(summary, "[PASS]") || !strings.Contains(summary, "composer_drafts.updated_at") || !strings.Contains(summary, "mem_updated=1") {
		t.Fatalf("unexpected summary: %s", summary)
	}

	brokenStateMachine := shadow.DriverFunc(func(ctx context.Context, env *shadow.Env, entry shadow.TraceEntry) (bool, error) {
		if entry.Kind != "hook" {
			return false, nil
		}
		if err := env.Core.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, "UPDATE bots SET model = 'haiku' WHERE id = ?", botID)
			return err
		}); err != nil {
			return false, err
		}
		if err := env.Herdr.PaneSendKeys(ctx, ports.HostFence{HostID: "local", Generation: 1}, "s1", "p1", []string{"Escape"}); err != nil {
			return false, err
		}
		_, _ = env.Events.EmitPayload(ctx, "extra_unexpected_event", map[string]any{"x": 1})
		return true, nil
	})

	badDriver := shadow.NewP2HTTPDriver(shadow.P2HTTPDriverOptions{
		P2Groups:     "drafts",
		StateMachine: brokenStateMachine,
	})
	badRep, err := shadow.Run(context.Background(), shadow.RunOptions{
		BundleDir:       bundleDir,
		Driver:          badDriver,
		IgnoreDBColumns: []string{"composer_drafts.updated_at"},
		IgnoreWSFields:  []string{"updated_at"},
		RedactContent:   true,
		Gate1Threshold:  0.05,
	})
	if err != nil {
		t.Fatalf("shadow.Run intentional-diff failed: %v", err)
	}
	if badRep.ZeroDiff || badRep.Gate1Passed {
		t.Fatalf("expected Gate 1 failure on intentional diffs, got %+v", badRep)
	}
	if badRep.DB.RowsDiff != 1 || badRep.WS.Diff != 1 || badRep.Herdr.Diff != 1 {
		t.Fatalf("expected 1 diff each in db/ws/herdr, got db=%d ws=%d herdr=%d",
			badRep.DB.RowsDiff, badRep.WS.Diff, badRep.Herdr.Diff)
	}
	if badRep.DiffUnits != 3 || badRep.DiffRate <= 0.05 {
		t.Fatalf("unexpected diff metrics: units=%d total=%d rate=%f", badRep.DiffUnits, badRep.TotalUnits, badRep.DiffRate)
	}
	badSummary := shadow.FormatSummary(badRep)
	if !strings.Contains(badSummary, "[FAIL]") {
		t.Fatalf("expected [FAIL] in summary: %s", badSummary)
	}
}

func sha256Prefix16(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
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

func TestReadmarksWrongAtTimestampFailsGateAndSideEffectExcludedFromWS(t *testing.T) {
	const projID = "01M9AH6YTQB8PAERQ0Y7WVK400"
	const botID = "01M9AH6YTQB8PAERQ0Y7WVK401"
	const oldAt = "2026-11-01T00:00:00.000Z"
	const reqAt = "2026-12-01T00:00:00.000Z"
	const nowMS = int64(1796728800000)

	seedInit := `
INSERT INTO projects (id, path, label, created_at) VALUES ('` + projID + `', '/tmp/p', 'p', '2026-11-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('` + botID + `', '` + projID + `', 'b1', 'claude', '[]', '{}', '<sha256:0000000000000000000000000000000000000000000000000000000000000000>', '2026-11-01T00:00:00.000Z');
INSERT INTO bot_reads (bot_id, read_at, message_id) VALUES ('` + botID + `', '` + oldAt + `', '');
`
	seedFinal := `
INSERT INTO projects (id, path, label, created_at) VALUES ('` + projID + `', '/tmp/p', 'p', '2026-11-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('` + botID + `', '` + projID + `', 'b1', 'claude', '[]', '{}', '<sha256:0000000000000000000000000000000000000000000000000000000000000000>', '2026-11-01T00:00:00.000Z');
INSERT INTO bot_reads (bot_id, read_at, message_id) VALUES ('` + botID + `', '` + reqAt + `', '');
`
	initDir, _ := testdb.Fresh(t, seedInit)
	finalDir, _ := testdb.Fresh(t, seedFinal)

	bundleDir := filepath.Join(t.TempDir(), "boot-1796728800000-55-0")
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	copySQLiteFile(t, db.Path(initDir), filepath.Join(bundleDir, shadow.InitDBFile))
	copySQLiteFile(t, db.Path(finalDir), filepath.Join(bundleDir, shadow.FinalDBFile))

	writeJSONL(t, filepath.Join(bundleDir, shadow.TraceFile), []any{
		map[string]any{
			"seq":        1,
			"kind":       "ws_out",
			"ts_ms":      nowMS - 10,
			"pid":        55,
			"ws_seq":     1,
			"event_kind": "bot_read",
			"data":       map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": reqAt, "id": ""}, "unread": 0},
		},
		map[string]any{
			"seq":         2,
			"kind":        "http",
			"ts_ms":       nowMS,
			"pid":         55,
			"method":      "POST",
			"path":        "/api/bots/" + botID + "/read",
			"req_headers": map[string]any{"x-am-token": "[REDACTED]", "content-type": "application/json"},
			"req_body":    map[string]any{"at": reqAt},
			"status":      200,
			"res_body":    map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": reqAt, "id": ""}, "unread": 0},
		},
	})

	goodDriver := shadow.NewP2HTTPDriver(shadow.P2HTTPDriverOptions{P2Groups: "readmarks"})
	goodRep, err := shadow.Run(context.Background(), shadow.RunOptions{
		BundleDir:     bundleDir,
		Driver:        goodDriver,
		RedactContent: true,
	})
	if err != nil {
		t.Fatalf("readmarks good run failed: %v", err)
	}
	if !goodRep.ZeroDiff || !goodRep.Gate1Passed {
		t.Fatalf("expected 0-diff PASS for real readmarks handler, got:\n%s\ndiffs: http=%+v db=%+v ws=%+v",
			shadow.FormatSummary(goodRep), goodRep.HTTP.Diffs, goodRep.DB.Diffs, goodRep.WS.Diffs)
	}
	if goodRep.SideEffects["bot_read_seen"] != 1 {
		t.Fatalf("expected bot_read_seen recorded as side effect (not WS), got %+v", goodRep.SideEffects)
	}

	badDriver := shadow.DriverFunc(func(ctx context.Context, env *shadow.Env, entry shadow.TraceEntry) (bool, error) {
		if entry.Kind != "http" {
			return false, nil
		}
		now := env.Clock.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		if _, err := env.DB.ExecContext(ctx, "UPDATE bot_reads SET read_at = ? WHERE bot_id = ?", now, botID); err != nil {
			return false, err
		}
		_, _ = env.Events.EmitPayload(ctx, "bot_read", map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": now, "id": ""}, "unread": 0})
		body, _ := json.Marshal(map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": now, "id": ""}, "unread": 0})
		h, _ := entry.AsHTTP()
		env.RecordHTTP(shadow.CapturedHTTP{
			Seq:            entry.Seq,
			TSMs:           entry.TSMs,
			Method:         h.Method,
			Path:           h.Path,
			RouteOwnedByGo: true,
			RouteGroup:     "readmarks",
			ExpectedStatus: h.Status,
			ActualStatus:   http.StatusOK,
			ExpectedBody:   h.ResBody,
			ActualBody:     body,
		})
		return true, nil
	})

	badRep, err := shadow.Run(context.Background(), shadow.RunOptions{
		BundleDir:     bundleDir,
		Driver:        badDriver,
		RedactContent: true,
	})
	if err != nil {
		t.Fatalf("readmarks bad run failed: %v", err)
	}
	if badRep.Gate1Passed || badRep.ZeroDiff {
		t.Fatalf("expected Gate 1 FAIL when readmarks returns now instead of req.at, got:\n%s", shadow.FormatSummary(badRep))
	}
	if badRep.DB.RowsCompared != 1 || badRep.DB.RowsDiff != 1 {
		t.Fatalf("bot_reads row must be counted as changed & mismatched (not untouched), got %+v", badRep.DB)
	}
	if badRep.HTTP.Diff != 1 || badRep.WS.Diff == 0 {
		t.Fatalf("expected HTTP & WS diffs on wrong read_at, got http=%+v ws=%+v", badRep.HTTP, badRep.WS)
	}
}

func TestDefaultOptionsCleanPassDraftRevFailReadmarksNowFail(t *testing.T) {
	const projID = "01M9AH6YTQB8PAERQ0Y7WVK500"
	const botID = "01M9AH6YTQB8PAERQ0Y7WVK501"
	const draftText = "windowed draft"
	const oldAt = "2026-11-01T00:00:00.000Z"
	const reqAt = "2026-12-01T00:00:00.000Z"

	const anchorMS = int64(1796730000000)
	const rustWriteMS = int64(1796730000065)
	const httpDoneMS = int64(1796730000100)
	const readDoneMS = int64(1796730000200)

	rustWriteTS := time.UnixMilli(rustWriteMS).UTC().Format("2006-01-02T15:04:05.000Z")
	digest := "<redacted:len=14:sha256=" + sha256Prefix16(draftText) + ">"

	seedInit := `
INSERT INTO projects (id, path, label, created_at) VALUES ('` + projID + `', '/tmp/p', 'p', '2026-11-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('` + botID + `', '` + projID + `', 'b1', 'claude', '[]', '{}', '<sha256:0000000000000000000000000000000000000000000000000000000000000000>', '2026-11-01T00:00:00.000Z');
INSERT INTO bot_reads (bot_id, read_at, message_id) VALUES ('` + botID + `', '` + oldAt + `', '');
`
	seedFinal := seedInit + `
INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES ('bot:` + botID + `', '` + digest + `', 1, '` + rustWriteTS + `');
UPDATE bot_reads SET read_at = '` + reqAt + `' WHERE bot_id = '` + botID + `';
`
	initDir, _ := testdb.Fresh(t, seedInit)
	finalDir, _ := testdb.Fresh(t, seedFinal)

	bundleDir := filepath.Join(t.TempDir(), "boot-1796730000000-77-0")
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	copySQLiteFile(t, db.Path(initDir), filepath.Join(bundleDir, shadow.InitDBFile))
	copySQLiteFile(t, db.Path(finalDir), filepath.Join(bundleDir, shadow.FinalDBFile))

	writeJSONL(t, filepath.Join(bundleDir, shadow.TraceFile), []any{
		map[string]any{
			"seq":      1,
			"kind":     "herdr_read",
			"ts_ms":    anchorMS,
			"pid":      77,
			"socket":   "/s",
			"method":   "ping",
			"params":   map[string]any{},
			"is_write": false,
			"ok":       true,
			"result":   map[string]any{"version": "1.0"},
		},
		map[string]any{
			"seq":        2,
			"kind":       "ws_out",
			"ts_ms":      rustWriteMS + 5,
			"pid":        77,
			"ws_seq":     1,
			"event_kind": "draft_updated",
			"data":       map[string]any{"key": "[REDACTED]", "text": digest, "rev": 1, "client_id": "c1", "updated_at": rustWriteTS},
		},
		map[string]any{
			"seq":         3,
			"kind":        "http",
			"ts_ms":       httpDoneMS,
			"pid":         77,
			"method":      "PUT",
			"path":        "/api/drafts/bot:" + botID,
			"req_headers": map[string]any{"x-am-token": "[REDACTED]", "content-type": "application/json"},
			"req_body":    map[string]any{"text": draftText, "client_id": "c1"},
			"status":      200,
			"res_body":    map[string]any{"key": "[REDACTED]", "rev": 1, "updated_at": rustWriteTS},
		},
		map[string]any{
			"seq":        4,
			"kind":       "ws_out",
			"ts_ms":      readDoneMS - 5,
			"pid":        77,
			"ws_seq":     2,
			"event_kind": "bot_read",
			"data":       map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": reqAt, "id": ""}, "unread": 0},
		},
		map[string]any{
			"seq":         5,
			"kind":        "http",
			"ts_ms":       readDoneMS,
			"pid":         77,
			"method":      "POST",
			"path":        "/api/bots/" + botID + "/read",
			"req_headers": map[string]any{"x-am-token": "[REDACTED]", "content-type": "application/json"},
			"req_body":    map[string]any{"at": reqAt},
			"status":      200,
			"res_body":    map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": reqAt, "id": ""}, "unread": 0},
		},
	})

	cleanRep, err := shadow.Run(context.Background(), shadow.RunOptions{
		BundleDir:     bundleDir,
		Driver:        shadow.NewP2HTTPDriver(shadow.P2HTTPDriverOptions{P2Groups: "drafts,readmarks"}),
		RedactContent: true,
	})
	if err != nil {
		t.Fatalf("clean default run failed: %v", err)
	}
	if !cleanRep.ZeroDiff || !cleanRep.Gate1Passed {
		t.Fatalf("clean bundle must PASS under default options, got:\n%s\nhttp=%+v db=%+v ws=%+v",
			shadow.FormatSummary(cleanRep), cleanRep.HTTP.Diffs, cleanRep.DB.Diffs, cleanRep.WS.Diffs)
	}
	if len(cleanRep.Transparency.WriteTimestampWhitelist) == 0 || len(cleanRep.Transparency.AppliedTimestampWindows) == 0 {
		t.Fatalf("expected whitelist and applied windows listed in transparency, got %+v", cleanRep.Transparency)
	}

	revBugDriver := shadow.DriverFunc(func(ctx context.Context, env *shadow.Env, entry shadow.TraceEntry) (bool, error) {
		if entry.Kind != "http" {
			return false, nil
		}
		h, _ := entry.AsHTTP()
		if strings.HasPrefix(h.Path, "/api/drafts/") {
			now := env.Clock.Now().UTC().Format("2006-01-02T15:04:05.000Z")
			_, _ = env.DB.ExecContext(ctx, "INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES (?, ?, 2, ?)", "bot:"+botID, draftText, now)
			_, _ = env.Events.EmitPayload(ctx, "draft_updated", map[string]any{"key": "bot:" + botID, "text": draftText, "rev": 2, "client_id": "c1", "updated_at": now})
			body, _ := json.Marshal(map[string]any{"key": "bot:" + botID, "rev": 2, "updated_at": now})
			env.RecordHTTP(shadow.CapturedHTTP{
				Seq: entry.Seq, TSMs: entry.TSMs, Window: env.CurrentWindow(),
				Method: h.Method, Path: h.Path, RouteOwnedByGo: true, RouteGroup: "drafts", RoutePattern: "PUT /api/drafts/{key}",
				ExpectedStatus: h.Status, ActualStatus: 200, ExpectedBody: h.ResBody, ActualBody: body,
			})
			return true, nil
		}
		_, _ = env.DB.ExecContext(ctx, "UPDATE bot_reads SET read_at = ? WHERE bot_id = ?", reqAt, botID)
		_, _ = env.Events.EmitPayload(ctx, "bot_read", map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": reqAt, "id": ""}, "unread": 0})
		body, _ := json.Marshal(map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": reqAt, "id": ""}, "unread": 0})
		env.RecordHTTP(shadow.CapturedHTTP{
			Seq: entry.Seq, TSMs: entry.TSMs, Window: env.CurrentWindow(),
			Method: h.Method, Path: h.Path, RouteOwnedByGo: true, RouteGroup: "readmarks", RoutePattern: "POST /api/bots/{id}/read",
			ExpectedStatus: h.Status, ActualStatus: 200, ExpectedBody: h.ResBody, ActualBody: body,
		})
		return true, nil
	})
	revRep, err := shadow.Run(context.Background(), shadow.RunOptions{
		BundleDir:     bundleDir,
		Driver:        revBugDriver,
		RedactContent: true,
	})
	if err != nil {
		t.Fatalf("rev+1 run failed: %v", err)
	}
	if revRep.Gate1Passed || revRep.HTTP.Diff == 0 || revRep.DB.RowsDiff == 0 || revRep.WS.Diff == 0 {
		t.Fatalf("drafts rev+1 must FAIL Gate 1 under default options, got:\n%s", shadow.FormatSummary(revRep))
	}

	readNowDriver := shadow.DriverFunc(func(ctx context.Context, env *shadow.Env, entry shadow.TraceEntry) (bool, error) {
		if entry.Kind != "http" {
			return false, nil
		}
		h, _ := entry.AsHTTP()
		now := env.Clock.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		if strings.HasPrefix(h.Path, "/api/drafts/") {
			_, _ = env.DB.ExecContext(ctx, "INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES (?, ?, 1, ?)", "bot:"+botID, draftText, now)
			_, _ = env.Events.EmitPayload(ctx, "draft_updated", map[string]any{"key": "bot:" + botID, "text": draftText, "rev": 1, "client_id": "c1", "updated_at": now})
			body, _ := json.Marshal(map[string]any{"key": "bot:" + botID, "rev": 1, "updated_at": now})
			env.RecordHTTP(shadow.CapturedHTTP{
				Seq: entry.Seq, TSMs: entry.TSMs, Window: env.CurrentWindow(),
				Method: h.Method, Path: h.Path, RouteOwnedByGo: true, RouteGroup: "drafts", RoutePattern: "PUT /api/drafts/{key}",
				ExpectedStatus: h.Status, ActualStatus: 200, ExpectedBody: h.ResBody, ActualBody: body,
			})
			return true, nil
		}
		_, _ = env.DB.ExecContext(ctx, "UPDATE bot_reads SET read_at = ? WHERE bot_id = ?", now, botID)
		_, _ = env.Events.EmitPayload(ctx, "bot_read", map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": now, "id": ""}, "unread": 0})
		body, _ := json.Marshal(map[string]any{"bot_id": botID, "read_mark": map[string]any{"at": now, "id": ""}, "unread": 0})
		env.RecordHTTP(shadow.CapturedHTTP{
			Seq: entry.Seq, TSMs: entry.TSMs, Window: env.CurrentWindow(),
			Method: h.Method, Path: h.Path, RouteOwnedByGo: true, RouteGroup: "readmarks", RoutePattern: "POST /api/bots/{id}/read",
			ExpectedStatus: h.Status, ActualStatus: 200, ExpectedBody: h.ResBody, ActualBody: body,
		})
		return true, nil
	})
	readNowRep, err := shadow.Run(context.Background(), shadow.RunOptions{
		BundleDir:     bundleDir,
		Driver:        readNowDriver,
		RedactContent: true,
	})
	if err != nil {
		t.Fatalf("readmarks now run failed: %v", err)
	}
	if readNowRep.Gate1Passed || readNowRep.HTTP.Diff == 0 || readNowRep.DB.RowsDiff == 0 || readNowRep.WS.Diff == 0 {
		t.Fatalf("readmarks returning now must FAIL Gate 1 under default options, got:\n%s", shadow.FormatSummary(readNowRep))
	}
}
