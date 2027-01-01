package hookproc

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const (
	museSessionID = "01a265dc-0c80-7863-bd76-13b0a3b82700"
	museTurnOne   = "01a265dc-2d9d-7aa2-9fc2-67e906bf7b10"
	museTurnTwo   = "01a265dc-3e4f-7bb3-8ca4-78f7c7c93821"
)

func (e env) museSetup() {
	e.t.Helper()
	e.sql("UPDATE bots SET kind='muse' WHERE id='c'")
	e.sql("UPDATE runs SET native_session_id=? WHERE id='rc'", museSessionID)
}

func (e env) museEvent(payload map[string]any, received string) {
	e.t.Helper()
	muse.Normalize(payload)
	raw, err := json.Marshal(payload)
	if err != nil {
		e.t.Fatal(err)
	}
	b := body(e.t, "c", "muse", string(raw))
	b.ReceivedAt = &received
	if err := e.p.Process(ctx, b); err != nil {
		e.t.Fatal(err)
	}
}

func museSubmit(turn, prompt string) map[string]any {
	return map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": museSessionID, "turn_id": turn, "prompt": prompt, "transcript_path": nil}
}

func museStop(turn, reply string) map[string]any {
	return map[string]any{"hook_event_name": "Stop", "session_id": museSessionID, "turn_id": turn, "last_assistant_message": reply, "stop_hook_active": false, "transcript_path": nil}
}

func (e env) museAssistant(turn string) string {
	return e.one("SELECT group_concat(content, '|') FROM (SELECT content FROM messages WHERE turn_id=? AND role='assistant' ORDER BY rowid)", turn)
}

func TestAMuseTerminalPromptOpensATurnThatItsMainStopCloses(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	at := e.real(3 * time.Second)
	e.museEvent(museSubmit(museTurnOne, "Use your request_user_input tool to ask me: red or blue? Do nothing else."), at)
	turn := e.inFlightIn("rc")
	if turn == "" || e.users(turn) != "Use your request_user_input tool to ask me: red or blue? Do nothing else." {
		t.Fatal("UserPromptSubmit opens the turn with the terminal prompt", turn, e.log.all())
	}
	e.museEvent(map[string]any{"hook_event_name": "Notification", "session_id": museSessionID, "turn_id": museTurnOne, "notification_type": "question_prompt"}, e.real(0))
	if e.status(turn) != "in_flight" {
		t.Fatal("a question notification does not close the turn", e.status(turn))
	}
	e.museEvent(museStop(museTurnOne, "You chose Red."), e.real(0))
	if e.status(turn) != "completed" || e.museAssistant(turn) != "You chose Red." || e.inFlightIn("rc") != "" {
		t.Fatal("the stop of that turn completes it with the reply", e.status(turn), e.museAssistant(turn))
	}
	e.museEvent(map[string]any{"hook_event_name": "SessionEnd", "session_id": museSessionID, "reason": "other"}, e.real(0))
	if e.turnsInRun("rc") != "1" {
		t.Fatal("session end opens and closes nothing", e.turnsInRun("rc"))
	}
}

func (e env) museFallback(id, prompt string) {
	e.t.Helper()
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, prompt_text, delivery, created_at, completed_at)
VALUES (?,'cc','rc','web','completed_fallback',?,'ok',?,?)`, id, prompt, e.ago(time.Minute), e.ago(30*time.Second))
}

func TestAMuseQueuedMessageWithTheRunningPromptIDJoinsItsTurnAndTheStopClosesIt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museEvent(museSubmit(museTurnOne, "第一題"), e.real(10*time.Second))
	turn := e.inFlightIn("rc")
	e.museEvent(museSubmit(museTurnOne, "插隊的第二句"), e.real(5*time.Second))
	if e.turnsInRun("rc") != "1" || e.status(turn) != "in_flight" {
		t.Fatal("a queued message that carries the running prompt id opens no second turn", e.turnsInRun("rc"), e.log.all())
	}
	e.museEvent(museStop(museTurnOne, "答一"), e.real(0))
	if e.status(turn) != "completed" || e.museAssistant(turn) != "答一" {
		t.Fatal("the stop closes the running turn", e.status(turn), e.museAssistant(turn))
	}
}

func TestAMuseQueuedMessageReusingAClosedPromptIDOpensItsOwnTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museEvent(museSubmit(museTurnOne, "第一題"), e.real(10*time.Second))
	first := e.inFlightIn("rc")
	e.museEvent(museStop(museTurnOne, "答一"), e.real(0))
	e.museEvent(museSubmit(museTurnOne, "排隊的第二題"), e.real(0))
	second := e.inFlightIn("rc")
	if second == "" || second == first || e.users(second) != "排隊的第二題" || e.status(first) != "completed" || e.turnsInRun("rc") != "2" {
		t.Fatal("a submit that reuses a closed prompt id opens its own turn", second, first, e.log.all())
	}
}

func TestAMuseInterruptClosesOnlyTheTurnWhoseTurnIDItCarries(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museEvent(museSubmit(museTurnOne, "第一題"), e.real(10*time.Second))
	first := e.inFlightIn("rc")
	e.museEvent(map[string]any{"hook_event_name": "Interrupt", "session_id": museSessionID, "turn_id": museTurnTwo, "source": "user"}, e.real(0))
	if e.interruptedAny() || e.status(first) != "in_flight" {
		t.Fatal("an interrupt for another turn id changes nothing", e.log.all())
	}
	e.museEvent(map[string]any{"hook_event_name": "Interrupt", "session_id": museSessionID, "turn_id": museTurnOne, "source": "user"}, e.real(0))
	if !e.interruptedLog(first, true) {
		t.Fatal("the interrupt names its turn by turn_id and reaches that turn", e.log.all())
	}
}

func TestAMuseLateInterruptForAClosedTurnDoesNotCloseTheNewerOne(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museEvent(museSubmit(museTurnOne, "第一題"), e.real(10*time.Second))
	old := e.inFlightIn("rc")
	e.museEvent(museStop(museTurnOne, "答一"), e.real(0))
	e.museEvent(museSubmit(museTurnTwo, "第二題"), e.real(0))
	newer := e.inFlightIn("rc")
	e.museEvent(map[string]any{"hook_event_name": "Interrupt", "session_id": museSessionID, "turn_id": museTurnOne, "source": "user"}, e.real(0))
	if e.interruptedLog(newer, true) || e.status(newer) != "in_flight" || e.status(old) != "completed" {
		t.Fatal("a late interrupt for the closed turn leaves the newer turn alone", e.log.all())
	}
}

func TestAMuseLateSubmitAfterItsOwnStopOpensNothing(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museEvent(museSubmit(museTurnOne, "請跑測試"), e.real(10*time.Second))
	e.museEvent(museStop(museTurnOne, "已經回完"), e.real(0))
	e.museEvent(museSubmit(museTurnOne, "請跑測試"), e.real(10*time.Second))
	if e.turnsInRun("rc") != "1" || e.inFlightIn("rc") != "" {
		t.Fatal("a late replay of the submit whose prompt already stopped opens nothing", e.turnsInRun("rc"), e.log.all())
	}
}

func TestAMuseLateStopCarryingItsPromptAnswersTheFallbackTurnNotTheCurrentOne(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museFallback("fb", "第一件很長的事情")
	e.turn("current", "rc", "cc", "web", "第二件完全不同的事")
	current := "current"
	late := museStop(museTurnOne, "第一件的回覆")
	late["agm_user_text"] = "第一件很長的事情"
	e.museEvent(late, e.real(0))
	if e.status("fb") != "completed" || e.museAssistant("fb") != "第一件的回覆" {
		t.Fatal("the late stop carrying the fallback's prompt answers that turn", e.status("fb"), e.museAssistant("fb"), e.log.all())
	}
	if e.status(current) != "in_flight" || e.museAssistant(current) != "" || e.inFlightIn("rc") != current {
		t.Fatal("the late stop leaves the current turn in flight", e.status(current), e.log.all())
	}
}

func TestAMuseSubagentAndToolEventsLeaveTheTurnAlone(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museEvent(museSubmit(museTurnOne, "請跑測試"), e.real(3*time.Second))
	turn := e.inFlightIn("rc")
	for _, event := range []map[string]any{
		{"hook_event_name": "SubagentStart", "session_id": museSessionID, "turn_id": museTurnOne, "agent_id": "sub-1", "agent_type": "explore"},
		{"hook_event_name": "SubagentStop", "session_id": museSessionID, "turn_id": museTurnOne, "agent_id": "sub-1", "agent_type": "explore", "last_assistant_message": "子代理的話"},
		{"hook_event_name": "PreToolUse", "session_id": museSessionID, "turn_id": museTurnOne, "tool_name": "bash"},
		{"hook_event_name": "PostToolUse", "session_id": museSessionID, "turn_id": museTurnOne, "tool_name": "bash"},
		{"hook_event_name": "PreLLMCall", "session_id": museSessionID, "turn_id": museTurnOne},
	} {
		e.museEvent(event, e.real(0))
	}
	if e.status(turn) != "in_flight" || e.museAssistant(turn) != "" || e.turnsInRun("rc") != "1" {
		t.Fatal("subagent and tool events never end or answer the turn", e.status(turn), e.museAssistant(turn))
	}
	if e.interruptedAny() {
		t.Fatal("subagent and tool events never interrupt the turn", e.log.all())
	}
}

func TestAMuseSubmitThatPredatesTheExternalTurnIsNotAttachedToIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		received, later, want string
	}{
		"just before the turn": {"2026-09-15T23:59:55.000Z", "", "終端打的一句"},
		"too long before":      {"2026-09-15T23:59:49.000Z", "", ""},
		"a Stop came after it": {"2026-09-15T23:59:55.000Z", "2026-09-15T23:59:58.000Z", ""},
	} {
		e := setup(t)
		e.museSetup()
		e.turn("t1", "rc", "cc", "external", "")
		if c.later != "" {
			raw, err := json.Marshal(map[string]any{"bot_id": "c", "provider": "muse", "run_id": "rc", "received_at": c.later,
				"payload": museStop("01a265dc-7d8f-7dd9-a0b8-b23d0dc1e054", "先前的回覆")})
			if err != nil {
				t.Fatal(err)
			}
			e.sql("INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at) VALUES ('later-stop','c','muse','http',?,?)", string(raw), c.later)
		}
		e.museEvent(museSubmit(museTurnOne, "終端打的一句"), c.received)
		if got := e.users("t1"); got != c.want {
			t.Fatal(name, got)
		}
		if e.status("t1") != "in_flight" {
			t.Fatal(name, "the turn in flight must stay open", e.status("t1"))
		}
	}
}

func (e env) museInbox(bot string, payload map[string]any, received string, process bool) bool {
	e.t.Helper()
	in := hookinbox.Inbox{DB: e.p.DB, Clock: e.p.Clock}
	got, err := in.Accept(ctx, hookrecv.HookBody{BotID: bot, Provider: "muse", Payload: payload, ReceivedAt: &received}, hookinbox.SourceSpool)
	if err != nil {
		e.t.Fatal(err)
	}
	if got == hookinbox.Duplicate {
		return false
	}
	if process {
		var id, raw string
		if err := e.raw.QueryRow("SELECT id,body_json FROM hook_events WHERE bot_id=? ORDER BY rowid DESC LIMIT 1", bot).Scan(&id, &raw); err != nil {
			e.t.Fatal(err)
		}
		stored, err := hookrecv.DecodeHookBody(raw)
		if err != nil {
			e.t.Fatal(err)
		}
		if err := e.p.ProcessFor(ctx, stored, &id); err != nil {
			e.t.Fatal(err)
		}
	}
	return true
}

func (e env) museSent(id, prompt, delivered string) {
	e.t.Helper()
	e.turn(id, "rc", "cc", "web", prompt)
	e.sql("UPDATE turns SET created_at=?,delivered_at=? WHERE id=?", delivered, delivered, id)
}

func TestAMuseStopBeyondTheLogTailRecoversAnyMatchingSubmit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museFallback("alpha", "Please finish task alpha")
	e.say("excerpt", "cc", "alpha", "assistant", "screen excerpt", "terminal_fallback")
	e.sql("UPDATE messages SET incomplete=1 WHERE id='excerpt'")
	submitted := e.ago(50 * time.Second)
	if !e.museInbox("c", museSubmit(museTurnOne, "Please finish task alpha"), submitted, false) ||
		!e.museInbox("c", museSubmit(museTurnOne, "Please finish task beta"), submitted, false) {
		t.Error("both submit events should be kept")
	}
	e.museSent("beta", "Please finish task beta", e.ago(20*time.Second))
	dir := t.TempDir()
	log := filepath.Join(dir, "sessions", "2000", "01", "01", museSessionID, "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(log), 0700); err != nil {
		t.Fatal(err)
	}
	start := `{"payload_type":"runtime.session","payload":{"kind":"run","run_id":"` + museTurnOne + `","event":{"kind":"started","prompt":"Please finish task alpha"}}}` + "\n"
	if err := os.WriteFile(log, []byte(start), 0600); err != nil {
		t.Fatal(err)
	}
	stop := museStop(museTurnOne, "Full original alpha reply")
	muse.Enrich(stop, dir)
	if stop["agm_user_text"] != "Please finish task alpha" {
		t.Fatal(stop)
	}
	if err := os.WriteFile(log, []byte(start+strings.Repeat("x", 2*1024*1024)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stop = museStop(museTurnOne, "Full original alpha reply")
	muse.Enrich(stop, dir)
	if _, has := stop["agm_user_text"]; has {
		t.Fatal("the prompt is outside the session-log tail")
	}
	e.museInbox("c", stop, e.ago(40*time.Second), true)
	if e.status("alpha") != "completed" || e.one("SELECT content||'|'||source||'|'||incomplete FROM messages WHERE id='excerpt'") != "Full original alpha reply|hook|0" {
		t.Errorf("wrong alpha reply: %s / %s", e.status("alpha"), e.museAssistant("alpha"))
	}
	if e.inFlightIn("rc") != "beta" || e.museAssistant("beta") != "" {
		t.Fatal("late alpha Stop closed beta", e.inFlightIn("rc"), e.museAssistant("beta"))
	}
	e.museInbox("c", museStop(museTurnTwo, "Beta reply"), e.ago(0), true)
	if e.status("beta") != "completed" || e.museAssistant("beta") != "Beta reply" || e.turnsInRun("rc") != "2" {
		t.Fatal(e.status("beta"), e.museAssistant("beta"), e.turnsInRun("rc"))
	}
}

func TestAnUnprovenLocalMuseStopCannotPredateDelivery(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"local", "example-remote"} {
		t.Run(host, func(t *testing.T) {
			e := setup(t)
			e.museSetup()
			e.sql("UPDATE projects SET host=? WHERE id=(SELECT project_id FROM bots WHERE id='c')", host)
			delivered := e.ago(20 * time.Second)
			e.museSent("current", "Current assignment", delivered)
			e.museInbox("c", museStop(museTurnOne, "Older reply"), e.ago(40*time.Second), true)
			if host == "local" {
				if e.inFlightIn("rc") != "current" || e.museAssistant("current") != "" {
					t.Fatal("old Stop closed the local turn", e.status("current"), e.museAssistant("current"))
				}
				e.museInbox("c", museStop(museTurnTwo, "Current reply"), delivered, true)
				if e.museAssistant("current") != "Current reply" {
					t.Fatal(e.museAssistant("current"))
				}
			} else if e.museAssistant("current") != "Older reply" {
				t.Fatal("a remote clock cannot establish age", e.status("current"), e.museAssistant("current"))
			}
			if e.status("current") != "completed" || e.turnsInRun("rc") != "1" {
				t.Fatal(e.status("current"), e.turnsInRun("rc"))
			}
		})
	}
}

func TestMusePromptRecoveryDoesNotCrossBotsOrResumedSessions(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museFallback("old", "Previous prompt text")
	e.say("excerpt", "cc", "old", "assistant", "screen excerpt", "terminal_fallback")
	e.sql("UPDATE runs SET native_session_id=NULL, resume_session_id=? WHERE id='rc'", museSessionID)
	const resumed = "a-fresh-session"
	e.museEvent(map[string]any{"hook_event_name": "SessionStart", "session_id": resumed}, e.ago(25*time.Second))
	e.museSent("current", "Current prompt text", e.ago(20*time.Second))
	e.museInbox("c", museSubmit(museTurnOne, "Previous prompt text"), e.ago(50*time.Second), false)
	wrongBot := museSubmit(museTurnOne, "Previous prompt text")
	wrongBot["session_id"] = resumed
	e.museInbox("x", wrongBot, e.ago(50*time.Second), false)
	stop := museStop(museTurnOne, "Unowned reply")
	stop["session_id"] = resumed
	e.museInbox("c", stop, e.ago(40*time.Second), true)
	if e.status("old") != "completed_fallback" || e.museAssistant("old") != "screen excerpt" || e.inFlightIn("rc") != "current" {
		t.Fatal(e.status("old"), e.museAssistant("old"), e.inFlightIn("rc"))
	}
	next := museStop(museTurnTwo, "Current reply")
	next["session_id"] = resumed
	e.museInbox("c", next, e.ago(0), true)
	if e.museAssistant("current") != "Current reply" {
		t.Fatal(e.museAssistant("current"))
	}
}

func TestAChangedMuseStopRevisesTheOriginalAndIdenticalRepliesAreDeduplicated(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museSent("original", "Original prompt", e.ago(time.Minute))
	short := museStop(museTurnOne, "Short")
	long := museStop(museTurnOne, "The final and substantially longer response")
	at := e.ago(50 * time.Second)
	if !e.museInbox("c", short, at, true) || e.museInbox("c", short, e.ago(40*time.Second), true) {
		t.Error("the first Stop is kept once")
	}
	e.museSent("next", "Next prompt", e.ago(20*time.Second))
	if !e.museInbox("c", long, at, true) {
		t.Error("changed content with the same timestamp is a new Stop")
	}
	if e.museInbox("c", long, e.ago(0), true) || e.museInbox("c", short, e.ago(0), true) {
		t.Error("retries of either content are deduplicated")
	}
	if got := e.museAssistant("original"); got != "The final and substantially longer response" ||
		e.inFlightIn("rc") != "next" || e.turnsInRun("rc") != "2" {
		t.Fatal(got, e.inFlightIn("rc"), e.turnsInRun("rc"))
	}
}

func TestAChangedMuseStopAfterNotificationMakesACorrectionLinkedToTheOriginal(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	e.museSent("original", "Original prompt", e.ago(time.Minute))
	e.museInbox("c", museStop(museTurnOne, "Short"), e.ago(50*time.Second), true)
	e.sql("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at,notified_at) VALUES('request','x','c','req-key','Original prompt','[]','original','notified',?,?)", e.ago(time.Minute), e.ago(40*time.Second))
	long := museStop(museTurnOne, "The final and substantially longer response")
	e.museInbox("c", long, e.ago(30*time.Second), true)
	if e.museInbox("c", long, e.ago(0), true) {
		t.Error("the same correction was accepted again")
	}
	if e.museAssistant("original") != "Short" || e.turnsInRun("rc") != "2" ||
		e.one("SELECT m.content FROM turns t JOIN messages m ON m.turn_id=t.id WHERE t.origin='external' AND t.client_request_id LIKE 'muse-stop-followup:original:%' AND m.role='assistant'") != "The final and substantially longer response" {
		t.Fatal("original notice did not retain its separate correction", e.museAssistant("original"), e.turnsInRun("rc"))
	}
}

type museNoticePolicy struct{}

func (museNoticePolicy) PromptAllowed(context.Context, string, string, relay.Admission) error {
	return nil
}

func (museNoticePolicy) PromptBasis(context.Context, string, string, relay.Admission) (*string, error) {
	return nil, nil
}

type museNoticePrompter struct {
	e                 env
	beforeFirstNotice func(string)
}

func (p museNoticePrompter) PromptQueueIfBusy(_ context.Context, bot, text, key string, _ []string, _ relay.RelaySrc) (ports.PromptOut, error) {
	if strings.HasSuffix(key, ":r0") {
		p.beforeFirstNotice(text)
	}
	id := db.NewULID()
	p.e.sql(`INSERT INTO turns (id,conversation_id,origin,status,delivery,delivery_verified,client_request_id,created_at,completed_at)
		VALUES (?,?, 'web','completed','ok',1,?,?,?)`, id, "c"+bot, key, db.Now(), db.Now())
	p.e.say(db.NewULID(), "c"+bot, id, "user", text, "web")
	return ports.PromptOut{TurnID: ports.TurnID(id)}, nil
}

func TestAMuseRevisionBetweenReadingAndRecordingTheNoticeGetsCorrected(t *testing.T) {
	t.Parallel()
	for _, reviseBeforeRead := range []bool{false, true} {
		name := "after reading"
		if reviseBeforeRead {
			name = "before reading"
		}
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.museSetup()
			e.museSent("original", "Original prompt", e.ago(time.Minute))
			e.museInbox("c", museStop(museTurnOne, "Short excerpt"), e.ago(50*time.Second), true)
			e.sql("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES('request','x','c','req-key','Original prompt','[]','original','answered',?)", db.IsoIn(-60))
			const full = "The complete response with its verification"
			revise := func() {
				e.museInbox("c", museStop(museTurnOne, full), e.ago(40*time.Second), true)
				if e.museAssistant("original") != full || e.turnsInRun("rc") != "1" {
					t.Fatal("expected the revision to update the original before the notification is recorded")
				}
			}
			if reviseBeforeRead {
				revise()
			}
			prompter := museNoticePrompter{e: e, beforeFirstNotice: func(text string) {
				want := full
				if !reviseBeforeRead {
					want = "Short excerpt"
				}
				if !strings.Contains(text, want) {
					t.Fatalf("first notice = %q, expected %q", text, want)
				}
				if !reviseBeforeRead {
					revise()
				}
			}}
			d := relay.Deps{Store: e.p.DB, Locks: relay.NewLocks(), Policy: museNoticePolicy{}, Prompter: prompter}
			d.Sweep(ctx)
			d.Sweep(ctx)
			d.Sweep(ctx)
			got := e.one(`SELECT COALESCE(group_concat(m.content), '') FROM turns t JOIN messages m ON m.turn_id=t.id
				WHERE t.client_request_id GLOB 'relay-result:request:f:*' AND m.role='user'`)
			count := e.one("SELECT COUNT(*) FROM turns WHERE client_request_id GLOB 'muse-stop-followup:original:*'")
			if reviseBeforeRead {
				if count != "0" || got != "" {
					t.Fatal("a notice that already contains the revision needs no correction", count, got)
				}
			} else if count != "1" || !strings.Contains(got, full) {
				t.Fatal("the stale persisted notice needs exactly one correction", count, got)
			}
		})
	}
}

func TestAMuseSpoolStopCannotReplaceANewerReply(t *testing.T) {
	t.Parallel()
	for _, notified := range []bool{false, true} {
		name := "unnotified"
		if notified {
			name = "notified"
		}
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.museSetup()
			e.museSent("original", "Original prompt", e.ago(time.Minute))
			const full = "The complete response with its verification"
			if !notified {
				e.museInbox("c", museStop(museTurnOne, full), e.ago(30*time.Second), true)
				e.museInbox("c", museStop(museTurnOne, "Obsolete excerpt"), e.ago(40*time.Second), true)
				if e.museAssistant("original") != full || e.turnsInRun("rc") != "1" {
					t.Fatal("the older Stop replaced the complete response", e.museAssistant("original"))
				}
				return
			}

			e.museInbox("c", museStop(museTurnOne, "Initial excerpt"), e.ago(50*time.Second), true)
			e.sql("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at,notified_at) VALUES('request','x','c','req-key','Original prompt','[]','original','notified',?,?)", e.ago(time.Minute), e.ago(45*time.Second))
			e.museInbox("c", museStop(museTurnOne, full), e.ago(30*time.Second), true)
			e.museInbox("c", museStop(museTurnOne, "Obsolete excerpt"), e.ago(40*time.Second), true)
			got := e.one(`SELECT group_concat(m.content) FROM turns t JOIN messages m ON m.turn_id=t.id
				WHERE t.client_request_id GLOB 'muse-stop-followup:original:*' AND m.role='assistant'`)
			if got != full || e.museAssistant("original") != "Initial excerpt" || e.turnsInRun("rc") != "2" {
				t.Fatal("the older Stop changed the correction", got, e.museAssistant("original"), e.turnsInRun("rc"))
			}
		})
	}
}

func TestAMixedMuseReplyStaysPrivateAcrossResultNotices(t *testing.T) {
	t.Parallel()
	const first = "fake private short reply"
	const full = "fake private complete response"
	for _, timing := range []string{"after_notice", "before_notice_turn", "existing_correction"} {
		t.Run(timing, func(t *testing.T) {
			e := setup(t)
			e.museSetup()
			e.museSent("original", "Original prompt", e.ago(time.Minute))
			e.say("assignment", "cc", "original", "user", "Original prompt", "web")
			e.say("supplement", "cc", "original", "user", "fake private supplement", "web")
			e.sql("UPDATE messages SET sent_via='supplement' WHERE id='supplement'")
			if !e.museInbox("c", museStop(museTurnOne, first), e.ago(50*time.Second), true) {
				t.Fatal("initial Stop was not accepted")
			}
			e.sql("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES('mixed','x','c','mixed-key','Original prompt','[]','original','answered',?)", db.IsoIn(-60))
			revise := func() {
				if !e.museInbox("c", museStop(museTurnOne, full), e.ago(40*time.Second), true) {
					t.Fatal("updated Stop was not accepted")
				}
			}
			prompter := museNoticePrompter{e: e, beforeFirstNotice: func(text string) {
				if !strings.Contains(text, "無法可靠歸屬回覆") || strings.Contains(text, "fake private") {
					t.Fatalf("initial notice revealed mixed input or reply: %q", text)
				}
				if timing == "before_notice_turn" {
					revise()
				}
			}}
			d := relay.Deps{Store: e.p.DB, Locks: relay.NewLocks(), Policy: museNoticePolicy{}, Prompter: prompter}
			d.Sweep(ctx)
			d.Sweep(ctx)
			if got := e.one("SELECT state FROM relay_requests WHERE id='mixed'"); got != "notified" {
				t.Fatalf("initial result notice was not delivered: %q", got)
			}

			wantCorrections := "0"
			if timing == "existing_correction" {
				e.sql(`INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,completed_at)
					VALUES ('legacy','cc','rc','external','completed','ok','muse-stop-followup:original:legacy',?,?)`, db.Now(), db.Now())
				e.say("legacy-reply", "cc", "legacy", "assistant", full, "hook")
				wantCorrections = "1"
			} else if timing == "after_notice" {
				revise()
			}
			d.Sweep(ctx)
			if got := e.one("SELECT COUNT(*) FROM turns WHERE client_request_id GLOB 'muse-stop-followup:original:*'"); got != wantCorrections {
				t.Errorf("correction turns = %s, want %s", got, wantCorrections)
			}
			if timing != "existing_correction" && e.museAssistant("original") != full {
				t.Error("the target conversation lost the revised reply")
			}
			notices := e.one(`SELECT COALESCE(group_concat(m.content), '') FROM turns t JOIN messages m ON m.turn_id=t.id
				WHERE t.client_request_id GLOB 'relay-result:mixed:*' AND m.role='user'`)
			if !strings.Contains(notices, "無法可靠歸屬回覆") || strings.Contains(notices, "fake private") {
				t.Fatalf("requester notices contain unexpected content: %q", notices)
			}
		})
	}
}

func TestAReusedMusePromptKeepsItsReplyOutOfTheOriginalRequest(t *testing.T) {
	t.Parallel()
	const privatePrompt = "Original prompt with an unrelated private question"
	const privateReply = "fake private reply"
	for _, evidence := range []string{"stop_text", "submit_event", "both"} {
		t.Run(evidence, func(t *testing.T) {
			e := setup(t)
			e.museSetup()
			base := time.Now().UTC()
			at := func(seconds int) string { return base.Add(time.Duration(seconds) * time.Second).Format(millisLayout) }
			e.museSent("original", "Original prompt", at(-60))
			e.museInbox("c", museStop(museTurnOne, "Original reply"), at(0), true)
			e.sql("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES('request','x','c','req-key','Original prompt','[]','original','answered',?)", at(-60))
			prompter := museNoticePrompter{e: e, beforeFirstNotice: func(text string) {
				if !strings.Contains(text, "Original reply") {
					t.Fatalf("first notice = %q", text)
				}
			}}
			d := relay.Deps{Store: e.p.DB, Locks: relay.NewLocks(), Policy: museNoticePolicy{}, Prompter: prompter}
			d.Sweep(ctx)
			d.Sweep(ctx)
			if got := e.one("SELECT state FROM relay_requests WHERE id='request'"); got != "notified" {
				t.Fatalf("initial result notice state = %q", got)
			}

			var second string
			if evidence != "stop_text" {
				e.museInbox("c", museSubmit(museTurnOne, privatePrompt), at(60), true)
				second = e.inFlightIn("rc")
				if second == "" || e.users(second) != privatePrompt {
					t.Fatal("a new submit must open its own turn")
				}
			}
			stop := museStop(museTurnOne, privateReply)
			if evidence != "submit_event" {
				stop[muse.CarriedUserText] = privatePrompt
			}
			e.museInbox("c", stop, at(120), true)
			d.Sweep(ctx)

			notices := e.one(`SELECT group_concat(m.content) FROM turns t JOIN messages m ON m.turn_id=t.id
				WHERE t.client_request_id GLOB 'relay-result:request:*' AND m.role='user'`)
			if strings.Contains(notices, privateReply) {
				t.Error("the requester received the private reply")
			}
			if got := e.one("SELECT COUNT(*) FROM turns WHERE client_request_id GLOB 'muse-stop-followup:original:*'"); got != "0" {
				t.Errorf("correction turns = %s, want 0", got)
			}
			if second == "" {
				second = e.museTurnByUser(privatePrompt)
			}
			if second == "" || e.status(second) != "completed" || e.museAssistant(second) != privateReply {
				t.Error("the private reply must be kept in its own completed turn")
			}
			if e.museAssistant("original") != "Original reply" {
				t.Error("the original reply changed")
			}
		})
	}
}

func (e env) museTurnByUser(prompt string) string {
	return e.one("SELECT t.id FROM turns t JOIN messages m ON m.turn_id=t.id AND m.role='user' WHERE m.content=? ORDER BY t.created_at DESC LIMIT 1", prompt)
}

func TestAMuseQuotaRefusalStopFailureRecordsOneHit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.museSetup()
	const line = "API error 429 [request_id=abc]: Subscription quota exhausted. Your usage window resets at 2026-12-14T00:00:00Z. (rate_limit_error)"
	e.museEvent(museSubmit(museTurnOne, "go"), e.real(3*time.Second))
	e.museEvent(map[string]any{"hook_event_name": "StopFailure", "session_id": museSessionID, "turn_id": museTurnOne, "error": "rate_limit", "error_details": line}, e.real(0))
	if !strings.Contains(strings.Join(e.log.all(), "\n"), "muse_limit c "+line) {
		t.Fatal(e.log.all())
	}
}
