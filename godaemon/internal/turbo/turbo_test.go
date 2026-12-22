package turbo

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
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
