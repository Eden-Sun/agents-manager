package judge

import (
	"context"
	"sync"
	"testing"
	"time"
)

type goSpawner struct {
	wg sync.WaitGroup
}

func (g *goSpawner) Go(ctx context.Context, _ string, fn func(context.Context)) {
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		fn(ctx)
	}()
}

func TestScheduleReturnsWhileJevIsStillHangingAndTheAssignmentStaysQueued(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	env := newCollisionEnv(t, func(map[string]any) ([]byte, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return sameReply(0.9)(nil)
	})
	seedBot(t, env.store, "bot-a", pTest, "a", "claude", "", "")
	seedBot(t, env.store, "bot-b", pTest, "b", "claude", "", "")
	seedAssignment(t, env.store, "old", "bot-b", "修 sidebar 的捲動", "queued", 1)
	seedAssignment(t, env.store, "new", "bot-a", "修 sidebar 的捲動殘影", "queued", 1)
	spawn := &goSpawner{}
	sched := NewCollisionSpawner(env.svc, spawn, func(context.Context) Config { return listedCfg(true, true) })
	done := make(chan struct{})
	go func() {
		sched.ScheduleAssignment(context.Background(), env.deps, "new")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ScheduleAssignment waited for Jev")
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the background check never reached Jev")
	}
	if st := assignmentStatus(t, env.store, "new"); st != "queued" {
		t.Fatalf("status while Jev hangs = %s, want queued", st)
	}
	close(release)
	waitTimeout(t, "background same_work check", &spawn.wg)
}

type backgroundSpawner struct {
	wg sync.WaitGroup
}

func (g *backgroundSpawner) Go(ctx context.Context, _ string, fn func(context.Context)) {
	task, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, cancel)
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer stop()
		defer cancel()
		fn(task)
	}()
}

func TestAScheduledReportFinishesAndLandsAfterTheCallersContextIsCanceled(t *testing.T) {
	svc, _, deps, _ := reportRig(t, 0.9, 0.1, false)
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	svc.llm = &scriptedLLM{reply: func(map[string]any) ([]byte, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return []byte(`{"model":"jev-1.14.0","answers":{"claims_verified":{"noul":0.9},"asks_parent_action":{"noul":0.1}}}`), nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	spawn := &backgroundSpawner{}
	sched := NewCollisionSpawner(svc, spawn, func(context.Context) Config { return cfgFor(true, "P1") })
	result := "完成，測試通過"
	sched.ScheduleReport(ctx, deps, ReportSettled{AssignmentID: "A1", BotID: "bot-child", TurnStatus: "completed", Result: &result})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the background report never reached Jev")
	}
	cancel()
	close(release)
	waitTimeout(t, "background report", &spawn.wg)
	if got := ledgerOf(t, svc.store, "A1"); got.claims == nil || *got.claims != 0.9 {
		t.Fatalf("report row after the caller was canceled = %+v, want claims 0.9 landed", got)
	}
}

func TestScheduleReportSendsOnlyACompletedNonBlankReportWhileJudgeIsOn(t *testing.T) {
	done := "  完成，測試通過  "
	blank := " \n\t "
	cases := []struct {
		name    string
		enabled bool
		status  string
		result  *string
		want    int
	}{
		{"completed with a report", true, "completed", &done, 1},
		{"turn not completed", true, "failed", &done, 0},
		{"blank result", true, "completed", &blank, 0},
		{"no result", true, "completed", nil, 0},
		{"judge off", false, "completed", &done, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, llm, deps, _ := reportRig(t, 0.9, 0.1, false)
			spawn := &goSpawner{}
			sched := NewCollisionSpawner(svc, spawn, func(context.Context) Config { return cfgFor(tc.enabled, "P1") })
			sched.ScheduleReport(context.Background(), deps, ReportSettled{AssignmentID: "A1", BotID: "bot-child", TurnStatus: tc.status, Result: tc.result})
			waitTimeout(t, "report", &spawn.wg)
			if n := llm.count(); n != tc.want {
				t.Fatalf("judge calls = %d, want %d", n, tc.want)
			}
			if tc.want == 1 {
				if got := llm.bodies[0]["state"].(map[string]any)["report"]; got != "完成，測試通過" {
					t.Fatalf("report sent = %q, want the trimmed text", got)
				}
			}
		})
	}
}
