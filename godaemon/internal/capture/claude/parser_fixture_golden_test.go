package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type claudeGoldenCase struct {
	File         string  `json:"file"`
	StillBusy    bool    `json:"still_busy"`
	AwaitsInput  bool    `json:"awaits_input"`
	ExtractReply *string `json:"extract_reply"`
	Activity     *string `json:"activity"`
	Noise        []bool  `json:"noise"`
}

func TestClaudeParserMatchesRustOutputOnEveryFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/rust_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []claudeGoldenCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("golden has no cases")
	}
	p := NewParser()
	for _, c := range cases {
		text := readClaudeFixture(t, filepath.Join("fixtures", c.File))
		if got := p.StillBusy(text); got != c.StillBusy {
			t.Errorf("%s: StillBusy = %v, rust %v", c.File, got, c.StillBusy)
		}
		if got := p.AwaitsInput(text); got != c.AwaitsInput {
			t.Errorf("%s: AwaitsInput = %v, rust %v", c.File, got, c.AwaitsInput)
		}
		reply, ok := p.ExtractReply(text)
		if (c.ExtractReply == nil) == ok || (ok && reply != *c.ExtractReply) {
			t.Errorf("%s: ExtractReply = %q, %v; rust %v", c.File, reply, ok, c.ExtractReply)
		}
		activity, ok := p.Activity(text)
		if (c.Activity == nil) == ok || (ok && activity != *c.Activity) {
			t.Errorf("%s: Activity = %q, %v; rust %v", c.File, activity, ok, c.Activity)
		}
		lines := rustLines(text)
		if len(lines) != len(c.Noise) {
			t.Fatalf("%s: %d lines, rust %d", c.File, len(lines), len(c.Noise))
		}
		for i, l := range lines {
			if got := p.NoiseLine(l); got != c.Noise[i] {
				t.Errorf("%s: NoiseLine(line %d %q) = %v, rust %v", c.File, i+1, l, got, c.Noise[i])
			}
		}
	}
}
