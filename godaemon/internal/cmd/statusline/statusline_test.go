//go:build unix

package statusline

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSlimPayloadKeepsOnlyQuotaFields(t *testing.T) {
	v, ok := slimPayload(`{"session_id":"s","transcript_path":"/x","rate_limits":{"five_hour":{"used_percentage":3,"resets_at":1}},"model":{"id":"m"},"context_window":{"used_percentage":40},"cost":{"total_cost_usd":1}}`, "me | proj | 5h:12%")
	if !ok {
		t.Fatal("slimPayload rejected a valid object")
	}
	if v["hook_event_name"] != "StatusLine" {
		t.Errorf("hook_event_name = %v", v["hook_event_name"])
	}
	fiveHour := v["rate_limits"].(map[string]any)["five_hour"].(map[string]any)
	if fiveHour["used_percentage"].(json.Number).String() != "3" {
		t.Errorf("used_percentage = %v", fiveHour["used_percentage"])
	}
	if _, has := v["transcript_path"]; has {
		t.Error("transcript_path was kept")
	}
	if v["cost"].(map[string]any)["total_cost_usd"].(json.Number).String() != "1" {
		t.Errorf("cost = %v", v["cost"])
	}
	if v["status_line"] != "me | proj | 5h:12%" {
		t.Errorf("status_line = %v", v["status_line"])
	}
	if _, ok := slimPayload("not json", ""); ok {
		t.Error("non-JSON input was accepted")
	}
	if _, ok := slimPayload("[1]", ""); ok {
		t.Error("non-object input was accepted")
	}
	v, _ = slimPayload(`{"session_id":"s"}`, "  ")
	if _, has := v["status_line"]; has {
		t.Error("blank status line was kept")
	}
}

func TestUserCommandFromSettings(t *testing.T) {
	cases := []struct {
		text string
		want string
		ok   bool
	}{
		{`{"statusLine":{"type":"command","command":"sh /x/statusline-command.sh"}}`, "sh /x/statusline-command.sh", true},
		{`{"statusLine":{"type":"static","command":"x"}}`, "", false},
		{`{}`, "", false},
		{`{"statusLine":{"command":"/a/agents-managerd statusline --bot b"}}`, "", false},
	}
	for _, c := range cases {
		got, ok := statuslineCommandFromSettings([]byte(c.text))
		if got != c.want || ok != c.ok {
			t.Errorf("statuslineCommandFromSettings(%s) = %q, %v; want %q, %v", c.text, got, ok, c.want, c.ok)
		}
	}
}

func TestAUserCommandCannotEscapeTheDeadlineAfterClosingStdout(t *testing.T) {
	deadline := time.Now().Add(100 * time.Millisecond)
	started := time.Now()
	relayUserCommand("exec 1>&-; sleep 30", "{}", deadline, &bytes.Buffer{}, &bytes.Buffer{})
	if elapsed := time.Since(started); elapsed >= 10*time.Second {
		t.Errorf("statusline waited for a child after stdout closed: %v", elapsed)
	}
}

func TestUserCommandOutputIsBoundedWhileStdoutIsStillDrained(t *testing.T) {
	out, ok := runUserCommand("head -c 131072 /dev/zero | tr '\\000' x", "{}", time.Now().Add(60*time.Second), &bytes.Buffer{})
	if !ok {
		t.Fatal("command that exits on its own hit the deadline")
	}
	if len(out.bytes) != maxStatuslineOutput {
		t.Errorf("kept %d bytes, want %d", len(out.bytes), maxStatuslineOutput)
	}
	if !out.truncated {
		t.Error("truncated flag not set")
	}
	if !bytes.Equal(out.bytes, bytes.Repeat([]byte("x"), maxStatuslineOutput)) {
		t.Error("kept bytes are not the command's output")
	}
}

func TestOversizedStdinIsDetectedAndOnlyThePrefixIsKept(t *testing.T) {
	input := bytes.Repeat([]byte("x"), 32)
	kept, truncated, err := readCapped(bytes.NewReader(input), 16)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(kept, bytes.Repeat([]byte("x"), 16)) || !truncated {
		t.Errorf("readCapped(16) = %q, %v", kept, truncated)
	}
	kept, truncated, err = readCapped(bytes.NewReader(input), 32)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(kept, input) || truncated {
		t.Errorf("readCapped(32) = %q, %v", kept, truncated)
	}
}

func TestReadCappedTrimsIncompleteUTF8AtCap(t *testing.T) {
	input := "status 🙂"
	limit := len("status ") + 1
	kept, truncated, err := readCapped(strings.NewReader(input), limit)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated {
		t.Fatal("truncated flag not set")
	}
	if string(kept) != "status " {
		t.Errorf("kept %q, want %q", kept, "status ")
	}
}

func TestStatuslineOutputCannotEscapeItsJSONField(t *testing.T) {
	injected := "\"},\"provider\":\"grok\",\"payload\":{\"secret\":\"x\"}"
	payload, ok := slimPayload(`{"session_id":"s"}`, injected)
	if !ok {
		t.Fatal("slimPayload rejected a valid object")
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["status_line"] != injected {
		t.Errorf("status_line = %v", decoded["status_line"])
	}
	if _, has := decoded["provider"]; has {
		t.Error("provider leaked from the status line text")
	}
}

func TestSlimPayloadIsAStatuslineEventWhateverEventNameTheInputCarries(t *testing.T) {
	v, ok := slimPayload(`{"session_id":"s","hook_event_name":"Notification"}`, "")
	if !ok {
		t.Fatal("slimPayload rejected a valid object")
	}
	if v["hook_event_name"] != "StatusLine" {
		t.Errorf("hook_event_name = %v, want StatusLine", v["hook_event_name"])
	}
}

func TestOutputWrittenBeforeStdoutClosedIsKeptEvenIfTheCommandLingers(t *testing.T) {
	out, ok := runUserCommand("printf statusline; exec 1>&-; sleep 30", "{}", time.Now().Add(10*time.Second), &bytes.Buffer{})
	if !ok {
		t.Fatal("output was complete but the command was dropped")
	}
	if string(out.bytes) != "statusline" {
		t.Errorf("bytes = %q", out.bytes)
	}
	if out.truncated {
		t.Error("truncated flag set")
	}
}

func TestParseArgsRequiresBotAndAValidPort(t *testing.T) {
	cases := []struct {
		args []string
		rc   int
		ok   bool
	}{
		{[]string{"--bot", "b1"}, 0, true},
		{[]string{"--bot", "b1", "--port", "0", "--data-dir", "/d"}, 0, true},
		{[]string{"--port", "7788"}, 2, false},
		{[]string{"--bot", "b1", "--port", "70000"}, 2, false},
		{[]string{"--bot", "b1", "extra"}, 2, false},
	}
	for _, c := range cases {
		_, rc, ok := parseArgs(c.args, &bytes.Buffer{})
		if rc != c.rc || ok != c.ok {
			t.Errorf("parseArgs(%q) = %d, %v; want %d, %v", c.args, rc, ok, c.rc, c.ok)
		}
	}
}

func TestRunExitsZeroEvenWhenArgsAreBad(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"--port", "7788"},
		{"--bot", "b1", "--port", "70000"},
		{"--bot", "b1", "extra"},
	} {
		var stdout, stderr bytes.Buffer
		if rc := Run(args, strings.NewReader("{}"), &stdout, &stderr); rc != 0 {
			t.Errorf("Run(%q) = %d, want 0 (stderr %q)", args, rc, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("Run(%q) wrote %q to stdout", args, stdout.String())
		}
	}
}

func TestRunPostsThePayloadAndRelaysTheUserCommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"statusLine":{"type":"command","command":"printf 'me | 5h:12'"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)

	type received struct {
		path  string
		token string
		body  map[string]any
	}
	got := make(chan received, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got <- received{path: r.URL.Path, token: r.Header.Get("X-AM-Bot-Token"), body: body}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	var stdout, stderr bytes.Buffer
	stdin := strings.NewReader(`{"session_id":"s","transcript_path":"/x","rate_limits":{"five_hour":{"used_percentage":3}}}`)
	rc := Run([]string{"--bot", "b1", "--token", "tok", "--port", strconv.Itoa(port)}, stdin, &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("exit code %d, stderr %q", rc, stderr.String())
	}
	if stdout.String() != "me | 5h:12" {
		t.Errorf("stdout = %q", stdout.String())
	}

	select {
	case r := <-got:
		if r.path != "/hook/claude" || r.token != "tok" {
			t.Errorf("request path %q token %q", r.path, r.token)
		}
		if r.body["bot_id"] != "b1" || r.body["provider"] != "claude" {
			t.Errorf("body = %v", r.body)
		}
		payload := r.body["payload"].(map[string]any)
		if payload["hook_event_name"] != "StatusLine" || payload["status_line"] != "me | 5h:12" {
			t.Errorf("payload = %v", payload)
		}
		if _, has := payload["transcript_path"]; has {
			t.Error("transcript_path was posted")
		}
	default:
		t.Fatal("no POST reached the hook endpoint")
	}
}
