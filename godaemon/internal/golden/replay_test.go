package golden

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedactionMatchesW4GoldenRecord(t *testing.T) {
	botID := "01M980P9VF5M7PHQPFXGS57MA8"
	turnID := "01M980P9VF5M7PHQPFXGS57MA9"
	ts := "2026-12-07T10:24:32.123Z"
	raw := []byte(`{"bot_id":"` + botID + `","turn_id":"` + turnID + `","created_at":"` + ts + `","expires_at":1796635862,"hook_token":"super-secret","nested":{"api_key":"sk-123","content":"assistant reply body"}}`)

	got := NewNormalizer(true).RedactBody(raw).(map[string]any)
	if got["bot_id"] != "<ULID_1>" {
		t.Fatalf("bot_id=%v want <ULID_1>", got["bot_id"])
	}
	if got["turn_id"] != "<ULID_2>" {
		t.Fatalf("turn_id=%v want <ULID_2>", got["turn_id"])
	}
	if got["created_at"] != "<TS_1>" {
		t.Fatalf("created_at=%v want <TS_1>", got["created_at"])
	}
	if got["expires_at"] != "<EPOCH_1>" {
		t.Fatalf("expires_at=%v want <EPOCH_1>", got["expires_at"])
	}
	if got["hook_token"] != Redacted {
		t.Fatalf("hook_token=%v want %s", got["hook_token"], Redacted)
	}
	nested := got["nested"].(map[string]any)
	if nested["api_key"] != Redacted {
		t.Fatalf("api_key=%v want %s", nested["api_key"], Redacted)
	}
	c := nested["content"].(string)
	if !strings.HasPrefix(c, "<redacted:len=20:sha256=") {
		t.Fatalf("content=%q want redacted digest", c)
	}
}

func TestReplayZeroDiffAndKeyOrderIndependent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/healthz":
			_, _ = w.Write([]byte(`{"ok":true,"version":"0.3.3"}`))
		case "/api/state":
			_, _ = w.Write([]byte(`{"updated_at":"2026-12-07T14:00:00Z","bot_id":"01M980P9VF5M7PHQPFXGS57MA1","hook_token":"live-secret","items":[{"b":2,"a":1}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	recFile := filepath.Join(dir, "http.jsonl")
	lines := []string{
		`{"seq":1,"kind":"http","method":"GET","path":"/api/healthz","query":null,"req_headers":{},"req_body":null,"status":200,"res_headers":{},"res_body":{"version":"0.3.3","ok":true}}`,
		`{"seq":2,"kind":"http","method":"GET","path":"/api/state","query":null,"req_headers":{},"req_body":null,"status":200,"res_headers":{},"res_body":{"items":[{"a":1,"b":2}],"hook_token":"[REDACTED]","bot_id":"<ULID_9>","updated_at":"<TS_4>"}}`,
		`{"seq":3,"kind":"hook","provider":"claude","event":"Stop","bot":"<ULID_1>","stdin":null,"stdout":null,"exit_code":0}`,
	}
	if err := os.WriteFile(recFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := Replay(context.Background(), Options{
		InputPath:     recFile,
		BaseURL:       srv.URL,
		RedactContent: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 2 || rep.Passed != 2 || rep.Failed != 0 || rep.DiffRate != 0 {
		b, _ := json.MarshalIndent(rep, "", "  ")
		t.Fatalf("unexpected report: %s", b)
	}
}

func TestReplayDetectsMutatedFieldAndRespectsIgnore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"count":42,"meta":{"boot_id":"new-boot","tag":"changed"}}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	recFile := filepath.Join(dir, "http.jsonl")
	line := `{"seq":1,"kind":"http","method":"GET","path":"/api/check","query":null,"req_headers":{},"req_body":null,"status":200,"res_headers":{},"res_body":{"ok":true,"count":41,"meta":{"boot_id":"old-boot","tag":"orig"}}}`
	if err := os.WriteFile(recFile, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := Replay(context.Background(), Options{
		InputPath:     recFile,
		BaseURL:       srv.URL,
		RedactContent: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 1 || len(rep.Entries) != 1 || len(rep.Entries[0].Diffs) != 3 {
		b, _ := json.MarshalIndent(rep, "", "  ")
		t.Fatalf("expected 3 diffs, got: %s", b)
	}
	summary := FormatSummary(rep)
	if !strings.Contains(summary, "$.count") || !strings.Contains(summary, "$.meta.tag") {
		t.Fatalf("summary missing diff paths: %s", summary)
	}

	repIgnored, err := Replay(context.Background(), Options{
		InputPath:     recFile,
		BaseURL:       srv.URL,
		IgnoreFields:  []string{"count", "boot_id", "meta.tag"},
		RedactContent: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if repIgnored.Failed != 0 || repIgnored.DiffRate != 0 {
		b, _ := json.MarshalIndent(repIgnored, "", "  ")
		t.Fatalf("expected 0 diffs with ignore list, got: %s", b)
	}
}

func TestReplayDetectsStatusMismatchAndSkipsStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	recFile := filepath.Join(dir, "http.jsonl")
	lines := []string{
		`{"seq":1,"kind":"http","method":"GET","path":"/api/fail","query":null,"req_headers":{},"req_body":null,"status":200,"res_headers":{},"res_body":{"ok":true}}`,
		`{"seq":2,"kind":"http","method":"GET","path":"/stream","query":null,"req_headers":{},"req_body":null,"status":200,"res_headers":{},"res_body":{"omitted":true,"reason":"stream"}}`,
	}
	if err := os.WriteFile(recFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := Replay(context.Background(), Options{
		InputPath:     recFile,
		BaseURL:       srv.URL,
		RedactContent: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 1 || rep.Failed != 1 || rep.Skipped != 1 {
		b, _ := json.MarshalIndent(rep, "", "  ")
		t.Fatalf("unexpected report: %s", b)
	}
	if rep.Entries[0].Diffs[0].Path != "$status" {
		t.Fatalf("expected $status diff first, got %+v", rep.Entries[0].Diffs)
	}
}

func TestReplayCompareURLAndULIDMap(t *testing.T) {
	realBot := "01M980P9VF5M7PHQPFXGS57MA8"
	realProj := "01M980P9VF5M7PHQPFXGS57MA1"
	var seenGo, seenRust []string

	goSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenGo = append(seenGo, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/bots/"+realBot+"/messages" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"forbidden","reason":"bot_not_allowed"}`))
			return
		}
		_, _ = w.Write([]byte(`{"project_id":"` + realProj + `","items":[{"b":2,"a":1}]}`))
	}))
	defer goSrv.Close()

	rustSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRust = append(seenRust, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/bots/"+realBot+"/messages" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"reason":"bot_not_allowed","error":"forbidden"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"a":1,"b":2}],"project_id":"` + realProj + `"}`))
	}))
	defer rustSrv.Close()

	dir := t.TempDir()
	recFile := filepath.Join(dir, "http.jsonl")
	lines := []string{
		`{"seq":1,"kind":"http","method":"GET","path":"/api/bots/<ULID_30>/messages","query":"limit=50","req_headers":{},"req_body":null,"status":200,"res_headers":{},"res_body":{"stale":"from-user"}}`,
		`{"seq":2,"kind":"http","method":"GET","path":"/api/projects/<ULID_206>/schedules","query":"ref=<ULID_30>","req_headers":{},"req_body":null,"status":200,"res_headers":{},"res_body":{"stale":"old"}}`,
	}
	if err := os.WriteFile(recFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := Replay(context.Background(), Options{
		InputPath:     recFile,
		BaseURL:       goSrv.URL,
		CompareURL:    rustSrv.URL,
		ULIDMap:       map[string]string{"<ULID_30>": realBot, "<ULID_206>": realProj},
		RedactContent: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 2 || rep.Passed != 2 || rep.Failed != 0 {
		b, _ := json.MarshalIndent(rep, "", "  ")
		t.Fatalf("expected 2/2 passed in compare mode, got: %s", b)
	}
	if rep.Entries[0].ResolvedPath != "/api/bots/"+realBot+"/messages" {
		t.Fatalf("unexpected resolved_path: %q", rep.Entries[0].ResolvedPath)
	}
	wantURI := "/api/projects/" + realProj + "/schedules?ref=" + realBot
	if len(seenGo) != 2 || seenGo[1] != wantURI || len(seenRust) != 2 || seenRust[1] != wantURI {
		t.Fatalf("ULID substitution mismatch: go=%v rust=%v", seenGo, seenRust)
	}
}

func TestReplayFloatULPTolerance(t *testing.T) {
	base := 0.1 + 0.2
	oneULP := math.Nextafter(base, math.Inf(1))
	twoULP := math.Nextafter(oneULP, math.Inf(1))

	if !equalScalar(base, oneULP, 1) {
		t.Fatalf("expected 1 ULP to pass with tolerance 1")
	}
	if equalScalar(base, oneULP, 0) {
		t.Fatalf("expected 1 ULP to fail with tolerance 0")
	}
	if equalScalar(base, twoULP, 1) {
		t.Fatalf("expected 2 ULP to fail with tolerance 1")
	}
	if !equalScalar(json.Number("1.0"), json.Number("1.0000000000000002"), 1) {
		t.Fatalf("expected json.Number 1 ULP to pass")
	}
	if equalScalar(math.NaN(), math.NaN(), 1) {
		t.Fatalf("expected NaN to fail")
	}
}
