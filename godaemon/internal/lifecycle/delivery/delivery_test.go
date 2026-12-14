package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func u32(n uint32) *uint32 { return &n }
func sp(s string) *string  { return &s }

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", msg, got, want)
	}
}

func TestEveryOutcomeRecordsWhatTheTurnStoresAndWhetherItMayBeResent(t *testing.T) {
	cases := []struct {
		d    Delivered
		want DeliveryRecord
		ok   bool
	}{
		{Delivered{Kind: Submitted}, DeliveryRecord{Stored: "ok", Verified: true, AutoResend: false}, true},
		{Delivered{Kind: Handed}, DeliveryRecord{Stored: "ok", Verified: false, AutoResend: true}, true},
		{Delivered{Kind: Unverified}, DeliveryRecord{Stored: "ok", Verified: false, AutoResend: false}, true},
		{Delivered{Kind: Unproven}, DeliveryRecord{Stored: "unknown", Verified: false, AutoResend: true}, true},
		{Delivered{Kind: NotAttempted}, DeliveryRecord{}, false},
	}
	for _, c := range cases {
		got, ok := c.d.Record()
		eq(t, got, c.want, "record")
		eq(t, ok, c.ok, "has record")
	}
}

func TestSendNowPressesTheTwoKeyChordAndOnlyATypedPlanSwitchesToIt(t *testing.T) {
	eq(t, strings.Join(SubmitSendNow.Keys(), "+"), "ctrl+x+ctrl+s", "chord")
	eq(t, strings.Join(SubmitEnter.Keys(), "+"), "Enter", "enter")
	typed := Plan{Kind: PlanType, Pane: "p"}.SubmittingWith(SubmitSendNow)
	eq(t, typed.Submit, SubmitSendNow, "typed plan")
	agent := Plan{Kind: PlanAgentPrompt, Target: "t"}.SubmittingWith(SubmitSendNow)
	eq(t, agent.Submit, SubmitEnter, "agent prompt plan untouched")
}

func TestOnlyAShortPlainOneLinePromptIsProvableByAnEchoRow(t *testing.T) {
	eq(t, ProvableByEchoRow("hello", 2, u32(80)), true, "short")
	eq(t, ProvableByEchoRow("hello", 2, nil), false, "unknown width")
	eq(t, ProvableByEchoRow("two\nlines", 2, u32(80)), false, "newline")
	eq(t, ProvableByEchoRow(" padded", 2, u32(80)), false, "leading space")
	eq(t, ProvableByEchoRow("zero\u200bwidth", 2, u32(80)), false, "invisible")
	eq(t, ProvableByEchoRow("", 2, u32(80)), false, "empty")
	eq(t, ProvableByEchoRow(strings.Repeat("a", 72), 2, u32(80)), true, "fits with margin exactly")
	eq(t, ProvableByEchoRow(strings.Repeat("a", 73), 2, u32(80)), false, "no margin left")
	eq(t, ProvableByEchoRow(strings.Repeat("字", 37), 2, u32(80)), false, "wide chars count double")
}

func TestTheEchoNeedleIsTheFirstLineHeadAndSkipsFoldedOrUnreliableText(t *testing.T) {
	n, ok := EchoNeedle("  hello world\nsecond")
	eq(t, ok, true, "ok")
	eq(t, n, "hello world", "needle")
	n, _ = EchoNeedle(strings.Repeat("x", 40))
	eq(t, len(n), 24, "capped")
	n, _ = EchoNeedle("abcd\u200befgh")
	eq(t, n, "abcd", "stops at an invisible char")
	_, ok = EchoNeedle("ab")
	eq(t, ok, false, "too short")
	_, ok = EchoNeedle(strings.Repeat("x", 801))
	eq(t, ok, false, "folded paste")
	_, ok = EchoNeedle("a\nb\nc\nd\nlong enough")
	eq(t, ok, false, "folded by newlines")
	_, ok = EchoNeedle("   \n")
	eq(t, ok, false, "blank")
}

func TestEchoRowHitsCountOnlySingleUncontinuedRowsAboveTheComposer(t *testing.T) {
	screen := "❯ ping\n⏺ ok\n❯ ping\n  more text\n❯ ping\n─────\n❯ \n─────"
	eq(t, EchoRowHits("claude", screen, "ping"), 2, "claude")
	eq(t, EchoRowHits("codex", "› ping\nreply\n› ", "ping"), 1, "codex")
	eq(t, EchoRowHits("claude", "❯ other", "ping"), 0, "different text")
}

func TestAnOpenChoiceMenuIsNotConfusedWithAFramedComposerDraft(t *testing.T) {
	framed := "─────\n❯ 1. draft\n─────"
	eq(t, ClaudeOpenChoiceMenu(framed), false, "framed draft")
}

func TestAnUnreadyAgyDialogMakesTheBoxUnready(t *testing.T) {
	r := Recognizers{AgyBlockingDialog: func(s string) bool { return strings.Contains(s, "login") }}
	eq(t, int(r.BoxState("agy", "select login method")), 2, "dialog")
}

func writeLog(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "log.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const codexLine = `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi there"}]}}`

func TestLogHitsCountOnlyExactUserEntriesAfterTheBaseline(t *testing.T) {
	ctx := context.Background()
	files := localfs.New()
	p := writeLog(t, codexLine)
	size, err := TranscriptLen(ctx, files, p)
	if err != nil {
		t.Fatal(err)
	}
	hits, err := LogHitsSince(ctx, files, LogCodex, p, 0, "hi there")
	eq(t, hits, 1, "from the start")
	if err != nil {
		t.Fatal(err)
	}
	hits, _ = LogHitsSince(ctx, files, LogCodex, p, size, "hi there")
	eq(t, hits, 0, "baseline past the old entry")
	hits, _ = LogHitsSince(ctx, files, LogCodex, p, 0, "hi")
	eq(t, hits, 0, "not exact")
	if _, err := LogHitsSince(ctx, files, LogCodex, p, size+100, "hi there"); err == nil {
		t.Fatal("a log that shrank below the baseline must be an error, never zero")
	}
	if _, err := LogHitsSince(ctx, files, LogCodex, filepath.Join(t.TempDir(), "gone"), 0, "x"); err == nil {
		t.Fatal("unreadable must be an error")
	}
}

func TestChooseProofPrefersTheTranscriptThenEchoRowThenUnverified(t *testing.T) {
	ctx := context.Background()
	files := localfs.New()
	log := writeLog(t, "{}")
	base := ProofInputs{Kind: "claude", HostIsLocal: true, Hooks: true, SessionID: sp("s"), TranscriptPath: &log, PaneCols: u32(80)}
	p, d := ChooseProof(ctx, files, base, "hello")
	eq(t, d == nil, true, "no refusal")
	eq(t, p.Kind, ProofTranscript, "transcript")
	eq(t, p.Format, LogClaude, "format")

	agy := base
	agy.Kind = "agy"
	p, _ = ChooseProof(ctx, files, agy, "hello")
	eq(t, p.Format, LogAgy, "agy format")

	remote := base
	remote.HostIsLocal = false
	p, _ = ChooseProof(ctx, files, remote, "hello")
	eq(t, p.Kind, ProofEchoRow, "remote falls to echo row")
	p, _ = ChooseProof(ctx, files, remote, "two\nlines")
	eq(t, p.Kind, ProofUnverified, "unprovable")

	noSession := base
	noSession.SessionID = nil
	_, d = ChooseProof(ctx, files, noSession, "two\nlines")
	if d == nil || d.Reason != "transcript_not_ready" || !d.Retry {
		t.Fatalf("claude with hooks and no transcript yet must wait: %+v", d)
	}
	noSession.Hooks = false
	p, d = ChooseProof(ctx, files, noSession, "two\nlines")
	eq(t, d == nil && p.Kind == ProofUnverified, true, "no hooks never waits")

	_, d = ChooseProof(ctx, files, base, strings.Repeat("x", MaxProvableChars+1))
	if d == nil || d.Reason != "prompt_too_long_to_prove" || d.Retry {
		t.Fatalf("too long: %+v", d)
	}
}

func TestACodexPromptWaitsOnceForTheRolloutThenFallsBack(t *testing.T) {
	ctx := context.Background()
	files := localfs.New()
	in := ProofInputs{Kind: "codex", HostIsLocal: true, SessionID: sp("s"), PaneCols: u32(80)}
	_, d := ChooseProof(ctx, files, in, "hello")
	if d == nil || d.Reason != "codex_log_not_ready" || !d.Retry {
		t.Fatalf("first: %+v", d)
	}
	in.WaitedForLog = true
	p, d := ChooseProof(ctx, files, in, "hello")
	eq(t, d == nil && p.Kind == ProofEchoRow, true, "after waiting")
	log := writeLog(t, codexLine)
	in.CodexLog = &log
	p, _ = ChooseProof(ctx, files, in, "hello")
	eq(t, p.Format, LogCodex, "rollout found")
}

func TestSameSessionDetectsAChangedSessionOrTranscriptPath(t *testing.T) {
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','k8','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at) VALUES ('r','b','running','idle','s1','/t.jsonl','t');`)
	ctx := context.Background()
	proof := Proof{Kind: ProofTranscript, Format: LogClaude, Path: "/t.jsonl", SessionID: "s1"}
	eq(t, SameSession(ctx, store, "r", proof), SessionSame, "same")
	eq(t, SameSession(ctx, store, "r", Proof{Kind: ProofEchoRow}), SessionSame, "no transcript to move")
	moved := proof
	moved.SessionID = "s2"
	eq(t, SameSession(ctx, store, "r", moved), SessionChanged, "session")
	moved = proof
	moved.Path = "/other"
	eq(t, SameSession(ctx, store, "r", moved), SessionChanged, "path")
	moved.Format = LogCodex
	eq(t, SameSession(ctx, store, "r", moved), SessionSame, "codex ignores the path")
	eq(t, SameSession(ctx, store, "gone", proof), SessionChanged, "deleted run")
	_ = db.Run{}
}

func TestADashFrameIsNotAFramedComposerSoItIsAnOpenMenu(t *testing.T) {
	eq(t, ClaudeOpenChoiceMenu("---\n❯ 1. Yes\n  2. No\n---"), true, "dash frame")
}

func TestAgyWithoutADialogRecognizerFailsClosed(t *testing.T) {
	eq(t, int(Recognizers{}.BoxState("agy", "anything")), 2, "agy nil recognizer")
	eq(t, Recognizers{}.unready("claude", "plain"), false, "other kinds unaffected")
}

func TestShouldRepasteNeedsAGuardEmptyBoxAndNoGrowth(t *testing.T) {
	echo := Proof{Kind: ProofEchoRow}
	eq(t, ShouldRepaste(echo, true, false), true, "repaste")
	eq(t, ShouldRepaste(echo, true, true), false, "evidence grew")
	eq(t, ShouldRepaste(echo, false, false), false, "box not empty")
	eq(t, ShouldRepaste(Proof{Kind: ProofUnverified}, true, false), false, "unverified")
}

func TestTheZeroDeliveredIsNeverASuccessAndRecordsAsUnproven(t *testing.T) {
	var d Delivered
	eq(t, d.Kind, DeliveredNone, "zero kind")
	eq(t, d.Kind != Submitted, true, "not submitted")
	rec, ok := d.Record()
	eq(t, ok, true, "has a record")
	eq(t, rec, DeliveryRecord{Stored: "unknown", Verified: false, AutoResend: true}, "unknown, resendable, unverified")
}

func TestAClaudeStartupQuestionWithoutNumbersIsNotAnEmptyComposer(t *testing.T) {
	b, err := os.ReadFile("../tuiprompts/testdata/claude-2.1.339-synth-account-switch-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, int(Recognizers{}.BoxState("claude", string(b))), 2, "account question")
}

func TestClaude339QuestionAndUnsentDraftNeverReadAsEmptyComposer(t *testing.T) {
	for _, name := range []string{
		"claude-2.1.339-ask-user-question.txt",
		"claude-2.1.339-ask-user-question-unsent-draft.txt",
	} {
		b, err := os.ReadFile("../tuiprompts/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		got := Recognizers{}.BoxState("claude", string(b))
		if got == 0 {
			t.Errorf("%s: box state = %d, want never empty (a prompt must not be typed over a question)", name, got)
		}
	}
}
