package tomltext

import (
	"encoding/json"
	"os"
	"testing"
)

func TestEditStringMatchesRustTomlEdit(t *testing.T) {
	data, err := os.ReadFile("testdata/toml_edit_strings.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Input string `json:"input"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("fixture: %v", err)
	}
	for _, c := range cases {
		if got := EditString(c.Input); got != c.Token {
			t.Errorf("EditString(%q) = %q, want %q", c.Input, got, c.Token)
		}
	}
}

func TestEditedTokensDecodeBackToTheirValue(t *testing.T) {
	for _, in := range []string{"", "plain", "it's", "say \"hi\"", "line1\nline2", "tab\there", "ctl\x01\x7f", "a'b\"c\\d", "x\n\"\"\"y'''z", "cr\r\nlf", "'''\\"} {
		tok := EditString(in)
		got, ok := decodeScalar(tok)
		if !ok || got != in {
			t.Errorf("token %q decodes to %#v (ok=%v), want %q", tok, got, ok, in)
		}
	}
}

func TestEditStringMatchesGeneratedRustTokens(t *testing.T) {
	data, err := os.ReadFile("testdata/toml_edit_fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Strings []struct {
			Input string `json:"input"`
			Token string `json:"token"`
		} `json:"strings"`
	}
	if err := json.Unmarshal(data, &fx); err != nil || len(fx.Strings) == 0 {
		t.Fatalf("fixture: %v", err)
	}
	for _, c := range fx.Strings {
		if got := EditString(c.Input); got != c.Token {
			t.Errorf("EditString(%q) = %q, want %q", c.Input, got, c.Token)
		}
	}
}
