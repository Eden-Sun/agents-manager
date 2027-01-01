package pickrules

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

var nearResetRule = config.ExecutorRuleFields{NearReset: &config.ExecutorNearReset{Hours: 24, MinLeftPct: 5}}

func TestTheDefaultOrderRanksLikeTheFixedOrderDidBefore(t *testing.T) {
	rules := []config.ExecutorRuleCfg{rule("claude", nearResetRule), rule("first", config.ExecutorRuleFields{Use: config.RuleUseFirst})}
	idle := func(in Input) Input { in.State = StateIdle; return in }
	busy := func(in Input) Input { in.State = StateBusy; return in }
	inputs := []Input{
		idle(in("idle-normal", "claude", 3, known(50, 10))),
		busy(in("busy-first", "first", 2, known(80, 2))),
		idle(in("idle-unknown", "other", 1, Reading{})),
		{ID: "stopped", Key: "first", Pool: config.PoolMain, Model: "claude-sonnet-5", State: StateStopped, Tie: 0, Reading: known(60, 4)},
		{ID: "dropped", Key: "other", Pool: config.PoolMain, State: StateIdle, Tie: 4, Excluded: ExcludedDisabled},
	}
	for _, size := range []string{"", SizeHard} {
		if got, want := describe(Rank(inputs, rules, size, nil)), describe(Rank(inputs, rules, size, defaultPickOrder)); got != want {
			t.Fatalf("%s: nil %q, default %q", size, got, want)
		}
	}
}

func TestAListedNearResetDoesNotLiftTheClassAndCountsAtItsOwnPlace(t *testing.T) {
	rules := []config.ExecutorRuleCfg{rule("claude", nearResetRule), rule("first", config.ExecutorRuleFields{Use: config.RuleUseFirst})}
	inputs := []Input{
		{ID: "idle-normal", Key: "claude", Pool: config.PoolMain, Model: "claude-sonnet-5", State: StateBusy, Tie: -1, Reading: known(50, 10)},
		{ID: "busy-first", Key: "first", Pool: config.PoolMain, Model: "claude-sonnet-5", State: StateBusy, Reading: known(50, 10)},
	}
	if got := describe(Rank(inputs, rules, "", nil)); got != "idle-normal busy-first" {
		t.Fatal("near_reset lifts by default:", got)
	}
	listed := []string{config.PickRuleUse, config.PickRuleNearReset}
	if got := describe(Rank(inputs, rules, "", listed)); got != "busy-first idle-normal" {
		t.Fatal("listed near_reset after use must not lift the class:", got)
	}
	ranked := Rank(inputs, rules, "", listed)
	if !ranked[1].NearReset || ranked[1].Class != ClassNormal {
		t.Fatalf("%+v", ranked[1])
	}
}

func TestAnIdleBotOnANormalAccountBeatsAStoppedOneOnAFirstAccountWhenNearResetComesFirst(t *testing.T) {
	rules := []config.ExecutorRuleCfg{rule("claude", nearResetRule), rule("first", config.ExecutorRuleFields{Use: config.RuleUseFirst})}
	inputs := []Input{
		{ID: "stopped-first", Key: "first", Pool: config.PoolMain, Model: "claude-sonnet-5", State: StateStopped, Reading: known(60, 4)},
		{ID: "idle-normal", Key: "claude", Pool: config.PoolMain, Model: "claude-sonnet-5", State: StateIdle, Reading: known(50, 10)},
	}
	order := []string{config.PickRuleNearReset, config.PickRuleState, config.PickRuleUse, config.PickRuleQueue}
	if got := describe(Rank(inputs, rules, "", order)); got != "idle-normal stopped-first" {
		t.Fatal(got)
	}
}

func TestNearResetNeverPromotesAZeroRemainingCandidate(t *testing.T) {
	rules := []config.ExecutorRuleCfg{rule("claude", config.ExecutorRuleFields{NearReset: &config.ExecutorNearReset{Hours: 24, MinLeftPct: 0}})}
	inputs := []Input{
		{ID: "empty", Key: "claude", Pool: config.PoolMain, Model: "claude-sonnet-5", State: StateIdle, Reading: known(0, 4)},
		{ID: "some", Key: "claude", Pool: config.PoolMain, Model: "claude-sonnet-5", State: StateIdle, Tie: 1, Reading: known(3, 4)},
	}
	ranked := Rank(inputs, rules, "", nil)
	for _, e := range ranked {
		if e.ID == "empty" && e.NearReset {
			t.Fatalf("zero remaining promoted: %+v", e)
		}
		if e.ID == "some" && !e.NearReset {
			t.Fatalf("positive remaining not promoted: %+v", e)
		}
	}
}

func TestABusyPreferredSiblingDoesNotBlockAnIdleOneFromNearReset(t *testing.T) {
	rules := []config.ExecutorRuleCfg{rule("claude", config.ExecutorRuleFields{NearReset: &config.ExecutorNearReset{Hours: 24, MinLeftPct: 5, Model: "opus"}})}
	busyOpus := Input{ID: "busy-opus", Key: "claude", Pool: config.PoolMain, Model: "claude-opus-5", State: StateBusy, Reading: known(50, 10)}
	idleSonnet := Input{ID: "idle-sonnet", Key: "claude", Pool: config.PoolMain, Model: "claude-sonnet-5", State: StateIdle, Tie: 1, Reading: known(50, 10)}
	stoppedSonnet := Input{ID: "stopped-sonnet", Key: "claude", Pool: config.PoolMain, Model: "claude-sonnet-5", State: StateStopped, Tie: 2, Reading: known(50, 10)}
	ranked := Rank([]Input{busyOpus, idleSonnet, stoppedSonnet}, rules, "", nil)
	byID := map[string]Eval{}
	for _, e := range ranked {
		byID[e.ID] = e
	}
	if !byID["idle-sonnet"].NearReset || !byID["stopped-sonnet"].NearReset {
		t.Fatalf("busy preferred sibling must not block idle or stopped: %+v", ranked)
	}
	idleOpus := Input{ID: "idle-opus", Key: "claude", Pool: config.PoolMain, Model: "claude-opus-5", State: StateIdle, Reading: known(50, 10)}
	ranked = Rank([]Input{idleOpus, idleSonnet}, rules, "", nil)
	byID = map[string]Eval{}
	for _, e := range ranked {
		byID[e.ID] = e
	}
	if byID["idle-sonnet"].NearReset {
		t.Fatalf("idle preferred sibling must still suppress: %+v", ranked)
	}
	if !byID["idle-opus"].NearReset {
		t.Fatalf("preferred candidate itself must still promote: %+v", ranked)
	}
}

func TestTheQueueStepIsSkippedWhenAnyCandidateHasNoQueue(t *testing.T) {
	queued := func(id string, state string, tie int, q *int) Input {
		return Input{ID: id, Key: "claude", Pool: config.PoolMain, Model: "claude-sonnet-5", State: state, Tie: tie, Queue: q}
	}
	order := []string{config.PickRuleQueue}
	allKnown := []Input{queued("idle-five", StateIdle, 0, ptrInt(5)), queued("busy-one", StateBusy, 1, ptrInt(1)), queued("busy-nine", StateBusy, 2, ptrInt(9))}
	if got := describe(Rank(allKnown, nil, "", order)); got != "busy-one idle-five busy-nine" {
		t.Fatal("queue ascending when all are known:", got)
	}
	missing := []Input{queued("idle-five", StateIdle, 0, ptrInt(5)), queued("busy-one", StateBusy, 1, ptrInt(1)), queued("busy-none", StateBusy, 2, nil)}
	if got := describe(Rank(missing, nil, "", order)); got != "idle-five busy-one busy-none" {
		t.Fatal("queue must be skipped for the whole list when one is unknown:", got)
	}
}

func TestMissingOnesAreAppendedInDefaultOrderAndQueueAndNearResetAreNever(t *testing.T) {
	cases := map[string][]string{
		"nil":              defaultPickOrder,
		"empty":            defaultPickOrder,
		"near_reset,state": {config.PickRuleNearReset, config.PickRuleState, config.PickRuleUse, config.PickRuleQuotaPace, config.PickRulePreferModel},
		"queue":            {config.PickRuleQueue, config.PickRuleUse, config.PickRuleState, config.PickRuleQuotaPace, config.PickRulePreferModel},
	}
	saved := map[string][]string{"nil": nil, "empty": {}, "near_reset,state": {config.PickRuleNearReset, config.PickRuleState}, "queue": {config.PickRuleQueue}}
	for name, want := range cases {
		if got := EffectiveOrder(saved[name]); !slices.Equal(got, want) {
			t.Fatal(name, got)
		}
	}
	full := []string{config.PickRuleQueue, config.PickRuleNearReset, config.PickRulePreferModel, config.PickRuleQuotaPace, config.PickRuleState, config.PickRuleUse}
	if got := EffectiveOrder(full); !slices.Equal(got, full) {
		t.Fatal(got)
	}
}

func TestAnUnknownOrDuplicateNameFallsBackToTheDefaultAndLogsOnce(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	for range 3 {
		if got := EffectiveOrder([]string{"queue-typo-x", config.PickRuleUse}); !slices.Equal(got, defaultPickOrder) {
			t.Fatal(got)
		}
	}
	if n := strings.Count(buf.String(), "executor pick rule order is ignored"); n != 1 {
		t.Fatal(n, buf.String())
	}
	if got := EffectiveOrder([]string{config.PickRuleUse, config.PickRuleUse}); !slices.Equal(got, defaultPickOrder) {
		t.Fatal(got)
	}
	if err := config.ValidatePickRuleOrder([]string{"bogus"}); err == nil || !strings.Contains(err.Error(), `"bogus"`) || !strings.Contains(err.Error(), config.PickRuleQueue) {
		t.Fatal(err)
	}
}

func TestTheRecorderStoresTheOrderUsedOnTheRow(t *testing.T) {
	rules := []config.ExecutorRuleCfg{{Key: "a", Pool: config.PoolMain}}
	log := &Log{Path: t.TempDir() + "/picks.jsonl"}
	order := []string{config.PickRuleNearReset}
	r := &Recorder{
		Rules:  func(context.Context) ([]config.ExecutorRuleCfg, error) { return rules, nil },
		Order:  func(context.Context) []string { return order },
		Quotas: fakeQuotas{}, Now: func() time.Time { return time.Now() }, Log: log,
	}
	r.Record(context.Background(), Request{Candidates: []Candidate{{ID: "x", Key: "a", State: StateIdle}}})
	rows, err := log.Rows()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	want := []string{config.PickRuleNearReset, config.PickRuleUse, config.PickRuleState, config.PickRuleQuotaPace, config.PickRulePreferModel}
	if !slices.Equal(rows[0].Order, want) {
		t.Fatalf("%v", rows[0].Order)
	}
}
