package poller

import "testing"

func TestABlockedGrokScreenThatQuotesTheLimitLeavesTheTurnInFlight(t *testing.T) {
	quoted := "❯ cat fixtures/grok_limit_hit.txt\n" + fixtureText(t, "grok_limit_hit.txt") + "\n⏺ 這是 fixture，我在讀它。\n────\n❯\n────\n"
	e := newFB(t)
	bot := e.bot("gk", "grok")
	run, turn := e.fakeRun(bot), "t1"
	e.exec(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at)
VALUES (?, ?, ?, 'web', 'in_flight', 'ok', '2026-12-12T00:00:00.000Z')`, turn, e.conv(bot), run)
	e.exec("UPDATE runs SET agent_status='blocked' WHERE id=?", run)
	e.setScreen(bot, quoted)

	if err := e.capture(bot, run, nil); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(turn), "in_flight", "the blocked-screen scan leaves the turn alone")
	if len(e.host.marked) != 0 {
		t.Fatalf("quoted limit altered quota: %v", e.host.marked)
	}
}
