package transcript

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func u64p(v uint64) *uint64 { return &v }

func strp(s string) *string { return &s }

func oneExchange(index *uint64, prompt, reply string) string {
	q := map[string]any{
		"type":    "user",
		"content": []any{map[string]any{"type": "text", "text": "<user_query>\n" + prompt + "\n</user_query>"}},
	}
	if index != nil {
		q["prompt_index"] = *index
	}
	a := map[string]any{"type": "assistant", "content": reply}
	qb, _ := json.Marshal(q)
	ab, _ := json.Marshal(a)
	return string(qb) + "\n" + string(ab) + "\n"
}

func TestFreshHistoryIsTwoExchangesWithoutContextEntries(t *testing.T) {
	ex := ParseChatHistory(fixture(t, "grok-1.0.46-chat_history.jsonl"))
	if len(ex) != 2 {
		t.Fatalf("`<user_info>` 與 system reminder 不是對話：%+v", ex)
	}
	if ex[0].PromptIndex == nil || *ex[0].PromptIndex != 0 {
		t.Fatalf("prompt_index 0: %+v", ex[0].PromptIndex)
	}
	if !strings.HasPrefix(ex[0].Prompt, "你是 agents-manager-mkng2n-g5（repo Eden-Sun/agents-manager") {
		t.Fatalf("prompt: %q", ex[0].Prompt)
	}
	if strings.Contains(ex[0].Prompt, "<user_query>") {
		t.Fatal("外層標籤拿掉")
	}
	if !ex[0].Closed {
		t.Fatal("first exchange should be closed")
	}
	if ex[0].Reply == nil || !strings.HasPrefix(*ex[0].Reply, "已接手 `fix/xreview-grok` 的未提交改動並完成收尾。") {
		t.Fatalf("reply: %v", ex[0].Reply)
	}
	if ex[1].PromptIndex == nil || *ex[1].PromptIndex != 1 {
		t.Fatalf("second prompt_index: %+v", ex[1].PromptIndex)
	}
	if !strings.HasPrefix(ex[1].Prompt, "繼續剛才的接手工作") {
		t.Fatalf("second prompt: %q", ex[1].Prompt)
	}
	if ex[1].Reply == nil || !strings.HasPrefix(*ex[1].Reply, "`fix/xreview-grok` 已收尾") {
		t.Fatalf("second reply: %v", ex[1].Reply)
	}
	if ex[0].Key() != "p0" || ex[1].Key() != "p1" {
		t.Fatalf("keys: %q %q", ex[0].Key(), ex[1].Key())
	}
}

func TestCompactedHistoryKeepsReplayedAndPendingPrompt(t *testing.T) {
	ex := ParseChatHistory(fixture(t, "grok-1.0.46-chat_history-compacted.jsonl"))
	if len(ex) != 2 {
		t.Fatalf("%+v", ex)
	}
	if ex[0].PromptIndex != nil {
		t.Fatal("壓縮後的重播沒有 prompt_index")
	}
	if !strings.HasPrefix(ex[0].Prompt, "做得好。最後兩支同樣的收尾 rebase") {
		t.Fatalf("prompt: %q", ex[0].Prompt)
	}
	if !strings.HasPrefix(ex[0].Key(), "q") {
		t.Fatal("沒有 index 用內容雜湊")
	}
	if ex[0].Key() != (Exchange{Prompt: ex[0].Prompt}).Key() {
		t.Fatal("同一句同一把鑰匙")
	}
	if ex[0].Reply == nil || !strings.HasPrefix(*ex[0].Reply, "**(1) `fix/xreview-grok-2`** 已推到") {
		t.Fatalf("reply: %v", ex[0].Reply)
	}
	if ex[1].PromptIndex == nil || *ex[1].PromptIndex != 5 {
		t.Fatalf("pending prompt_index: %+v", ex[1].PromptIndex)
	}
	if ex[1].Closed || ex[1].Reply != nil {
		t.Fatal("還在跑的一問")
	}
}

func TestPromptWithoutIndexKeysMatchAcrossProcesses(t *testing.T) {
	ex := ParseChatHistory(fixture(t, "grok-1.0.46-chat_history-compacted.jsonl"))
	want := "q" + ShortHash([]byte(strings.TrimSpace(ex[0].Prompt)))
	if ex[0].Key() != want {
		t.Fatalf("key %q, want %q", ex[0].Key(), want)
	}
}

func TestShortHashMatchesRustFNVPrefix(t *testing.T) {
	if got := ShortHash([]byte("hello")); got != "a430d84680aa" {
		t.Fatalf("ShortHash(hello) = %q", got)
	}
}

func TestSessionIsPickedByPanePidThenByUniqueCWD(t *testing.T) {
	active := ParseActive(`[{"session_id":"01a10136-175e-7480-a7a0-64b5b49c5e54","pid":1875628,"cwd":"/home/u/agents-manager","opened_at":"2026-10-03T10:01:25.135106874Z"},
		{"session_id":"01a10187-dcbd-7702-8927-d12eab9fd583","pid":513147,"cwd":"/home/u/agents-manager","opened_at":"2026-10-03T11:30:44.042502623Z"},
		{"session_id":"01a10187-dcb8-7f92-a98a-9391fc3210e1","pid":513154,"cwd":"/home/u/agents-manager","opened_at":"2026-10-03T11:30:44.050464499Z"},
		{"session_id":"bad;rm -rf","pid":1,"cwd":"/x"}]`)
	if len(active) != 3 {
		t.Fatalf("不合法的 session id 不收: %+v", active)
	}
	none := map[string]bool{}
	if got, ok := PickSession(active, []int32{513154, 513160}, nil, none); !ok || got != "01a10187-dcb8-7f92-a98a-9391fc3210e1" {
		t.Fatalf("pid pick: %q %v", got, ok)
	}
	if _, ok := PickSession(active, []int32{42}, strp("/home/u/agents-manager"), none); ok {
		t.Fatal("pane 的行程讀得到卻不在名單上：還沒登記，不退回猜")
	}
	if _, ok := PickSession(active, nil, strp("/home/u/agents-manager"), none); ok {
		t.Fatal("讀不到行程、同 cwd 不只一個：不猜")
	}
	only := []ActiveSession{{SessionID: "a", PID: 1, CWD: "/p/"}, {SessionID: "b", PID: 2, CWD: "/q"}}
	if got, ok := PickSession(only, nil, strp("/p"), none); !ok || got != "a" {
		t.Fatalf("cwd pick: %q %v", got, ok)
	}
	if _, ok := PickSession(only, nil, strp("/p"), map[string]bool{"a": true}); ok {
		t.Fatal("別的 run 綁走的不能再給")
	}
}

func TestStartupMenuIsNotAReply(t *testing.T) {
	if !IsStartupScreen(fixture(t, "grok-1.0.46-welcome.txt")) {
		t.Fatal("welcome fixture")
	}
	if !IsStartupScreen("main ~/x\n\nNew worktree   ctrl+w\nResume session   ctrl+r\nChangelog\nQuit   ctrl+q\n") {
		t.Fatal("inline menu")
	}
	if IsStartupScreen("回覆裡提到 Resume session ctrl+r 這個快捷鍵") {
		t.Fatal("prose is not the menu")
	}
}

func TestStartupMenuIsNotAReplyInGrok1070(t *testing.T) {
	if !IsStartupScreen(fixture(t, "grok-1.0.70-welcome-80col.txt")) {
		t.Fatal("窄 pane：選單是裸的兩欄")
	}
	if !IsStartupScreen(fixture(t, "grok-1.0.70-welcome-120col.txt")) {
		t.Fatal("寬 pane：選單外面有 `│` 框")
	}
}

func TestBorderedTableWithOneMenuPairIsNotStartupScreen(t *testing.T) {
	table := "│ 快捷鍵 │ 用途 │\n│ Quit   ctrl+q │ 離開 │\n│ 其他列 │ 說明 │\n"
	if IsStartupScreen(table) {
		t.Fatal("只有一組 label＋key，三個要到齊")
	}
}

func TestSlashCommandsAreNotConversation(t *testing.T) {
	for _, s := range []string{"/effort high", " /model grok-4.7 "} {
		if !IsSlashCommand(s) {
			t.Fatalf("slash: %q", s)
		}
	}
	for _, s := range []string{"/home/user/x 看一下這個檔", "/effort high\n然後繼續", "請跑 /verify"} {
		if IsSlashCommand(s) {
			t.Fatalf("not slash: %q", s)
		}
	}
}

func TestCutOffFirstLineDoesNotOverwritePreviousReply(t *testing.T) {
	cut := oneExchange(u64p(0), "第一問", "第一答") +
		`xxxx{"type":"user","content":[{"type":"text","text":"<user_query>\n第二問\n</user_query>"}],"prompt_index":1}` + "\n" +
		`{"type":"assistant","content":"第二答"}` + "\n"
	ex := ParseChatHistory(cut)
	if len(ex) != 1 {
		t.Fatalf("被切到的那一問整段丟掉，不另開：%+v", ex)
	}
	if ex[0].Prompt != "第一問" || ex[0].Reply == nil || *ex[0].Reply != "第一答" {
		t.Fatalf("切剩的 assistant 不能蓋掉上一問：%+v", ex[0])
	}
}

func TestCutOffLastLineDoesNotBecomeReply(t *testing.T) {
	cut := oneExchange(u64p(0), "問一句", "完整回覆") + `{"type":"assistant","content":"寫到一半`
	ex := ParseChatHistory(cut)
	if len(ex) != 1 {
		t.Fatalf("%+v", ex)
	}
	if ex[0].Reply == nil || *ex[0].Reply != "完整回覆" || !ex[0].Closed {
		t.Fatalf("%+v", ex[0])
	}
}

func TestTruncatedEchoStillMatchesPrompt(t *testing.T) {
	p := "g8（repo Eden-Sun/agents-manager，父 bot agents-manager-mkng2n）。接手任務：前一顆 GPT-6-Luna 子 agent 因額度用完停在半路"
	if !PromptMatches("g8（repo Eden-Sun/agents-\nmanager，父 bot agents-manager- …", p) {
		t.Fatal("截斷的回音要能對上")
	}
	if PromptMatches("/effort high", p) {
		t.Fatal("不同句不對")
	}
	if PromptMatches("…", p) {
		t.Fatal("只剩省略號不對")
	}
}

func TestParseActiveRejectsWholeListOnBadField(t *testing.T) {
	if got := ParseActive(`[{"session_id":"a1","pid":"x"}]`); len(got) != 0 {
		t.Fatalf("pid 型別錯：整份不收，got %+v", got)
	}
	if got := ParseActive(`[{"session_id":"a1"}] trailing`); len(got) != 0 {
		t.Fatalf("尾端垃圾：整份不收，got %+v", got)
	}
	if got := ParseActive(`[{"session_id":"a1","cwd":null}]`); len(got) != 0 {
		t.Fatalf("cwd 為 null：整份不收，got %+v", got)
	}
}

type fakeExec struct{}

func (fakeExec) PortMode() ports.Mode { return ports.ModeLive }

func (fakeExec) Exec(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	out, err := exec.Command("/bin/sh", "-c", cmd).Output()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		return ports.ExecResult{}, err
	}
	return ports.ExecResult{Stdout: string(out), ExitCode: code}, nil
}

func (fakeExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return nil
}

func (fakeExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, nil
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadHistoryLocalPicksFirstRegularNonSymlinkFile(t *testing.T) {
	home := t.TempDir()
	sid := "01a10136-175e-7480-a7a0-64b5b49c5e54"
	writeFile(t, filepath.Join(home, "sessions", "a", sid, "chat_history.jsonl"), "x")
	os.Remove(filepath.Join(home, "sessions", "a", sid, "chat_history.jsonl"))
	if err := os.Symlink("/etc/hostname", filepath.Join(home, "sessions", "a", sid, "chat_history.jsonl")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, "sessions", "b", sid, "chat_history.jsonl"), oneExchange(nil, "問", "答"))
	site := Site{Host: "local", Files: localfs.New(), Exec: fakeExec{}}
	body, found, err := ReadHistory(context.Background(), site, home, sid)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if !strings.Contains(body, "問") {
		t.Fatalf("symlink 目錄要略過、取下一個一般檔：%q", body)
	}
}

func TestReadHistoryRemoteUsesTheSameRuleThroughTheExecPort(t *testing.T) {
	home := t.TempDir()
	sid := "01a10136-175e-7480-a7a0-64b5b49c5e54"
	writeFile(t, filepath.Join(home, "sessions", "p", sid, "chat_history.jsonl"), oneExchange(nil, "遠端問", "遠端答"))
	site := Site{Host: "m4p", Exec: fakeExec{}}
	body, found, err := ReadHistory(context.Background(), site, home, sid)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if ex := ParseChatHistory(body); len(ex) != 1 || ex[0].Prompt != "遠端問" {
		t.Fatalf("%+v", ex)
	}
	if _, found, _ := ReadHistory(context.Background(), site, home, "../etc"); found {
		t.Fatal("不合法的 session id 不讀")
	}
}

func TestReadActiveLocalMissingFileIsEmpty(t *testing.T) {
	site := Site{Host: "local", Files: localfs.New(), Exec: fakeExec{}}
	got, err := ReadActive(context.Background(), site, t.TempDir())
	if err != nil || len(got) != 0 {
		t.Fatalf("got %+v err %v", got, err)
	}
}
