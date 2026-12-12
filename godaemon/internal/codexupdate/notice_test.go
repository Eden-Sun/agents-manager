package codexupdate

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func sp(s string) *string { return &s }

func pr(from, to string) *Prompt { return &Prompt{From: sp(from), To: to} }

func parsed(screen string) *Prompt {
	if p, ok := ParsePrompt(screen); ok {
		return &p
	}
	return nil
}

func val(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func wantDecide(t *testing.T, got *string, want *string, why string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %s, want %s", why, val(got), val(want))
	}
}

func TestTheInteractiveMenuIsReadWithBothVersions(t *testing.T) {
	t.Parallel()
	if got := parsed(menuFixture); !reflect.DeepEqual(got, pr("0.154.0", "0.155.1")) {
		t.Fatalf("%+v", got)
	}
}

func TestTheNonInteractiveBoxIsReadWithBothVersions(t *testing.T) {
	t.Parallel()
	if got := parsed(boxedFixture); !reflect.DeepEqual(got, pr("0.154.0", "0.155.1")) {
		t.Fatalf("%+v", got)
	}
	framed := "│ ✨ Update available! 0.154.0 -> 0.155.1 │\n│ Run sh -c 'curl x/install.sh | sh' to update. │\n"
	if got := parsed(framed); !reflect.DeepEqual(got, pr("0.154.0", "0.155.1")) {
		t.Fatalf("%+v", got)
	}
	command := "✨ Update available! 0.154.0 -> 0.155.1\nRun brew upgrade codex to update.\n"
	if got := parsed(command); !reflect.DeepEqual(got, pr("0.154.0", "0.155.1")) {
		t.Fatalf("a box naming a command to run is a prompt even without an installer: %+v", got)
	}
}

func TestAWrappedArrowAndAUnicodeArrowStillRead(t *testing.T) {
	t.Parallel()
	wrapped := "✨ Update available! 0.154.0\n-> 0.155.1\nRun sh -c 'curl x/install.sh | sh' to update.\n"
	if got := parsed(wrapped); !reflect.DeepEqual(got, pr("0.154.0", "0.155.1")) {
		t.Fatalf("%+v", got)
	}
	uni := "✨ Update available! 0.154.0 → 0.155.1\nRun sh -c 'curl x/install.sh | sh' to update.\n"
	if got := parsed(uni); !reflect.DeepEqual(got, pr("0.154.0", "0.155.1")) {
		t.Fatalf("%+v", got)
	}
}

func TestTheSentenceAloneOrQuotedInConversationIsNotAPrompt(t *testing.T) {
	t.Parallel()
	for screen, why := range map[string]string{
		"✨ Update available! 0.154.0 -> 0.155.1\n› hello\n":                                "後面沒有選項或安裝指令",
		"the banner says Update available! 0.154.0 -> 0.155.1 and then Run x to update.\n": "不在行首",
		"Update available soon\nRun the installer to update.\n":                            "沒有版本號",
		"": "empty",
		"Update installed · Restart to update\n":                             "那是 claude 的寫法",
		"✨ Update available! 0.154.0 -> 0.155.1\nRestart Codex to update.\n": "提到 to update 但沒有安裝指令",
	} {
		if got := parsed(screen); got != nil {
			t.Errorf("%s: %+v", why, got)
		}
	}
}

func TestTheNoticeSaysItMustBeInstalledFirst(t *testing.T) {
	t.Parallel()
	text := PendingText(sp("0.154.0"), "0.155.1")
	if !strings.HasPrefix(text, NoticePrefix) || !strings.Contains(text, "0.154.0 → 0.155.1") || !strings.Contains(text, "需安裝後重啟") {
		t.Fatal(text)
	}
	if !strings.Contains(PendingText(nil, "0.155.1"), "0.155.1") {
		t.Fatal("a notice without a starting version still names the target")
	}
}

func TestThePromptOnScreenAloneMakesAPendingNotice(t *testing.T) {
	t.Parallel()
	n := Decide(pr("0.154.0", "0.155.1"), sp("0.154.0"), sp("codex-cli 0.154.0"), nil, nil)
	if n == nil || !strings.Contains(*n, "需安裝後重啟") {
		t.Fatal(val(n))
	}
}

func TestOnceThePromptIsPushedOffScreenTheDiskVersionIsWhatRemains(t *testing.T) {
	t.Parallel()
	n := Decide(nil, sp("0.154.0"), sp("codex-cli 0.155.1"), nil, nil)
	if n == nil {
		t.Fatal("expected a notice")
	}
	for _, want := range []string{"0.155.1", "0.154.0", "已安裝", "重啟套用"} {
		if !strings.Contains(*n, want) {
			t.Fatalf("%s lacks %s", *n, want)
		}
	}
	if strings.Contains(*n, "需安裝") {
		t.Fatalf("已經裝好了，不能再叫人去裝：%s", *n)
	}
	wantDecide(t, Decide(nil, sp("0.155.1"), sp("codex-cli 0.155.1"), nil, nil), nil, "same version")
	wantDecide(t, Decide(nil, sp("0.155.1"), sp("codex-cli 0.154.0"), nil, nil), nil, "disk older")
	wantDecide(t, Decide(nil, nil, sp("codex-cli 0.155.1"), nil, nil), nil, "不知道跑著的版本就不比")
}

func TestAStalePromptDoesNotSayInstallWhenItIsAlreadyInstalled(t *testing.T) {
	t.Parallel()
	n := Decide(pr("0.154.0", "0.155.1"), nil, sp("codex-cli 0.155.1"), nil, nil)
	if n == nil || !strings.Contains(*n, "已安裝") || strings.Contains(*n, "需安裝") {
		t.Fatal(val(n))
	}
}

func TestAPendingNoticeSurvivesThePromptLeavingTheScreen(t *testing.T) {
	t.Parallel()
	pending := PendingText(sp("0.154.0"), "0.155.1")
	wantDecide(t, Decide(nil, sp("0.154.0"), sp("codex-cli 0.154.0"), nil, &pending), &pending, "pending survives")
	wantDecide(t, Decide(nil, nil, nil, nil, sp("Update installed · Restart to update")), nil, "claude wording is not kept")
}

func TestTheTriageLedgerAloneIsEnoughToKnowThereIsANewerVersion(t *testing.T) {
	t.Parallel()
	wantDecide(t, Decide(nil, nil, sp("codex-cli 0.155.1"), sp("0.157.0"), nil), sp(PendingText(sp("0.155.1"), "0.157.0")), "帳本比磁碟新＝有新版")
	wantDecide(t, Decide(nil, nil, sp("codex-cli 0.157.0"), sp("0.157.0"), nil), nil, "equal")
	wantDecide(t, Decide(nil, nil, sp("codex-cli 0.157.0"), sp("0.156.1"), nil), nil, "ledger older")
	wantDecide(t, Decide(nil, nil, nil, sp("0.157.0"), nil), nil, "nothing installed known")
	wantDecide(t, Decide(nil, sp("0.155.1"), nil, sp("0.157.0"), nil), sp(PendingText(sp("0.155.1"), "0.157.0")), "running only")
}

func TestTheNewerOfThePromptAndTheLedgerIsTheTarget(t *testing.T) {
	t.Parallel()
	wantDecide(t, Decide(pr("0.155.1", "0.156.1"), sp("0.155.1"), sp("codex-cli 0.155.1"), sp("0.157.0"), nil), sp(PendingText(sp("0.155.1"), "0.157.0")), "ledger newer")
	wantDecide(t, Decide(pr("0.155.1", "0.156.1"), sp("0.155.1"), sp("codex-cli 0.155.1"), sp("0.155.1"), nil), sp(PendingText(sp("0.155.1"), "0.156.1")), "prompt newer")
	wantDecide(t, Decide(pr("0.155.1", "0.156.1"), nil, sp("codex-cli 0.156.1"), sp("0.157.0"), nil), sp(PendingText(sp("0.156.1"), "0.157.0")), "stale prompt, ledger newer")
}

func TestAnExistingPendingNoticeMovesUpToTheLedgerVersionButNeverDown(t *testing.T) {
	t.Parallel()
	old := PendingText(sp("0.155.1"), "0.156.1")
	wantDecide(t, Decide(nil, nil, sp("codex-cli 0.155.1"), sp("0.157.0"), &old), sp(PendingText(sp("0.155.1"), "0.157.0")), "moves up")
	ahead := PendingText(sp("0.155.1"), "0.158.0")
	wantDecide(t, Decide(nil, nil, sp("codex-cli 0.155.1"), sp("0.157.0"), &ahead), &ahead, "never down")
}

func TestAPendingNoticeTurnsIntoInstalledOnceTheDiskCatchesUp(t *testing.T) {
	t.Parallel()
	pending := PendingText(sp("0.155.1"), "0.157.0")
	if from, ok := PendingFrom(pending); !ok || from != "0.155.1" {
		t.Fatalf("pending from = %q, %v", from, ok)
	}
	if _, ok := PendingFrom(PendingText(nil, "0.157.0")); ok {
		t.Fatal("a notice without a start has no from")
	}
	if _, ok := PendingFrom("Update installed · Restart to update"); ok {
		t.Fatal("claude wording has no from")
	}
	if to, ok := PendingTo(pending); !ok || to != "0.157.0" {
		t.Fatalf("pending to = %q, %v", to, ok)
	}
	if to, ok := PendingTo(PendingText(nil, "0.157.0")); !ok || to != "0.157.0" {
		t.Fatalf("pending to without a start = %q, %v", to, ok)
	}
	if _, ok := PendingTo("codex 有新版 0.157.0，已安裝，重啟套用"); ok {
		t.Fatal("an installed notice has no pending target")
	}
	n := Decide(nil, nil, sp("codex-cli 0.157.0"), sp("0.157.0"), &pending)
	if n == nil || !strings.Contains(*n, "已安裝") || strings.Contains(*n, "需安裝") || !strings.Contains(*n, "0.155.1") {
		t.Fatal(val(n))
	}
	wantDecide(t, Decide(nil, nil, sp("codex-cli 0.155.1"), sp("0.157.0"), &pending), &pending, "disk still old")
}

func TestTheRunningVersionFallsBackToThePromptsStartingVersion(t *testing.T) {
	t.Parallel()
	id := "run-remember-from-test"
	if v, ok := RememberRunningFrom(id, menuFixture, nil); !ok || v != "0.154.0" {
		t.Fatalf("%q, %v", v, ok)
	}
	if v, ok := RememberRunningFrom(id, "long conversation\n", nil); !ok || v != "0.154.0" {
		t.Fatalf("%q, %v", v, ok)
	}
	if _, ok := RememberRunningFrom("run-other-from", "nothing\n", nil); ok {
		t.Fatal("an unseen run has no version")
	}
	if v, ok := RememberRunningFrom("run-from-from", "x\n", pr("0.150.0", "0.151.0")); !ok || v != "0.150.0" {
		t.Fatalf("%q, %v", v, ok)
	}
}

func TestAnUnreadableDiskDoesNotTurnAnInstalledNoticeBackIntoNeedsInstall(t *testing.T) {
	t.Parallel()
	installed := "codex 有新版 0.157.0（這個 run 跑的是 0.156.0），已安裝，重啟套用"
	wantDecide(t, Decide(nil, sp("0.156.0"), nil, sp("0.157.0"), &installed), &installed, "unreadable disk keeps installed")
	wantDecide(t, Decide(pr("0.156.0", "0.157.0"), sp("0.156.0"), nil, sp("0.157.0"), &installed), &installed, "even with a prompt")
	if n := Decide(nil, sp("0.156.0"), nil, sp("0.157.0"), nil); n == nil || !strings.Contains(*n, "需安裝") {
		t.Fatal(val(n))
	}
	if n := Decide(nil, sp("0.156.0"), sp("codex-cli 0.156.0"), sp("0.157.0"), &installed); n == nil || !strings.Contains(*n, "需安裝") {
		t.Fatal(val(n))
	}
}

func TestNoticeWordingMatchesTheRustSource(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../crates/am-base/src/codex_update.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, want := range []string{
		`pub const NOTICE_PREFIX: &str = "codex 有新版";`,
		`format!("{NOTICE_PREFIX} {f} → {to}，需安裝後重啟")`,
		`format!("{NOTICE_PREFIX} {to}，需安裝後重啟")`,
		`format!("{NOTICE_PREFIX} {}（這個 run 跑的是 {running}），已安裝，重啟套用"`,
		`format!("{NOTICE_PREFIX} {}，已安裝，重啟套用", p.to)`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Rust wording changed, update the Go text: %s", want)
		}
	}
	if NoticePrefix != "codex 有新版" {
		t.Fatal("notice prefix drifted")
	}
	if got, _ := InstalledText("codex-cli 0.155.1", "0.154.0"); got != "codex 有新版 0.155.1（這個 run 跑的是 0.154.0），已安裝，重啟套用" {
		t.Fatal(got)
	}
	if got := PendingText(sp("0.154.0"), "0.155.1"); got != "codex 有新版 0.154.0 → 0.155.1，需安裝後重啟" {
		t.Fatal(got)
	}
	if got := Decide(pr("0.154.0", "0.155.1"), nil, sp("0.155.1"), nil, nil); val(got) != "codex 有新版 0.155.1，已安裝，重啟套用" {
		t.Fatal(val(got))
	}
}
