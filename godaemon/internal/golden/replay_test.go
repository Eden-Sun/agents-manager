package golden

import (
	"context"
	"encoding/json"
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
