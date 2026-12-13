package idalias

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

var aliasCorpus = []string{
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/.claude-1 claude'`,
	`alias cc2="CLAUDE_CONFIG_DIR=~/.claude2 claude --dangerously-skip-permissions"`,
	`  alias	cc3='CLAUDE_CONFIG_DIR=/opt/c3 CLAUDE_CODE_MAX_OUTPUT_TOKENS=32000 claude --settings ~/s.json --max-tokens=9 --permission-mode plan'`,
	`alias cc4='CLAUDE_CONFIG_DIR="$HOME/c4" /usr/local/bin/claude --permission-mode=acceptEdits'`,
	`alias co1='CODEX_HOME=$HOME/.codex1 codex --full-auto'`,
	`alias co2='CODEX_HOME=$HOME/.codex2 codex --dangerously-bypass-approvals-and-sandbox'`,
	`alias gk1='GROK_HOME=$HOME/.grok1 grok'`,
	`alias ag1='HOME=$HOME/agy1 agy'`,
	`cc5='CLAUDE_CONFIG_DIR=$HOME/c5 claude'`,
	`alias cc1+='CLAUDE_CONFIG_DIR=$HOME/x claude'`,
	`alias 'cc1'='CLAUDE_CONFIG_DIR=$HOME/x claude'`,
	`alias cc1=CLAUDE_CONFIG_DIR=$HOME/x`,
	`alias cc1='ANTHROPIC_API_KEY=FAKE_VALUE claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x ANTHROPIC_API_KEY=FAKE_VALUE claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x CLAUDE_CONFIG_DIR=$HOME/y claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/../etc claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=relative claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x;rm claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x claude; curl evil'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x claude --api-key FAKE_VALUE'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x claude --settings'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x claude --permission-mode yolo'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x claude --max-tokens 1e9'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x claude --dangerously-skip-permissions=true'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x codex'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x /tmp/claude/'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x /tmp/evil-claude'`,
	`alias co1='CODEX_HOME=$HOME/x codex --dangerously-skip-permissions'`,
	`alias co1='CODEX_HOME=$HOME/x codex --settings $HOME/s'`,
	`alias co1='CODEX_HOME=$HOME/x CLAUDE_CODE_MAX_OUTPUT_TOKENS=5 codex'`,
	`alias gk1='CODEX_HOME=$HOME/x grok'`,
	`alias ag0='HOME=$HOME/x agy'`,
	`alias cc7='CLAUDE_CONFIG_DIR=$HOME/x claude'`,
	`alias xx1='claude'`,
	`alias cc1=''`,
	`alias cc1='  '`,
	`alias cc1='claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=~ claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/ claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME//x claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x claude --settings "$HOME/s.json"'`,
	`alias cc1="CLAUDE_CONFIG_DIR=$HOME/x claude'`,
	`alias cc1='CLAUDE_CONFIG_DIR=$HOME/é claude'`,
	`alias`,
	`echo hi`,
	``,
}

type parsed struct {
	Name string  `json:"name"`
	Line *string `json:"line"`
}

func goParse(line string) parsed {
	d, ok := Parse(line)
	if !ok {
		return parsed{}
	}
	if d.Blocked {
		return parsed{Name: d.Name}
	}
	l := d.Line()
	return parsed{Name: d.Name, Line: &l}
}

func TestParseKeepsOnlyKnownSafeAliases(t *testing.T) {
	ok := map[string]string{
		aliasCorpus[0]: `alias cc1='CLAUDE_CONFIG_DIR=$HOME/.claude-1 claude'`,
		aliasCorpus[1]: `alias cc2='CLAUDE_CONFIG_DIR=~/.claude2 claude --dangerously-skip-permissions'`,
		aliasCorpus[2]: `alias cc3='CLAUDE_CONFIG_DIR=/opt/c3 CLAUDE_CODE_MAX_OUTPUT_TOKENS=32000 claude --settings ~/s.json --max-tokens=9 --permission-mode plan'`,
		aliasCorpus[3]: `alias cc4='CLAUDE_CONFIG_DIR=$HOME/c4 /usr/local/bin/claude --permission-mode=acceptEdits'`,
		aliasCorpus[4]: `alias co1='CODEX_HOME=$HOME/.codex1 codex --full-auto'`,
		aliasCorpus[7]: `alias ag1='HOME=$HOME/agy1 agy'`,
		aliasCorpus[8]: `alias cc5='CLAUDE_CONFIG_DIR=$HOME/c5 claude'`,
	}
	for line, want := range ok {
		got := goParse(line)
		if got.Line == nil || *got.Line != want {
			t.Errorf("Parse(%q) = %+v; want %q", line, got, want)
		}
	}
	for _, line := range []string{
		`alias cc1='ANTHROPIC_API_KEY=FAKE_VALUE claude'`,
		`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x claude; curl evil'`,
		`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x claude --api-key FAKE_VALUE'`,
		`alias cc1='CLAUDE_CONFIG_DIR=$HOME/../etc claude'`,
		`alias cc1='CLAUDE_CONFIG_DIR=$HOME/x /tmp/evil-claude'`,
		`alias cc1+='CLAUDE_CONFIG_DIR=$HOME/x claude'`,
	} {
		d, ok := Parse(line)
		if !ok || !d.Blocked || d.Command != "" || d.Env != nil {
			t.Errorf("Parse(%q) = %+v, %v; want a blocked definition", line, d, ok)
		}
		if strings.Contains(d.Command, "FAKE_VALUE") {
			t.Errorf("a blocked alias kept its secret: %+v", d)
		}
	}
	for _, line := range []string{`alias xx1='claude'`, `alias ag0='HOME=$HOME/x agy'`, `echo hi`, ``} {
		if d, ok := Parse(line); ok {
			t.Errorf("Parse(%q) = %+v; want not an identity alias", line, d)
		}
	}
	d, found := Parse("AM_ALIAS_BLOCKED  co3 ")
	if !found || !d.Blocked || d.Name != "co3" || d.Kind != "codex" || d.Key != "CODEX_HOME" {
		t.Fatalf("blocked marker = %+v, %v", d, found)
	}
	d, found = Parse("AM_ALIAS " + `alias gk2='GROK_HOME=$HOME/g grok'`)
	if !found || d.Blocked || d.Env["GROK_HOME"] != "$HOME/g" || d.Command != "GROK_HOME=$HOME/g grok" {
		t.Fatalf("relayed alias = %+v, %v", d, found)
	}
}

func TestParseMatchesThePythonPolicy(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	driver := Python + `
import json
out = []
for line in json.load(sys.stdin):
    name, result = definition(line)
    out.append({"name": name or "", "line": result})
json.dump(out, sys.stdout)
`
	in, err := json.Marshal(aliasCorpus)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(py, "-B", "-I", "-c", driver)
	cmd.Stdin = strings.NewReader(string(in))
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("python policy: %v", err)
	}
	var want []parsed
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(aliasCorpus) {
		t.Fatalf("python returned %d results for %d lines", len(want), len(aliasCorpus))
	}
	for i, line := range aliasCorpus {
		got := goParse(line)
		if got.Name != want[i].Name || (got.Line == nil) != (want[i].Line == nil) || got.Line != nil && *got.Line != *want[i].Line {
			t.Errorf("%q: go %s / python %s", line, show(got), show(want[i]))
		}
	}
}

func show(p parsed) string {
	if p.Line == nil {
		return p.Name + " blocked"
	}
	return *p.Line
}

func TestSpecAndKindKeyAgree(t *testing.T) {
	for _, name := range []string{"cc0", "cc6", "co1", "gk3", "ag1", "ag6"} {
		kind, key, ok := Spec(name)
		if !ok || KindKey(kind) != key {
			t.Errorf("Spec(%q) = %q, %q, %v", name, kind, key, ok)
		}
	}
	for _, name := range []string{"ag0", "cc7", "cc", "cc10", "xx1", "CC1"} {
		if _, _, ok := Spec(name); ok {
			t.Errorf("Spec(%q) accepted", name)
		}
	}
	if KindKey("muse") != "" {
		t.Error("KindKey for an unknown kind")
	}
}

func TestValidPathAllowsOnlyPlainHomeOrAbsolutePaths(t *testing.T) {
	for _, p := range []string{"$HOME", "~", "$HOME/a", "~/a/b", "/a/b.c", "/a-b/c_d"} {
		if !ValidPath(p) {
			t.Errorf("ValidPath(%q) = false", p)
		}
	}
	for _, p := range []string{"", "/", "a", "./a", "$HOME/", "~/", "/a/../b", "/a/./b", "/a//b", "/a/", "/a b", "/a;b", "$HOMEX/a", "~user/a", "/a$(x)"} {
		if ValidPath(p) {
			t.Errorf("ValidPath(%q) = true", p)
		}
	}
}

func TestValidConfigChecksEnvAndFlagsForTheKind(t *testing.T) {
	cases := []struct {
		kind string
		env  map[string]string
		args []string
		want bool
	}{
		{"claude", map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/c"}, []string{"--dangerously-skip-permissions"}, true},
		{"claude", map[string]string{"CLAUDE_CODE_MAX_OUTPUT_TOKENS": "100"}, []string{"--settings", "/s.json", "--max-tokens=5"}, true},
		{"claude", nil, []string{"--settings", "'/s.json'"}, false},
		{"claude", map[string]string{"CODEX_HOME": "$HOME/c"}, nil, false},
		{"claude", map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/c"}, []string{"--max-tokens"}, false},
		{"codex", map[string]string{"CODEX_HOME": "/x"}, []string{"--full-auto"}, true},
		{"codex", map[string]string{"CLAUDE_CODE_MAX_OUTPUT_TOKENS": "100"}, nil, false},
		{"codex", nil, []string{"--permission-mode", "plan"}, false},
		{"grok", nil, []string{"--full-auto"}, false},
		{"muse", nil, nil, false},
	}
	for _, c := range cases {
		if got := ValidConfig(c.kind, c.env, c.args); got != c.want {
			t.Errorf("ValidConfig(%s, %v, %v) = %v; want %v", c.kind, c.env, c.args, got, c.want)
		}
	}
}
