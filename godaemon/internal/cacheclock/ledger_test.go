package cacheclock

import (
	"context"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func testClock() *portstest.FakeClock { return portstest.NewFakeClock(0) }

type fakeWindows struct {
	window map[string]bool
	echo   map[string]bool
}

func (f fakeWindows) WindowOpen(runID string) bool { return f.window[runID] }

func (f fakeWindows) EchoOpen(runID string) bool { return f.echo[runID] }

func (f fakeWindows) RetainRuns([]string) {}

func eq(t *testing.T, what string, got *string, want string) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s: got %v want %q", what, got, want)
	}
}

func TestAgyTranscriptTimeOnlyMovesForward(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	c.OnAgyTranscript("agy-run-1", "2026-10-04T10:00:00.000Z")
	c.OnAgyTranscript("agy-run-1", "2026-10-04T09:00:00.000Z")
	eq(t, "舊紀錄不倒退", c.StatuslineAt("agy-run-1"), "2026-10-04T10:00:00.000Z")
	c.OnAgyTranscript("agy-run-1", "2026-10-04T10:05:00.000Z")
	eq(t, "較新的紀錄前移", c.StatuslineAt("agy-run-1"), "2026-10-04T10:05:00.000Z")
	c.OnAgyTranscript("agy-run-1", "not-a-time")
	eq(t, "解不開的紀錄不動", c.StatuslineAt("agy-run-1"), "2026-10-04T10:05:00.000Z")
}

func TestStatuslineCountsOnlyWhenTheAPIFingerprintMoves(t *testing.T) {
	a := `{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5},"status_line":"x"}`
	redraw := `{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5},"session_name":"改名"}`
	b := `{"cost":{"total_api_duration_ms":180},"context_window":{"total_output_tokens":9}}`
	c := New(fakeWindows{}, testClock())
	run := "r-statusline-fp"
	if c.OnStatusline(run, nil, sp(a), "2026-10-04T11:00:00.000Z") {
		t.Fatal("沒有舊值不算")
	}
	if c.OnStatusline(run, sp(a), sp(redraw), "2026-10-04T11:01:00.000Z") {
		t.Fatal("閒置重繪（指紋沒變）不算")
	}
	if c.StatuslineAt(run) != nil {
		t.Fatal("重繪不該寫入記憶體帳")
	}
	if !c.OnStatusline(run, sp(redraw), sp(b), "2026-10-04T11:02:00.000Z") {
		t.Fatal("指紋變了要算")
	}
	eq(t, "statusline 時間", c.StatuslineAt(run), "2026-10-04T11:02:00.000Z")
	if c.OnStatusline("r-statusline-empty", sp("{}"), sp(`{"model":{}}`), testNow) {
		t.Fatal("沒有任何指紋欄位不算")
	}
	if c.OnStatusline("r-bad-json", sp("{"), sp(b), testNow) {
		t.Fatal("解不開的 JSON 不算")
	}
}

func TestStatuslineIgnoresWhenAKeepWarmWindowIsOpen(t *testing.T) {
	a := `{"cost":{"total_api_duration_ms":100}}`
	b := `{"cost":{"total_api_duration_ms":200}}`
	for name, w := range map[string]fakeWindows{
		"window": {window: map[string]bool{"r": true}},
		"echo":   {echo: map[string]bool{"r": true}},
	} {
		c := New(w, testClock())
		if c.OnStatusline("r", sp(a), sp(b), testNow) {
			t.Fatalf("%s 開著時不記帳", name)
		}
		if c.StatuslineAt("r") != nil {
			t.Fatalf("%s 開著時不該有紀錄", name)
		}
	}
}

func TestStatuslineReceivedIsRecordedAndRetained(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	c.OnStatuslineReceived("r1", "2026-10-04T11:00:00.000Z")
	c.OnStatuslineReceived("r2", "2026-10-04T11:00:00.000Z")
	c.OnAgyTranscript("r1", "2026-10-04T11:00:00.000Z")
	c.OnAgyTranscript("r2", "2026-10-04T11:00:00.000Z")
	eq(t, "received", c.StatuslineReceivedAt("r1"), "2026-10-04T11:00:00.000Z")
	c.RetainRuns([]string{"r1"})
	if c.StatuslineReceivedAt("r2") != nil || c.StatuslineAt("r2") != nil {
		t.Fatal("RetainRuns 應清掉不在名單內的 run")
	}
	eq(t, "保留的 run 不動", c.StatuslineAt("r1"), "2026-10-04T11:00:00.000Z")
	eq(t, "保留的 received 不動", c.StatuslineReceivedAt("r1"), "2026-10-04T11:00:00.000Z")
}

func TestNewRejectsNilWindows(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("KeepWarmWindows 是 nil 時應 panic")
		}
	}()
	New(nil, testClock())
}

func TestRetainRunsAlsoSweepsTheSharedPromptCacheStore(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	path := t.TempDir() + "/rollout.jsonl"
	line := `{"timestamp":"2026-11-21T10:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":3},"model_context_window":100}}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	c.PromptCache().RefreshLocal(context.Background(), localfs.New(), "gone", "s", func(context.Context) (string, bool) { return path, true })
	if _, ok := c.PromptCache().CodexContextPct("gone"); !ok {
		t.Fatal("讀數沒進 store")
	}
	c.RetainRuns(nil)
	if _, ok := c.PromptCache().CodexContextPct("gone"); ok {
		t.Fatal("結束的 run 沒清掉")
	}
}

func TestStatuslineFingerprintUsesRustStoredNumbers(t *testing.T) {
	c := New(fakeWindows{}, testClock())
	a := `{"context_window":{"current_usage":{"score":0.00048699999999999997,"count":9007199254740993}}}`
	same := `{"context_window":{"current_usage":{"score":0.000487,"count":9007199254740993}}}`
	different := `{"context_window":{"current_usage":{"score":0.000487,"count":9007199254740992}}}`
	if c.OnStatusline("fixture", sp(a), sp(same), testNow) {
		t.Fatal("Rust-equivalent floats changed the fingerprint")
	}
	if !c.OnStatusline("fixture", sp(same), sp(different), testNow) {
		t.Fatal("distinct large integers shared a fingerprint")
	}
}
