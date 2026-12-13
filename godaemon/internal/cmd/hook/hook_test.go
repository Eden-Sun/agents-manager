package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const mib = 1024 * 1024

func freshDataDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sparse(t *testing.T, path string, length int64, tail []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(length - int64(len(tail))); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(tail); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestTheSpoolFollowsTheInjectedDataDir(t *testing.T) {
	dir := freshDataDir(t)
	spoolTo(dir, "b1", map[string]any{"event": "Stop"})
	line := readFile(t, filepath.Join(dir, "bots", "b1", "hook-spool.jsonl"))
	if !strings.Contains(line, `"event":"Stop"`) {
		t.Errorf("spool line = %s", line)
	}
	home := dataDirFrom("")
	if strings.HasPrefix(filepath.Join(home, "bots", "b1", "hook-spool.jsonl"), dir) {
		t.Error("沒注入時才回到預設目錄")
	}
	if dataDirFrom("/tmp/am-iso") != "/tmp/am-iso" {
		t.Error("env data dir")
	}
	if dataDirFrom("") == dataDirFrom("/x") || dataDirFrom("") == "" {
		t.Error("空字串當沒設")
	}
	if resolveDataDir("/tmp/am-iso") != "/tmp/am-iso" {
		t.Error("argv data dir")
	}
	if resolveDataDir("  ") != dataDirFrom(os.Getenv("AM_DATA_DIR")) {
		t.Error("沒給才看 env")
	}
}

func TestAChildPaneNeverReportsAsItsParent(t *testing.T) {
	if !isChildPane("proj-abc123", true) {
		t.Error("child")
	}
	if isChildPane("", false) {
		t.Error("unset")
	}
	if isChildPane("", true) {
		t.Error("empty")
	}
	if isChildPane("  ", true) {
		t.Error("blank")
	}
}

func TestPermanentRejectionsAreNotSpooled(t *testing.T) {
	if worthSpooling(409) || worthSpooling(410) {
		t.Error("409/410 spooled")
	}
	for _, c := range []int{401, 503, 500, 413} {
		if !worthSpooling(c) {
			t.Errorf("%d not spooled", c)
		}
	}
}

func TestExplicitTokenWinsOverEnv(t *testing.T) {
	t.Setenv("AM_HOOK_TOKEN", "env")
	if hookToken("cli") != "cli" {
		t.Error("explicit token")
	}
}

func TestEmptyTokenReadsEnvOrStaysEmpty(t *testing.T) {
	t.Setenv("AM_HOOK_TOKEN", "from-env")
	if hookToken("") != "from-env" {
		t.Error("env token")
	}
	t.Setenv("AM_HOOK_TOKEN", "")
	if hookToken("") != "" {
		t.Error("empty")
	}
}

func TestTheBodyNamesTheRunItsProcessWasStartedFor(t *testing.T) {
	run := "01RUN"
	with := hookBody("b1", "claude", map[string]any{"a": 1}, "2026-09-18T00:00:00.000Z", false, &run)
	if with["run_id"] != "01RUN" || with["bot_id"] != "b1" {
		t.Errorf("body = %v", with)
	}
	b, _ := json.Marshal(with)
	var parsed struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(b, &parsed); err != nil || parsed.RunID != "01RUN" {
		t.Errorf("round trip run_id = %q, %v", parsed.RunID, err)
	}
	for _, none := range []*string{nil, ptr(""), ptr("  ")} {
		without := hookBody("b1", "claude", map[string]any{}, "t", false, none)
		if _, has := without["run_id"]; has {
			t.Errorf("run_id present for %v", none)
		}
	}
}

func ptr(s string) *string { return &s }

func TestObjectPayloadPassesThrough(t *testing.T) {
	v := parsePayload(`{"a":1}`)
	if v["a"].(json.Number).String() != "1" {
		t.Errorf("a = %v", v["a"])
	}
}

func TestNonObjectJSONBecomesRaw(t *testing.T) {
	for in, want := range map[string]string{"[1,2]": "[1,2]", "not json": "not json", "": ""} {
		if got := parsePayload(in)["raw"]; got != want {
			t.Errorf("parsePayload(%q)[raw] = %v", in, got)
		}
	}
}

func TestTruncationRespectsCharBoundaries(t *testing.T) {
	s := "aa你好"
	if truncateUTF8(s, 4) != "aa" {
		t.Error("4")
	}
	if truncateUTF8(s, 5) != "aa你" {
		t.Error("5")
	}
	if truncateUTF8(s, 99) != s {
		t.Error("99")
	}
}

func TestAnAgyStopGetsItsEventNameAndTheReplyReadFromTheTranscript(t *testing.T) {
	dir := freshDataDir(t)
	tp := filepath.Join(dir, "transcript_full.jsonl")
	content := `{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>\nsay OK\n</USER_REQUEST>\n<ADDITIONAL_METADATA>x</ADDITIONAL_METADATA>"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"OK","input_tokens":11824}` + "\n"
	if err := os.WriteFile(tp, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	p := map[string]any{"conversationId": "c-1", "transcriptPath": tp, "fullyIdle": true}
	enrichAgyPayload(p, "Stop")
	if p["hookEventName"] != "Stop" || p["lastAssistantMessage"] != "OK" || p["lastUserMessage"] != "say OK" {
		t.Errorf("stop payload = %v", p)
	}
	if p["lastInputTokens"] != int64(11824) {
		t.Errorf("lastInputTokens = %v", p["lastInputTokens"])
	}

	p = map[string]any{"conversationId": "c-1", "transcriptPath": tp}
	enrichAgyPayload(p, "PreInvocation")
	if p["hookEventName"] != "PreInvocation" {
		t.Errorf("pre event = %v", p["hookEventName"])
	}
	if _, has := p["lastAssistantMessage"]; has {
		t.Error("PreInvocation got reply")
	}

	p = map[string]any{"transcriptPath": "/no/such/transcript_full.jsonl"}
	enrichAgyPayload(p, "Stop")
	if _, has := p["lastAssistantMessage"]; has {
		t.Error("missing transcript")
	}
	p = map[string]any{"transcriptPath": "/etc/passwd"}
	enrichAgyPayload(p, "Stop")
	if _, has := p["lastAssistantMessage"]; has {
		t.Error("只讀 .jsonl")
	}

	raw := `{"artifactDirectoryPath":"/tmp/d","conversationId":"d721","initialNumSteps":1,"invocationNum":0,"lastUserInput":"test_last_user_input_ping","modelName":"gemini-3.8-flash-low","transcriptPath":"/tmp/d/transcript_full.jsonl","workspacePaths":["/tmp/d"]}`
	fromFixture := parsePayload(raw)
	enrichAgyPayload(fromFixture, "PreInvocation")
	if fromFixture["hookEventName"] != "PreInvocation" || fromFixture["lastUserInput"] != "test_last_user_input_ping" {
		t.Errorf("fixture = %v", fromFixture)
	}

	fromPayloadEvent := map[string]any{"hookEventName": "PreInvocation", "cwd": "/path/to/workdir", "toolCall": map[string]any{"id": "call_abc"}}
	enrichAgyPayload(fromPayloadEvent, "")
	if fromPayloadEvent["hookEventName"] != "PreInvocation" || fromPayloadEvent["cwd"] != "/path/to/workdir" {
		t.Errorf("from payload event = %v", fromPayloadEvent)
	}

	wrongType := map[string]any{"conversationId": "c-1", "lastUserInput": json.Number("12345")}
	enrichAgyPayload(wrongType, "PreInvocation")
	if wrongType["hookEventName"] != "PreInvocation" || wrongType["lastUserInput"] != json.Number("12345") {
		t.Errorf("wrong type = %v", wrongType)
	}

	bom := parsePayload("\uFEFF" + `{"conversationId":"c-bom","hookEventName":"PreInvocation"}`)
	if bom["conversationId"] != "c-bom" || bom["hookEventName"] != "PreInvocation" {
		t.Errorf("bom = %v", bom)
	}
}

func TestTheSpoolDropsItsOldestFileFirstWhenTheTotalWouldPassTheCap(t *testing.T) {
	data := freshDataDir(t)
	bot := filepath.Join(data, "bots", "b1")
	if err := os.MkdirAll(bot, 0o700); err != nil {
		t.Fatal(err)
	}
	sparse(t, filepath.Join(bot, spoolReplay), 40*mib, []byte("old-a\n"))
	sparse(t, filepath.Join(bot, spoolClaim), 30*mib, []byte("mid-b\n"))
	if err := os.WriteFile(filepath.Join(bot, spoolName), []byte("new-c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spoolTo(data, "b1", map[string]any{"event": "Stop", "tag": "fresh"})
	if _, err := os.Stat(filepath.Join(bot, spoolReplay)); !os.IsNotExist(err) {
		t.Error("最舊的先丟")
	}
	if _, err := os.Stat(filepath.Join(bot, spoolClaim)); err != nil {
		t.Error("丟到夠了就停，中間那個不動")
	}
	active := readFile(t, filepath.Join(bot, spoolName))
	if !strings.Contains(active, "new-c") || !strings.Contains(active, `"tag":"fresh"`) {
		t.Errorf("active = %s", active)
	}
}

func TestWhenOnlyTheNewestFileIsOverTheCapItsOldestLinesGo(t *testing.T) {
	data := freshDataDir(t)
	bot := filepath.Join(data, "bots", "b1")
	if err := os.MkdirAll(bot, 0o700); err != nil {
		t.Fatal(err)
	}
	var tail bytes.Buffer
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&tail, "{\"n\":%d}\n", i)
	}
	sparse(t, filepath.Join(bot, spoolName), 64*mib, tail.Bytes())
	spoolTo(data, "b1", map[string]any{"event": "Stop", "tag": "fresh"})
	st, err := os.Stat(filepath.Join(bot, spoolName))
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() > 64*mib {
		t.Errorf("size %d over cap", st.Size())
	}
	text := readFile(t, filepath.Join(bot, spoolName))
	if !strings.HasSuffix(text, `"tag":"fresh"}`+"\n") {
		t.Error("新的那行一定在最後")
	}
	if !strings.Contains(text, "{\"n\":19999}\n") {
		t.Error("最新的舊行要留著")
	}
	if strings.Contains(text, "{\"n\":0}\n") {
		t.Error("最舊的舊行要丟掉")
	}
	if !strings.HasPrefix(text, "{\"n\":") {
		t.Error("從行邊界開始")
	}
}

func TestDroppedRecordsAreCountedCumulativelyAndLogged(t *testing.T) {
	data := freshDataDir(t)
	bot := filepath.Join(data, "bots", "b1")
	if err := os.MkdirAll(bot, 0o700); err != nil {
		t.Fatal(err)
	}
	sparse(t, filepath.Join(bot, spoolReplay), 40*mib, []byte("a\nb\nc\n"))
	sparse(t, filepath.Join(bot, spoolClaim), 30*mib, []byte("d\n"))
	spoolTo(data, "b1", map[string]any{"event": "Stop"})
	total, err := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(bot, spoolDropped))))
	if err != nil || total != 3 {
		t.Errorf("dropped = %d, %v", total, err)
	}
	log := readFile(t, filepath.Join(bot, "hook.log"))
	if !strings.Contains(log, "spool over cap") || !strings.Contains(log, spoolReplay) {
		t.Errorf("log = %s", log)
	}
}

func TestAKillGuardPassWithAReasonIsLoggedToHookLogAndACleanOneIsNot(t *testing.T) {
	data := freshDataDir(t)
	argsFor := func(command string) Args {
		payload, _ := json.Marshal(map[string]any{"toolCall": map[string]any{"args": map[string]any{"CommandLine": command}}})
		s := string(payload)
		return Args{Provider: "agy", Bot: "b1", Token: "t", Port: 1, DataDir: data, Event: "PreToolUse", PayloadArg: &s}
	}
	var stdout, stderr bytes.Buffer
	inner(argsFor("pkill -f next-server"), strings.NewReader(""), &stdout, &stderr)
	if _, err := os.Stat(filepath.Join(data, "bots", "b1", "hook.log")); !os.IsNotExist(err) {
		t.Error("乾淨的放行不寫 log")
	}
	inner(argsFor("pkill -f claude 'unterminated"), strings.NewReader(""), &stdout, &stderr)
	log := readFile(t, filepath.Join(data, "bots", "b1", "hook.log"))
	if !strings.Contains(log, "kill_guard:") || !strings.Contains(log, "解析失敗") {
		t.Errorf("log = %s", log)
	}
	if _, err := os.Stat(filepath.Join(data, "bots", "b1", spoolName)); !os.IsNotExist(err) {
		t.Error("守門不 spool")
	}
}

func TestPostDeliversTheBodyWithTheBotTokenHeader(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotToken string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotPath = r.URL.Path
		gotToken = r.Header.Get("X-AM-Bot-Token")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	data := freshDataDir(t)
	var stdout, stderr bytes.Buffer
	rc := Run([]string{"claude", "--bot", "b1", "--token", "tok", "--port", strconv.Itoa(port), "--data-dir", data}, strings.NewReader(`{"hook_event_name":"Stop","session_id":"s"}`), &stdout, &stderr)
	if rc != 0 || stdout.Len() != 0 {
		t.Fatalf("rc=%d stdout=%q stderr=%q", rc, stdout.String(), stderr.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/hook/claude" || gotToken != "tok" {
		t.Errorf("path %q token %q", gotPath, gotToken)
	}
	if gotBody["bot_id"] != "b1" || gotBody["provider"] != "claude" || gotBody["truncated"] != false {
		t.Errorf("body = %v", gotBody)
	}
	if gotBody["payload"].(map[string]any)["session_id"] != "s" {
		t.Errorf("payload = %v", gotBody["payload"])
	}
}

func TestACodexStopOverTheArgumentLimitIsSpooledIntact(t *testing.T) {
	data := freshDataDir(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	reply := strings.Repeat("x", 256*1024)
	payload := map[string]any{
		"hook_event_name": "Stop", "session_id": "stdin-session", "turn_id": "stdin-turn",
		"stop_hook_active": false, "last_assistant_message": reply,
	}
	encoded, _ := json.Marshal(payload)
	if len(encoded) <= 128*1024 || len(encoded) >= 1024*1024 {
		t.Fatalf("encoded size %d out of range", len(encoded))
	}
	var stdout, stderr bytes.Buffer
	rc := Run([]string{"codex", "--bot", "b-stdin", "--token", "fixture-only", "--port", strconv.Itoa(port), "--data-dir", data}, bytes.NewReader(encoded), &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("rc = %d", rc)
	}
	text := readFile(t, filepath.Join(data, "bots", "b-stdin", spoolName))
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 1 {
		t.Fatalf("lines = %d", len(lines))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &body); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(body["payload"]) != fmt.Sprint(payload) || body["truncated"] != false {
		t.Errorf("spooled body = %v", body)
	}
	if strings.Contains(stdout.String(), "stdin-session") {
		t.Error("stdout leaked payload")
	}
}

func TestParseArgsMatchesClapShapeAndExitCodes(t *testing.T) {
	cases := []struct {
		args []string
		rc   int
	}{
		{[]string{"claude", "--bot", "b1"}, 0},
		{[]string{"codex", "--bot=b1", "--port", "7790", "{}"}, 0},
		{[]string{"claude"}, 2},
		{[]string{"--bot", "b1"}, 2},
		{[]string{"claude", "--bot", "b1", "--port", "70000"}, 2},
		{[]string{"claude", "--bot", "b1", "--nope"}, 2},
		{[]string{"claude", "--bot"}, 2},
	}
	for _, c := range cases {
		var stderr bytes.Buffer
		_, rc, _ := parseArgs(c.args, &stderr)
		if rc != c.rc {
			t.Errorf("parseArgs(%q) rc = %d, want %d (%s)", c.args, rc, c.rc, stderr.String())
		}
	}
}

func TestRunExitsZeroEvenWhenArgsAreBad(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"claude"},
		{"--bot", "b1"},
		{"claude", "--bot", "b1", "--port", "70000"},
		{"claude", "--bot", "b1", "--nope"},
		{"claude", "--bot"},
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

func TestAClaudeHookExitsZeroWithNoOutputWhenTheDaemonIsUnreachable(t *testing.T) {
	data := freshDataDir(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	for _, event := range []string{"Stop", "UserPromptSubmit", "SessionStart", "Notification", "PostToolUse"} {
		var stdout, stderr bytes.Buffer
		payload := `{"hook_event_name":"` + event + `","session_id":"s","prompt":"hi"}`
		rc := Run([]string{"claude", "--bot", "b-down", "--token", "fixture-only", "--port", strconv.Itoa(port), "--data-dir", data}, strings.NewReader(payload), &stdout, &stderr)
		if rc != 0 || stdout.Len() != 0 {
			t.Errorf("%s: rc=%d stdout=%q: a non-zero exit (2 above all) or stdout would reach claude", event, rc, stdout.String())
		}
	}
}
