package codexupdate

import "testing"

const startupBanner = `╭─────────────────────────────────────────────╮
│ >_ OpenAI Codex (v0.154.0)                  │
│ model: gpt-5.6-luna   /model to change      │
╰─────────────────────────────────────────────╯
`

func TestTheRunningVersionComesOffTheStartupBanner(t *testing.T) {
	if v, ok := ParseRunningVersion(startupBanner); !ok || v != "0.154.0" {
		t.Fatalf("got %q,%v", v, ok)
	}
	if _, ok := ParseRunningVersion("just chatting\n"); ok {
		t.Fatal("no banner, no version")
	}
}

func TestTheRunningVersionIsRememberedAfterTheBannerScrollsAway(t *testing.T) {
	const id = "run-remember-test"
	if v, ok := RememberRunning(id, startupBanner); !ok || v != "0.154.0" {
		t.Fatalf("first read: %q,%v", v, ok)
	}
	if v, ok := RememberRunning(id, "long conversation\n"); !ok || v != "0.154.0" {
		t.Fatalf("banner scrolled away: %q,%v", v, ok)
	}
	if _, ok := RememberRunning("run-other", "nothing\n"); ok {
		t.Fatal("unknown run stays unknown")
	}
}

func TestAFinishedRunsRememberedVersionIsDroppedBySweep(t *testing.T) {
	RememberRunning("retain-gone", "│ >_ OpenAI Codex (v0.154.0) │")
	RememberRunning("retain-kept", "│ >_ OpenAI Codex (v0.155.1) │")
	RetainRuns([]string{"retain-kept"})
	if _, ok := RunningVersionOf("retain-gone"); ok {
		t.Fatal("a finished run does not stay in memory")
	}
	if v, ok := RunningVersionOf("retain-kept"); !ok || v != "0.155.1" {
		t.Fatalf("kept run: %q,%v", v, ok)
	}
}

func TestTheStoredVersionFillsInOnlyWhenMemoryHasNone(t *testing.T) {
	RememberCLIVersion("stored-only", "0.160.0")
	if v, ok := RunningVersionOr("stored-only", nil); !ok || v != "0.160.0" {
		t.Fatalf("memory from --version: %q,%v", v, ok)
	}
	db161 := "0.161.0"
	if v, ok := RunningVersionOr("db-only", &db161); !ok || v != "0.161.0" {
		t.Fatalf("after restart memory is empty, DB decides: %q,%v", v, ok)
	}
	bad := "nonsense"
	if _, ok := RunningVersionOr("db-only-bad", &bad); ok {
		t.Fatal("unreadable stored version stays unknown")
	}
	RememberRunning("both", "│ >_ OpenAI Codex (v0.162.0) │")
	old := "0.100.0"
	if v, ok := RunningVersionOr("both", &old); !ok || v != "0.162.0" {
		t.Fatalf("memory from the banner wins: %q,%v", v, ok)
	}
	if _, ok := RunningVersionOr("none", nil); ok {
		t.Fatal("nothing known")
	}
}
