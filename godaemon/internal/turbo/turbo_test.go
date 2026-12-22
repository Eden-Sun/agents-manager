package turbo

import (
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func str(s string) *string { return &s }

func TestDecide(t *testing.T) {
	on := config.TurboCfg{Enabled: true}
	skip := config.TurboCfg{Enabled: true, SkipIdentities: []string{"cc1", DefaultIdentity}}
	claude := Input{Kind: "claude", DefaultEffort: "high"}
	with := func(edit func(*Input)) Input {
		in := claude
		edit(&in)
		return in
	}
	cases := []struct {
		name   string
		cfg    config.TurboCfg
		in     Input
		reason string
		effort string
	}{
		{"off", config.TurboCfg{}, claude, ReasonOff, ""},
		{"a claude bot applies with the default effort", on, claude, "", "high"},
		{"muse-claude is not claude", on, with(func(i *Input) { i.Kind = "muse-claude" }), ReasonKind, ""},
		{"muse is not claude", on, with(func(i *Input) { i.Kind = "muse" }), ReasonKind, ""},
		{"codex", on, with(func(i *Input) { i.Kind = "codex" }), ReasonKind, ""},
		{"agy", on, with(func(i *Input) { i.Kind = "agy" }), ReasonKind, ""},
		{"grok", on, with(func(i *Input) { i.Kind = "grok" }), ReasonKind, ""},
		{"upper case is not the exact kind", on, with(func(i *Input) { i.Kind = "Claude" }), ReasonKind, ""},
		{"supervisor", on, with(func(i *Input) { i.Supervisor = true }), ReasonSupervisor, ""},
		{"child", on, with(func(i *Input) { i.Child = true }), ReasonChild, ""},
		{"a skipped identity", skip, with(func(i *Input) { i.Identity = str("cc1") }), ReasonIdentity, ""},
		{"the default account is written default", skip, claude, ReasonIdentity, ""},
		{"an empty identity is the default account", skip, with(func(i *Input) { i.Identity = str("") }), ReasonIdentity, ""},
		{"another identity applies", skip, with(func(i *Input) { i.Identity = str("cc2") }), "", "high"},
		{"the explicit effort wins", on, with(func(i *Input) { i.Effort, i.RuntimeEffort = str("low"), str("max") }), "", "low"},
		{"then the last reported effort", on, with(func(i *Input) { i.RuntimeEffort = str("max") }), "", "max"},
		{"no effort known", on, Input{Kind: "claude"}, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Decide(c.cfg, c.in)
			model := ""
			if c.reason == "" {
				model = Model
			}
			got := ""
			if d.Effort != nil {
				got = *d.Effort
			}
			if d.Applies != (c.reason == "") || d.Reason != c.reason || d.Model != model || got != c.effort {
				t.Fatalf("Decide = %+v (effort %q); want reason %q effort %q", d, got, c.reason, c.effort)
			}
		})
	}
}

func TestDecideLeavesABotThatIsAlreadyOnFable(t *testing.T) {
	cfg := config.TurboCfg{Enabled: true}
	for model, already := range map[string]bool{
		"fable": true, "fable[1m]": true, "claude-fable-5-2": true, "claude-fable-5[1m]": true,
		"opus": false, "claude-opus-5-6": false, "": false,
	} {
		d := Decide(cfg, Input{Kind: Kind, Model: str(model), DefaultEffort: "high"})
		if d.Applies == already || (d.Reason == ReasonAlready) != already {
			t.Errorf("%q: %+v, want already=%v", model, d, already)
		}
	}
}

func TestAccountNameAndSkipAccountsFoldIdentitiesThatShareTheDefault(t *testing.T) {
	local := []quota.IdentityCfg{
		{Name: "cc0", Kind: "claude", Env: map[string]string{}},
		{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1"}},
		{Name: "co1", Kind: "codex", Env: map[string]string{"CODEX_HOME": "~/.codex-1"}},
	}
	for _, c := range []struct {
		identity *string
		want     string
	}{
		{nil, "default"}, {str(""), "default"}, {str(" cc0 "), "default"}, {str("cc1"), "cc1"}, {str("co1"), "default"}, {str("unknown"), "unknown"},
	} {
		if got := AccountName(c.identity, local); got != c.want {
			t.Errorf("AccountName(%v) = %q, want %q", c.identity, got, c.want)
		}
	}
	if got := AccountName(str("cc0"), nil); got != "cc0" {
		t.Errorf("without identities the name stays: %q", got)
	}
	ownElsewhere := []quota.IdentityCfg{{Name: "cc0", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc0"}}}
	for _, c := range []struct {
		name  string
		skip  []string
		hosts [][]quota.IdentityCfg
		want  []string
	}{
		{"a sharing identity becomes default", []string{"cc0"}, [][]quota.IdentityCfg{local}, []string{"default"}},
		{"no duplicates", []string{" cc0 ", "default", "cc1", "", "cc1"}, [][]quota.IdentityCfg{local}, []string{"default", "cc1"}},
		{"its own account on another host keeps the name", []string{"cc0"}, [][]quota.IdentityCfg{local, ownElsewhere}, []string{"cc0"}},
		{"unknown names stay", []string{"gone"}, [][]quota.IdentityCfg{local}, []string{"gone"}},
		{"no hosts", []string{"cc0"}, nil, []string{"cc0"}},
		{"empty", nil, [][]quota.IdentityCfg{local}, []string{}},
	} {
		if got := SkipAccounts(c.skip, c.hosts...); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
