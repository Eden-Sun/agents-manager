package pickrules

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func ptrInt(v int) *int { return &v }

func TestAStoppedChoiceHasAnIdleAlternative(t *testing.T) {
	rules := []config.ExecutorRuleCfg{{Key: "spare", Pool: "main", Fields: config.ExecutorRuleFields{Use: config.RuleUseSparing}}}
	ranked := Rank([]Input{
		{ID: "stopped", Key: "a", Pool: "main", State: StateStopped},
		{ID: "idle-spare", Key: "spare", Pool: "main", State: StateIdle},
	}, rules, "", nil)
	best, _ := Choice(ranked)
	other, ok := IdleAlternative(ranked)
	if best.ID != "stopped" || !ok || other.ID != "idle-spare" {
		t.Fatal(best.ID, other.ID, ok)
	}
	ranked = Rank([]Input{{ID: "stopped", Key: "a", Pool: "main", State: StateStopped}}, nil, "", nil)
	if _, ok := IdleAlternative(ranked); ok {
		t.Fatal("a stopped choice with no idle member has no alternative")
	}
}

func TestEvalCarriesTheQueueAndTheReadingAgeOnlyWhenKnown(t *testing.T) {
	age := int64(90)
	ranked := Rank([]Input{
		{ID: "a", Key: "k", Pool: "main", Queue: ptrInt(2), ReadAge: &age},
		{ID: "b", Key: "k", Pool: "main"},
	}, nil, "", nil)
	var a, b Eval
	for _, e := range ranked {
		if e.ID == "a" {
			a = e
		} else {
			b = e
		}
	}
	ja, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ja), `"queue":2`) || !strings.Contains(string(ja), `"reading_age_secs":90`) {
		t.Fatal(string(ja))
	}
	if strings.Contains(string(jb), `"queue"`) || strings.Contains(string(jb), `"reading_age_secs"`) {
		t.Fatal(string(jb))
	}
}

func TestRecorderStoresTheQueueTheReadingAgeAndTheSender(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	rules := []config.ExecutorRuleCfg{{Key: "a", Pool: "main"}}
	log := &Log{Path: t.TempDir() + "/picks.jsonl"}
	r := &Recorder{
		Rules:  func(context.Context) ([]config.ExecutorRuleCfg, error) { return rules, nil },
		Quotas: fakeQuotas{"a": {UpdatedAt: now.Add(-90 * time.Second).Format(time.RFC3339)}},
		Now:    func() time.Time { return now },
		Log:    log,
	}
	r.Record(context.Background(), Request{FromBotID: "sender", Target: "bot:auto:cheap", Candidates: []Candidate{
		{ID: "x", Key: "a", State: StateBusy, Queue: ptrInt(2)},
		{ID: "y", Key: "missing", State: StateIdle, Tie: 1, Queue: ptrInt(0)},
	}})
	rows, err := log.Rows()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	row := rows[0]
	if row.FromBot != "sender" {
		t.Fatalf("%+v", row)
	}
	byID := map[string]Eval{}
	for _, e := range row.Candidates {
		byID[e.ID] = e
	}
	if x := byID["x"]; x.Queue == nil || *x.Queue != 2 || x.ReadAge == nil || *x.ReadAge != 90 {
		t.Fatalf("%+v", x)
	}
	if y := byID["y"]; y.Queue == nil || *y.Queue != 0 || y.ReadAge != nil {
		t.Fatalf("an unknown reading has no age: %+v", y)
	}
}

func TestRecorderRowNamesTheIdleAlternativeWhenTheChoiceIsStopped(t *testing.T) {
	rules := []config.ExecutorRuleCfg{{Key: "spare", Pool: "main", Fields: config.ExecutorRuleFields{Use: config.RuleUseSparing}}}
	log := &Log{Path: t.TempDir() + "/picks.jsonl"}
	r := &Recorder{
		Rules:  func(context.Context) ([]config.ExecutorRuleCfg, error) { return rules, nil },
		Quotas: fakeQuotas{}, Now: time.Now, Log: log,
	}
	r.Record(context.Background(), Request{Candidates: []Candidate{
		{ID: "stopped", Key: "a", State: StateStopped},
		{ID: "idle-spare", Key: "spare", State: StateIdle, Tie: 1},
	}})
	rows, err := log.Rows()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if rows[0].Choice != "stopped" || rows[0].IdleAlt != "idle-spare" {
		t.Fatalf("%+v", rows[0])
	}
}

func TestRowsWrittenBeforeTheNewFieldsStillLoad(t *testing.T) {
	path := t.TempDir() + "/picks.jsonl"
	old := `{"id":5,"at":"2026-12-01T00:00:00Z","project_id":"p1","target":"bot:auto:cheap","actual_bot_id":"x","rule_bot_id":"x","candidates":[{"bot_id":"x","key":"k","pool":"main","state":"idle"}]}` + "\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err := (&Log{Path: path}).Rows()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	row := rows[0]
	if row.Actual != "x" || row.FromBot != "" || row.Candidates[0].Queue != nil || row.Candidates[0].ReadAge != nil {
		t.Fatalf("%+v", row)
	}
}
