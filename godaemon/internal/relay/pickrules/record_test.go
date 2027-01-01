package pickrules

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type fakeQuotas map[string]qm.Quota

func (f fakeQuotas) Get(k string) (qm.Quota, bool) { q, ok := f[k]; return q, ok }
func (fakeQuotas) IsStale(string) bool             { return false }
func (fakeQuotas) NoFiveHour(string) bool          { return false }

func TestRecorderStoresTheRuleChoiceOnlyWhenRulesExist(t *testing.T) {
	var rules []config.ExecutorRuleCfg
	stamp := now.Format(time.RFC3339)
	path := filepath.Join(t.TempDir(), "picks.jsonl")
	r := &Recorder{
		Rules: func(context.Context) ([]config.ExecutorRuleCfg, error) { return rules, nil },
		Quotas: fakeQuotas{"claude": {UpdatedAt: stamp, SevenDay: &qm.Window{UsedPct: 10}},
			"claude:cc1": {UpdatedAt: stamp, SevenDay: &qm.Window{UsedPct: 20}}},
		Now: func() time.Time { return now },
		Log: &Log{Path: path},
	}
	req := Request{ProjectID: "p", Target: "bot:auto:standard", Actual: "a", Candidates: []Candidate{
		{ID: "a", Kind: "claude", Key: "claude"}, {ID: "b", Kind: "claude", Key: "claude:cc1", Tie: 1}}}
	r.Record(context.Background(), req)
	if _, err := os.Stat(path); r.Active(context.Background()) || err == nil {
		t.Fatal("nothing is recorded without rules")
	}
	rules = []config.ExecutorRuleCfg{rule("claude", config.ExecutorRuleFields{Use: "never"})}
	r.Record(context.Background(), req)
	rows, err := (&Log{Path: path}).Rows()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	got := rows[0]
	if got.ID == 0 || got.Actual != "a" || got.Choice != "b" || got.At != stamp || len(got.Candidates) != 2 ||
		got.Candidates[0].ID != "b" || *got.Candidates[0].LeftPct != 80 || got.Candidates[1].Drop != DropNever {
		t.Fatalf("%+v", got)
	}
}

func TestLogKeepsTheNewestRowsAcrossReloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "picks.jsonl")
	l := &Log{Path: path}
	total := KeepRows + slackRows + 7
	var ids []int64
	last := func(log *Log) int64 {
		rows, err := log.Rows()
		if err != nil {
			t.Fatal(err)
		}
		return rows[len(rows)-1].ID
	}
	for i := range total {
		if err := l.Append(Row{Target: strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, last(l))
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{torn")
	f.Close()
	again := &Log{Path: path}
	for range 2 {
		rows, err := again.Rows()
		if err != nil || len(rows) != KeepRows || rows[len(rows)-1].ID != ids[len(ids)-1] || rows[0].ID != ids[len(ids)-KeepRows] {
			t.Fatal(len(rows), err)
		}
		if err := again.Append(Row{}); err != nil {
			t.Fatal(err)
		}
		added := last(again)
		if added <= ids[len(ids)-1] || last(&Log{Path: path}) != added {
			t.Fatal("the row after a torn line is lost")
		}
		ids = append(ids, added)
	}
}

func TestAJudgedCandidateKeepsTheLiveVerdictOnTheRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "picks.jsonl")
	r := &Recorder{
		Rules: func(context.Context) ([]config.ExecutorRuleCfg, error) {
			return []config.ExecutorRuleCfg{rule("claude", config.ExecutorRuleFields{Use: "first"})}, nil
		},
		Quotas: fakeQuotas{"claude": {UpdatedAt: now.Format(time.RFC3339), SevenDay: &qm.Window{UsedPct: 100}}},
		Now:    func() time.Time { return now },
		Log:    &Log{Path: path},
	}
	r.Record(context.Background(), Request{ProjectID: "p", Target: "t", Actual: "a", Candidates: []Candidate{{ID: "a", Kind: "claude", Key: "claude", Judged: true}}})
	rows, err := (&Log{Path: path}).Rows()
	if err != nil || len(rows) != 1 || rows[0].Candidates[0].Drop != "" || rows[0].Choice != "a" {
		t.Fatalf("%+v %v", rows, err)
	}
}
