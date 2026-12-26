package setup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const stopPayload = `{"hook_event_name":"Stop","session_id":"s-1","transcript_path":"/tmp/t.jsonl","stop_hook_active":false}`

type sandbox struct {
	t        *testing.T
	dir, bot string
	root     string
}

func newSandbox(t *testing.T, withHerdr bool) *sandbox {
	return sandboxAt(t, withHerdr, hosts.RemoteRootFor("", false))
}

func sandboxAt(t *testing.T, withHerdr bool, root string) *sandbox {
	t.Helper()
	sb := &sandbox{t: t, dir: t.TempDir(), bot: "b-test", root: root}
	write(t, filepath.Join(sb.dir, "hook.sh"), RemoteHookSH(root), 0o755)
	if withHerdr {
		write(t, filepath.Join(sb.dir, "herdr"), "#!/bin/sh\n{ for a in \"$@\"; do printf '%s ' \"$a\"; done; printf '\\n'; } >> \"$AM_TEST_LOG\"\n", 0o755)
	}
	return sb
}

func (sb *sandbox) botDir() string { return filepath.Join(sb.dir, sb.root, "bots", sb.bot) }

func spoolFiles(botDir string) []string {
	files, _ := filepath.Glob(filepath.Join(botDir, "hook-spool.d", "*.json"))
	sort.Strings(files)
	return files
}

func spoolEvents(botDir string) string {
	var out strings.Builder
	for _, f := range spoolFiles(botDir) {
		data, _ := os.ReadFile(f)
		out.Write(data)
		if len(data) > 0 && data[len(data)-1] != '\n' {
			out.WriteByte('\n')
		}
	}
	legacy, _ := os.ReadFile(filepath.Join(botDir, "hook-spool.jsonl"))
	out.Write(legacy)
	return out.String()
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func (sb *sandbox) spool() []string { return nonEmptyLines(spoolEvents(sb.botDir())) }

func (sb *sandbox) read(name string) string {
	data, _ := os.ReadFile(filepath.Join(sb.botDir(), name))
	return string(data)
}

func (sb *sandbox) calls() []string {
	data, _ := os.ReadFile(filepath.Join(sb.dir, "herdr.log"))
	return nonEmptyLines(string(data))
}

func (sb *sandbox) waitCalls(n int) []string {
	deadline := time.Now().Add(5 * time.Second)
	for {
		calls := sb.calls()
		if len(calls) >= n || time.Now().After(deadline) {
			if len(calls) != n {
				sb.t.Fatalf("want %d herdr calls, got %q", n, calls)
			}
			return calls
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (sb *sandbox) command(argv []string, extra ...string) *exec.Cmd {
	c := exec.Command("/bin/sh", append([]string{filepath.Join(sb.dir, "hook.sh")}, argv...)...)
	c.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + sb.dir, "AM_TEST_LOG=" + filepath.Join(sb.dir, "herdr.log"), "HERDR_PANE_ID=p1", "HERDR_SESSION=am-test"}
	if _, err := os.Stat(filepath.Join(sb.dir, "herdr")); err == nil {
		c.Env = append(c.Env, "AM_REAL_HERDR="+filepath.Join(sb.dir, "herdr"))
	}
	c.Env = append(c.Env, extra...)
	return c
}

func (sb *sandbox) run(stdin string, argv []string, extra ...string) string {
	sb.t.Helper()
	c := sb.command(argv, extra...)
	c.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	c.Stdout = &out
	if err := c.Run(); err != nil {
		sb.t.Fatalf("the hook must always exit 0: %v", err)
	}
	return out.String()
}

func (sb *sandbox) claude(stdin string, extra ...string) {
	sb.t.Helper()
	sb.run(stdin, []string{"claude", sb.bot, "-"}, extra...)
}

type hookBody struct {
	RunID     string `json:"run_id"`
	Payload   any    `json:"payload"`
	Truncated bool   `json:"truncated"`
}

func strictBody(t *testing.T, line string) hookBody {
	t.Helper()
	var any_ any
	if err := serdejson.UnmarshalString(line, &any_); err != nil {
		t.Fatalf("spool line is not JSON serde would accept (%v): %.300s", err, line)
	}
	var b hookBody
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	if err := dec.Decode(&b); err != nil {
		t.Fatal(err)
	}
	return b
}

func (sb *sandbox) last() map[string]any {
	sb.t.Helper()
	lines := sb.spool()
	if len(lines) == 0 {
		sb.t.Fatal("nothing spooled")
	}
	p, _ := strictBody(sb.t, lines[len(lines)-1]).Payload.(map[string]any)
	return p
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := serdejson.MarshalString(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type obj = map[string]any

func jsonl(t *testing.T, lines ...any) string {
	var b strings.Builder
	for _, l := range lines {
		if s, ok := l.(string); ok {
			b.WriteString(s)
		} else {
			b.WriteString(mustJSON(t, l))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (sb *sandbox) transcript(lines ...any) string {
	path := filepath.Join(sb.dir, ".claude/projects/project/t.jsonl")
	write(sb.t, path, jsonl(sb.t, lines...), 0o644)
	return path
}

func stopFor(t *testing.T, path, event string) string {
	return mustJSON(t, obj{"hook_event_name": event, "session_id": "s-1", "transcript_path": path, "stop_hook_active": false, "last_assistant_message": "回覆 ✓"})
}

func userLine(content any, extra ...obj) obj {
	l := obj{"type": "user", "message": obj{"role": "user", "content": content}}
	for _, e := range extra {
		for k, v := range e {
			l[k] = v
		}
	}
	return l
}

var assistantLine = obj{"type": "assistant", "message": obj{"role": "assistant", "content": []any{obj{"type": "text", "text": "好"}}}}

var toolResultLine = userLine([]any{obj{"type": "tool_result", "content": "ok"}})

var humanOrigin = obj{"origin": obj{"kind": "human"}}

func absentKeys(t *testing.T, m map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := m[k]; ok {
			t.Errorf("%s must be absent: %v", k, m)
		}
	}
}

func TestHookCodexStopReadsLargeStdinAndReportsTheNativeSession(t *testing.T) {
	sb := newSandbox(t, true)
	payload := obj{"hook_event_name": "Stop", "session_id": "codex-stdin", "turn_id": "native-turn", "stop_hook_active": false, "last_assistant_message": strings.Repeat("x", 256*1024)}
	if out := sb.run(mustJSON(t, payload), []string{"codex", sb.bot, "-"}); out != "" {
		t.Fatal(out)
	}
	if len(sb.spool()) != 1 {
		t.Fatal("one event")
	}
	body := strictBody(t, sb.spool()[0])
	equal(t, body.Payload, payload)
	contains(t, sb.waitCalls(1)[0], "--state idle ", "--agent-session-id codex-stdin")
	if body.Truncated {
		t.Fatal("not truncated")
	}
}

func TestHookCodexLegacyArgvAndActiveStopKeepTheirSemantics(t *testing.T) {
	sb := newSandbox(t, false)
	legacy := `{"type":"agent-turn-complete","thread-id":"legacy","turn-id":"one","last-assistant-message":"reply"}`
	sb.run("", []string{"codex", sb.bot, "-", legacy})
	var want any
	if err := json.Unmarshal([]byte(legacy), &want); err != nil {
		t.Fatal(err)
	}
	equal(t, strictBody(t, sb.spool()[0]).Payload, want)
	sb.run(mustJSON(t, obj{"hook_event_name": "Stop", "session_id": "active", "turn_id": "two", "stop_hook_active": true}), []string{"codex", sb.bot, "-"})
	if len(sb.spool()) != 2 || len(sb.calls()) != 0 {
		t.Fatal(sb.spool(), sb.calls())
	}
}

func TestHookStopCarriesTheLastUserMessage(t *testing.T) {
	sb := newSandbox(t, false)
	path := sb.transcript(userLine("舊的一句"), userLine("現在部 \"demo\"\n第二行"), assistantLine, toolResultLine, userLine("meta", obj{"isMeta": true}))
	sb.claude(stopFor(t, path, "Stop"))
	p := sb.last()
	equal(t, p["agm_user_text"], "現在部 \"demo\"\n第二行")
	equal(t, p["last_assistant_message"], "回覆 ✓")
	equal(t, p["session_id"], "s-1")
	for _, c := range [][2]string{{"/Users/nobody/none.jsonl", "Stop"}, {path, "SessionStart"}} {
		other := newSandbox(t, false)
		other.claude(stopFor(t, c[0], c[1]))
		absentKeys(t, other.last(), "agm_user_text")
		equal(t, other.last()["session_id"], "s-1")
	}
}

func TestHookStopSkipsCompactSummariesAndCommandEchoes(t *testing.T) {
	sb := newSandbox(t, false)
	path := sb.transcript(userLine("跑完整測試", humanOrigin), assistantLine,
		userLine("This session is being continued from a previous conversation", obj{"isCompactSummary": true, "isVisibleInTranscriptOnly": true}),
		userLine("<command-name>/usage</command-name>"), userLine("子代理的提示", obj{"isSidechain": true}), assistantLine)
	sb.claude(stopFor(t, path, "Stop"))
	equal(t, sb.last()["agm_user_text"], "跑完整測試")
	equal(t, sb.last()["agm_origin_kind"], "human")
}

func TestHookCompactSessionStartCarriesTheLastBoundary(t *testing.T) {
	sb := newSandbox(t, false)
	idle := obj{"type": "system", "subtype": "informational", "content": "Compacted while idle, before the prompt cache expired"}
	path := sb.transcript(
		obj{"type": "system", "subtype": "compact_boundary", "compactMetadata": obj{"trigger": "manual", "preTokens": 5000}}, idle,
		obj{"type": "system", "subtype": "compact_boundary", "compactMetadata": obj{"trigger": "auto", "preTokens": 286047, "postTokens": 11362}},
		userLine("summary", obj{"isCompactSummary": true}), idle)
	payload := func(source string) string {
		return mustJSON(t, obj{"hook_event_name": "SessionStart", "source": source, "session_id": "s-1", "transcript_path": path})
	}
	sb.claude(payload("compact"))
	equal(t, sb.last()["agm_compact"], obj{"trigger": "auto", "idle": true, "pre_tokens": 286047, "post_tokens": 11362})
	sb.claude(payload("resume"))
	absentKeys(t, sb.last(), "agm_compact")
}

func TestHookStopCarriesTheFinishedAskRecords(t *testing.T) {
	sb := newSandbox(t, false)
	qs := []any{obj{"question": "拋單怎麼處理？", "header": "拋單倉庫", "options": []any{}}, obj{"question": "go API 放哪？", "header": "go API", "options": []any{}}}
	ask := func(id string) obj {
		return obj{"type": "assistant", "message": obj{"content": []any{obj{"type": "tool_use", "id": id, "name": "AskUserQuestion", "input": obj{"questions": qs}}}}}
	}
	result := func(id, at, content string, extra obj) obj {
		return obj{"type": "user", "timestamp": at, "message": obj{"content": []any{obj{"type": "tool_result", "tool_use_id": id, "content": content}}}, "toolUseResult": extra}
	}
	path := sb.transcript(ask("t1"),
		result("t1", "2026-10-02T08:34:54.635Z", "Your questions have been answered", obj{"questions": qs, "answers": obj{"拋單怎麼處理？": "拿掉\"拋單\"\n第二行", "go API 放哪？": "自訂：gateway"}, "annotations": obj{"go API 放哪？": obj{"notes": "備註"}}}),
		ask("t2"), result("t2", "2026-10-02T08:40:00.000Z", "The user did not answer the questions.", obj{"questions": qs}), ask("t3"))
	for _, event := range []string{"Stop", "StopFailure"} {
		sb.claude(stopFor(t, path, event))
		asks, _ := sb.last()["agm_asks"].([]any)
		if len(asks) != 2 {
			t.Fatalf("%s: %v", event, sb.last())
		}
		first, second := asks[0].(map[string]any), asks[1].(map[string]any)
		equal(t, first["id"], "t1")
		equal(t, first["at"], "2026-10-02T08:34:54.635Z")
		equal(t, first["items"].([]any)[0], obj{"question": "拋單怎麼處理？", "header": "拋單倉庫", "answer": "拿掉\"拋單\"\n第二行"})
		equal(t, first["items"].([]any)[1].(map[string]any)["notes"], "備註")
		equal(t, second["id"], "t2")
		for _, i := range second["items"].([]any) {
			equal(t, i.(map[string]any)["answer"], nil)
		}
	}
	for _, c := range [][2]string{{path, "SessionStart"}, {"/Users/nobody/none.jsonl", "Stop"}} {
		other := newSandbox(t, false)
		other.claude(stopFor(t, c[0], c[1]))
		absentKeys(t, other.last(), "agm_asks")
	}
	lone := newSandbox(t, false)
	path = lone.transcript(ask("t1"), `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"x"}]},"toolUseResult":{"answers":{"拋單怎麼處理？":"切斷 \ud83d"}}}`)
	lone.claude(stopFor(t, path, "Stop"))
	equal(t, lone.last()["session_id"], "s-1")
}

func TestHookLoneSurrogateInTheTranscriptNeverBreaksTheLine(t *testing.T) {
	sb := newSandbox(t, false)
	path := sb.transcript(`{"type":"user","message":{"role":"user","content":"貼上的字 \ud83d 被切斷"}}`)
	sb.claude(stopFor(t, path, "Stop"))
	equal(t, sb.last()["session_id"], "s-1")
	equal(t, sb.last()["last_assistant_message"], "回覆 ✓")
}

func TestHookStopCarriesWhoStartedTheTurn(t *testing.T) {
	human := userLine("現在部 demo", humanOrigin)
	wake := userLine("<task-notification>done</task-notification>", obj{"origin": obj{"kind": "task-notification"}})
	for _, c := range []struct {
		lines      []any
		text, kind any
	}{
		{[]any{human, assistantLine, toolResultLine}, "現在部 demo", "human"},
		{[]any{human, assistantLine, wake, toolResultLine}, nil, "task-notification"},
		{[]any{userLine("舊版")}, "舊版", nil},
	} {
		sb := newSandbox(t, false)
		sb.claude(stopFor(t, sb.transcript(c.lines...), "Stop"))
		p := sb.last()
		if c.text != nil {
			equal(t, p["agm_user_text"], c.text)
		}
		if c.kind != nil {
			equal(t, p["agm_origin_kind"], c.kind)
		} else {
			absentKeys(t, p, "agm_origin_kind")
		}
	}
}

func TestHookStopCarriesWhenTheStarterWasTyped(t *testing.T) {
	sb := newSandbox(t, false)
	path := sb.transcript(userLine("現在部 demo", humanOrigin, obj{"timestamp": "2026-11-22T01:21:00.000Z"}), assistantLine, userLine("定時檢查", obj{"timestamp": "2026-11-22T01:30:09.000Z"}))
	sb.claude(stopFor(t, path, "Stop"))
	equal(t, sb.last()["agm_origin_kind"], "human")
	equal(t, sb.last()["agm_origin_at"], "2026-11-22T01:21:00.000Z")
}

func TestHookStopReadsTheTranscriptInOnePythonRun(t *testing.T) {
	sb := newSandbox(t, false)
	shim := filepath.Join(sb.dir, "shim")
	count := filepath.Join(sb.dir, "py-transcript.count")
	write(t, filepath.Join(shim, "python3"), "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in *_am_transcript*) echo x >> '"+count+"';; esac; done\nexec /usr/bin/python3 \"$@\"\n", 0o755)
	sb.claude(stopFor(t, sb.transcript(userLine("只讀一次", humanOrigin)), "Stop"), "PATH="+shim+":/usr/bin:/bin")
	if n := len(nonEmptyLines(read(t, count))); n != 1 {
		t.Fatal(n)
	}
	equal(t, sb.last()["agm_user_text"], "只讀一次")
}

func TestHookSpoolsUnderItsOwnInstanceRoot(t *testing.T) {
	def := RemoteHookSH(hosts.RemoteRootFor("", false))
	contains(t, def, `DIR="$HOME/.config/agents-manager/bots/$BOT"`)
	if strings.Contains(def, "__AM_REMOTE_ROOT__") {
		t.Fatal("placeholder left")
	}
	for _, slug := range []string{"", "a1b2c3d4"} {
		sb := sandboxAt(t, false, hosts.RemoteRootFor(slug, slug != ""))
		sb.claude(stopPayload)
		contains(t, spoolEvents(sb.botDir()), `"Stop"`)
		if slug != "" && spoolEvents(filepath.Join(sb.dir, ".config/agents-manager/bots", sb.bot)) != "" {
			t.Fatal("isolated events reached the production spool")
		}
	}
}

func TestHookChildPaneNeverSpoolsAsItsParent(t *testing.T) {
	sb := newSandbox(t, true)
	sb.claude(stopPayload, "AM_CHILD_OF=parent-bot")
	if len(sb.spool()) != 0 || len(sb.calls()) != 0 {
		t.Fatal(sb.spool(), sb.calls())
	}
	sb.claude(stopPayload)
	if len(sb.spool()) != 1 {
		t.Fatal("a normal pane still sends")
	}
}

func dispatcherReaches(t *testing.T, home, slug string, env ...string) bool {
	t.Helper()
	root := hosts.RemoteRootFor(slug, slug != "")
	botDir := filepath.Join(home, root, "bots/b1")
	marker := filepath.Join(botDir, "called")
	_ = os.Remove(marker)
	write(t, filepath.Join(botDir, "hook.sh"), "#!/bin/sh\ntouch '"+marker+"'\n", 0o755)
	disp := filepath.Join(home, "dispatch-"+slug+".sh")
	write(t, disp, RemoteGrokDispatchSH(root, slug), 0o755)
	c := exec.Command("/bin/sh", disp)
	c.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + home, "AM_BOT_ID=b1", "AM_HOOK_TOKEN=t"}, env...)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(marker)
	return err == nil
}

func TestGrokDispatcherIgnoresAChildPane(t *testing.T) {
	home := t.TempDir()
	if dispatcherReaches(t, home, "", "AM_CHILD_OF=parent-bot") || !dispatcherReaches(t, home, "") {
		t.Fatal("child gate")
	}
}

func TestEachGrokDispatcherOnlyServesItsOwnInstance(t *testing.T) {
	home := t.TempDir()
	for _, c := range []struct {
		slug, pane string
		want       bool
	}{{"", "", true}, {"", "a1b2", false}, {"a1b2", "a1b2", true}, {"a1b2", "", false}, {"a1b2", "zzzz", false}} {
		var env []string
		if c.pane != "" {
			env = []string{"AM_INSTANCE=" + c.pane}
		}
		if got := dispatcherReaches(t, home, c.slug, env...); got != c.want {
			t.Errorf("%+v got %v", c, got)
		}
	}
	if GrokHooksFileFor("") != GrokHooksFile || GrokHooksFileFor("a1b2") != "agents-manager-a1b2.json" {
		t.Fatal("hooks file name")
	}
}

func TestNeitherGrokDispatcherPutsTheTokenOnTheCommandLine(t *testing.T) {
	for _, slug := range []string{"", "a1b2"} {
		remote := RemoteGrokDispatchSH(hosts.RemoteRootFor(slug, slug != ""), slug)
		local := LocalGrokDispatchSH("/x/agents-managerd", "/x/data", slug)
		for _, s := range []string{remote, local} {
			contains(t, s, `[ -n "$AM_HOOK_TOKEN" ]`)
			if _, after, ok := strings.Cut(s, "exec"); !ok || strings.Contains(after, "$AM_HOOK_TOKEN") {
				t.Fatal(s)
			}
		}
		contains(t, remote, `grok "$AM_BOT_ID" `+RemoteTokenSlot)
		if strings.Contains(local, "--token") {
			t.Fatal(local)
		}
	}
}

func TestHookNamesTheRunItsProcessWasStartedFor(t *testing.T) {
	sb := newSandbox(t, false)
	argv := []string{"claude", sb.bot, "tok"}
	sb.run(stopPayload, argv, "AM_RUN_ID=01RUNREMOTE")
	sb.run(stopPayload, argv, `AM_RUN_ID=01RUN"$(touch pwned)\x`)
	sb.run(stopPayload, argv)
	lines := sb.spool()
	if len(lines) != 3 {
		t.Fatal(lines)
	}
	for i, want := range []string{"01RUNREMOTE", "01RUNtouchpwnedx", ""} {
		if got := strings.TrimSpace(strictBody(t, lines[i]).RunID); got != want {
			t.Errorf("run id %d = %q", i, got)
		}
	}
}

func TestHookClaudeStopSpoolsThenReportsIdle(t *testing.T) {
	sb := newSandbox(t, true)
	if out := sb.run(stopPayload, []string{"claude", sb.bot, "tok"}); out != "" {
		t.Fatal(out)
	}
	if len(sb.spool()) != 1 {
		t.Fatal(sb.spool())
	}
	contains(t, sb.spool()[0], `"bot_id":"b-test"`, `"provider":"claude"`, `"hook_event_name":"Stop"`)
	c := sb.waitCalls(1)[0] + " "
	contains(t, c, "--session am-test ", "pane report-agent p1 ", "--source agents-manager:b-test ", "--agent claude ", "--state idle ", "--agent-session-id s-1", "--agent-session-path /tmp/t.jsonl")
	if strings.Contains(c, "--message") {
		t.Fatal(c)
	}
}

func TestHookClaudeStopFailureReportsIdle(t *testing.T) {
	sb := newSandbox(t, true)
	sb.run(`{"hook_event_name":"StopFailure","session_id":"sf-1","reason":"API Error: 500"}`, []string{"claude", sb.bot, "tok"})
	contains(t, sb.waitCalls(1)[0], "--state idle ", "--agent-session-id sf-1")
	contains(t, strings.Join(sb.spool(), "\n"), "StopFailure")
}

func TestHookReturnsBeforeAStalledHerdrReport(t *testing.T) {
	sb := newSandbox(t, true)
	write(t, filepath.Join(sb.dir, "herdr"), "#!/bin/sh\nprintf '%s\\n' \"$$\" > \"$HOME/herdr.pid\"\nexec sleep 120\n", 0o755)
	c := sb.command([]string{"codex", sb.bot, "-", `{"type":"agent-turn-complete","thread-id":"slow"}`})
	started := time.Now()
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if time.Since(started) > 8*time.Second {
		t.Fatal("hook waited for a blocked herdr report")
	}
	pidPath := filepath.Join(sb.dir, "herdr.pid")
	var pid int
	for deadline := time.Now().Add(5 * time.Second); pid == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		data, _ := os.ReadFile(pidPath)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
	}
	if pid == 0 {
		t.Fatal("the report still starts in the background")
	}
	if sleeper, err := os.FindProcess(pid); err == nil {
		_ = sleeper.Kill()
	}
	contains(t, strings.Join(sb.spool(), "\n"), "agent-turn-complete")
}

func TestHookNestedStopAndGrokShutdownDoNotReport(t *testing.T) {
	sb := newSandbox(t, true)
	sb.run(`{"hook_event_name":"Stop","stop_hook_active":true}`, []string{"claude", sb.bot, "tok"})
	sb.run(`{"hookEventName":"stop","reason":"shutdown"}`, []string{"grok", sb.bot, "tok"})
	if len(sb.spool()) != 2 || len(sb.calls()) != 0 {
		t.Fatal(sb.spool(), sb.calls())
	}
}

func TestHookGrokEndTurnReportsIdle(t *testing.T) {
	sb := newSandbox(t, true)
	sb.run(`{"hookEventName":"stop","reason":"end_turn","sessionId":"g-9"}`, []string{"grok", sb.bot, "tok"})
	contains(t, sb.waitCalls(1)[0], "--agent grok ", "--state idle ", "--agent-session-id g-9")
}

func TestHookPlaceholderTokenSlotChangesNothing(t *testing.T) {
	sb := newSandbox(t, true)
	if out := sb.run(stopPayload, []string{"claude", sb.bot, RemoteTokenSlot}); out != "" {
		t.Fatal(out)
	}
	contains(t, sb.spool()[0], `"bot_id":"b-test"`)
	if len(sb.spool()) != 1 || strings.Contains(sb.spool()[0], "tok") {
		t.Fatal(sb.spool())
	}
	sb.waitCalls(1)
	sb.run("", []string{"codex", sb.bot, RemoteTokenSlot, `{"type":"agent-turn-complete","thread-id":"c-4"}`})
	if len(sb.spool()) != 2 {
		t.Fatal(sb.spool())
	}
	contains(t, sb.waitCalls(2)[1], "--agent-session-id c-4")
}

func TestHookCodexTakesThePayloadFromArgv(t *testing.T) {
	sb := newSandbox(t, true)
	sb.run("", []string{"codex", sb.bot, "tok", `{"type":"agent-turn-complete","thread-id":"c-3"}`})
	contains(t, strings.Join(sb.spool(), "\n"), "agent-turn-complete")
	contains(t, sb.waitCalls(1)[0], "--state idle ", "--agent-session-id c-3")
}

func TestRemoteMuseHookUsesTheRunEnvFile(t *testing.T) {
	sb := newSandbox(t, true)
	envFile := filepath.Join(sb.dir, "run-from-file")
	write(t, envFile, "HERDR_PANE_ID=muse-pane\nHERDR_SESSION=muse-session\nAM_RUN_ID=wrong-run\n", 0o600)
	sb.run(`{"hook_event_name":"SessionStart","session_id":"muse-session-id"}`,
		[]string{"muse", sb.bot, RemoteTokenSlot, envFile}, "HERDR_PANE_ID=", "HERDR_SESSION=", "AM_RUN_ID=old-run")
	spool := sb.spool()
	if len(spool) != 1 {
		t.Fatalf("want one spooled event, got %q", spool)
	}
	if body := strictBody(t, spool[0]); body.RunID != "run-from-file" {
		t.Errorf("spooled run = %q, want the env file's basename", body.RunID)
	}
	contains(t, sb.waitCalls(1)[0], "--session muse-session pane report-agent-session muse-pane ", "--agent-session-id muse-session-id")
}

func TestHookSessionStartOnlyReportsTheSession(t *testing.T) {
	sb := newSandbox(t, true)
	sb.run(`{"hook_event_name":"SessionStart","session_id":"s-2"}`, []string{"claude", sb.bot, "tok"})
	c := sb.waitCalls(1)[0]
	contains(t, c, "pane report-agent-session p1 ")
	if strings.Contains(c, "--state") || len(sb.spool()) != 1 {
		t.Fatal(c)
	}
}

func TestHookEventHintsIgnoreNestedFields(t *testing.T) {
	sb := newSandbox(t, true)
	argv := []string{"claude", sb.bot, "tok"}
	sb.run(`{"metadata":{"hook_event_name":"Stop","session_id":"nested"},"hook_event_name":"PostToolUse"}`, argv)
	sb.run(`{"hook_event_name":"Stop"`, argv)
	if len(sb.calls()) != 0 {
		t.Fatal(sb.calls())
	}
	sb.run(" \n {\"hook_event_name\":\"SessionStart\",\"session_id\":\"s-start\"} \n", argv)
	contains(t, sb.waitCalls(1)[0], "pane report-agent-session p1 ", "--agent-session-id s-start")
	sb.run(`{"hook_event_name":"Stop"}`, argv)
	second := sb.waitCalls(2)[1]
	contains(t, second, "--state idle ")
	if strings.Contains(second, "--agent-session-id") || len(sb.spool()) != 4 {
		t.Fatal(second, sb.spool())
	}
	for _, l := range sb.spool() {
		strictBody(t, l)
	}
}

func TestHookRepairsInvalidUTF8(t *testing.T) {
	sb := newSandbox(t, false)
	sb.claude("{\"hook_event_name\":\"PostToolUse\",\"bad\":\"before\xffafter\"}")
	body := strictBody(t, sb.spool()[0])
	equal(t, body.Payload.(map[string]any)["bad"], "before�after")
	if body.Truncated || len(sb.spool()) != 1 {
		t.Fatal(body)
	}
}

func TestHookKeepsSurrogatePairsAndRepairsLoneOnes(t *testing.T) {
	sb := newSandbox(t, false)
	sb.claude(`{"hook_event_name":"PostToolUse","pair":"😀","lone":"\ud83d"}`)
	equal(t, sb.last()["pair"], "😀")
	equal(t, sb.last()["lone"], "�")
}

func TestHookEmptyPayloadIsJSONNull(t *testing.T) {
	sb := newSandbox(t, false)
	sb.claude("")
	if body := strictBody(t, sb.spool()[0]); body.Payload != nil {
		t.Fatal(body)
	}
}

func TestHookWithoutHerdrSpoolsAndSaysSo(t *testing.T) {
	sb := newSandbox(t, false)
	if out := sb.run(stopPayload, []string{"claude", sb.bot, "tok"}); out != "" || len(sb.spool()) != 1 {
		t.Fatal(out, sb.spool())
	}
	contains(t, sb.read("hook.log"), "herdr not found; spooled only")
}

func TestHookParallelLargeHooksStayOneJSONEach(t *testing.T) {
	sb := newSandbox(t, false)
	payload := `{"hook_event_name":"PostToolUse","blob":"` + strings.Repeat("y", 20_000) + `"}`
	var kids []*exec.Cmd
	for i := range 24 {
		c := sb.command([]string{"claude", sb.bot, "-"}, fmt.Sprintf("AM_RUN_ID=r%d", i))
		c.Stdin = strings.NewReader(payload)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		kids = append(kids, c)
	}
	for _, c := range kids {
		if err := c.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	lines := sb.spool()
	if len(lines) != 24 {
		t.Fatal(len(lines))
	}
	for _, l := range lines {
		b := strictBody(t, l)
		if p := b.Payload.(map[string]any); len(p["blob"].(string)) != 20_000 || b.Truncated {
			t.Fatal("damaged line")
		}
	}
	if _, err := os.Stat(filepath.Join(sb.botDir(), "hook-spool.jsonl")); err == nil {
		t.Fatal("the shared jsonl is no longer appended")
	}
}

func TestHookWrapsATruncatedObject(t *testing.T) {
	sb := newSandbox(t, false)
	sb.claude(`{"hook_event_name":"Stop","blob":"` + strings.Repeat("a", 1_100_000))
	body := strictBody(t, sb.spool()[0])
	raw, _ := body.Payload.(map[string]any)["raw"].(string)
	if !body.Truncated || !strings.HasPrefix(raw, "{") || !strings.Contains(raw, "hook_event_name") || len(raw) > 1_048_576+8 {
		t.Fatal(body.Truncated, len(raw))
	}
}

func TestHookKeepsTheSpoolPrivate(t *testing.T) {
	sb := newSandbox(t, false)
	c := exec.Command("/bin/sh", "-c", "umask 022; exec "+hosts.SHQuote(filepath.Join(sb.dir, "hook.sh"))+" claude "+sb.bot+" -")
	c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + sb.dir}
	c.Stdin = strings.NewReader(stopPayload)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	files := spoolFiles(sb.botDir())
	if len(files) != 1 || modeOf(t, files[0]) != 0o600 {
		t.Fatal(files)
	}
	for _, dir := range []string{sb.botDir(), filepath.Join(sb.botDir(), "hook-spool.d"), filepath.Join(sb.dir, ".config/agents-manager/bots")} {
		if modeOf(t, dir) != 0o700 {
			t.Error(dir, modeOf(t, dir))
		}
	}
}

func TestHookStatuslineKeepsTheUsersUmask(t *testing.T) {
	sb := newSandbox(t, true)
	write(t, filepath.Join(sb.dir, ".claude/settings.json"), `{"statusLine":{"type":"command","command":"umask"}}`, 0o644)
	out := sb.run(`{"cost":{"a":1}}`, []string{"statusline", sb.bot, "-"})
	baseline, err := exec.Command("/bin/sh", "-c", "umask").Output()
	if err != nil || strings.TrimSpace(out) != strings.TrimSpace(string(baseline)) {
		t.Fatal(out, string(baseline))
	}
	if modeOf(t, filepath.Join(sb.botDir(), "hook-status.json")) != 0o600 {
		t.Fatal("slot mode")
	}
}

func TestHookStatuslineOverwritesOneSlotAndRunsTheUserCommand(t *testing.T) {
	sb := newSandbox(t, true)
	write(t, filepath.Join(sb.dir, ".claude/settings.json"), `{"statusLine":{"type":"command","command":"printf USERLINE"}}`, 0o644)
	sb.run(`{"cost":{"a":1}}`, []string{"statusline", sb.bot, "tok"})
	if out := sb.run(`{"cost":{"b":2}}`, []string{"statusline", sb.bot, "tok"}); out != "USERLINE" {
		t.Fatal(out)
	}
	slot := sb.read("hook-status.json")
	if len(nonEmptyLines(slot)) != 1 || !strings.HasPrefix(slot, `{"hook_event_name":"StatusLine","status_line":"USERLINE","cost":{"b":2}}`) || len(sb.spool()) != 0 || len(sb.calls()) != 0 {
		t.Fatal(slot, sb.spool(), sb.calls())
	}
}

func TestHookSeqIsStrictlyIncreasing(t *testing.T) {
	sb := newSandbox(t, true)
	sb.run(stopPayload, []string{"claude", sb.bot, "tok"})
	sb.waitCalls(1)
	sb.run(stopPayload, []string{"claude", sb.bot, "tok"})
	var seqs []uint64
	for _, c := range sb.waitCalls(2) {
		_, after, _ := strings.Cut(c, " --seq ")
		n, err := strconv.ParseUint(strings.Fields(after)[0], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, n)
	}
	if seqs[1] <= seqs[0] {
		t.Fatal(seqs)
	}
}

func TestHookWithoutAPaneIDOnlySpools(t *testing.T) {
	sb := newSandbox(t, true)
	sb.run(stopPayload, []string{"claude", sb.bot, "tok"}, "HERDR_PANE_ID=")
	if len(sb.spool()) != 1 || len(sb.calls()) != 0 {
		t.Fatal(sb.spool(), sb.calls())
	}
}

func TestHookReadsOnlyThisBotsTranscript(t *testing.T) {
	home := t.TempDir()
	own, other := filepath.Join(home, "own"), filepath.Join(home, "other")
	line := func(text string) string {
		return `{"type":"user","message":{"content":"` + text + `"},"origin":{"kind":"human"}}`
	}
	ownFile := filepath.Join(own, "projects/own.jsonl")
	foreign := filepath.Join(other, "projects/other.jsonl")
	defaultFile := filepath.Join(home, ".claude/projects/default.jsonl")
	nested := filepath.Join(own, "projects/nested")
	write(t, ownFile, line("OWN-TEXT"), 0o644)
	write(t, foreign, line("FOREIGN-TEXT"), 0o644)
	write(t, defaultFile, line("DEFAULT-TEXT"), 0o644)
	write(t, filepath.Join(nested, "nested.jsonl"), line("NESTED-TEXT"), 0o644)
	fifo, link := filepath.Join(own, "projects/wait.jsonl"), filepath.Join(own, "projects/link.jsonl")
	alias, linked := filepath.Join(own, "projects/alias"), filepath.Join(home, "linked-config")
	if err := os.MkdirAll(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{exec.Command("mkfifo", fifo).Run(), os.Symlink(ownFile, link), os.Symlink(nested, alias), os.Symlink(filepath.Join(own, "projects"), filepath.Join(linked, "projects"))} {
		if err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(home, "hook.sh")
	write(t, script, RemoteHookSH("am-root"), 0o755)
	botDir := filepath.Join(home, "am-root/bots/bot-h")
	run := func(path, config string) string {
		for _, f := range spoolFiles(botDir) {
			_ = os.Remove(f)
		}
		c := exec.Command("/bin/sh", script, "claude", "bot-h", "-")
		c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home}
		if config != "" {
			c.Env = append(c.Env, "CLAUDE_CONFIG_DIR="+config)
		}
		c.Stdin = strings.NewReader(mustJSON(t, obj{"hook_event_name": "Stop", "transcript_path": path}))
		c.WaitDelay = time.Second
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		timer := time.AfterFunc(30*time.Second, func() { _ = c.Process.Kill() })
		defer timer.Stop()
		if err := c.Wait(); err != nil {
			t.Fatalf("hook.sh must finish without blocking: %v", err)
		}
		return spoolEvents(botDir)
	}
	if body := run(foreign, own); strings.Contains(body, "FOREIGN-TEXT") {
		t.Fatal(body)
	}
	contains(t, run(ownFile, own), "OWN-TEXT")
	for _, path := range []string{fifo, link, filepath.Join(alias, "nested.jsonl")} {
		if body := run(path, own); strings.Contains(body, "agm_user_text") {
			t.Fatal(path, body)
		}
	}
	hard := filepath.Join(own, "projects/hardlink.jsonl")
	if err := os.Link(ownFile, hard); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{hard, own}, {ownFile, linked}} {
		if body := run(c[0], c[1]); strings.Contains(body, "agm_user_text") {
			t.Fatal(c, body)
		}
	}
	contains(t, run(defaultFile, ""), "DEFAULT-TEXT")
}
