package maint

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type callTestAccount struct {
	ports.LocalAccountView
	escalated     bool
	interruptCall bool
}

func (a callTestAccount) DeployUserEscalated(string) bool     { return a.escalated }
func (a callTestAccount) DeployUserInterruptCall(string) bool { return a.interruptCall }

func TestDeliveringBlocksAtMostSixtySecondsAndProtectsActiveTyping(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "neo")
	oldHour := db.IsoIn(-3600)
	old16m := db.IsoIn(-16 * 60)
	now := time.Now().UTC()
	cur := now
	tracker := delivery.NewTypingTracker(func() time.Time { return cur })
	d := Deps{Store: s, Typing: tracker}

	execSQL(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('c-neo','neo',?)", oldHour)
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-neo','neo','running','idle',?)", oldHour)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('t-old-inf','c-neo','r-neo','web','in_flight','pending',?)", old16m)
	execSQL(t, s, "INSERT INTO turns (id,conversation_id,origin,status,delivery,prompt_text,created_at) VALUES ('t-old-q','c-neo','web','queued','pending','hello',?)", oldHour)

	waited := approvedAgo(t, s, "ops", "restart", 5)
	ctx := context.Background()

	sf, err := d.Safety(ctx, nil, &waited, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "old in_flight and idle queued do not block relaxed window", sf["safe"], true)
	wantBool(t, "delivering is empty when nobody is typing", len(rowsOf(sf["delivering"])) == 0, true)

	cur = now.Add(-2 * time.Second)
	done := tracker.Begin("neo", "t-old-q")
	cur = now

	sf, err = d.Safety(ctx, nil, &waited, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "1h-old queued turn whose typing began 2s ago must block", sf["safe"], false)
	deliv := rowsOf(sf["delivering"])
	if len(deliv) != 1 || strOf(deliv[0]["bot_id"]) != "neo" || strOf(deliv[0]["turn_id"]) != "t-old-q" {
		t.Fatalf("delivering = %v, want neo/t-old-q", deliv)
	}
	if _, err := d.Acquire(ctx, acquireReq("restart", "ops", waited)); conflictReason(t, err) != "not_idle" {
		t.Fatalf("acquire during active typing = %v, want not_idle", err)
	}

	cur = now.Add(59 * time.Second)
	sf, err = d.Safety(ctx, nil, &waited, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "typing stuck past 60s stops blocking", sf["safe"], true)
	wantBool(t, "delivering empty past 60s", len(rowsOf(sf["delivering"])) == 0, true)

	cur = now
	done()
	sf, err = d.Safety(ctx, nil, &waited, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "after typing finishes it stops blocking immediately", sf["safe"], true)
}

type typesWhileTaken struct{ TypingView }

func (typesWhileTaken) WhileQuiet(*ports.BotID, func() error) (bool, error) { return false, nil }

func TestLosingTheRaceAgainstTypingOrACallKeepsTheApproval(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "caller")
	waited := approvedAgo(t, s, "ops", "restart", 5)
	ctx := context.Background()
	quiet := delivery.NewTypingTracker(time.Now)

	asked := 0
	raced := map[string]Deps{
		"typing": {Store: s, Typing: typesWhileTaken{quiet}},
		"call": {Store: s, Typing: quiet, ActiveCalls: func() []string {
			asked++
			if asked > 1 {
				return []string{"caller"}
			}
			return nil
		}},
	}
	for what, d := range raced {
		if _, err := d.Acquire(ctx, acquireReq("restart", "ops", waited)); conflictReason(t, err) != "not_idle" {
			t.Fatalf("%s: %v", what, err)
		}
	}
	if _, err := (Deps{Store: s, Typing: quiet}).Acquire(ctx, acquireReq("restart", "ops", waited)); err != nil {
		t.Fatalf("the same approval must still open the window: %v", err)
	}
}

func TestTypingBlocksTheStrictWindowToo(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "neo")
	tracker := delivery.NewTypingTracker(time.Now)
	defer tracker.Begin("neo", "")()
	sf, err := Deps{Store: s, Typing: tracker}.Safety(context.Background(), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "typing without a waited approval", sf["safe"], false)
}

func TestLiveVoiceCallBlocksUntilUserExplicitlyAllowsInterrupt(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "caller")
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-call','caller','running','idle',?)", db.Now())
	waited := approvedAgo(t, s, "ops", "restart", 5)
	ctx := context.Background()

	acct := callTestAccount{escalated: false, interruptCall: false}
	d := Deps{
		Store:       s,
		Account:     acct,
		ActiveCalls: func() []string { return []string{"caller"} },
	}

	sf, err := d.Safety(ctx, nil, &waited, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "live call blocks even when relaxed", sf["safe"], false)
	wantBool(t, "call_interrupt_allowed is false", sf["call_interrupt_allowed"], false)
	calls := rowsOf(sf["calls"])
	if len(calls) != 1 || strOf(calls[0]["bot_id"]) != "caller" || strOf(calls[0]["name"]) != "caller" {
		t.Fatalf("calls = %v, want caller/caller", calls)
	}
	if _, err := d.Acquire(ctx, acquireReq("restart", "ops", waited)); conflictReason(t, err) != "not_idle" {
		t.Fatalf("acquire with live call = %v, want not_idle", err)
	}

	d.Account = callTestAccount{escalated: true, interruptCall: false}
	sf, err = d.Safety(ctx, nil, &waited, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "user_escalated without interrupt_call still blocks", sf["safe"], false)

	d.Account = callTestAccount{escalated: true, interruptCall: true}
	sf, err = d.Safety(ctx, nil, &waited, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "explicit interrupt_call unblocks the call", sf["safe"], true)
	wantBool(t, "call_interrupt_allowed is true", sf["call_interrupt_allowed"], true)
	if _, err := d.Acquire(ctx, acquireReq("restart", "ops", waited)); err != nil {
		t.Fatalf("acquire with explicit interrupt_call failed: %v", err)
	}
}

func TestSafetyListsAllActiveCallsAndBlocksDeploy(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "bot-a")
	seedBotFor(t, s, "bot-b")
	waited := approvedAgo(t, s, "ops", "restart", 5)
	ctx := context.Background()
	d := Deps{
		Store:       s,
		Account:     callTestAccount{escalated: true, interruptCall: false},
		ActiveCalls: func() []string { return []string{"bot-a", "bot-b"} },
	}
	sf, err := d.Safety(ctx, nil, &waited, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantBool(t, "two active calls block deploy", sf["safe"], false)
	calls := rowsOf(sf["calls"])
	if len(calls) != 2 {
		t.Fatalf("calls = %v, want 2 entries", calls)
	}
	if strOf(calls[0]["bot_id"]) != "bot-a" || strOf(calls[1]["bot_id"]) != "bot-b" {
		t.Fatalf("calls = %v, want bot-a and bot-b", calls)
	}
}
