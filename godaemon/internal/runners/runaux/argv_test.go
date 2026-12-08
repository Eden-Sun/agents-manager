package runaux

import "testing"

func splitArgv(s ...string) []string { return s }

func TestArgvModelAndEffortScanStopsAtDoubleDash(t *testing.T) {
	m, e := ModelEffortFromArgv("claude", splitArgv("claude", "--model", "sonnet", "--", "--model=haiku"))
	if m != "sonnet" || e != "" {
		t.Fatalf("got %q %q", m, e)
	}
	m, e = ModelEffortFromArgv("claude", splitArgv("claude", "--effort", "high", "--", "--effort=low"))
	if m != "" || e != "high" {
		t.Fatalf("got %q %q", m, e)
	}
	if fast, known := FastFromArgv("codex", splitArgv("codex", "--", "--config=service_tier=priority")); known || fast {
		t.Fatalf("fast after -- must be unknown, got %v %v", fast, known)
	}
}

func TestArgvUnparseableLeavesFieldsUnset(t *testing.T) {
	if m, e := ModelEffortFromArgv("claude", splitArgv("claude", "--dangerously-skip-permissions")); m != "" || e != "" {
		t.Fatalf("got %q %q", m, e)
	}
	if m, e := ModelEffortFromArgv("grok", splitArgv("grok", "--reasoning-effort", "max")); m != "" || e != "" {
		t.Fatalf("got %q %q", m, e)
	}
	m, e := ModelEffortFromArgv("claude", splitArgv("claude", "--model", "--effort", "high"))
	if m != "" || e != "high" {
		t.Fatalf("got %q %q", m, e)
	}
}

func TestArgvModelAndEffortFromInlineAndConfig(t *testing.T) {
	m, e := ModelEffortFromArgv("grok", splitArgv("grok", "--always-approve", "-m", "grok-4.6", "--reasoning-effort", "high"))
	if m != "grok-4.6" || e != "high" {
		t.Fatalf("grok: %q %q", m, e)
	}
	m, e = ModelEffortFromArgv("claude", splitArgv("claude", "--model=sonnet", "--effort=xhigh"))
	if m != "sonnet" || e != "xhigh" {
		t.Fatalf("claude inline: %q %q", m, e)
	}
	m, e = ModelEffortFromArgv("codex", splitArgv("codex", "-m", "gpt-5.6-sol", "-c", `model_reasoning_effort="max"`, "-c", `service_tier="priority"`))
	if m != "gpt-6.1-sol" || e != "max" {
		t.Fatalf("codex: %q %q", m, e)
	}
}

func TestArgvAdoptedModelIsCanonicalizedOnlyForRetiredNames(t *testing.T) {
	cases := []struct {
		kind string
		argv []string
		want string
	}{
		{"codex", splitArgv("codex", "-m", "gpt-5.6-sol"), "gpt-6.1-sol"},
		{"codex", splitArgv("codex", "-m", "gpt-5.6-terra"), "gpt-6.1-sol"},
		{"codex", splitArgv("codex", "-m", "gpt-5.6-luna"), "gpt-6-luna"},
		{"claude", splitArgv("claude", "--model", "opus"), "claude-opus-5-5"},
		{"claude", splitArgv("claude", "--model", "claude-opus-4-1"), "claude-opus-4-1"},
	}
	for _, c := range cases {
		if m, _ := ModelEffortFromArgv(c.kind, c.argv); m != c.want {
			t.Fatalf("%v: got %q want %q", c.argv, m, c.want)
		}
	}
}

func TestFastFromArgvReadsCodexServiceTier(t *testing.T) {
	cases := []struct {
		kind  string
		argv  []string
		fast  bool
		known bool
	}{
		{"codex", splitArgv("codex", "-c", `service_tier="priority"`), true, true},
		{"codex", splitArgv("codex", "-c", `service_tier="fast"`), true, true},
		{"codex", splitArgv("codex", "-c", `service_tier=""`), false, true},
		{"codex", splitArgv("codex", "-c", `service_tier="default"`), false, true},
		{"codex", splitArgv("codex", "-c", `service_tier="turbo"`), false, false},
		{"codex", splitArgv("codex", "-c", `model="x"`), false, false},
		{"claude", splitArgv("claude", "-c", `service_tier="priority"`), false, false},
	}
	for _, c := range cases {
		fast, known := FastFromArgv(c.kind, c.argv)
		if fast != c.fast || known != c.known {
			t.Fatalf("%v: got %v %v want %v %v", c.argv, fast, known, c.fast, c.known)
		}
	}
}

func TestGrokFallsBackToItsTerminalTitle(t *testing.T) {
	cases := []struct {
		title, model, effort string
	}{
		{"Grok 4.6 (xhigh)", "grok-4.6", "xhigh"},
		{"Grok 4.6", "grok-4.6", ""},
		{"遠端主機 gh 登入 API 與 UI - grok", "", ""},
		{"Grok Code Fast", "", ""},
	}
	for _, c := range cases {
		m, e := GrokTitleModelEffort(c.title)
		if m != c.model || e != c.effort {
			t.Fatalf("%q: got %q %q", c.title, m, e)
		}
	}
}

func TestGrokEffortIsReadOffTheTUIFooter(t *testing.T) {
	high := "  │ ❯                                        │\n  ╰──────────────── Grok 4.6 (high) · always-approve ─╯\n"
	if got := GrokEffortFromScreen(high); got != "high" {
		t.Fatalf("high: %q", got)
	}
	medium := "  ╰──────────────────────────────── Grok 4.6 (medium) · always-approve ─╯\n"
	if got := GrokEffortFromScreen(medium); got != "medium" {
		t.Fatalf("medium: %q", got)
	}
	if got := GrokEffortFromScreen("claude composer, no grok footer"); got != "" {
		t.Fatalf("no footer: %q", got)
	}
}

func TestGrokEffortReadbackUsesTheComposerNotAnEarlierSwitchLine(t *testing.T) {
	screen := "  ⏺ Switched to Grok 4.7 (low effort)\n\n  ╭────────────────────────────────────────────────╮\n  │ ❯                                              │\n  ╰────────────── Grok 4.7 (high) · always-approve ─╯\n"
	if got := GrokEffortFromScreen(screen); got != "high" {
		t.Fatalf("got %q", got)
	}
}

func TestGrokComposerFragmentJoinsWrappedBottomBox(t *testing.T) {
	screen := "x\n  ╰─────────────\n  Grok 4.6 (high)\n  · always-approve ─╯\n"
	frag, ok := GrokComposerFragment(screen)
	if !ok || frag != "Grok 4.6 (high) · always-approve ─╯" {
		t.Fatalf("got %q %v", frag, ok)
	}
}
