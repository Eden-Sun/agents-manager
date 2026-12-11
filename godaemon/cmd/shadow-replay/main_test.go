package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestShadowReplayCLIMissingBundleExits2(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run(context.Background(), nil, &out, &errBuf); code != 2 {
		t.Fatalf("got exit %d, want 2", code)
	}
}

func TestShadowReplayCLIEndToEnd(t *testing.T) {
	const botID = "01M9AH6YTQB8PAERQ0Y7WVK3A9"
	const projID = "01M9AH6YTQB8PAERQ0Y7WVK3A8"
	const draftText = "cli draft text"
	sum := sha256.Sum256([]byte(draftText))
	digest := "<redacted:len=14:sha256=" + hex.EncodeToString(sum[:])[:16] + ">"

	seedInit := `
INSERT INTO projects (id, path, label, created_at) VALUES ('` + projID + `', '/tmp/p2', 'p2', '2026-12-08T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, args_json, env_json, hook_token, created_at)
VALUES ('` + botID + `', '` + projID + `', 'b2', 'claude', '[]', '{}', '<sha256:0000000000000000000000000000000000000000000000000000000000000000>', '2026-12-08T00:00:00Z');
`
	initDir, _ := testdb.Fresh(t, seedInit)
	draftTS := time.UnixMilli(1796723801000).UTC().Format("2006-01-02T15:04:05.000Z")
	finalDir, _ := testdb.Fresh(t, seedInit+`INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES ('bot:`+botID+`', '`+digest+`', 1, '`+draftTS+`');`)

	bundleDir := filepath.Join(t.TempDir(), "boot-1796723800000-10-0")
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{
		{db.Path(initDir), filepath.Join(bundleDir, shadow.InitDBFile)},
		{db.Path(finalDir), filepath.Join(bundleDir, shadow.FinalDBFile)},
	} {
		raw, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pair[1], raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	traceLines := []map[string]any{
		{
			"seq":        1,
			"kind":       "ws_out",
			"ts_ms":      1796723800990,
			"pid":        10,
			"ws_seq":     1,
			"event_kind": "draft_updated",
			"data": map[string]any{
				"key":        "[REDACTED]",
				"text":       digest,
				"rev":        1,
				"client_id":  "cli",
				"updated_at": draftTS,
			},
		},
		{
			"seq":         2,
			"kind":        "http",
			"ts_ms":       1796723801000,
			"pid":         10,
			"method":      "PUT",
			"path":        "/api/drafts/bot:" + botID,
			"req_headers": map[string]any{"x-am-token": "[REDACTED]", "content-type": "application/json"},
			"req_body":    map[string]any{"text": draftText, "client_id": "cli"},
			"status":      200,
			"res_body":    map[string]any{"key": "[REDACTED]", "rev": 1, "updated_at": draftTS},
		},
	}
	var sb strings.Builder
	for _, l := range traceLines {
		raw, _ := json.Marshal(l)
		sb.Write(raw)
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(bundleDir, shadow.TraceFile), []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	jsonOut := filepath.Join(t.TempDir(), "report.json")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"--bundle", bundleDir,
		"--p2-groups", "drafts",
		"--ignore-db", "composer_drafts.updated_at",
		"--ignore-ws", "updated_at",
		"--strict",
		"--json-out", jsonOut,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("got exit %d, want 0; stderr=%s", code, stderr.String())
	}
	rawRep, err := os.ReadFile(jsonOut)
	if err != nil {
		t.Fatal(err)
	}
	var rep shadow.Report
	if err := json.Unmarshal(rawRep, &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.ZeroDiff || !rep.Gate1Passed || rep.DiffRate != 0 {
		t.Fatalf("unexpected CLI report: %+v", rep)
	}
}

func TestShadowReplayServesBuildSlotsFromTheShadowCopyOnly(t *testing.T) {
	t.Setenv("AM_BUILD_MAX_CONCURRENT", "")
	os.Unsetenv("AM_BUILD_MAX_CONCURRENT")
	const alive = `INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES ('alive', 'tok-a', NULL, 'test', 'local', 'held', '2026-12-08T00:00:00.000Z', '2026-12-08T00:00:00.000Z', '2099-01-01T00:00:00.000Z');`
	const dead = `INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES ('dead', 'tok-d', NULL, 'test', 'local', 'held', '2026-12-07T00:00:00.000Z', '2026-12-07T00:00:00.000Z', '2026-12-07T00:03:00.000Z');`
	tokSum := sha256.Sum256([]byte("tok-a"))
	initDir, _ := testdb.Fresh(t, alive+dead)
	finalDir, _ := testdb.Fresh(t, strings.Replace(alive, "'tok-a'", "'<sha256:"+hex.EncodeToString(tokSum[:])+">'", 1))
	liveDir, liveDB := testdb.Fresh(t, alive+dead)

	bundleDir := filepath.Join(t.TempDir(), "boot-1796723800000-10-0")
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{
		{db.Path(initDir), filepath.Join(bundleDir, shadow.InitDBFile)},
		{db.Path(finalDir), filepath.Join(bundleDir, shadow.FinalDBFile)},
	} {
		raw, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pair[1], raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resBody := `{"active":1,"cargo_jobs":2,"lease_ttl_secs":180,"max_concurrent":2,` +
		`"remote":{"checked_at":null,"enabled":false,"hosts":[],"reason":null,"remote_reachable":null,"target":null},"remote_runs":[],` +
		`"slots":[{"bot_id":null,"expires_at":"2099-01-01T00:00:00.000Z","holder":"alive","host":"local","last_seen":"2026-12-08T00:00:00.000Z","purpose":"test","since":"2026-12-08T00:00:00.000Z","status":"held"}],` +
		`"test_threads":8,"total_active":1,"total_waiting":0}`
	line, err := json.Marshal(map[string]any{
		"seq": 1, "kind": "http", "ts_ms": 1796723801000, "pid": 10,
		"method": "GET", "path": "/api/build-slots",
		"req_headers": map[string]any{"x-am-token": "[REDACTED]"},
		"status":      200, "res_body": json.RawMessage(resBody),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, shadow.TraceFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		groups   string
		wantCode int
	}{{"build", 0}, {"drafts", 1}} {
		jsonOut := filepath.Join(t.TempDir(), "report.json")
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"--bundle", bundleDir, "--live-data-dir", liveDir, "--p2-groups", c.groups, "--strict", "--json-out", jsonOut}, &stdout, &stderr)
		rawRep, err := os.ReadFile(jsonOut)
		if err != nil {
			t.Fatal(code, err, stderr.String())
		}
		var rep shadow.Report
		if err := json.Unmarshal(rawRep, &rep); err != nil {
			t.Fatal(err)
		}
		if code != c.wantCode {
			t.Fatalf("groups %s: exit %d, want %d; %s", c.groups, code, c.wantCode, rawRep)
		}
		if c.groups == "build" && (rep.HTTP.GoOwned != 1 || rep.HTTP.Handled != 1 || rep.HTTP.Matched != 1 || rep.HTTP.UnexpectedSkipped != 0 || !rep.ZeroDiff || len(rep.DB.Diffs) != 0) {
			t.Fatalf("Go serves the GET with Rust's body and reaps only the shadow copy's expired slot: %s", rawRep)
		}
		if c.groups != "build" && rep.HTTP.Handled != 0 {
			t.Fatalf("with the build group off the request is not Go's: %s", rawRep)
		}
	}
	var holders []string
	rows, err := liveDB.Query("SELECT holder FROM build_slots ORDER BY holder")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		holders = append(holders, h)
	}
	if strings.Join(holders, ",") != "alive,dead" {
		t.Fatal("the live database keeps its expired slot:", holders)
	}
}
