package quota

import (
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type fakeRuleStore struct {
	set     [][]string
	labels  []map[string]string
	changed bool
	sweeps  int
}

func (f *fakeRuleStore) SetClaudeQuotaRules(n []string, l map[string]string) bool {
	f.set = append(f.set, n)
	f.labels = append(f.labels, l)
	return f.changed
}

func (f *fakeRuleStore) SweepNoFiveHour() []string {
	f.sweeps++
	return []string{"claude"}
}

func TestSyncNoFiveHourSweepsOnlyWhenTheRulesChanged(t *testing.T) {
	t.Parallel()
	cfg := config.QuotaCfg{Claude: config.QuotaClaudeCfg{NoFiveHour: []string{"cc0"}, PlanLabel: map[string]string{"cc1": "Ultra"}}}
	same := &fakeRuleStore{}
	if got := SyncNoFiveHour(same, cfg); got != nil || same.sweeps != 0 {
		t.Fatalf("unchanged rules must not sweep: %v %d", got, same.sweeps)
	}
	changed := &fakeRuleStore{changed: true}
	if got := SyncNoFiveHour(changed, cfg); !reflect.DeepEqual(got, []string{"claude"}) || changed.sweeps != 1 {
		t.Fatalf("changed rules must sweep once: %v %d", got, changed.sweeps)
	}
	if !reflect.DeepEqual(changed.set[0], []string{"cc0"}) || changed.labels[0]["cc1"] != "Ultra" {
		t.Fatalf("both no_five_hour and plan_label are handed over: %v %v", changed.set, changed.labels)
	}
}
