package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func tmpSource(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "persona.md")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func stepTexts(t *testing.T, reply string) []string {
	t.Helper()
	var v struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal([]byte(reply), &v); err != nil {
		t.Fatalf("不是合法 JSON：%s", reply)
	}
	out := make([]string, 0, len(v.InjectSteps))
	for _, s := range v.InjectSteps {
		out = append(out, s.SystemMessage.SystemMessage)
	}
	return out
}

func conv(id string) map[string]any {
	return map[string]any{"conversationId": id, "modelName": "gemini-4-neon-low"}
}

func TestChunksCoverTheTextInOrderAndNeverSplitAChar(t *testing.T) {
	text := strings.Repeat("一二三\n", 4000)
	parts := Chunks(text)
	if len(parts) < 2 {
		t.Fatal("should split")
	}
	joined := strings.Join(parts, "")
	if joined != text {
		t.Error("chunks lost or reordered text")
	}
	for _, p := range parts {
		if n := len([]rune(p)); n > ChunkChars {
			t.Errorf("chunk has %d chars", n)
		}
	}
	if !strings.HasSuffix(parts[0], "\n") {
		t.Error("能切在換行就切在換行")
	}
	if got := Chunks("短"); len(got) != 1 || got[0] != "短" {
		t.Errorf("short = %v", got)
	}
	if len(Chunks("")) != 0 {
		t.Error("empty")
	}
}

func TestSessionStartCarriesAttributionThenTheWholeTextAndRecordsTheConversation(t *testing.T) {
	src := tmpSource(t, "人設：回答結尾加 PONG_TAG")
	out := Reply("SessionStart", conv("c-1"), src, "gemini-4-neon-low")
	if out.Note != "" {
		t.Errorf("note = %s", out.Note)
	}
	msgs := stepTexts(t, out.Reply)
	if !strings.Contains(msgs[0], "Co-Authored-By: Gemini (gemini-4-neon-low)") {
		t.Errorf("attribution = %v", msgs)
	}
	if msgs[1] != HeaderNew || !strings.Contains(msgs[2], "PONG_TAG") {
		t.Errorf("msgs = %v", msgs)
	}
	s := readState(stateFilePath(src))
	if len(s.Conversations) != 1 || s.Conversations[0].Conversation != "c-1" || s.Conversations[0].Digest != Digest("人設：回答結尾加 PONG_TAG") {
		t.Errorf("state = %+v", s)
	}
}

func TestPreInvocationInjectsAConversationOnceAndSkipsWhatSessionStartAlreadyGave(t *testing.T) {
	src := tmpSource(t, "規則 A")
	first := Reply("PreInvocation", conv("c-2"), src, "")
	if !first.HasReply || stepTexts(t, first.Reply)[1] != "規則 A" {
		t.Errorf("first = %+v", first)
	}
	if again := Reply("PreInvocation", conv("c-2"), src, ""); again.HasReply {
		t.Error("同內容不重複")
	}
	src2 := tmpSource(t, "規則 A")
	Reply("SessionStart", conv("c-3"), src2, "")
	if out := Reply("PreInvocation", conv("c-3"), src2, ""); out.HasReply {
		t.Error("SessionStart 已注入的對話不重複")
	}
}

func TestAChangedTextIsInjectedAgainWithAReplaceHeader(t *testing.T) {
	src := tmpSource(t, "舊人設")
	Reply("PreInvocation", conv("c-4"), src, "")
	if err := os.WriteFile(src, []byte("新人設"), 0o600); err != nil {
		t.Fatal(err)
	}
	again := stepTexts(t, Reply("PreInvocation", conv("c-4"), src, "").Reply)
	if again[0] != HeaderReplace || again[1] != "新人設" {
		t.Errorf("replace = %v", again)
	}
	if Reply("PreInvocation", conv("c-4"), src, "").HasReply {
		t.Error("同一新內容第二次不注入")
	}
	other := stepTexts(t, Reply("PreInvocation", conv("c-5"), src, "").Reply)
	if other[0] != HeaderNew {
		t.Errorf("other conversation = %v", other)
	}
}

func TestAMissingOrOversizedSourceNeverBlocksAndLogsWhy(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "nope.md")
	out := Reply("SessionStart", conv("c-6"), gone, "gemini-4-neon-low")
	if !strings.Contains(out.Note, "讀不到") || !strings.Contains(out.Note, "Co-Authored-By") {
		t.Errorf("note = %q", out.Note)
	}
	if n := len(stepTexts(t, out.Reply)); n != 1 {
		t.Errorf("steps = %d, want only attribution", n)
	}
	if Reply("PreInvocation", conv("c-6"), gone, "").HasReply {
		t.Error("missing source injected")
	}

	big := tmpSource(t, "")
	if err := os.WriteFile(big, []byte(strings.Repeat("a", MaxSourceBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	out = Reply("PreInvocation", conv("c-7"), big, "")
	if out.HasReply || !strings.Contains(out.Note, "256 KiB") {
		t.Errorf("oversized = %+v", out)
	}
}

func TestAnEmptySourceOrNoConversationOrNoPathInjectsNothing(t *testing.T) {
	empty := tmpSource(t, "   \n")
	if msgs := stepTexts(t, Reply("SessionStart", conv("c-8"), empty, "").Reply); len(msgs) != 1 {
		t.Errorf("empty session start = %v", msgs)
	}
	if Reply("PreInvocation", conv("c-8"), empty, "").HasReply {
		t.Error("empty source injected")
	}
	src := tmpSource(t, "規則")
	if Reply("PreInvocation", map[string]any{}, src, "").HasReply {
		t.Error("no conversation")
	}
	if Reply("PreInvocation", conv("c-9"), "", "").HasReply {
		t.Error("no path")
	}
	if Reply("Stop", conv("c-9"), src, "").HasReply {
		t.Error("Stop")
	}
}

func TestTheStateKeepsOnlyTheLatestConversationsAndSurvivesACorruptFile(t *testing.T) {
	src := tmpSource(t, "規則")
	dir := filepath.Dir(src)
	if err := os.WriteFile(filepath.Join(dir, StateFile), []byte("{不是 JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < KeepConversations+5; i++ {
		Reply("PreInvocation", conv("c-"+itoa(i)), src, "")
	}
	s := readState(filepath.Join(dir, StateFile))
	if len(s.Conversations) != KeepConversations {
		t.Fatalf("kept %d", len(s.Conversations))
	}
	if last := s.Conversations[len(s.Conversations)-1].Conversation; last != "c-"+itoa(KeepConversations+4) {
		t.Errorf("last = %s", last)
	}
}

func itoa(i int) string {
	return strconv.Itoa(i)
}
