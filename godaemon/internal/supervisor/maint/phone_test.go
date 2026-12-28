package maint

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
)

func TestThePhoneRuleOnlyTouchesAutomaticDeploys(t *testing.T) {
	s := shadowStore(t, "")
	seedBotFor(t, s, "busy")
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r','busy','running','working',?)", db.Now())
	auto := approvedAgo(t, s, "kick", "restart", 0)
	execSQL(t, s, "UPDATE supervisor_approvals SET decided_by=? WHERE id=?", DaemonSwapActor, auto)
	manual := approvedAgo(t, s, "ops", "restart", 0)
	inUse, call := false, false
	typing := delivery.NewTypingTracker(time.Now)
	d := Deps{Store: s, Typing: typing, PhoneInUse: func() bool { return inUse }, ActiveCalls: func() []string {
		if call {
			return []string{"busy"}
		}
		return nil
	}}
	check := func(what, id string, d Deps, safe, phone bool) {
		t.Helper()
		sf, err := d.Safety(context.Background(), nil, &id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantBool(t, what+": safe", sf["safe"], safe)
		wantBool(t, what+": phone_blocks", sf["phone_blocks"], phone)
	}
	check("phone free, bot working", auto, d, true, false)
	check("a bot's own restart still waits", manual, d, false, false)
	call = true
	check("a call still blocks", auto, d, false, false)
	call = false
	done := typing.Begin("busy", "")
	check("typing still blocks", auto, d, false, false)
	done()
	inUse = true
	check("phone in use", auto, d, false, true)
	check("phone does not touch other restarts", manual, d, false, false)
	d.Account = callTestAccount{escalated: true}
	check("swap now overrides the phone", auto, d, true, false)
	call = true
	check("swap now does not override a call", auto, d, false, false)
}
