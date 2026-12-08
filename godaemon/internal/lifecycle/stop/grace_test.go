package stop

import (
	"strings"
	"testing"
	"time"
)

func TestABrokenGraceEnvFallsBackToSixtySeconds(t *testing.T) {
	if InterruptGraceEnv != "AM_INTERRUPT_FLUSH_GRACE_SECS" || parseGraceSecs("90") != 90 || parseGraceSecs(" 15 ") != 15 {
		t.Fatal("parse")
	}
	for _, bad := range []string{"0", "-3", "-5", "soon", "abc", "", "1.5"} {
		if parseGraceSecs(bad) != 60 {
			t.Fatal(bad)
		}
	}
}

const logAt = "2026-09-16T12:01:00.000Z"

func userLine(text string) string { return promptLine(text, "2026-09-16T12:00:00.000Z") }

func codexPrompt(text string) string {
	return `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}}`
}

func codexAbort(at, reason string) string {
	return `{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"turn_aborted","reason":"` + reason + `"}}`
}

const codexDone = `{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"ok"}}`

func join(lines ...string) string { return strings.Join(lines, "\n") }

func TestAClaudeTurnEndedByTheUserCountsOnlyWhileItIsTheLastBoundary(t *testing.T) {
	at, ok := claudeInterruptedAt(join(userLine("t"), escMarker(logAt)))
	if !ok || !at.Equal(time.Date(2026, 9, 16, 12, 1, 0, 0, time.UTC)) {
		t.Fatal(at, ok)
	}
	tool := `{"type":"user","timestamp":"` + logAt + `","message":{"content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}`
	if _, ok := claudeInterruptedAt(join(userLine("t"), tool)); !ok {
		t.Fatal("tool use")
	}
	for _, log := range []string{join(userLine("t"), escMarker(logAt), userLine("me")), join(userLine("t"), escMarker(logAt), endTurnLine(logAt)), join(userLine("t"), endTurnLine(logAt))} {
		if _, ok := claudeInterruptedAt(log); ok {
			t.Fatal(log)
		}
	}
}

func TestTheEchoIsRecognisedByTheInterruptedTurnNotByTheClock(t *testing.T) {
	t0 := startAt
	s := func(n int) *time.Time { v := t0.Add(time.Duration(n) * time.Second); return &v }
	p := func(prompt, turn string) InterruptedTurn {
		return InterruptedTurn{RunID: "run-1", TurnID: turn, SessionID: "s-1", PromptID: prompt, At: t0}
	}
	cur := func(id string, began int) *InFlight { return &InFlight{TurnID: id, Began: s(began)} }
	verdict := func(p InterruptedTurn, run string, ev FailureEvidence, f *InFlight) Verdict {
		v, _ := EchoVerdict(p, run, ev, f)
		return v
	}
	cases := []struct {
		got, want Verdict
	}{
		{verdict(p("", ""), "run-2", FailureEvidence{StampedAt: s(0)}, nil), Superseded},
		{verdict(p("", ""), "run-1", FailureEvidence{SessionID: "s-2", StampedAt: s(0)}, nil), NotEcho},
		{verdict(p("p-a", ""), "run-1", FailureEvidence{SessionID: "s-1", PromptID: "p-a", StampedAt: s(600)}, cur("b", 20)), Echo},
		{verdict(p("p-a", ""), "run-1", FailureEvidence{SessionID: "s-1", PromptID: "p-b", StampedAt: s(0)}, nil), NotEcho},
		{verdict(p("", "a"), "run-1", FailureEvidence{PromptID: "p-x"}, cur("a", -30)), Echo},
		{verdict(p("", "a"), "run-1", FailureEvidence{PromptID: "p-a", StampedAt: s(-1)}, nil), Echo},
		{verdict(p("", "a"), "run-1", FailureEvidence{PromptID: "p-a", StampedAt: s(1)}, cur("b", 20)), Echo},
		{verdict(p("", "a"), "run-1", FailureEvidence{PromptID: "p-b", StampedAt: s(40)}, cur("b", 20)), NotEcho},
		{verdict(p("", "a"), "run-1", FailureEvidence{PromptID: "p-b", StampedAt: s(40)}, cur("b", -60)), NotEcho},
		{verdict(p("", "a"), "run-1", FailureEvidence{PromptID: "p-b", StampedAt: s(2)}, cur("b", 1)), NotEcho},
		{verdict(p("", "a"), "run-1", FailureEvidence{PromptID: "p-b"}, cur("b", 1)), NotEcho},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Fatal(i, c.got, c.want)
		}
	}
	began := t0.Add(600 * time.Millisecond)
	v, why := EchoVerdict(InterruptedTurn{RunID: "run-1", TurnID: "a", At: t0.Add(100 * time.Millisecond)}, "run-1",
		FailureEvidence{PromptID: "p-b", StampedAt: &t0}, &InFlight{TurnID: "b", Began: &began})
	if v != NotEcho || why != "在新回合開始之後才擷取" {
		t.Fatal(v, why)
	}
}

func TestAChildNoticeAfterAnInterruptIsNotUserInput(t *testing.T) {
	child := codexPrompt(`<subagent_notification>\nworker done\n</subagent_notification>`)
	if _, ok := codexInterruptedAt(join(codexAbort(logAt, "interrupted"), child)); !ok {
		t.Fatal("a child report keeps the hold")
	}
	if _, ok := codexInterruptedAt(join(codexAbort(logAt, "interrupted"), child, codexPrompt("me"))); ok {
		t.Fatal("typed input settles it")
	}
}

func TestACodexTurnAbortedByTheUserIsRecognised(t *testing.T) {
	if _, ok := codexInterruptedAt(join(codexPrompt("t"), codexAbort(logAt, "interrupted"))); !ok {
		t.Fatal("aborted")
	}
	for _, log := range []string{join(codexPrompt("t"), codexAbort(logAt, "replaced")), join(codexAbort(logAt, "interrupted"), codexPrompt("t")), join(codexAbort(logAt, "interrupted"), codexDone)} {
		if _, ok := codexInterruptedAt(log); ok {
			t.Fatal(log)
		}
	}
}

func TestOnlyAnInterruptionBeforeOurTurnFinishedCounts(t *testing.T) {
	sent := []string{"跑測試"}
	wrapped := userLine(`\n\n<pasted_content id=\"0a9f\">\n跑測試\n</pasted_content id=\"0a9f\">\n`)
	side := strings.Replace(escMarker(logAt), `{`, `{"isSidechain":true,`, 1)
	for i, c := range []struct {
		log  string
		want bool
	}{
		{join(userLine("跑測試"), escMarker(logAt)), true},
		{join(userLine("跑測試"), escMarker(logAt), userLine("me")), true},
		{join(userLine("跑測試"), endTurnLine(logAt), userLine("more"), escMarker(logAt)), false},
		{userLine("跑測試"), false},
		{join(userLine("other"), escMarker(logAt)), false},
		{join(wrapped, escMarker(logAt)), true},
		{join(userLine("跑測試"), side), false},
	} {
		if claudeInterruptedAfter(c.log, sent) != c.want {
			t.Fatal(i)
		}
	}
	if !codexInterruptedAfter(join(codexPrompt("跑測試"), codexAbort(logAt, "interrupted")), sent) ||
		codexInterruptedAfter(join(codexPrompt("跑測試"), codexDone, codexAbort(logAt, "interrupted")), sent) ||
		codexInterruptedAfter(join(codexPrompt("跑測試"), codexAbort(logAt, "replaced")), sent) {
		t.Fatal("codex")
	}
}

func TestAnInterruptionLoggedAfterTheKeyIsFoundEvenIfMoreFollowed(t *testing.T) {
	since := time.Date(2026, 9, 16, 12, 1, 0, 0, time.UTC)
	after := escMarker("2026-09-16T12:01:00.250Z")
	if !claudeInterruptedSince(join(userLine("t"), after, userLine("me"), endTurnLine(logAt)), since) ||
		claudeInterruptedSince(join(escMarker("2026-09-16T12:00:59.000Z"), userLine("t")), since) ||
		claudeInterruptedSince(strings.Replace(after, `{`, `{"isSidechain":true,`, 1), since) ||
		claudeInterruptedSince(strings.Replace(after, `"timestamp"`, `"x"`, 1), since) {
		t.Fatal("claude")
	}
	if !codexInterruptedSince(codexAbort("2026-09-16T12:01:02.000Z", "interrupted"), since) ||
		codexInterruptedSince(codexAbort("2026-09-16T12:00:30.000Z", "interrupted"), since) ||
		codexInterruptedSince(codexAbort("2026-09-16T12:01:02.000Z", "replaced"), since) {
		t.Fatal("codex")
	}
}

func TestTheInterruptGraceCountsContinuousIdleAndYieldsToNewUserInput(t *testing.T) {
	now := startAt
	at := func(d time.Duration) time.Time { return now.Add(-d) }
	s := time.Second
	for i, c := range []struct {
		ago   time.Duration
		input bool
		idle  time.Duration
		left  time.Duration
	}{
		{20 * s, false, 20 * s, 40 * s},
		{120 * s, true, 10 * s, 0},
		{120 * s, false, 10 * s, 50 * s},
		{20 * s, false, 600 * s, 40 * s},
		{120 * s, false, 120 * s, 0},
		{31 * time.Minute, false, s, 0},
	} {
		left, wait := GraceRemaining(at(c.ago), c.input, c.idle, now, 60*s)
		if wait != (c.left > 0) || (wait && left != c.left) {
			t.Fatal(i, left, wait)
		}
	}
}

func TestADeletedBotsInterruptMarksAreDropped(t *testing.T) {
	e := newEnv(t)
	for _, bot := range []string{"gone", "kept"} {
		e.s.noteUserInterrupt(bot)
		e.s.expectInterruptEcho(bot, InterruptedTurn{RunID: "r", At: startAt})
		e.s.RememberPrompt(bot, "r", "t", "p")
		e.s.record(bot, pending{runID: "r", turnID: "t"})
	}
	e.s.RetainBots([]string{"kept"})
	_, hold := e.s.HoldOf("gone")
	_, echo := e.s.pendingEcho("gone")
	_, prompt := e.s.PromptOfTurn("gone", "r", "t")
	if hold || echo || prompt || len(e.s.pending("gone")) != 0 {
		t.Fatal("gone")
	}
	_, hold = e.s.HoldOf("kept")
	_, echo = e.s.pendingEcho("kept")
	if !hold || !echo || len(e.s.pending("kept")) != 1 {
		t.Fatal("kept")
	}
}

func TestInterruptReadersIgnoreATranscriptOutsideTheBotsProjectsDir(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET transcript_path='/outside/log.jsonl' WHERE id='r'")
	bot, err := fetchBot(e, "b")
	if err != nil {
		t.Fatal(err)
	}
	run, err := e.s.activeRun(bg, "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.s.sessionLog(bg, bot, *run); ok || e.s.claudePromptID(bg, bot, *run) != "" {
		t.Fatal("read a foreign transcript")
	}
}

func (e *env) pendingAt() time.Time {
	e.t.Helper()
	p, ok := e.s.pendingEcho("b")
	if !ok {
		e.t.Fatal("no pending echo")
	}
	return p.At
}

func stamped(t time.Time) *time.Time { return &t }

func (e *env) turnAt(id string, at time.Time) string {
	e.turn(id, "in_flight")
	e.exec("UPDATE turns SET created_at=? WHERE id=?", iso(at), id)
	return id
}

func TestAStopFailureLongAfterAnInterruptIsARealFailure(t *testing.T) {
	e := newEnv(t)
	e.s.expectInterruptEcho("b", InterruptedTurn{RunID: "r", At: startAt.Add(-10 * time.Minute)})
	e.turn("t1", "in_flight")
	if e.echo(FailureEvidence{SessionID: "s", PromptID: "p"}) {
		t.Fatal("an old Esc is not the source")
	}
}

func TestANewTurnAfterAnEscapedOneFailsForRealAndADelayedEchoDoesNotCloseIt(t *testing.T) {
	e, a := busy(t)
	if err := e.interrupt(); err != nil || e.status(a) != "failed" {
		t.Fatal(err)
	}
	t0 := e.pendingAt()
	b := e.turnAt("b2", t0.Add(20*time.Second))
	if !e.echo(FailureEvidence{PromptID: "p-a", StampedAt: stamped(t0.Add(300 * time.Millisecond))}) || e.status(b) != "in_flight" {
		t.Fatal("A's echo must not close B")
	}
	if _, ok := e.s.pendingEcho("b"); ok {
		t.Fatal("settled")
	}
	if _, ok := e.s.HoldOf("b"); !ok {
		t.Fatal("the queue hold is separate")
	}
	if e.echo(FailureEvidence{PromptID: "p-b", StampedAt: stamped(t0.Add(40 * time.Second))}) {
		t.Fatal("B's failure is real")
	}
}

func TestTheInterruptedPromptIDDecidesWhatIsAnEcho(t *testing.T) {
	e, _ := busy(t)
	line := func(extra, prompt string) string {
		return `{"type":"user",` + extra + `"promptId":"` + prompt + `","message":{"content":"x"}}`
	}
	e.transcript(line("", "p-old"), line("", "p-a"), line(`"isSidechain":true,`, "p-sub"))
	if err := e.interrupt(); err != nil {
		t.Fatal(err)
	}
	p, _ := e.s.pendingEcho("b")
	if p.PromptID != "p-a" {
		t.Fatal(p.PromptID)
	}
	e.turnAt("b2", p.At.Add(20*time.Second))
	if e.echo(FailureEvidence{PromptID: "p-b", StampedAt: stamped(p.At.Add(time.Second))}) {
		t.Fatal("another prompt is not an echo")
	}
	if !e.echo(FailureEvidence{PromptID: "p-a", StampedAt: stamped(p.At.Add(600 * time.Second))}) || e.status("b2") != "in_flight" {
		t.Fatal("the same prompt is, however late")
	}
}

func TestAnOldInterruptNeverSwallowsTheFailureOfATurnStartedAfterIt(t *testing.T) {
	e, _ := busy(t)
	if _, err := e.s.AbortTurns(bg, "b", nil); err != nil {
		t.Fatal(err)
	}
	t0 := e.pendingAt()
	e.turnAt("b2", t0.Add(800*time.Millisecond))
	if e.echo(FailureEvidence{PromptID: "p-b", StampedAt: stamped(t0.Add(1500 * time.Millisecond))}) {
		t.Fatal("swallowed")
	}
}

func TestTheHoldWaitsOutTheGraceAndYieldsToANewerTurn(t *testing.T) {
	t.Setenv(InterruptGraceEnv, "60")
	e := newEnv(t)
	bot, err := fetchBot(e, "b")
	if err != nil {
		t.Fatal(err)
	}
	run, err := e.s.activeRun(bg, "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, wait := e.s.Hold(bg, bot, *run, "c"); wait {
		t.Fatal("nothing was interrupted")
	}
	e.s.noteUserInterrupt("b")
	e.clock.Advance(20 * time.Second)
	e.w.idle = 20 * time.Second
	if left, wait := e.s.Hold(bg, bot, *run, "c"); !wait || left != 40*time.Second {
		t.Fatal(left, wait)
	}
	e.turnAt("later", e.clock.Now())
	if _, wait := e.s.Hold(bg, bot, *run, "c"); wait {
		t.Fatal("the user already moved on")
	}
	if _, ok := e.s.HoldOf("b"); ok {
		t.Fatal("cleared")
	}
}
