package contract

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	selfProject = "01M9AH6YTQB8PAERQ0Y7WVK500"
	selfBot     = "01M9AH6YTQB8PAERQ0Y7WVK501"
	selfDraft   = "windowed draft"
	selfOldAt   = "2026-11-01T00:00:00.000Z"
	selfReqAt   = "2026-12-01T00:00:00.000Z"
	selfAnchor  = int64(1796730000000)
	selfWriteMS = int64(1796730000065)
	selfHTTPMS  = int64(1796730000100)
	selfReadMS  = int64(1796730000200)
)

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeTrace(t *testing.T, path string, lines []map[string]any) {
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

func writeSelfBundle(t *testing.T, dir string, finalRev int, kinds ...string) {
	t.Helper()
	sum := sha256.Sum256([]byte(selfDraft))
	digest := "<redacted:len=14:sha256=" + hex.EncodeToString(sum[:])[:16] + ">"
	writeTS := time.UnixMilli(selfWriteMS).UTC().Format("2006-01-02T15:04:05.000Z")
	seed := `
INSERT INTO projects (id, path, label, created_at) VALUES ('` + selfProject + `', '/tmp/p', 'p', '` + selfOldAt + `');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('` + selfBot + `', '` + selfProject + `', 'b1', 'claude', '[]', '{}', '<sha256:0000000000000000000000000000000000000000000000000000000000000000>', '` + selfOldAt + `');
INSERT INTO bot_reads (bot_id, read_at, message_id) VALUES ('` + selfBot + `', '` + selfOldAt + `', '');
`
	final := seed + `
INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES ('bot:` + selfBot + `', '` + digest + `', ` + strconv.Itoa(finalRev) + `, '` + writeTS + `');
UPDATE bot_reads SET read_at = '` + selfReqAt + `' WHERE bot_id = '` + selfBot + `';
`
	initDir, _ := testdb.Fresh(t, seed)
	finalDir, _ := testdb.Fresh(t, final)
	boot := filepath.Join(dir, "boot-1796730000000-77-0")
	if err := os.MkdirAll(boot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "current"), []byte("boot-1796730000000-77-0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	copyFile(t, db.Path(initDir), filepath.Join(boot, "init.sqlite3"))
	copyFile(t, db.Path(finalDir), filepath.Join(boot, "expected_final.sqlite3"))
	trace := []map[string]any{
		{"seq": 1, "kind": "herdr_read", "ts_ms": selfAnchor, "pid": 77, "socket": "/s", "method": "ping", "params": map[string]any{}, "is_write": false, "ok": true, "result": map[string]any{"version": "1.0"}},
		{"seq": 2, "kind": "ws_out", "ts_ms": selfWriteMS + 5, "pid": 77, "ws_seq": 1, "event_kind": "draft_updated",
			"data": map[string]any{"key": "[REDACTED]", "text": digest, "rev": 1, "client_id": "c1", "updated_at": writeTS}},
		{"seq": 3, "kind": "http", "ts_ms": selfHTTPMS, "pid": 77, "method": "PUT", "path": "/api/drafts/bot:" + selfBot,
			"req_headers": map[string]any{"x-am-token": "[REDACTED]", "content-type": "application/json"},
			"req_body":    map[string]any{"text": selfDraft, "client_id": "c1"}, "status": 200,
			"res_body": map[string]any{"key": "[REDACTED]", "rev": 1, "updated_at": writeTS}},
		{"seq": 4, "kind": "ws_out", "ts_ms": selfReadMS - 5, "pid": 77, "ws_seq": 2, "event_kind": "bot_read",
			"data": map[string]any{"bot_id": selfBot, "read_mark": map[string]any{"at": selfReqAt, "id": ""}, "unread": 0}},
		{"seq": 5, "kind": "http", "ts_ms": selfReadMS, "pid": 77, "method": "POST", "path": "/api/bots/" + selfBot + "/read",
			"req_headers": map[string]any{"x-am-token": "[REDACTED]", "content-type": "application/json"},
			"req_body":    map[string]any{"at": selfReqAt}, "status": 200,
			"res_body": map[string]any{"bot_id": selfBot, "read_mark": map[string]any{"at": selfReqAt, "id": ""}, "unread": 0}},
	}
	if len(kinds) > 0 {
		var kept []map[string]any
		for _, line := range trace {
			for _, k := range kinds {
				if line["kind"] == k {
					kept = append(kept, line)
				}
			}
		}
		trace = kept
	}
	writeTrace(t, filepath.Join(boot, "trace.jsonl"), trace)
}

func scenarioNamed(t *testing.T, name string) shadowScenario {
	t.Helper()
	for _, s := range shadowScenarios {
		if s.name == name {
			return s
		}
	}
	t.Fatalf("no scenario %s", name)
	return shadowScenario{}
}

func TestP3ShadowHarnessReplaysAndClassifiesBundles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeSelfBundle(t, filepath.Join(root, "p2-http"), 1)
	writeSelfBundle(t, filepath.Join(root, "claude-turn"), 1, "http", "ws_out")
	writeSelfBundle(t, filepath.Join(root, "interrupt"), 1, "http", "herdr_read", "ws_out")
	interrupt := scenarioNamed(t, "interrupt")
	interrupt.needs = []string{"http", "herdr_read", "ws_out"}

	clean := replayScenario(ctx, root, scenarioNamed(t, "p2-http"))
	if clean.Status != "zero_diff" || clean.Report == nil || clean.Report.TotalUnits == 0 {
		t.Fatalf("clean P2 bundle: %+v", clean)
	}
	if got := replayScenario(ctx, root, scenarioNamed(t, "claude-turn")); got.Status != "incomplete_bundle" || !strings.Contains(strings.Join(got.Missing, ","), "herdr_write_intent") {
		t.Fatalf("a claude-turn bundle without herdr writes must be flagged incomplete: %+v", got)
	}
	if got := replayScenario(ctx, root, interrupt); got.Status != "pending" || len(got.WaitsOn) == 0 {
		t.Fatalf("a complete bundle for an unwired scenario must stay pending: %+v", got)
	}
	if got := replayScenario(ctx, root, scenarioNamed(t, "codex-turn")); got.Status != "no_bundle" {
		t.Fatalf("a scenario with no recording must report no_bundle: %+v", got)
	}

	tampered := t.TempDir()
	writeSelfBundle(t, filepath.Join(tampered, "p2-http"), 2)
	broken := replayScenario(ctx, tampered, scenarioNamed(t, "p2-http"))
	if broken.Status != "diff" || broken.Report.DB.RowsDiff == 0 {
		t.Fatalf("a final DB that Go cannot reproduce must be reported as a diff: %+v", broken)
	}

	sum := summarize([]scenarioResult{clean, broken})
	want := float64(clean.Report.DiffUnits+broken.Report.DiffUnits) / float64(clean.Report.TotalUnits+broken.Report.TotalUnits)
	if sum.Replayed != 2 || sum.DiffRate != want || sum.DiffRate == 0 {
		t.Fatalf("summary %+v, want diff_rate %v", sum, want)
	}
}

func TestP3ShadowBundlesMustLiveOutsideTheRepoAndOutbox(t *testing.T) {
	if err := guardBundleRoot("fixtures"); err == nil {
		t.Fatal("a bundle root inside the repo must be refused")
	}
	outbox := t.TempDir()
	t.Setenv("AM_OUTBOX", outbox)
	if err := guardBundleRoot(filepath.Join(outbox, "bundles")); err == nil {
		t.Fatal("a bundle root inside the outbox must be refused")
	}
	if err := guardBundleRoot(t.TempDir()); err != nil {
		t.Fatalf("a private temp dir is fine: %v", err)
	}
}
