package transcript

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const claudeSID = "99b1f189-867f-4f13-87d7-fb9464ef4041"

func cjson(m map[string]any) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func cUser(uuid, text string) string {
	return cjson(map[string]any{"type": "user", "uuid": uuid, "isSidechain": false, "message": map[string]any{"role": "user", "content": text}})
}

func cAssistant(text string, stop any, tool bool) string {
	content := []any{map[string]any{"type": "text", "text": text}}
	if tool {
		content = append(content, map[string]any{"type": "tool_use", "id": "t1", "name": "Read", "input": map[string]any{}})
	}
	return cjson(map[string]any{"type": "assistant", "isSidechain": false, "message": map[string]any{"role": "assistant", "content": content, "stop_reason": stop}})
}

func cBlock(uuid, msgID, text string, stop any) string {
	return cjson(map[string]any{"type": "assistant", "uuid": uuid, "isSidechain": false, "message": map[string]any{"id": msgID, "role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}, "stop_reason": stop}})
}

func cToolResult() string {
	return cjson(map[string]any{"type": "user", "uuid": "tr", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"}}}})
}

func cLog(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func prompts(ex []Exchange) []string {
	var out []string
	for _, e := range ex {
		out = append(out, e.Prompt)
	}
	return out
}

func TestClaudeReplyIsEndTurnTextNotNarrationBeforeTool(t *testing.T) {
	ex := ParseClaudeExchanges(cLog(
		cUser("u1", "請讀 brief 並開工"),
		cAssistant("我先讀那份 brief。", "tool_use", true),
		cToolResult(),
		cAssistant("brief 讀完，三件事都做好了。", "end_turn", false),
		cUser("u2", "第二句"),
		cAssistant("寫到一半", nil, false),
	))
	if len(ex) != 2 {
		t.Fatalf("%+v", ex)
	}
	if ex[0].Prompt != "請讀 brief 並開工" || ex[0].Reply == nil || *ex[0].Reply != "brief 讀完，三件事都做好了。" || !ex[0].Closed {
		t.Fatalf("first: %+v", ex[0])
	}
	if ex[0].PromptIndex == nil || ex[1].PromptIndex == nil || *ex[0].PromptIndex == *ex[1].PromptIndex {
		t.Fatal("uuid 不同＝鑰匙不同")
	}
	if ex[1].Closed || ex[1].Reply != nil {
		t.Fatalf("還在串流的半行不是回覆：%+v", ex[1])
	}
}

func TestOnlyNarrationSoFarLeavesExchangeOpen(t *testing.T) {
	ex := ParseClaudeExchanges(cLog(cUser("u1", "開工"), cAssistant("我先讀那份 brief。", "tool_use", true)))
	if len(ex) != 1 || ex[0].Closed || ex[0].Reply != nil {
		t.Fatalf("旁白不是結尾: %+v", ex)
	}
}

func TestSlashEchoesMetaSidechainAndInterruptsAreNotPrompts(t *testing.T) {
	meta := cjson(map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"content": "Caveat: x"}})
	side := cjson(map[string]any{"type": "user", "isSidechain": true, "message": map[string]any{"content": "子任務的 prompt"}})
	sideReply := cjson(map[string]any{"type": "assistant", "isSidechain": true, "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "子任務的回覆"}}, "stop_reason": "end_turn"}})
	ex := ParseClaudeExchanges(cLog(
		meta,
		cUser("c1", "<command-name>/model</command-name>"),
		cUser("c2", "<local-command-stdout>Set model</local-command-stdout>"),
		cUser("u1", "真正的一問"),
		side,
		sideReply,
		cUser("i1", "[Request interrupted by user]"),
		cUser("u2", "接著做"),
		cAssistant("好", "end_turn", false),
	))
	if !reflect.DeepEqual(prompts(ex), []string{"真正的一問", "接著做"}) {
		t.Fatalf("%+v", ex)
	}
	if !ex[0].Closed || ex[0].Reply != nil {
		t.Fatalf("被打斷：結束了，沒有回覆: %+v", ex[0])
	}
	if ex[1].Reply == nil || *ex[1].Reply != "好" {
		t.Fatalf("%+v", ex[1])
	}
}

func TestCompactSummaryRowIsNotPromptAndDoesNotStealNextReply(t *testing.T) {
	summary := cjson(map[string]any{"type": "user", "uuid": "sum", "isCompactSummary": true, "isVisibleInTranscriptOnly": true,
		"message": map[string]any{"role": "user", "content": "This session is being continued from a previous conversation that ran out of context. Summary:\n1. ..."}})
	ex := ParseClaudeExchanges(cLog(cUser("uA", "做 A"), cAssistant("A 做完了", "end_turn", false), summary, cAssistant("接著的旁白 B", "end_turn", false)))
	if len(ex) != 1 || ex[0].Prompt != "做 A" || ex[0].Reply == nil || *ex[0].Reply != "A 做完了" || !ex[0].Closed {
		t.Fatalf("%+v", ex)
	}
	if _, ok := IsHumanPromptRow(mustMap(t, summary)); ok {
		t.Fatal("compact summary is not a human prompt")
	}
	ex = ParseClaudeExchanges(cLog(cUser("uA", "做 A"), cAssistant("A 做完了", "end_turn", false), summary, cUser("uB", "做 B"), cAssistant("B 做完了", "end_turn", false)))
	if len(ex) != 2 || *ex[0].Reply != "A 做完了" || *ex[1].Reply != "B 做完了" {
		t.Fatalf("%+v", ex)
	}
}

func TestScheduledWakeupRowsBecomeScheduledEntriesNotPrompts(t *testing.T) {
	scheduled := cjson(map[string]any{
		"type": "user", "uuid": "w1", "isMeta": true, "promptSource": "system",
		"wakeupSource": "schedule_wakeup", "scheduledTaskId": "961e3f68", "scheduledFireId": "fire1",
		"wakeupText": "as_scheduled", "turnOrigin": "scheduled", "queuePriority": "later",
		"timestamp": "2026-12-28T01:21:52Z",
		"message":   map[string]any{"role": "user", "content": "check the build and report back"},
	})
	partial := cjson(map[string]any{
		"type": "user", "uuid": "w2", "turnOrigin": "scheduled",
		"message": map[string]any{"role": "user", "content": "partial wakeup text"},
	})
	byTask := cjson(map[string]any{
		"type": "user", "uuid": "w3", "promptSource": "system", "scheduledTaskId": "abc123",
		"message": map[string]any{"role": "user", "content": "task wakeup text"},
	})
	notification := cjson(map[string]any{
		"type": "user", "uuid": "n1", "promptSource": "system", "turnOrigin": "task_notification",
		"message": map[string]any{"role": "user", "content": "<task-notification><task-id>x</task-id></task-notification>"},
	})
	ex := ParseClaudeExchanges(cLog(
		cUser("u1", "第一問"),
		cAssistant("第一答", "end_turn", false),
		scheduled,
		cAssistant("wakeup 的回覆", "end_turn", false),
		partial,
		byTask,
		notification,
		cUser("u2", "第二問"),
		cAssistant("第二答", "end_turn", false),
	))
	if len(ex) != 5 {
		t.Fatalf("want 5 entries, got %+v", ex)
	}
	if ex[0].Kind != "" || ex[0].Prompt != "第一問" || ex[0].Reply == nil || *ex[0].Reply != "第一答" || !ex[0].Closed {
		t.Fatalf("human exchange changed: %+v", ex[0])
	}
	if ex[1].Kind != "scheduled" || ex[1].Prompt != "check the build and report back" || ex[1].ScheduledTaskID != "961e3f68" || !ex[1].Closed {
		t.Fatalf("scheduled entry: %+v", ex[1])
	}
	if ex[2].Kind != "scheduled" || ex[2].Prompt != "partial wakeup text" || ex[2].ScheduledTaskID != "" {
		t.Fatalf("partial scheduled entry: %+v", ex[2])
	}
	if ex[3].Kind != "scheduled" || ex[3].Prompt != "task wakeup text" || ex[3].ScheduledTaskID != "abc123" {
		t.Fatalf("by-task scheduled entry: %+v", ex[3])
	}
	if ex[4].Kind != "" || ex[4].Prompt != "第二問" || ex[4].Reply == nil || *ex[4].Reply != "第二答" {
		t.Fatalf("second human exchange: %+v", ex[4])
	}
	for _, row := range []string{scheduled, partial, byTask} {
		if _, ok := IsHumanPromptRow(mustMap(t, row)); ok {
			t.Fatalf("scheduled row counted as human prompt: %s", row)
		}
	}
	if _, ok := IsHumanPromptRow(mustMap(t, cUser("u9", "一般使用者文字"))); !ok {
		t.Fatal("normal user row must stay a human prompt")
	}
}

func mustMap(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSkippedUserRowClosesPreviousExchange(t *testing.T) {
	image := cjson(map[string]any{"type": "user", "uuid": "img", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": "AAAA"}}}}})
	ex := ParseClaudeExchanges(cLog(cUser("uA", "做 A"), cAssistant("A 做完了", "end_turn", false), image, cAssistant("B 的回覆", "end_turn", false)))
	if len(ex) != 1 || *ex[0].Reply != "A 做完了" || !ex[0].Closed {
		t.Fatalf("B 的回覆不能蓋掉 A: %+v", ex)
	}
	ex = ParseClaudeExchanges(cLog(cUser("uA", "做 A"), cAssistant("先讀檔", "tool_use", true), cToolResult(), cAssistant("讀完了", "end_turn", false)))
	if *ex[0].Reply != "讀完了" {
		t.Fatalf("%+v", ex)
	}
}

func TestSlashCommandEchoIsNotHumanPromptButPastedWrapperIsUnwrapped(t *testing.T) {
	echo := cUser("c1", "<command-name>/usage</command-name>\n<command-message>usage</command-message>\n<command-args></command-args>")
	if _, ok := IsHumanPromptRow(mustMap(t, echo)); ok {
		t.Fatal("slash echo")
	}
	if got, ok := IsHumanPromptRow(mustMap(t, cUser("u1", "真正的一問"))); !ok || got != "真正的一問" {
		t.Fatalf("typed: %q %v", got, ok)
	}
	wrapped := "\n\n<pasted_content id=\"c4ab\">\n長長的一段\n</pasted_content id=\"c4ab\">\n"
	if got, ok := IsHumanPromptRow(mustMap(t, cUser("u2", wrapped))); !ok || got != "長長的一段" {
		t.Fatalf("pasted: %q %v", got, ok)
	}
	if _, ok := IsHumanPromptRow(mustMap(t, cUser("i1", "[Request interrupted by user]"))); ok {
		t.Fatal("interrupt marker")
	}
	ex := ParseClaudeExchanges(cLog(cUser("u1", wrapped), cAssistant("收到", "end_turn", false)))
	if len(ex) != 1 || ex[0].Prompt != "長長的一段" {
		t.Fatalf("pasted wrapper should unwrap to what was sent: %+v", ex)
	}
}

func TestCutOffFirstLineDoesNotOverwritePreviousClaudeReply(t *testing.T) {
	whole := cLog(cUser("u1", "第一問"), cAssistant("第一答", "end_turn", false))
	cut := whole + `xxxx{"type":"assistant"` + "\n" + cAssistant("切剩的後半", "end_turn", false) + "\n"
	ex := ParseClaudeExchanges(cut)
	if len(ex) != 1 || ex[0].Reply == nil || *ex[0].Reply != "第一答" {
		t.Fatalf("%+v", ex)
	}
}

func TestTextBlocksOfOneMessageAreJoinedInOrder(t *testing.T) {
	ex := ParseClaudeExchanges(cLog(cUser("u1", "做個調查"), cBlock("a1", "msg_1", "## 結論", "end_turn"), cBlock("a2", "msg_1", "**細節**：第二段", "end_turn")))
	if ex[0].Reply == nil || *ex[0].Reply != "## 結論\n**細節**：第二段" || !ex[0].Closed {
		t.Fatalf("%+v", ex[0])
	}
}

func TestResentBlockRowAndIdenticalBlockAreNotAppendedTwice(t *testing.T) {
	ex := ParseClaudeExchanges(cLog(
		cUser("u1", "做個調查"),
		cBlock("a1", "msg_1", "第一段", "end_turn"),
		cBlock("a1", "msg_1", "第一段", "end_turn"),
		cBlock("a2", "msg_1", "第二段", "end_turn"),
		cBlock("a3", "msg_1", "第二段", "end_turn"),
	))
	if *ex[0].Reply != "第一段\n第二段" {
		t.Fatalf("%q", *ex[0].Reply)
	}
}

func TestNewMessageIDStartsNewReply(t *testing.T) {
	ex := ParseClaudeExchanges(cLog(cUser("u1", "做個調查"), cBlock("a1", "msg_1", "舊的一則", "end_turn"), cBlock("a2", "msg_2", "新的一則", "end_turn")))
	if *ex[0].Reply != "新的一則" {
		t.Fatalf("%q", *ex[0].Reply)
	}
}

func TestRuntimeIsLatestAssistantEffortAndModel(t *testing.T) {
	asst := func(effort, model string) string {
		return cjson(map[string]any{"type": "assistant", "effort": effort, "message": map[string]any{"model": model}})
	}
	text := cLog(asst("high", "claude-opus-5-5"), cUser("u", "x"), asst(" XHigh ", "sonnet"), cjson(map[string]any{"type": "assistant", "isSidechain": true, "effort": "low", "message": map[string]any{"model": "claude-haiku-5-5"}}))
	seen := ParseClaudeRuntime(text)
	if seen.Effort == nil || *seen.Effort != "xhigh" {
		t.Fatalf("effort: %+v", seen)
	}
	if seen.Model == nil || *seen.Model != "claude-opus-5-5" {
		t.Fatalf("別名 sonnet 那行不是 claude-* id，往前找到 opus 的完整 id：%+v", seen)
	}
	seen = ParseClaudeRuntime(cLog(asst("medium", "claude-sonnet-5-5[1m]")))
	if seen.Model == nil || *seen.Model != "claude-sonnet-5-5[1m]" || *seen.Effort != "medium" {
		t.Fatalf("%+v", seen)
	}
}

func TestSameFamilyAliasMatchesAliasAndLatestID(t *testing.T) {
	for _, c := range [][2]string{{"sonnet", "claude-sonnet-5-5"}, {"opus", "claude-opus-5-5[1m]"}, {"claude-haiku-5-5", "claude-haiku-5-5"}} {
		if !SameFamilyAlias(c[0], c[1]) {
			t.Fatalf("%v should match", c)
		}
	}
	if SameFamilyAlias("sonnet", "claude-opus-5-5") {
		t.Fatal("different family")
	}
}

func TestWithinProjectsRequiresProjectsDirAndTwoLevelJSONL(t *testing.T) {
	roots := []string{"/r"}
	good := "/r/projects/-cwd/" + claudeSID + ".jsonl"
	if !WithinProjects(good, roots) {
		t.Fatal("standard path")
	}
	for _, bad := range []string{
		"/r/projects/a/b/" + claudeSID + ".jsonl",
		"/r/" + claudeSID + ".jsonl",
		"/x/projects/a/" + claudeSID + ".jsonl",
		"/r/projects/a/../" + claudeSID + ".jsonl",
		"relative/projects/a/x.jsonl",
		"/r/projects/a/x.txt",
		"/r/projects/a/x\n.jsonl",
	} {
		if WithinProjects(bad, roots) {
			t.Fatalf("should reject %q", bad)
		}
	}
}

func TestSplitClaudeOutputAndNoOutputMeansNothing(t *testing.T) {
	p, body, ok := splitClaudeOut(claudeLogMark + "\n/r/projects/-x/" + claudeSID + ".jsonl\n{\"a\":1}\n")
	if !ok || p != "/r/projects/-x/"+claudeSID+".jsonl" || body != "{\"a\":1}\n" {
		t.Fatalf("%q %q %v", p, body, ok)
	}
	if _, _, ok := splitClaudeOut(""); ok {
		t.Fatal("沒有這個檔")
	}
}

func cwrite(t *testing.T, p, body string) {
	t.Helper()
	writeFile(t, p, body)
}

func TestLocalScanRejectsSymlinkedDirsRootsAndFilesAndHardlinks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	own := filepath.Join(dir, "own")
	outside := filepath.Join(dir, "outside")
	good := filepath.Join(dir, "good")
	if err := os.MkdirAll(filepath.Join(own, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	cwrite(t, filepath.Join(outside, claudeSID+".jsonl"), "OUTSIDE")
	cwrite(t, filepath.Join(good, "projects", "-cwd", claudeSID+".jsonl"), "normal-tail")
	if err := os.Symlink(outside, filepath.Join(own, "projects", "-alias")); err != nil {
		t.Fatal(err)
	}
	files := localfs.New()
	site := Site{Host: "local", Files: files}
	run := func(roots ...string) (string, bool) {
		_, body, ok, err := ClaudeTail(ctx, site, roots, claudeSID, "")
		if err != nil {
			t.Fatal(err)
		}
		return body, ok
	}
	if _, ok := run(own); ok {
		t.Fatal("cwd symlink must not expose outside data")
	}
	if body, ok := run(own, good); !ok || body != "normal-tail" {
		t.Fatalf("normal root after the symlinked one: %q %v", body, ok)
	}
	if err := os.Remove(filepath.Join(own, "projects", "-alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(own, "projects")); err != nil {
		t.Fatal(err)
	}
	cwrite(t, filepath.Join(outside, "-cwd", claudeSID+".jsonl"), "OUTSIDE")
	if err := os.Symlink(outside, filepath.Join(own, "projects")); err != nil {
		t.Fatal(err)
	}
	if _, ok := run(own); ok {
		t.Fatal("projects symlink must be rejected")
	}
	rootAlias := filepath.Join(dir, "root-alias")
	if err := os.Symlink(good, rootAlias); err != nil {
		t.Fatal(err)
	}
	if _, ok := run(rootAlias); ok {
		t.Fatal("symlinked config dir must be refused (claude_child_tail.py opens every component with O_NOFOLLOW)")
	}
	ancestor := filepath.Join(dir, "ancestor-alias")
	if err := os.Symlink(dir, ancestor); err != nil {
		t.Fatal(err)
	}
	if _, ok := run(filepath.Join(ancestor, "good")); ok {
		t.Fatal("an ancestor symlink above the config dir must be refused")
	}
	transcript := filepath.Join(good, "projects", "-cwd", claudeSID+".jsonl")
	if err := os.Remove(transcript); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, claudeSID+".jsonl"), transcript); err != nil {
		t.Fatal(err)
	}
	if _, ok := run(good); ok {
		t.Fatal("file symlink must still be rejected")
	}
	if err := os.Remove(transcript); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(outside, claudeSID+".jsonl"), transcript); err != nil {
		t.Fatal(err)
	}
	if _, ok := run(good); ok {
		t.Fatal("hardlink must be rejected")
	}
}

func TestLocalDiscoveryFailsClosedWhenSessionIDIsAmbiguous(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	cwrite(t, filepath.Join(root, "projects", "-a", claudeSID+".jsonl"), "A")
	cwrite(t, filepath.Join(root, "projects", "-b", claudeSID+".jsonl"), "B")
	site := Site{Host: "local", Files: localfs.New()}
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{root}, claudeSID, ""); ok {
		t.Fatal("有兩份候選 transcript 時不能讓 glob 順序決定 run 身份")
	}
	other := filepath.Join(dir, "other-root")
	cwrite(t, filepath.Join(other, "projects", "-c", claudeSID+".jsonl"), "C")
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{root, other}, claudeSID, ""); ok {
		t.Fatal("不同 config root 的重複 session id 也必須視為 ambiguous")
	}
}

func TestRecordedPathSelectsExactWorktreeFileAndSymlinkedRootIsRefused(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	a := filepath.Join(root, "projects", "-a", claudeSID+".jsonl")
	b := filepath.Join(root, "projects", "-b", claudeSID+".jsonl")
	cwrite(t, a, "QUESTION-A")
	cwrite(t, b, "QUESTION-B")
	site := Site{Host: "local", Files: localfs.New()}
	p, body, ok, err := ClaudeTail(ctx, site, []string{root}, claudeSID, b)
	if err != nil || !ok || p != b || body != "QUESTION-B" {
		t.Fatalf("recorded B: %q %q %v %v", p, body, ok, err)
	}
	alias := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	aliasB := filepath.Join(alias, "projects", "-b", claudeSID+".jsonl")
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{alias}, claudeSID, aliasB); ok {
		t.Fatal("symlinked config dir must be refused, also for the recorded path")
	}
}

func TestSymlinkedConfigDirIsRefusedLikeTheRustScript(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	real := filepath.Join(dir, "real-cfg")
	cwrite(t, filepath.Join(real, "projects", "-a", claudeSID+".jsonl"), "SYM-OK")
	alias := filepath.Join(dir, "cfg-link")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	site := Site{Host: "local", Files: localfs.New()}
	if _, _, ok, err := ClaudeTail(ctx, site, []string{alias}, claudeSID, ""); err != nil || ok {
		t.Fatalf("scan through symlinked config dir must be refused: %v %v", ok, err)
	}
	recorded := filepath.Join(alias, "projects", "-a", claudeSID+".jsonl")
	if _, _, ok, err := ClaudeTail(ctx, site, []string{alias}, claudeSID, recorded); err != nil || ok {
		t.Fatalf("recorded path through symlinked config dir must be refused: %v %v", ok, err)
	}
	if p, body, ok, err := ClaudeTail(ctx, site, []string{real}, claudeSID, ""); err != nil || !ok || body != "SYM-OK" || p != filepath.Join(real, "projects", "-a", claudeSID+".jsonl") {
		t.Fatalf("the real config dir still reads: %q %q %v %v", p, body, ok, err)
	}
}

func TestSymlinkEscapingTheProjectsRootIsRefused(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root := filepath.Join(dir, "cfg")
	outside := filepath.Join(dir, "outside")
	cwrite(t, filepath.Join(outside, "-x", claudeSID+".jsonl"), "OUTSIDE")
	if err := os.MkdirAll(filepath.Join(root, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "projects", "-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "projects", "-f"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "-x", claudeSID+".jsonl"), filepath.Join(root, "projects", "-f", claudeSID+".jsonl")); err != nil {
		t.Fatal(err)
	}
	site := Site{Host: "local", Files: localfs.New()}
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{root}, claudeSID, ""); ok {
		t.Fatal("scan must not follow a symlinked project dir or file out of the root")
	}
	for _, rec := range []string{
		filepath.Join(root, "projects", "-dir", claudeSID+".jsonl"),
		filepath.Join(root, "projects", "-f", claudeSID+".jsonl"),
	} {
		if _, _, ok, _ := ClaudeTail(ctx, site, []string{root}, claudeSID, rec); ok {
			t.Fatalf("recorded path escaping the root must be refused: %s", rec)
		}
	}
	projAlias := filepath.Join(dir, "cfg2")
	if err := os.MkdirAll(projAlias, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(projAlias, "projects")); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{projAlias}, claudeSID, ""); ok {
		t.Fatal("a symlinked projects dir must be refused")
	}
}

func TestRemoteScanReadsOnlyAUniqueCandidateThroughExecPort(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cwrite(t, filepath.Join(root, "projects", "-one", claudeSID+".jsonl"), "REMOTE-ONE")
	site := Site{Host: "m4p", Exec: fakeExec{}}
	p, body, ok, err := ClaudeTail(ctx, site, []string{root}, claudeSID, "")
	if err != nil || !ok || p != filepath.Join(root, "projects", "-one", claudeSID+".jsonl") || body != "REMOTE-ONE" {
		t.Fatalf("%q %q %v %v", p, body, ok, err)
	}
	cwrite(t, filepath.Join(root, "projects", "-two", claudeSID+".jsonl"), "REMOTE-TWO")
	if _, _, ok, _ := ClaudeTail(ctx, site, []string{root}, claudeSID, ""); ok {
		t.Fatal("remote ambiguity must also fail closed")
	}
}

func TestClaudeSkipsPreservedTrees(t *testing.T) {
	cfg := t.TempDir()
	p := filepath.Join(cfg, "projects", "side.preserved-01ARZ3NDEKTSV4RRFFQ69G5FAV", claudeSID+".jsonl")
	cwrite(t, p, "secret")
	if WithinProjects(p, []string{cfg}) {
		t.Fatal(p)
	}
	if _, ok := recordedUnder(cfg, claudeSID, p); ok {
		t.Fatal("recorded path")
	}
	for _, site := range []Site{{Host: "local", Files: localfs.New()}, remoteSite()} {
		for _, recorded := range []string{"", p} {
			if _, _, ok, err := ClaudeTail(context.Background(), site, []string{cfg}, claudeSID, recorded); ok || err != nil {
				t.Fatal(site.Host, recorded, err)
			}
		}
	}
	if _, _, ok, err := claudeRemoteTail(context.Background(), remoteSite(), []string{cfg}, claudeSID, p); ok || err != nil {
		t.Fatal("remote script", ok, err)
	}
}

func TestGoAndPythonPreservedComponentsAgree(t *testing.T) {
	const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	for _, tc := range []struct {
		name string
		skip bool
	}{
		{"account.preserved-work", false},
		{"foo.preserved-", false},
		{".preserved-" + id, false},
		{"name.preserved-" + id[:25], false},
		{"name.preserved-" + id + "0", false},
		{"name.preserved-" + id + ".config", false},
		{"name.preserved-8" + id[1:], false},
		{"name.preserved-" + id[:25] + "I", false},
		{"name.preserved-" + id[:25] + "o", false},
		{"name.preserved-" + id[:25] + "U", false},
		{"name.preserved-" + id[:25] + "l", false},
		{"name.preserved-" + id, true},
		{"s.jsonl.preserved-" + strings.ToLower(id), true},
		{"name.preserved-7" + id[1:], true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := filepath.Join(t.TempDir(), tc.name, "cfg")
			p := filepath.Join(cfg, "projects", "cwd", claudeSID+".jsonl")
			cwrite(t, p, "user")
			if transcriptread.Preserved(p) != tc.skip || WithinProjects(p, []string{cfg}) == tc.skip {
				t.Fatal("Go shape", p)
			}
			for _, rec := range []string{"", p} {
				_, body, ok, err := ClaudeTail(context.Background(), Site{Host: "local", Files: localfs.New()}, []string{cfg}, claudeSID, rec)
				if err != nil || ok == tc.skip || ok && body != "user" {
					t.Fatal("Go", rec, ok, err)
				}
				_, body, ok, err = claudeRemoteTail(context.Background(), remoteSite(), []string{cfg}, claudeSID, rec)
				if err != nil || ok == tc.skip || ok && body != "user" {
					t.Fatal("Python", rec, ok, err)
				}
			}
		})
	}
}
