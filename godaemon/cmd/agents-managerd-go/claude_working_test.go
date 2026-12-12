package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
)

func TestClaudeWorkingFromObservedMapsOnlyWorkingAndIdle(t *testing.T) {
	cases := map[observed.Report]lcaux.ClaudeWorkingState{
		observed.ReportWorking: lcaux.ClaudeWorkingWorking,
		observed.ReportIdle:    lcaux.ClaudeWorkingIdle,
		observed.ReportUnknown: lcaux.ClaudeWorkingUnknown,
		observed.NoReceipt:     lcaux.ClaudeWorkingUnknown,
	}
	for in, want := range cases {
		if got := claudeWorkingFromObserved(in); got != want {
			t.Fatalf("report %v -> %v, want %v", in, got, want)
		}
	}
}

func TestLiveDefaultSessionClaudeWorkingReportIsWired(t *testing.T) {
	c, err := buildCoreForTest(t, liveFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	report := c.lcRun.peers.ClaudeWorkingReport
	if report == nil {
		t.Fatal("lifecycle Peers.ClaudeWorkingReport is unset in live: default-session claude status is never read")
	}
	if got := report(context.Background(), db.Run{ID: "no-such-run"}); got != lcaux.ClaudeWorkingUnknown {
		t.Fatalf("unknown run reported %v, want unknown", got)
	}
}
