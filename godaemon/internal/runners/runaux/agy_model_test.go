package runaux

import "testing"

func TestAgyModelWithEffortAppendsOnlyToClaudeSlugs(t *testing.T) {
	cases := []struct{ model, effort, want string }{
		{"claude-opus-5-5", "High", "claude-opus-5-5-high"},
		{"claude-opus-5-5", " xhigh ", "claude-opus-5-5-xhigh"},
		{"claude-opus-5-5-low", "high", "claude-opus-5-5-low"},
		{"claude-opus-5-5", "bogus", "claude-opus-5-5"},
		{"claude-opus-5-5", "", "claude-opus-5-5"},
		{"gemini-3.8-flash-medium", "high", "gemini-3.8-flash-medium"},
	}
	for _, c := range cases {
		if got := AgyModelWithEffort(c.model, c.effort); got != c.want {
			t.Fatalf("AgyModelWithEffort(%q,%q)=%q want %q", c.model, c.effort, got, c.want)
		}
	}
}

func TestAgyFooterModelReadsTheStatusLineUnderTheRule(t *testing.T) {
	screen := "output\n" + "──────────────────────────────\n" + "  Gemini 3.8 Flash · high\n"
	got, ok := AgyFooterModel(screen)
	if !ok || got != "gemini-3.8-flash-high" {
		t.Fatalf("got %q %v", got, ok)
	}
	if AgyFooterIsOrchestrator(screen) {
		t.Fatal("plain model footer is not an orchestrator")
	}
}

func TestAgyFooterOrchestratorHasNoModelSlug(t *testing.T) {
	screen := "output\n" + "──────────────────────────────\n" + "  Orchestrator (Neon) · high\n  Gemini 3.8 Flash · high\n"
	if !AgyFooterIsOrchestrator(screen) {
		t.Fatal("orchestrator footer not recognised")
	}
	if got, ok := AgyFooterModel(screen); ok {
		t.Fatalf("orchestrator must not yield a model, got %q", got)
	}
}

func TestAgyFooterIgnoresScreensWithoutARuleAboveAShortTail(t *testing.T) {
	if _, ok := AgyFooterModel("Gemini 3.8 Flash · high\n"); ok {
		t.Fatal("no rule above the footer")
	}
	long := "──────────────────────────────\na\nb\nc\nGemini 3.8 Flash · high\n"
	if _, ok := AgyFooterModel(long); ok {
		t.Fatal("footer longer than three lines is not a footer")
	}
}

func TestAgyDisplayNameMapsBackToSlugs(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Claude Opus 5.5 (High)", "claude-opus-5-5-high"},
		{"Claude Sonnet 5.5 (Low)", "claude-sonnet-5-5-low"},
		{"Claude Haiku 9 (Max)", ""},
		{"Orchestrator (Argon)", "gemini-pro-orchestrator-g1-pro"},
		{"Orchestrator (Neon)", "gemini-pro-orchestrator-neon"},
		{"Orchestrator (Bad Name)", ""},
		{"Gemini 3.8 Flash (High)", "gemini-3.8-flash-high"},
		{"Gemini 3.8 Flash", ""},
	}
	for _, c := range cases {
		got, ok := AgyDisplayNameToSlug(c.in)
		if got != c.want || ok != (c.want != "") {
			t.Fatalf("AgyDisplayNameToSlug(%q)=%q,%v want %q", c.in, got, ok, c.want)
		}
	}
}

func TestAgyModelFallbackOnlyWhenTheIdentityLacksTheModel(t *testing.T) {
	list := AgyModelsFromText("gemini-3.8-flash-high\tFlash High\ngemini-3.8-flash-medium\tFlash Medium\n")
	if got, ok := AgyModelFallback(list, "gemini-3.8-flash-high"); ok {
		t.Fatalf("present model must not change, got %q", got)
	}
	if got, ok := AgyModelFallback(list, "gemini-4-neon-medium"); !ok || got != "gemini-3.8-flash-medium" {
		t.Fatalf("missing model falls back to default, got %q %v", got, ok)
	}
	if got, ok := AgyModelFallback(nil, "gemini-4-neon-medium"); ok {
		t.Fatalf("empty list means no judgement, got %q", got)
	}
}

func TestAgyFooterModelReadsUnderACtxPercentDivider(t *testing.T) {
	screen := "output\n" + "────────────────────── ctx 42% ──────\n" + "  Gemini 3.8 Flash · high\n"
	got, ok := AgyFooterModel(screen)
	if !ok || got != "gemini-3.8-flash-high" {
		t.Fatalf("got %q %v", got, ok)
	}
}

func TestAgyFooterModelReadsVersionlessHelium(t *testing.T) {
	screen := "output\n" + "──────────────────────────────\n" + "  Gemini Helium · medium\n"
	if got, ok := AgyFooterModel(screen); !ok || got != "gemini-helium-medium" {
		t.Fatalf("got %q %v", got, ok)
	}
}
