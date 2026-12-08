package config

import "testing"

func TestNormalizeEffortTrimsLowercasesAndChecksTheKind(t *testing.T) {
	cases := []struct {
		kind, in, want string
		wantErr        bool
	}{
		{"grok", " High ", "high", false},
		{"grok", "xhigh", "xhigh", false},
		{"grok", "max", "", true},
		{"agy", "high", "", true},
		{"agy", "", "", false},
		{"codex", "xhigh", "xhigh", false},
		{"codex", "none", "none", false},
		{"codex", "turbo", "", true},
		{"claude", "High", "high", false},
		{"claude", "   ", "", false},
		{"claude-api", "max", "max", false},
		{"openai-api", "none", "none", false},
		{"claude-api", "none", "", true},
		{"unknown", "low", "", true},
	}
	for _, c := range cases {
		got, err := NormalizeEffort(c.kind, c.in)
		if (err != nil) != c.wantErr {
			t.Fatalf("NormalizeEffort(%q,%q) err=%v, wantErr=%v", c.kind, c.in, err, c.wantErr)
		}
		if got != c.want {
			t.Fatalf("NormalizeEffort(%q,%q)=%q, want %q", c.kind, c.in, got, c.want)
		}
	}
}
