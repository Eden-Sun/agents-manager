package idlesleep

import (
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/assignmentstate"
)

func cand() Cand {
	return Cand{BotID: "b1", Name: "worker", ManagedBy: "user", State: "running", AgentStatus: "idle", Resumable: true, IdleMinutes: 120}
}

func noTranscript(string) bool { return false }

func TestAnEndedRunsObservedStatusIsDropped(t *testing.T) {
	seen := map[string]struct{}{"obs-gone": {}, "obs-kept": {}}
	prune(seen, []string{"obs-kept"})
	if _, ok := seen["obs-gone"]; ok {
		t.Fatal("ended run kept")
	}
	if _, ok := seen["obs-kept"]; !ok {
		t.Fatal("active run dropped")
	}
}

func TestEveryUnsettledAssignmentStatusKeepsTheBotAwake(t *testing.T) {
	open := OpenAssignmentStatuses()
	for _, st := range open {
		if assignmentstate.IsTerminal(st) {
			t.Fatalf("%s is terminal", st)
		}
	}
	for _, st := range []string{"queued", "delivered", "unknown", "awaiting_review", "blocked", "quota_blocked"} {
		if !slices.Contains(open, st) {
			t.Fatalf("%s not treated as open", st)
		}
	}
	for _, st := range assignmentstate.Terminal {
		if slices.Contains(open, st) {
			t.Fatalf("%s is settled", st)
		}
	}
	c := cand()
	c.OpenAssignment = true
	if got := Decide(c, 90); got != SkipOpenAssignment {
		t.Fatalf("got %s", got.Code())
	}
}

func TestAPrimaryBotIsNeverPutToSleep(t *testing.T) {
	c := cand()
	c.IsPrimary, c.IdleMinutes = true, 10_000
	if Decide(c, 90) != SkipPrimary {
		t.Fatal("primary must stay")
	}
	c.IsPrimary = false
	if Decide(c, 90) != SkipNone {
		t.Fatal("non-primary sleeps")
	}
}

func TestAShareBotIsNeverPutToSleep(t *testing.T) {
	c := cand()
	c.IsShareBot, c.IsPrimary, c.IdleMinutes = true, true, 100_000
	if Decide(c, 90) != SkipShareBot || SkipShareBot.Code() != "share_bot" {
		t.Fatal("share bot reason must come before primary")
	}
	c.IsShareBot, c.IsPrimary = false, false
	if Decide(c, 90) != SkipNone {
		t.Fatal("plain bot sleeps")
	}
}

func TestAnExpertAdvisorStaysResidentAndAnExecutorDoesNot(t *testing.T) {
	a := cand()
	a.IsExpertAdvisor, a.IdleMinutes = true, 600
	if Decide(a, 90) != SkipExpertAdvisor || SkipExpertAdvisor.Code() != "expert_advisor" {
		t.Fatal("advisor must stay")
	}
	e := cand()
	e.IdleMinutes = 600
	if Decide(e, 90) != SkipNone {
		t.Fatal("executor sleeps")
	}
}

func TestAPaneWithBackgroundWorkIsLeftAlone(t *testing.T) {
	c := cand()
	c.BackgroundShell = true
	if Decide(c, 90) != SkipBackgroundShell {
		t.Fatal("background work must keep it")
	}
}

func TestAnIdleResumableBotPastTheThresholdIsPutToSleep(t *testing.T) {
	if Decide(cand(), 90) != SkipNone {
		t.Fatal("should sleep")
	}
}

func TestABotThatIsStillWarmIsLeftAlone(t *testing.T) {
	c := cand()
	c.IdleMinutes = 89
	if Decide(c, 90) != SkipStillWarm {
		t.Fatal("89 is warm")
	}
	c.IdleMinutes = 90
	if Decide(c, 90) != SkipNone {
		t.Fatal("90 sleeps")
	}
}

func TestNothingTheUserIsWaitingOnIsTakenDown(t *testing.T) {
	for _, tc := range []struct {
		set  func(*Cand)
		want Skip
	}{
		{func(c *Cand) { c.AgentStatus = "working" }, SkipWorking},
		{func(c *Cand) { c.AgentStatus = "blocked" }, SkipBlocked},
		{func(c *Cand) { c.AgentStatus = "unknown" }, SkipUnknownStatus},
		{func(c *Cand) { c.State = "starting" }, SkipNotRunning},
		{func(c *Cand) { c.TurnInFlight = true }, SkipTurnInFlight},
		{func(c *Cand) { c.QueuedTurn = true }, SkipQueuedTurn},
		{func(c *Cand) { c.OpenAssignment = true }, SkipOpenAssignment},
		{func(c *Cand) { c.LiveChildren = true }, SkipLiveChildren},
	} {
		c := cand()
		tc.set(&c)
		if got := Decide(c, 90); got != tc.want {
			t.Fatalf("want %s got %s", tc.want.Code(), got.Code())
		}
	}
}

func TestASessionThatCannotBeResumedIsNeverTradedForRAM(t *testing.T) {
	c := cand()
	c.Resumable = false
	if Decide(c, 90) != SkipNoResume {
		t.Fatal("no resume")
	}
	if resumable("cursor", ptr("sess-1"), nil, true, noTranscript) {
		t.Fatal("unknown kind cannot resume")
	}
}

func TestGrokAndAgyBotsAreCollectedWhenTheirSessionCanComeBack(t *testing.T) {
	if !resumable("grok", ptr("grok-sess-1"), nil, true, noTranscript) || !resumable("agy", ptr("abc-123"), nil, true, noTranscript) {
		t.Fatal("grok/agy resume")
	}
	if !resumable("claude", ptr("sess-1"), nil, true, noTranscript) || !resumable("codex", ptr("sess-1"), nil, true, noTranscript) || !resumable("muse-claude", ptr("sess-1"), nil, true, noTranscript) {
		t.Fatal("claude/codex/muse-claude resume")
	}
	if resumable("agy", ptr("bad id!"), nil, true, noTranscript) || resumable("grok", nil, nil, true, noTranscript) {
		t.Fatal("bad agy id / missing grok session")
	}
}

func TestTheSupervisorChildrenAndTeamMembersAreNotOursToTakeDown(t *testing.T) {
	c := cand()
	c.IsSupervisor = true
	if Decide(c, 90) != SkipSupervisor {
		t.Fatal("supervisor")
	}
	for m, want := range map[string]Skip{"team": SkipTeamMember, "child": SkipChild} {
		c := cand()
		c.ManagedBy = m
		if Decide(c, 90) != want {
			t.Fatalf("%s", m)
		}
	}
}

func TestARunWithNoSessionOrATranscriptThatIsGoneIsNotResumable(t *testing.T) {
	if resumable("claude", nil, nil, true, noTranscript) {
		t.Fatal("no session")
	}
	if !resumable("claude", ptr("sid-1"), nil, true, noTranscript) {
		t.Fatal("session without transcript path")
	}
	gone := ptr("/nope/never-written.jsonl")
	if resumable("claude", ptr("sid-1"), gone, true, noTranscript) {
		t.Fatal("local transcript gone")
	}
	if !resumable("claude", ptr("sid-1"), gone, false, noTranscript) {
		t.Fatal("remote transcript is not checked locally")
	}
}

func TestIdleMinutesEnvParsing(t *testing.T) {
	for raw, want := range map[string]int64{"": 90, " 30 ": 30, "0": 0, "-1": 90, "x": 90} {
		if got := parseIdleMinutes(raw); got != want {
			t.Fatalf("%q: got %d want %d", raw, got, want)
		}
	}
}

func TestMinutesSinceTruncatesAndUnreadableIsZero(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if got := minutesSince("2026-01-01T10:29:30Z", now); got != 90 {
		t.Fatalf("got %d", got)
	}
	if got := minutesSince("2026-01-01T19:59:30+08:00", now); got != 0 {
		t.Fatalf("got %d", got)
	}
	if minutesSince("garbage", now) != 0 {
		t.Fatal("unreadable is 0")
	}
}

func TestSweepDueEveryMinute(t *testing.T) {
	now := time.Now()
	if !sweepDue(nil, now) {
		t.Fatal("first sweep is due")
	}
	recent, old, future := now.Add(-30*time.Second), now.Add(-61*time.Second), now.Add(time.Minute)
	if sweepDue(&recent, now) || !sweepDue(&old, now) || !sweepDue(&future, now) {
		t.Fatal("sweep cadence")
	}
}
