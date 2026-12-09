package delivery

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func userEntry(t *testing.T, content any) string {
	t.Helper()
	return jsonLine(t, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func claudeHits(t *testing.T, path string, offset uint64, text string) (int, error) {
	t.Helper()
	return LogHitsSince(context.Background(), localfs.New(), LogClaude, path, offset, text)
}

func mustHits(t *testing.T, path string, offset uint64, text string) int {
	t.Helper()
	n, err := claudeHits(t, path, offset, text)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTheTranscriptIsReadFromTheBaselineOffsetAndComparedByteForByte(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	code := "修這段：\n\nfn main() {\n    println!(\"hi\");  \n}"
	if err := os.WriteFile(path, []byte(userEntry(t, code)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	offset, err := TranscriptLen(context.Background(), localfs.New(), path)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, mustHits(t, path, offset, code), 0, "nothing after the baseline")
	var long strings.Builder
	for i := range 2000 {
		long.WriteString("  line " + string(rune('0'+i%10)) + "\n")
	}
	appended := []string{
		userEntry(t, "修這段：\nfn main() {\nprintln!(\"hi\");\n}"),
		userEntry(t, []any{map[string]any{"type": "tool_result", "content": code}}),
		jsonLine(t, map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"content": code}}),
		userEntry(t, code),
		userEntry(t, []any{map[string]any{"type": "text", "text": long.String()}}),
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(strings.Join(appended, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	eq(t, mustHits(t, path, offset, code), 1, "exactly the typed entry")
	eq(t, mustHits(t, path, offset, strings.ReplaceAll(code, "  \n", "\n")), 0, "trailing spaces are content")
	eq(t, mustHits(t, path, offset, long.String()), 1, "2k lines")
	if n, err := claudeHits(t, path, offset+1, code); err != nil || n > 1 {
		t.Fatalf("a baseline inside the first appended line: %d %v", n, err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := claudeHits(t, path, offset, code); err == nil {
		t.Fatal("a log that shrank below the baseline must be an error")
	}
	if _, err := claudeHits(t, filepath.Join(t.TempDir(), "missing.jsonl"), 0, code); err == nil {
		t.Fatal("a missing log must be an error")
	}
}

func TestCompactSummariesAndCommandEchoesDoNotChangeTheDeliveryCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	summary := jsonLine(t, map[string]any{"type": "user", "isCompactSummary": true, "isVisibleInTranscriptOnly": true,
		"message": map[string]any{"role": "user", "content": "This session is being continued from a previous conversation. Summary: ..."}})
	echo := userEntry(t, "<command-name>/compact</command-name>\n<command-args></command-args>")
	write := func(lines ...string) {
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(summary, echo, userEntry(t, "送出的那句"), summary)
	eq(t, mustHits(t, path, 0, "送出的那句"), 1, "summaries and echoes are skipped")
	sameText := jsonLine(t, map[string]any{"type": "user", "isCompactSummary": true, "message": map[string]any{"role": "user", "content": "送出的那句"}})
	write(sameText, userEntry(t, "送出的那句"))
	eq(t, mustHits(t, path, 0, "送出的那句"), 1, "a summary with our text is not ours")
	_, ok := LogUserText(LogClaude, summary)
	eq(t, ok, false, "summary has no user text")
	_, ok = LogUserText(LogClaude, echo)
	eq(t, ok, false, "command echo has no user text")
}

func TestApiRequestRecordsDoNotChangeTheDeliveryCount(t *testing.T) {
	log := strings.TrimRight(fixture(t, "claude_2.1.300_api_request.jsonl"), "\n")
	path := filepath.Join(t.TempDir(), "t.jsonl")
	blob := jsonLine(t, map[string]any{"type": "api-request-blob", "hash": "h", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "送出的那句"}}}})
	if err := os.WriteFile(path, []byte(strings.Join([]string{log, userEntry(t, "送出的那句"), log, blob}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	eq(t, mustHits(t, path, 0, "送出的那句"), 1, "request records are skipped")
	for _, l := range strings.Split(log, "\n") {
		if _, ok := LogUserText(LogClaude, l); ok {
			t.Fatalf("api request line yielded user text: %s", l)
		}
	}
}

func TestAPromptTheCliWrappedAsPastedContentIsStillOurPrompt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, []byte(fixture(t, "claude_2.1.278_pasted_content.jsonl")), 0o600); err != nil {
		t.Fatal(err)
	}
	hits := func(text string) int { return mustHits(t, path, 0, text) }
	eq(t, hits("請只回覆 OK 兩個字母，不要多說任何其他的話，也不要使用任何工具。"), 1, "whole prompt wrapped")
	eq(t, hits("請只回覆 OK 兩個字母不要多說其他話"), 1, "19 chars: not wrapped")
	eq(t, hits("請只回覆 OK 兩個字母，不要多說其他話"), 1, "20 chars: wrapped")
	eq(t, hits("第一行：這是多行貼上測試。\n第二行：請不要使用任何工具。\n第三行：還是一樣。\n第四行：只回覆 OK 兩個字母。"), 1, "multi-line")
	eq(t, hits("這段文字裡有字面的 <pasted_content id=\"1234\">x</pasted_content id=\"1234\"> 標籤，請只回覆 OK 兩個字母。"), 1, "literal tags escaped by the CLI")
	eq(t, hits("請只回覆 OK 兩個字母"), 0, "a contained fragment does not count")
}

func TestOnlyAnErrorAboutFormatDowngradesTheRead(t *testing.T) {
	e := func(code, msg string) error { return &herdr.HerdrError{Code: code, Message: msg} }
	eq(t, composer.AnsiUnsupported(e("invalid_params", "unknown field `format`")), true, "format error")
	eq(t, composer.AnsiUnsupported(e("invalid_params", "lines must be positive")), false, "other invalid params")
	eq(t, composer.AnsiUnsupported(e("unsupported", "pane is gone")), false, "other code")
}

func TestTheScanSourceIsTheOneHerdrAccepts(t *testing.T) {
	eq(t, ScanSource, "recent_unwrapped", "the real-herdr check is opt-in (AM_TEST_REAL_HERDR) and has no Go counterpart")
}
