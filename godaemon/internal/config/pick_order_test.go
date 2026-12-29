package config_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestPickRuleOrderSurvivesAStoreWriteAndEdit(t *testing.T) {
	path := scratch(t, seedText)
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]string{{config.PickRuleNearReset, config.PickRuleUse}, {config.PickRuleQueue}, nil} {
		if err := s.Update(context.Background(), func(c *config.Config) error { c.PickRuleOrder = want; return nil }); err != nil {
			t.Fatal(err)
		}
		reopened, err := config.OpenShadowStore(context.Background(), path, localfs.New())
		if err != nil {
			t.Fatal(err)
		}
		got, err := reopened.Get()
		if err != nil || !slices.Equal(got.PickRuleOrder, want) {
			t.Fatalf("%v %v", err, got.PickRuleOrder)
		}
		raw, _ := os.ReadFile(path)
		if strings.Contains(string(raw), "executor_rule_order") != (len(want) > 0) {
			t.Fatalf("stored order in file: %v\n%s", want, raw)
		}
		for _, keep := range []string{"# mine", "# keep", "# not ours"} {
			if !strings.Contains(string(raw), keep) {
				t.Fatalf("%q lost:\n%s", keep, raw)
			}
		}
	}
}

func TestAHandEditedOrderWithAnUnknownNameStillLoads(t *testing.T) {
	path := scratch(t, "executor_rule_order = [\"bogus\", \"use\"]\n"+seedText)
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.PickRuleOrder, []string{"bogus", "use"}) {
		t.Fatalf("%v", got.PickRuleOrder)
	}
	if err := config.ValidatePickRuleOrder(got.PickRuleOrder); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatal(err)
	}
}

func TestEveryCriterionHasAMeaning(t *testing.T) {
	if len(config.PickRuleMeanings) != len(config.PickRuleNames) {
		t.Fatalf("%d meanings for %d names", len(config.PickRuleMeanings), len(config.PickRuleNames))
	}
	for _, name := range config.PickRuleNames {
		if config.PickRuleMeanings[name] == "" {
			t.Fatal("no meaning for", name)
		}
	}
}
