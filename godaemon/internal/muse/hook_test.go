package muse

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	session = "01a265dc-0c80-7863-bd76-13b0a3b82700"
	turn    = "01a265dc-2d9d-7aa2-9fc2-67e906bf7b10"
	prompt  = "Use your request_user_input tool to ask me: red or blue? Do nothing else."
	noTurn  = "01a265dc-0000-7000-8000-000000000000"

	stopFixture        = "../../../crates/am-base/tests/fixtures/muse/stop.json"
	startFixture       = "../../../crates/am-base/tests/fixtures/muse/session_start.json"
	submitFixture      = "../../../crates/am-base/tests/fixtures/muse/user_prompt_submit.json"
	postLLMCallFixture = "../../../crates/am-base/tests/fixtures/muse/post_llm_call.json"
	sessionLogFixture  = "../../../crates/am-base/tests/fixtures/muse/session.jsonl"
)

func parsed(t *testing.T, text string) map[string]any {
	t.Helper()
	v, err := serdejson.DecodeAny(text)
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func hookOf(t *testing.T, cfg map[string]any, event string) map[string]any {
	t.Helper()
	groups, ok := cfg[event].([]any)
	if !ok {
		t.Fatalf("%s is not subscribed", event)
	}
	return groups[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)
}

func TestHooksConfigSubscribesOnlyTheMappedEventsInClaudeShape(t *testing.T) {
	cmd := "/bin/agents-managerd hook muse --bot b1"
	cfg := HooksConfig(cmd, true)
	if got, want := slices.Sorted(maps.Keys(cfg)), strings.Fields("Interrupt Notification PostLLMCall SessionEnd SessionStart Stop StopFailure UserPromptSubmit"); !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got, want := hookOf(t, cfg, "Stop"), (map[string]any{"type": "command", "command": cmd, "timeout": 5}); !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if hookOf(t, cfg, "Interrupt")["async"] != true {
		t.Error("muse only loads an async Interrupt hook")
	}
}

func TestRemoteHooksLeaveOutTheLargeLLMCallEvent(t *testing.T) {
	cfg := HooksConfig("hook.sh muse b1 -", false)
	if _, ok := cfg["PostLLMCall"]; ok {
		t.Error("remote hooks must not subscribe PostLLMCall")
	}
	hookOf(t, cfg, "Stop")
}

func TestHookArgsPassOneConfigOverride(t *testing.T) {
	args, err := HookArgs("cmd", true)
	if err != nil || len(args) != 2 || args[0] != "-c" {
		t.Fatal(args, err)
	}
	key, raw, _ := strings.Cut(args[1], "=")
	want, err := serdejson.MarshalString(HooksConfig("cmd", true))
	if err != nil || key != "hooks" || raw != want {
		t.Errorf("%s=%s, want %s (%v)", key, raw, want, err)
	}
	parsed(t, raw)
}

func TestNormalizeAliasesTurnIDAsPromptIDAndIsIdempotent(t *testing.T) {
	p := parsed(t, readRepoFile(t, stopFixture))
	Normalize(p)
	if p["prompt_id"] != turn {
		t.Fatal(p)
	}
	once := maps.Clone(p)
	Normalize(p)
	if !reflect.DeepEqual(p, once) {
		t.Errorf("%v, want %v", p, once)
	}
	s := parsed(t, readRepoFile(t, startFixture))
	Normalize(s)
	if _, ok := s["prompt_id"]; ok {
		t.Error("an event without a turn must not get a prompt_id")
	}
}

func TestNormalizeKeepsOnlyUsageAndModelOfAnLLMCall(t *testing.T) {
	p := parsed(t, readRepoFile(t, postLLMCallFixture))
	if p["messages"] == nil || p["options"] == nil {
		t.Fatal("the fixture lost the fields this test drops")
	}
	usage := p["usage"]
	Normalize(p)
	if got, want := slices.Sorted(maps.Keys(p)), strings.Fields("hook_event_name model prompt_id session_id turn_id usage"); !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if !reflect.DeepEqual(p["usage"], usage) || p["model"] != "muse-spark-1.3" {
		t.Errorf("%v", p)
	}
}

func TestBackgroundThreadsAreFilteredAndMissingEnvIsNot(t *testing.T) {
	for _, c := range []struct {
		thread, session string
		want            bool
	}{
		{"01a265dc-89f3-7cd1-87d4-02b75bd0dc5f", session, true},
		{session, session, false},
		{"", session, false},
		{session, "", false},
		{" ", session, false},
	} {
		if IsBackgroundThread(c.thread, c.session) != c.want {
			t.Errorf("%+v", c)
		}
	}
}

func TestOnlyATruncatedLLMCallIsDroppedWhole(t *testing.T) {
	if !IsOversizedLLMCall(`{"hook_event_name":"PostLLMCall","messages":[`, true) ||
		IsOversizedLLMCall(`{"hook_event_name":"PostLLMCall"}`, false) ||
		IsOversizedLLMCall(`{"hook_event_name":"Stop","last_assistant_message":"`, true) {
		t.Error("only a truncated PostLLMCall is dropped")
	}
}

func TestDataDirPrefersAnAbsoluteXDGDataHome(t *testing.T) {
	home := "/home/u"
	for xdg, want := range map[string]string{"/x/data": "/x/data/muse", "relative": "/home/u/.local/share/muse", "": "/home/u/.local/share/muse"} {
		if got, ok := DataDir(xdg, &home); !ok || got != want {
			t.Errorf("%q: %q %v", xdg, got, ok)
		}
	}
	if got, ok := DataDir("", nil); ok {
		t.Errorf("no home gave %q", got)
	}
}

func TestPromptOfTurnReadsTheStartedRecordOfThatRunOnly(t *testing.T) {
	text := readRepoFile(t, sessionLogFixture)
	for _, tail := range []string{text, "ord\":1}}\n" + text} {
		if got, ok := PromptOfTurn(tail, turn); !ok || got != prompt {
			t.Errorf("%q %v", got, ok)
		}
	}
	if got, ok := PromptOfTurn(text, noTurn); ok {
		t.Errorf("another run's prompt was returned: %q", got)
	}
}

func museDirWithLog(t *testing.T, day, log string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "muse")
	s := filepath.Join(dir, "sessions", day, session)
	if err := os.MkdirAll(s, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s, "session.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSessionLogIsFoundUnderItsCreationDayAndRejectsPathTricks(t *testing.T) {
	dir := museDirWithLog(t, "2026/12/11", readRepoFile(t, sessionLogFixture))
	if err := os.MkdirAll(filepath.Join(dir, "sessions/2026/12/12"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, ok := SessionLog(dir, session); !ok || got != filepath.Join(dir, "sessions/2026/12/11", session, "session.jsonl") {
		t.Errorf("%q %v", got, ok)
	}
	for _, id := range []string{noTurn, "../../etc", "", strings.Repeat("a", 65)} {
		if got, ok := SessionLog(dir, id); ok {
			t.Errorf("%q found %q", id, got)
		}
	}
}

func TestSessionLogPrefersTheNewestDayAndSkipsWhatIsNotARegularFile(t *testing.T) {
	dir := museDirWithLog(t, "2026/09/30", "old")
	for _, day := range []string{"2026/10/02", "2025/12/31"} {
		p := filepath.Join(dir, "sessions", day, session)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "session.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "sessions/2026/11/01", session, "session.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions/2026/12"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := SessionLog(dir, session); got != filepath.Join(dir, "sessions/2026/10/02", session, "session.jsonl") {
		t.Errorf("%q", got)
	}
}

func TestSessionLogOnlyAcceptsAnIDMadeOfHexDigitsAndDashes(t *testing.T) {
	for id, want := range map[string]bool{
		"09afAF-":               true,
		strings.Repeat("f", 64): true,
		strings.Repeat("f", 65): false,
		"g0":                    false,
		"G0":                    false,
		"a_b":                   false,
		"a`b":                   false,
		"a@b":                   false,
		"..":                    false,
		"../11":                 false,
		".":                     false,
	} {
		dir := museDirWithLog(t, "2026/12/11", "")
		p := filepath.Join(dir, "sessions/2026/12/11", id)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "session.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, ok := SessionLog(dir, id); ok != want {
			t.Errorf("%q: %q %v, want %v", id, got, ok, want)
		}
	}
}

func TestEnrichWithoutAMuseDirNeverReadsTheWorkingDirectory(t *testing.T) {
	stop := parsed(t, readRepoFile(t, stopFixture))
	t.Chdir(museDirWithLog(t, "2026/12/11", readRepoFile(t, sessionLogFixture)))
	Enrich(stop, "")
	if _, ok := stop[CarriedUserText]; ok {
		t.Errorf("%v", stop)
	}
}

func TestEnrichCarriesTheUserTextOnStopOnly(t *testing.T) {
	dir := museDirWithLog(t, "2026/12/11", readRepoFile(t, sessionLogFixture))
	stop := parsed(t, readRepoFile(t, stopFixture))
	Enrich(stop, dir)
	if stop[CarriedUserText] != prompt || stop["prompt_id"] != turn {
		t.Errorf("%v", stop)
	}
	submit := parsed(t, readRepoFile(t, submitFixture))
	Enrich(submit, dir)
	if _, ok := submit[CarriedUserText]; ok {
		t.Error("only Stop carries the user text")
	}
	noDir := parsed(t, readRepoFile(t, stopFixture))
	Enrich(noDir, "")
	if _, ok := noDir[CarriedUserText]; ok || noDir["prompt_id"] != turn {
		t.Errorf("%v", noDir)
	}
}

func startedLine(text string) string {
	return `{"payload_type":"runtime.session","payload":{"kind":"run","run_id":"` + turn + `","event":{"kind":"started","prompt":"` + text + `"}}}` + "\n"
}

func TestEnrichReadsOnlyTheTailOfTheSessionLog(t *testing.T) {
	filler := strings.Repeat("中", sessionLogTail/3+1)
	for _, c := range []struct {
		log  string
		want any
	}{
		{filler + "\n" + startedLine("near the end"), "near the end"},
		{startedLine("too old") + filler, nil},
		{startedLine("too old") + strings.Repeat(" ", sessionLogTail-len(startedLine("too old"))), "too old"},
		{startedLine("too old") + strings.Repeat(" ", sessionLogTail-len(startedLine("too old"))+1), nil},
		{startedLine("bad \xff utf8"), "bad � utf8"},
		{startedLine("first") + startedLine("second"), "second"},
		{strings.Replace(startedLine("dup"), `"prompt":`, `"prompt":"earlier","prompt":`, 1), "dup"},
	} {
		stop := parsed(t, readRepoFile(t, stopFixture))
		Enrich(stop, museDirWithLog(t, "2026/12/11", c.log))
		if got := stop[CarriedUserText]; got != c.want {
			t.Errorf("log of %d bytes carried %v, want %v", len(c.log), got, c.want)
		}
	}
}

func TestEnrichLeavesThePayloadAloneWhenTheLogIsMissingOrBroken(t *testing.T) {
	full := readRepoFile(t, sessionLogFixture)
	good := museDirWithLog(t, "2026/12/11", full)
	for name, c := range map[string]struct{ dir, payload string }{
		"missing muse dir":   {filepath.Join(good, "nope"), readRepoFile(t, stopFixture)},
		"empty log":          {museDirWithLog(t, "2026/12/11", ""), readRepoFile(t, stopFixture)},
		"broken log":         {museDirWithLog(t, "2026/12/11", strings.ReplaceAll(full, "}\n", "\n")), readRepoFile(t, stopFixture)},
		"already carried":    {good, `{"hook_event_name":"Stop","session_id":"` + session + `","turn_id":"` + turn + `","prompt_id":"p","agm_user_text":null}`},
		"no session id":      {good, `{"hook_event_name":"Stop","turn_id":"` + turn + `","prompt_id":"p"}`},
		"turn id not a text": {good, `{"hook_event_name":"Stop","session_id":"` + session + `","turn_id":7}`},
		"no turn id":         {museDirWithLog(t, "2026/12/11", strings.Replace(startedLine("x"), turn, "", 1)), `{"hook_event_name":"Stop","session_id":"` + session + `"}`},
		"path in session id": {good, `{"hook_event_name":"Stop","session_id":"../` + session + `","turn_id":"` + turn + `","prompt_id":"p"}`},
	} {
		got, want := parsed(t, c.payload), parsed(t, c.payload)
		Normalize(want)
		Enrich(got, c.dir)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	for _, v := range []any{nil, "text", []any{"x"}} {
		Enrich(v, good)
	}
}

func TestEnrichSurvivesAnUnreadableLog(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := museDirWithLog(t, "2026/12/11", readRepoFile(t, sessionLogFixture))
	if err := os.Chmod(filepath.Join(dir, "sessions/2026/12/11", session, "session.jsonl"), 0); err != nil {
		t.Fatal(err)
	}
	stop := parsed(t, readRepoFile(t, stopFixture))
	Enrich(stop, dir)
	if _, ok := stop[CarriedUserText]; ok || stop["prompt_id"] != turn {
		t.Errorf("%v", stop)
	}
}
