package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const runtimeSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, model, effort, fast) VALUES ('b','p','k','codex','h','t','child','gpt-6-astra','high',0);
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at, runtime_model, runtime_effort, runtime_fast) VALUES ('r','b','running','idle','pane','test','t','gpt-6-astra','high',0);
`

const astraHigh = "› Ask Codex to do anything\n\n  gpt-6-astra high · ~/project/agents-manager · Context 3% used\n  ? for shortcuts\n"
const astraDefault = "› Ask Codex to do anything\n\n  GPT-6-Astra default · ~/project/agents-manager · Context 3% used\n  ? for shortcuts\n"

type fakeEmit struct {
	mu      sync.Mutex
	changed []string
	status  []string
}

func (f *fakeEmit) BotChanged(_ context.Context, bot string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changed = append(f.changed, bot)
}

func (f *fakeEmit) BotStatus(_ context.Context, bot string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = append(f.status, bot)
}

func (f *fakeEmit) events() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.changed) + len(f.status)
}

func newRuntime(t *testing.T, seed string) (*Runtime, *db.CoreStore, *fakeEmit) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	emit := &fakeEmit{}
	return NewRuntime(store, emit), store, emit
}

func runtimeExec(t *testing.T, store *db.CoreStore, query string, args ...any) {
	t.Helper()
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func scalar(t *testing.T, store *db.CoreStore, query string, args ...any) *string {
	t.Helper()
	var out *string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var v *string
		if err := rows.Scan(&v); err != nil {
			return err
		}
		out = v
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func botField(t *testing.T, store *db.CoreStore, column string) *string {
	t.Helper()
	return scalar(t, store, fmt.Sprintf("SELECT %s FROM bots WHERE id = 'b'", column))
}

func runField(t *testing.T, store *db.CoreStore, column string) *string {
	t.Helper()
	return scalar(t, store, fmt.Sprintf("SELECT %s FROM runs WHERE id = 'r'", column))
}

func botFast(t *testing.T, store *db.CoreStore) string { return *botField(t, store, "fast") }
func runFast(t *testing.T, store *db.CoreStore) string { return *runField(t, store, "runtime_fast") }

func strOrNil(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func setRun(t *testing.T, store *db.CoreStore, model, effort, fast any) {
	t.Helper()
	runtimeExec(t, store, "UPDATE runs SET runtime_model=?, runtime_effort=?, runtime_fast=? WHERE id='r'", model, effort, fast)
}

func setBot(t *testing.T, store *db.CoreStore, managedBy string, model, effort any, fast int) {
	t.Helper()
	runtimeExec(t, store, "UPDATE bots SET managed_by=?, model=?, effort=?, fast=? WHERE id='b'", managedBy, model, effort, fast)
}

func TestAStatusLineWithoutFastCorrectsAStaleRuntimeFast(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	setRun(t, store, "gpt-5.6-luna", "max", 1)
	screen := "› Ask Codex\n\n  gpt-5.6-luna max · ~/project/sample-agents · Context 43% used · 5h 12% left\n"
	if !rt.CorrectRuntimeFromScreen(context.Background(), "r", screen) {
		t.Fatal("a stale fast must be corrected")
	}
	if got := runFast(t, store); got != "0" {
		t.Fatalf("runtime_fast = %s, want 0", got)
	}
}

func TestAStatusLineWithFastCorrectsTheOtherWay(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	setRun(t, store, "gpt-5.6-luna", "max", 0)
	screen := "  gpt-5.6-luna max fast · /tmp · Context 43% used · 5h 12% left\n"
	if !rt.CorrectRuntimeFromScreen(context.Background(), "r", screen) {
		t.Fatal("fast on screen must correct the runtime")
	}
	if got := runFast(t, store); got != "1" {
		t.Fatalf("runtime_fast = %s, want 1", got)
	}
}

func TestFastSwitchesFollowOnlyChildrenAndUnchangedRuntimeKeepsPendingSettings(t *testing.T) {
	for _, managed := range []string{"child", "user"} {
		t.Run(managed, func(t *testing.T) {
			rt, store, _ := newRuntime(t, runtimeSeed)
			ctx := context.Background()
			setBot(t, store, managed, "gpt-6-astra", "high", 1)
			setRun(t, store, "gpt-6-astra", "high", 1)
			if !rt.CorrectRuntimeFromScreen(ctx, "r", astraHigh) {
				t.Fatal("fast off on screen must correct")
			}
			if got := botFast(t, store); got != fmt.Sprint(boolInt(managed != "child")) {
				t.Fatalf("bot fast = %s", got)
			}
			if got := runFast(t, store); got != "0" {
				t.Fatalf("runtime_fast = %s", got)
			}

			setBot(t, store, managed, "gpt-6-astra", "high", 1)
			low := strings.Replace(astraHigh, "astra high", "astra low", 1)
			if !rt.CorrectRuntimeFromScreen(ctx, "r", low) {
				t.Fatal("effort change must correct")
			}
			if got := botFast(t, store); got != "1" {
				t.Fatalf("pending fast intent must survive: %s", got)
			}
			if rt.CorrectRuntimeFromScreen(ctx, "r", low) {
				t.Fatal("the same screen again changes nothing")
			}
			if got := botFast(t, store); got != "1" {
				t.Fatalf("bot fast after repeat = %s", got)
			}

			setBot(t, store, managed, "gpt-6-astra", "low", 0)
			on := strings.Replace(low, "astra low", "astra low fast", 1)
			if !rt.CorrectRuntimeFromScreen(ctx, "r", on) {
				t.Fatal("fast on must correct")
			}
			if got := botFast(t, store); got != fmt.Sprint(boolInt(managed == "child")) {
				t.Fatalf("bot fast after switch on = %s", got)
			}
			if got := runFast(t, store); got != "1" {
				t.Fatalf("runtime_fast = %s", got)
			}
		})
	}
}

func TestFastFollowFailureIsNotReplayedAndUnknownIsNotASwitch(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	ctx := context.Background()
	setBot(t, store, "child", "gpt-6-astra", "high", 1)
	setRun(t, store, "gpt-6-astra", "high", nil)
	if !rt.CorrectRuntimeFromScreen(ctx, "r", astraHigh) {
		t.Fatal("unknown start is still observed")
	}
	if got := botFast(t, store); got != "1" {
		t.Fatalf("an unknown first observation is not a known switch: bot fast=%s", got)
	}
	runtimeExec(t, store, "UPDATE runs SET runtime_fast=1 WHERE id='r'")
	rt.before = failWrite
	if rt.CorrectRuntimeFromScreen(ctx, "r", astraHigh) {
		t.Fatal("the rejected fast write fails the correction")
	}
	rt.before = nil
	if got := runFast(t, store); got != "1" {
		t.Fatalf("runtime_fast after rollback = %s", got)
	}
	if !rt.CorrectRuntimeFromScreen(ctx, "r", astraHigh) {
		t.Fatal("the retry corrects the runtime")
	}
	if got := botFast(t, store); got != "1" {
		t.Fatalf("a failed edge is not written back to the bot, only the runtime is healed: bot fast=%s", got)
	}
	if got := runFast(t, store); got != "0" {
		t.Fatalf("runtime_fast = %s", got)
	}
}

func dedupedFastEdge(t *testing.T, rt *Runtime, store *db.CoreStore) {
	t.Helper()
	setBot(t, store, "child", "gpt-6-astra", "high", 1)
	setRun(t, store, "gpt-6-astra", "high", 1)
	rt.before = failWrite
	if rt.CorrectRuntimeFromScreen(context.Background(), "r", astraHigh) {
		t.Fatal("the first fast edge attempt fails")
	}
	rt.before = nil
}

func TestADedupedFastEdgeStillFollowsAModelAndEffortChange(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	ctx := context.Background()
	dedupedFastEdge(t, rt, store)
	switched := strings.Replace(astraHigh, "gpt-6-astra high", "gpt-6-luna low", 1)
	if !rt.CorrectRuntimeFromScreen(ctx, "r", switched) {
		t.Fatal("model and effort follow even when the fast edge is deduped")
	}
	if got := strOrNil(botField(t, store, "model")); got != "gpt-6-luna" {
		t.Fatalf("bot model = %s", got)
	}
	if got := strOrNil(botField(t, store, "effort")); got != "low" {
		t.Fatalf("bot effort = %s", got)
	}
	if got := botFast(t, store); got != "1" {
		t.Fatalf("a deduped fast edge does not replay fast: bot fast=%s", got)
	}
	if got := runFast(t, store); got != "0" {
		t.Fatalf("runtime_fast = %s", got)
	}
	if rt.CorrectRuntimeFromScreen(ctx, "r", switched) {
		t.Fatal("the same screen again changes nothing")
	}
}

func TestWithoutAFastEdgeModelAndEffortFollowAndFastIsUntouched(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	setBot(t, store, "child", "gpt-6-astra", "high", 1)
	switched := strings.Replace(astraHigh, "gpt-6-astra high", "gpt-6-luna low", 1)
	if !rt.CorrectRuntimeFromScreen(context.Background(), "r", switched) {
		t.Fatal("follow without a fast edge")
	}
	if got := strOrNil(botField(t, store, "model")); got != "gpt-6-luna" {
		t.Fatalf("bot model = %s", got)
	}
	if got := strOrNil(botField(t, store, "effort")); got != "low" {
		t.Fatalf("bot effort = %s", got)
	}
	if got := botFast(t, store); got != "1" {
		t.Fatalf("no fast edge means no fast write: %s", got)
	}
	if _, ok := rt.edges.m["r"]; ok {
		t.Fatal("no edge means nothing is registered")
	}
}

func TestAFirstFastEdgeAttemptWritesModelAndFastInOneTransaction(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	ctx := context.Background()
	setBot(t, store, "child", "gpt-6-astra", "high", 0)
	switched := strings.Replace(astraHigh, "gpt-6-astra high", "gpt-6-luna high fast", 1)
	if !rt.CorrectRuntimeFromScreen(ctx, "r", switched) {
		t.Fatal("first fast edge applies")
	}
	if got := strOrNil(botField(t, store, "model")); got != "gpt-6-luna" || botFast(t, store) != "1" {
		t.Fatalf("bot model=%s fast=%s", got, botFast(t, store))
	}
	if got := runFast(t, store); got != "1" {
		t.Fatalf("runtime_fast = %s", got)
	}

	rt2, store2, _ := newRuntime(t, runtimeSeed)
	setBot(t, store2, "child", "gpt-6-astra", "high", 0)
	rt2.before = failWrite
	if rt2.CorrectRuntimeFromScreen(ctx, "r", switched) {
		t.Fatal("the rejected bot write fails the whole correction")
	}
	if got := strOrNil(botField(t, store2, "model")); got != "gpt-6-astra" || botFast(t, store2) != "0" {
		t.Fatalf("rolled back: bot model=%s fast=%s", got, botFast(t, store2))
	}
	if got := runFast(t, store2); got != "0" {
		t.Fatalf("rolled back runtime_fast = %s", got)
	}
}

func TestATuiFastSwitchAfterUiLiveApplyIsANewEdgeWithOrWithoutAMatchingPoll(t *testing.T) {
	for _, matchingPoll := range []bool{false, true} {
		t.Run(fmt.Sprint(matchingPoll), func(t *testing.T) {
			rt, store, _ := newRuntime(t, runtimeSeed)
			ctx := context.Background()
			setBot(t, store, "child", "gpt-6-astra", "high", 1)
			setRun(t, store, "gpt-6-astra", "high", 1)
			if !rt.CorrectRuntimeFromScreen(ctx, "r", astraHigh) {
				t.Fatal("first off observation")
			}
			if got := botFast(t, store); got != "0" {
				t.Fatalf("bot fast = %s", got)
			}
			if got := runFast(t, store); got != "0" {
				t.Fatalf("runtime_fast = %s", got)
			}
			setBot(t, store, "child", "gpt-6-astra", "high", 1)
			setRun(t, store, "gpt-6-astra", "high", 1)
			if matchingPoll {
				on := strings.Replace(astraHigh, "astra high", "astra high fast", 1)
				if rt.CorrectRuntimeFromScreen(ctx, "r", on) {
					t.Fatal("a matching observation emits no change")
				}
				if !rt.edges.m["r"].attempted {
					t.Fatal("the matching poll records the attempt")
				}
			}
			if !rt.CorrectRuntimeFromScreen(ctx, "r", astraHigh) {
				t.Fatal("second TUI off follows after the UI live apply")
			}
			if got := runFast(t, store); got != "0" {
				t.Fatalf("runtime_fast = %s", got)
			}
			if got := botFast(t, store); got != "0" {
				t.Fatalf("the second TUI off must follow: bot fast=%s", got)
			}
			if rt.CorrectRuntimeFromScreen(ctx, "r", astraHigh) {
				t.Fatal("the same screen again changes nothing")
			}
		})
	}
}

func TestAFailedOrCancelledRuntimeWriteNeverPublishesOrReplaysChildSettings(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(fmt.Sprint("cancel=", cancel), func(t *testing.T) {
			rt, store, emit := newRuntime(t, runtimeSeed)
			setBot(t, store, "child", "gpt-6-astra", "high", 1)
			setRun(t, store, "gpt-6-astra", "high", 1)
			if cancel {
				ctx, stop := context.WithCancel(context.Background())
				rt.before = func(context.Context, string) error {
					stop()
					return ctx.Err()
				}
				if rt.CorrectRuntimeFromScreen(ctx, "r", astraHigh) {
					t.Fatal("a cancelled correction does not succeed")
				}
				rt.before = nil
			} else {
				rt.before = failWrite
				if rt.CorrectRuntimeFromScreen(context.Background(), "r", astraHigh) {
					t.Fatal("the rejected runtime write fails")
				}
				rt.before = nil
			}
			if got := botFast(t, store); got != "1" {
				t.Fatalf("child UPDATE must roll back with runtime: bot fast=%s", got)
			}
			if got := runFast(t, store); got != "1" {
				t.Fatalf("runtime_fast = %s", got)
			}
			if emit.events() != 0 {
				t.Fatal("no event before the atomic commit")
			}
			setBot(t, store, "child", "gpt-6-astra", "high", 1)
			if !rt.CorrectRuntimeFromScreen(context.Background(), "r", astraHigh) {
				t.Fatal("the retry corrects")
			}
			if got := botFast(t, store); got != "1" {
				t.Fatalf("preserve the newer UI intent: bot fast=%s", got)
			}
			if got := runFast(t, store); got != "0" {
				t.Fatalf("runtime_fast = %s", got)
			}
			if rt.CorrectRuntimeFromScreen(context.Background(), "r", astraHigh) {
				t.Fatal("the same screen again changes nothing")
			}
			on := strings.Replace(astraHigh, "astra high", "astra high fast", 1)
			if !rt.CorrectRuntimeFromScreen(context.Background(), "r", on) {
				t.Fatal("fast on")
			}
			if !rt.CorrectRuntimeFromScreen(context.Background(), "r", astraHigh) {
				t.Fatal("fast off")
			}
			if got := botFast(t, store); got != "0" {
				t.Fatalf("bot fast = %s", got)
			}
			runtimeExec(t, store, "UPDATE runs SET state='exited' WHERE id='r'")
			if n := rt.edges.sweepFinished(context.Background(), store); n < 1 {
				t.Fatal("the sweep drops the ended run's edge")
			}
			if _, ok := rt.edges.m["r"]; ok {
				t.Fatal("ended run is not kept in the edge table")
			}
		})
	}
}

func childWithEffort(t *testing.T, store *db.CoreStore, managed string, effort, prev any) {
	t.Helper()
	setBot(t, store, managed, "gpt-6-astra", effort, 0)
	setRun(t, store, "gpt-6-astra", prev, 0)
}

func TestUnknownToDefaultRecordsTheCLIDefaultAndKeepsTheChildEffort(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	childWithEffort(t, store, "child", "high", nil)
	if !rt.CorrectRuntimeFromScreen(context.Background(), "r", astraDefault) {
		t.Fatal("default observed")
	}
	if got := strOrNil(runField(t, store, "runtime_effort")); got != "default" {
		t.Fatalf("runtime_effort = %s", got)
	}
	if got := strOrNil(botField(t, store, "effort")); got != "high" {
		t.Fatalf("unknown is not a known default: bot effort=%s", got)
	}
	if rt.CorrectRuntimeFromScreen(context.Background(), "r", astraDefault) {
		t.Fatal("same default again changes nothing")
	}
}

func TestAKnownHighSwitchedToTheCLIDefaultClearsTheChildEffort(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	childWithEffort(t, store, "child", "high", "high")
	if !rt.CorrectRuntimeFromScreen(context.Background(), "r", astraDefault) {
		t.Fatal("default observed")
	}
	if got := botField(t, store, "effort"); got != nil {
		t.Fatalf("bot effort = %s, want NULL", *got)
	}
	if got := strOrNil(runField(t, store, "runtime_effort")); got != "default" {
		t.Fatalf("runtime_effort = %s", got)
	}
}

func TestADefaultThatStaysDefaultDoesNotTouchTheChildEffort(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	childWithEffort(t, store, "child", "high", "default")
	if rt.CorrectRuntimeFromScreen(context.Background(), "r", astraDefault) {
		t.Fatal("nothing changes")
	}
	if got := strOrNil(botField(t, store, "effort")); got != "high" {
		t.Fatalf("bot effort = %s", got)
	}
}

func TestAUserBotKeepsItsEffortWhenTheTUIGoesToDefault(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	childWithEffort(t, store, "user", "high", "high")
	if !rt.CorrectRuntimeFromScreen(context.Background(), "r", astraDefault) {
		t.Fatal("default observed")
	}
	if got := strOrNil(botField(t, store, "effort")); got != "high" {
		t.Fatalf("bot effort = %s", got)
	}
	if got := strOrNil(runField(t, store, "runtime_effort")); got != "default" {
		t.Fatalf("runtime_effort = %s", got)
	}
}

func TestAScreenWithoutAReadableFooterClearsNothing(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	childWithEffort(t, store, "child", "high", "high")
	for _, screen := range []string{"› Ask Codex to do anything\n", "  GPT-6-Astra default · ~/project/agents-manager\n"} {
		if rt.CorrectRuntimeFromScreen(context.Background(), "r", screen) {
			t.Fatalf("screen %q changes nothing", screen)
		}
	}
	if got := strOrNil(botField(t, store, "effort")); got != "high" {
		t.Fatalf("bot effort = %s", got)
	}
	if got := strOrNil(runField(t, store, "runtime_effort")); got != "high" {
		t.Fatalf("runtime_effort = %s", got)
	}
}

func TestAPendingWebChangeIsKeptWhileTheRuntimeIsUnchanged(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	childWithEffort(t, store, "child", "low", "high")
	if rt.CorrectRuntimeFromScreen(context.Background(), "r", astraHigh) {
		t.Fatal("unchanged runtime changes nothing")
	}
	if got := strOrNil(botField(t, store, "effort")); got != "low" {
		t.Fatalf("bot effort = %s", got)
	}
}

func TestARealEffortSwitchStillFollowsIntoTheChildSettings(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	childWithEffort(t, store, "child", "high", "high")
	low := "› Ask Codex to do anything\n\n  gpt-6-astra low · ~/project/agents-manager · Context 3% used\n  ? for shortcuts\n"
	if !rt.CorrectRuntimeFromScreen(context.Background(), "r", low) {
		t.Fatal("effort switch")
	}
	if got := strOrNil(botField(t, store, "effort")); got != "low" {
		t.Fatalf("bot effort = %s", got)
	}
	if got := strOrNil(runField(t, store, "runtime_effort")); got != "low" {
		t.Fatalf("runtime_effort = %s", got)
	}
}

func TestAValidFooterWithoutAnEffortWordKeepsTheKnownEffortAndStillCorrectsModelAndFast(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	childWithEffort(t, store, "child", "high", "high")
	footer := "› Ask Codex to do anything\n\n  gpt-6-luna fast · ~/project/agents-manager · Context 3% used\n  ? for shortcuts\n"
	if !rt.CorrectRuntimeFromScreen(context.Background(), "r", footer) {
		t.Fatal("model and fast correct")
	}
	if got := strOrNil(runField(t, store, "runtime_model")); got != "gpt-6-luna" {
		t.Fatalf("runtime_model = %s", got)
	}
	if got := runFast(t, store); got != "1" {
		t.Fatalf("runtime_fast = %s", got)
	}
	if got := strOrNil(runField(t, store, "runtime_effort")); got != "high" {
		t.Fatalf("unknown effort keeps the known one: %s", got)
	}
	if got := strOrNil(botField(t, store, "effort")); got != "high" {
		t.Fatalf("unknown effort is not followed to the child: %s", got)
	}
	if rt.CorrectRuntimeFromScreen(context.Background(), "r", footer) {
		t.Fatal("same footer again changes nothing")
	}
}

func TestAStatusLineWithTopicCorrectsNullRuntimeAndEnablesFast(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	runtimeExec(t, store, "UPDATE runs SET runtime_model=NULL, runtime_effort=NULL, runtime_fast=NULL WHERE id='r'")
	screen := "› Ask Codex to do anything\n\n  GPT-6-Luna max fast · ~/project/agents-manager · 修正主力 cache 冷 context 規則\n  ? for shortcuts\n"
	if !rt.CorrectRuntimeFromScreen(context.Background(), "r", screen) {
		t.Fatal("topic line corrects null runtime")
	}
	if got := strOrNil(runField(t, store, "runtime_model")); got != "gpt-6-luna" {
		t.Fatalf("runtime_model = %s", got)
	}
	if got := strOrNil(runField(t, store, "runtime_effort")); got != "max" {
		t.Fatalf("runtime_effort = %s", got)
	}
	if got := runFast(t, store); got != "1" {
		t.Fatalf("runtime_fast = %s", got)
	}
}

func TestAnUnreadableScreenLeavesTheRuntimeAlone(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	setRun(t, store, "gpt-6-luna", "max", 1)
	menu := "  Select Model and Effort\n\n  1. gpt-6-astra (default)\n› 4. gpt-5.6-luna (current)\n\n  Press enter to confirm or esc to go back\n"
	for _, screen := range []string{"", "› Ask Codex to do anything\n", menu} {
		if rt.CorrectRuntimeFromScreen(context.Background(), "r", screen) {
			t.Fatalf("screen %q must not touch the runtime", screen)
		}
	}
	if got := runFast(t, store); got != "1" {
		t.Fatalf("runtime_fast = %s", got)
	}
}

func TestTheFooterIsWrittenToTheRunOnlyWhenItChanges(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	ctx := context.Background()
	footer := fixture1671(t)
	if !rt.RecordFooterFromScreen(ctx, "r", footer) {
		t.Fatal("footer written")
	}
	if got := strOrNil(runField(t, store, "status_line")); got != "GPT-6.1-Sol high · ~/project/sample-agents/projects/rt · Context 17% used · weekly 100% left" {
		t.Fatalf("status_line = %s", got)
	}
	if got := strOrNil(runField(t, store, "status_json")); got != `{"codex_warnings":1,"context_window":{"used_percentage":17.0}}` {
		t.Fatalf("status_json = %s", got)
	}
	if rt.RecordFooterFromScreen(ctx, "r", footer) {
		t.Fatal("the same screen does not rewrite")
	}
	if rt.RecordFooterFromScreen(ctx, "r", "• Compacting context (1s • esc to interrupt)\n") {
		t.Fatal("an unreadable screen does not clear the old value")
	}
	next := strings.Replace(footer, "Context 17% used", "Context 18% used", 1)
	if !rt.RecordFooterFromScreen(ctx, "r", next) {
		t.Fatal("a changed context percentage is written")
	}
	if got := strOrNil(runField(t, store, "status_json")); got != `{"codex_warnings":1,"context_window":{"used_percentage":18.0}}` {
		t.Fatalf("status_json = %s", got)
	}
}

func TestTheFooterWarningCountIsMergedIntoStatusJSONAndRemovedWithItsRow(t *testing.T) {
	rt, store, _ := newRuntime(t, runtimeSeed)
	ctx := context.Background()
	record := func(screen, want string) {
		t.Helper()
		rt.RecordFooterFromScreen(ctx, "r", screen)
		if got := strOrNil(runField(t, store, "status_json")); got != want {
			t.Fatalf("status_json = %s, want %s", got, want)
		}
	}
	const model = "  gpt-6 high · ~/p · Context 3% used"
	record("› \n\n"+model+"        ⚠ 7 warnings · f2 to view\n", `{"codex_warnings":7,"context_window":{"used_percentage":3.0}}`)
	record("› \n\n  ← for agents · ? for shortcuts        ⚠ 8 warnings · f2 to view\n", `{"codex_warnings":8,"context_window":{"used_percentage":3.0}}`)
	record("• working\n", `{"codex_warnings":8,"context_window":{"used_percentage":3.0}}`)
	record("› \n\n  gpt-6 high · ~/p\n", "<nil>")
}

func TestFastEdgesKeepOnlyTheLatestEdgeAndDoNotEvictActiveRunsAtCapacity(t *testing.T) {
	e := NewFastEdges(fastFollowLimit)
	expect := func(got fastOutcome, want fastOutcome) {
		t.Helper()
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	go1 := fastOutcome{follow: true, startSweeper: true}
	go2 := fastOutcome{follow: true}
	expect(e.attemptLocked("one", false, true), go1)
	expect(e.attemptLocked("one", false, true), fastOutcome{})
	expect(e.attemptLocked("one", true, true), go2)
	expect(e.attemptLocked("one", false, true), go2)
	if len(e.m) != 1 {
		t.Fatalf("edges = %d", len(e.m))
	}
	for i := 1; i < fastFollowLimit; i++ {
		expect(e.attemptLocked(fmt.Sprintf("run-%d", i), false, true), fastOutcome{follow: true})
	}
	expect(e.attemptLocked("overflow", true, false), fastOutcome{full: true})
	if len(e.m) != fastFollowLimit {
		t.Fatalf("edges = %d", len(e.m))
	}
	expect(e.attemptLocked("one", false, true), fastOutcome{})
}

func TestANewEdgeNeverLandsInTheGapAfterTheSweeperDecidesToEnd(t *testing.T) {
	e := NewFastEdges(fastFollowLimit)
	if out := e.attemptLocked("a", true, false); !out.startSweeper {
		t.Fatal("first edge starts the sweeper")
	}
	delete(e.m, "a")
	if !e.finishSweeperIfEmptyLocked() {
		t.Fatal("empty table ends the sweeper")
	}
	if out := e.attemptLocked("b", true, false); !out.startSweeper {
		t.Fatal("a new edge starts a new sweeper after the flag cleared")
	}
	if !e.sweeper {
		t.Fatal("sweeper flag is set")
	}
	e = NewFastEdges(fastFollowLimit)
	e.attemptLocked("a", true, false)
	delete(e.m, "a")
	if out := e.attemptLocked("b", true, false); out.startSweeper {
		t.Fatal("the flag is still set, the sweeper is alive")
	}
	if e.finishSweeperIfEmptyLocked() {
		t.Fatal("non-empty table keeps the sweeper")
	}
}

func TestConcurrentInsertsAndSweeperExitsNeverLeaveEdgesWithoutASweeper(t *testing.T) {
	for round := 0; round < 200; round++ {
		e := NewFastEdges(fastFollowLimit)
		var running, maxRunning int
		var rmu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				e.mu.Lock()
				out := e.attemptLocked(fmt.Sprintf("r%d-%d", round, i), true, false)
				if out.startSweeper {
					rmu.Lock()
					running++
					maxRunning = max(maxRunning, running)
					rmu.Unlock()
				}
				e.mu.Unlock()
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				e.mu.Lock()
				if e.sweeper {
					e.m = map[string]*fastEdge{}
					if e.finishSweeperIfEmptyLocked() {
						rmu.Lock()
						running--
						rmu.Unlock()
					}
				}
				e.mu.Unlock()
			}
		}()
		wg.Wait()
		e.mu.Lock()
		if maxRunning > 1 {
			t.Fatal("at most one sweeper at a time")
		}
		if e.sweeper != (running == 1) {
			t.Fatal("flag and running sweepers agree")
		}
		if len(e.m) > 0 && !e.sweeper {
			t.Fatal("non-empty table must have a sweeper")
		}
		e.mu.Unlock()
	}
}

func TestTheTableFullWarningIsThrottledToOnceAnHour(t *testing.T) {
	e := NewFastEdges(fastFollowLimit)
	t0 := time.Now()
	if !e.shouldWarnFullLocked(t0) {
		t.Fatal("first warning")
	}
	if e.shouldWarnFullLocked(t0.Add(3599 * time.Second)) {
		t.Fatal("within an hour no warning")
	}
	if !e.shouldWarnFullLocked(t0.Add(3600 * time.Second)) {
		t.Fatal("an hour later warns again")
	}
}

func TestOneSweepDropsEndedRunsInEveryBatchAndKeepsActiveOnes(t *testing.T) {
	ctx := context.Background()
	rt, store, _ := newRuntime(t, runtimeSeed)
	insertRun(t, store, "a", "running")
	insertRun(t, store, "b", "running")
	insertRun(t, store, "ended", "exited")
	rt.edges = NewFastEdges(10000)
	for _, id := range []string{"a", "b", "ended"} {
		rt.edges.attemptLocked(id, true, false)
	}
	phantoms := 3*sweepBatch + 7
	for i := 0; i < phantoms; i++ {
		rt.edges.attemptLocked(fmt.Sprintf("gone-%d", i), true, false)
	}
	if removed := rt.edges.sweepFinished(ctx, store); removed != phantoms+1 {
		t.Fatalf("removed = %d, want %d", removed, phantoms+1)
	}
	if len(rt.edges.m) != 2 {
		t.Fatalf("left = %d, want 2", len(rt.edges.m))
	}
	if _, ok := rt.edges.m["a"]; !ok {
		t.Fatal("active run a is kept")
	}
	if _, ok := rt.edges.m["b"]; !ok {
		t.Fatal("active run b is kept")
	}
}

func TestAFullTableMakesRoomBySweepingEndedRunsButNeverEvictsActiveOnes(t *testing.T) {
	ctx := context.Background()
	_, store, _ := newRuntime(t, runtimeSeed)
	for _, id := range []string{"a", "b", "c", "d"} {
		insertRun(t, store, id, "running")
	}
	e := NewFastEdges(3)
	e.attemptLocked("a", true, false)
	e.attemptLocked("b", true, false)
	e.attemptLocked("gone-1", true, false)
	out := e.attempt(ctx, store, "c", true, false)
	if out == nil {
		t.Fatal("full table with an ended run makes room")
	}
	if len(e.m) != 3 {
		t.Fatalf("edges = %d", len(e.m))
	}
	if e.attempt(ctx, store, "d", true, false) != nil {
		t.Fatal("a full table of active runs refuses the new run")
	}
	if !e.shouldWarnFullLocked(time.Now().Add(time.Hour)) {
		t.Fatal("the refusal is logged")
	}
}

func fixture1671(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/codex-1671-model-row-with-warning.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v.Text
}

func failWrite(context.Context, string) error {
	return errors.New("test write failure")
}

func insertRun(t *testing.T, store *db.CoreStore, id, state string) {
	t.Helper()
	bot := "bot-" + id
	runtimeExec(t, store, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, fast) VALUES (?, 'p', ?, 'codex', ?, 't', 'user', 0)", bot, bot, "h-"+id)
	runtimeExec(t, store, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES (?, ?, ?, 'idle', 'pane', 'test', 't')", id, bot, state)
}
