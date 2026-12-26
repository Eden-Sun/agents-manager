package hook

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGoldenRecordingIsOffWithoutTheEnvAndWritesARedactedLineWithIt(t *testing.T) {
	t.Setenv(envGoldenRecordDir, "")
	if goldenFromEnv() != nil {
		t.Fatal("recorder on without env")
	}
	rec := t.TempDir()
	t.Setenv(envGoldenRecordDir, rec)
	t.Setenv(envGoldenRedactContent, "")
	data := t.TempDir()
	payload := `{"hook_event_name":"Stop","prompt":"secret reply","session_id":"s-9"}`
	var stdout, stderr bytes.Buffer
	inner(Args{Provider: "claude", Bot: "b1", Token: "t", Port: 1, DataDir: data, Event: "Stop"}, strings.NewReader(payload), &stdout, &stderr)
	b, err := os.ReadFile(filepath.Join(rec, "hook.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(b), &line); err != nil {
		t.Fatalf("line = %s: %v", b, err)
	}
	if line["kind"] != "hook" || line["provider"] != "claude" || line["event"] != "Stop" || line["seq"] != float64(1) {
		t.Errorf("line = %v", line)
	}
	if line["bot"] != "b1" {
		t.Errorf("bot = %v", line["bot"])
	}
	stdinVal := line["stdin"].(map[string]any)
	if strings.Contains(string(b), "secret reply") {
		t.Error("content leaked into golden record")
	}
	if stdinVal["session_id"] != "s-9" {
		t.Errorf("session_id should stay: %v", stdinVal)
	}
	if !strings.Contains(stdinVal["prompt"].(string), "<redacted:len=") {
		t.Errorf("prompt not digested: %v", stdinVal)
	}
	if line["exit_code"] != float64(0) {
		t.Errorf("exit_code = %v", line["exit_code"])
	}
}

func TestRecordingPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	t.Setenv(envGoldenRecordDir, t.TempDir())
	g := goldenFromEnv()
	path := filepath.Join(g.dir, "hook.jsonl")
	for i := 1; i <= 2; i++ {
		if i == 2 {
			if err := os.Chmod(path, 0644); err != nil {
				t.Fatal(err)
			}
		}
		g.recordHook("test", "stop", "bot", "", "")
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("record %d: %v", i, info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil || bytes.Count(data, []byte("\n")) != i {
			t.Fatal("append", err)
		}
	}
}
