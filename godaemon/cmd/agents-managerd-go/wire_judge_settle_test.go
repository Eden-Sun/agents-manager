package main

import (
	"slices"
	"testing"
	"time"
)

func TestLiveStartupSettlesPendingJudgeRowsBetweenTheBarrierAndTheQuotaSteps(t *testing.T) {
	c, _, _ := liveStartupUpdateCore(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	l12Exec(t, c, `INSERT INTO judge_shadow (id, at, bot_id, run_id, kind, matched_line, composer_idle, regex_verdict, error)
VALUES ('judge-pending', ?, 'bot-j', 'run-j', 'fixture', 'line', 0, 'pending', 'pending')`, now)
	c.loops = nil
	c.recover = slices.DeleteFunc(c.recover, func(s step) bool { return s.name != judgeSettleStep })
	if len(c.recover) != 1 {
		t.Fatalf("the judge settle step is not registered in the live assembly: %d steps", len(c.recover))
	}
	if !(apibotBarrierOrder < stepSettleOrder && stepSettleOrder < stepNoFiveHour) {
		t.Fatalf("settle order %d must sit between the apibot barrier %d and quota %d", stepSettleOrder, apibotBarrierOrder, stepNoFiveHour)
	}
	if err := c.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := c.conn.QueryRow("SELECT error FROM judge_shadow WHERE id = 'judge-pending'").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "interrupted" || !c.state.Startup.IsReady() {
		t.Fatalf("error = %q, ready = %v; want the pending row settled to interrupted before ready", got, c.state.Startup.IsReady())
	}
}
