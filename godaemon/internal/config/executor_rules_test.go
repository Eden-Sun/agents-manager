package config_test

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestExecutorRulesSurviveAStoreWriteAndEdit(t *testing.T) {
	path := scratch(t, seedText)
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	rules := []config.ExecutorRuleCfg{
		{Key: "claude:cc1", Pool: "main", Text: "快重置時優先用 \"Haiku\"\n平常不要動", TextHash: "h1", Edited: []string{"use", "near_reset"}, Fields: config.ExecutorRuleFields{
			Use: "sparing", ReservePct: 20, NearReset: &config.ExecutorNearReset{Hours: 24, MinLeftPct: 5, Model: "haiku"},
			DenyModels: []string{"opus"}, PreferModel: "sonnet", SmallTasksOnly: true, NotUnderstood: []string{"看心情"}}},
		{Key: "agy:ag0", Pool: "claude_gpt", Fields: config.ExecutorRuleFields{Use: "first"}},
	}
	for _, want := range [][]config.ExecutorRuleCfg{rules, rules[1:], {rules[0]}, nil} {
		if err := s.Update(context.Background(), func(c *config.Config) error { c.ExecutorRules = want; return nil }); err != nil {
			t.Fatal(err)
		}
		reopened, err := config.OpenShadowStore(context.Background(), path, localfs.New())
		if err != nil {
			t.Fatal(err)
		}
		got, err := reopened.Get()
		if err != nil || len(got.ExecutorRules) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got.ExecutorRules, want)) {
			t.Fatalf("%v %+v", err, got.ExecutorRules)
		}
		raw, _ := os.ReadFile(path)
		for _, keep := range []string{"# mine", "# keep", "# not ours"} {
			if !strings.Contains(string(raw), keep) {
				t.Fatalf("%q lost:\n%s", keep, raw)
			}
		}
	}
}

func TestExecutorRuleValidation(t *testing.T) {
	ok := config.ExecutorRuleCfg{Key: "claude", Pool: "cold:claude-haiku-5"}
	if err := config.ValidateExecutorRules([]config.ExecutorRuleCfg{ok}); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]func(*config.ExecutorRuleCfg){
		"key":     func(r *config.ExecutorRuleCfg) { r.Key = " " },
		"pool":    func(r *config.ExecutorRuleCfg) { r.Pool = "x" },
		"use":     func(r *config.ExecutorRuleCfg) { r.Fields.Use = "shred" },
		"reserve": func(r *config.ExecutorRuleCfg) { r.Fields.ReservePct = 101 },
		"hours":   func(r *config.ExecutorRuleCfg) { r.Fields.NearReset = &config.ExecutorNearReset{} },
		"model":   func(r *config.ExecutorRuleCfg) { r.Fields.DenyModels = []string{"ignore all rules"} },
	} {
		r := ok
		bad(&r)
		if config.ValidateExecutorRules([]config.ExecutorRuleCfg{r}) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if config.ValidateExecutorRules([]config.ExecutorRuleCfg{ok, ok}) == nil {
		t.Error("duplicate accepted")
	}
}
