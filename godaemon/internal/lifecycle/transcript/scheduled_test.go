package transcript

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (f grokFixture) submitted(t *testing.T, turn, promptID, text string) {
	t.Helper()
	f.submittedAs(t, "completed", turn, promptID, text)
}

func (f grokFixture) submittedAs(t *testing.T, status, turn, promptID, text string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"payload": map[string]any{"prompt_id": promptID, "prompt": text}})
	if err != nil {
		t.Fatal(err)
	}
	f.turn(t, turn, status, text, "hook")
	f.exec(t, "INSERT INTO hook_events (id, bot_id, provider, source, body_json, received_at) VALUES (?,?,'claude','http',?,?)", "ev-"+turn, f.botID, string(body), db.Now())
	f.exec(t, "UPDATE turns SET origin = 'external', claude_submit_event_id = ? WHERE id = ?", "ev-"+turn, turn)
}

func wakeRow(promptID, text string) string {
	return cjson(map[string]any{
		"type": "user", "uuid": "u-" + promptID, "promptId": promptID, "isMeta": true, "turnOrigin": "scheduled",
		"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"message":   map[string]any{"role": "user", "content": text},
	})
}

func (f grokFixture) labelled(t *testing.T, body string) string {
	t.Helper()
	for range 2 {
		if err := f.env.markScheduled(context.Background(), BotRow{ID: f.botID}, body); err != nil {
			t.Fatal(err)
		}
	}
	return f.text(t, "SELECT group_concat(turn_id || ':' || role, ',') FROM (SELECT turn_id, role FROM messages ORDER BY rowid)")
}

func TestOnlyTheEchoOfTheScheduledSubmitBecomesANote(t *testing.T) {
	for name, typed := range map[string]string{
		"shorter": "check", "identical": "check the build", "longer": "check the builds", "around": "please check the build",
	} {
		for _, order := range []string{"typed before the wake", "typed after the wake"} {
			f := newGrokFixture(t, nil)
			want := "typed:user,woken:system"
			if order == "typed before the wake" {
				f.submitted(t, "typed", "p-typed", typed)
				f.submitted(t, "woken", "p-wake", "check the build")
			} else {
				f.submitted(t, "woken", "p-wake", "check the build")
				f.submitted(t, "typed", "p-typed", typed)
				want = "woken:system,typed:user"
			}
			if got := f.labelled(t, wakeRow("p-wake", "check the build")); got != want {
				t.Fatal(name, order, got)
			}
			if len(f.sink.msgs) != 1 || f.text(t, "SELECT content FROM messages WHERE turn_id = 'typed'") != typed {
				t.Fatal(name, order, f.sink.msgs)
			}
		}
	}
}

func TestAWakeupRepeatingEveryMinuteLabelsEachOneAndNothingElse(t *testing.T) {
	f := newGrokFixture(t, nil)
	var body []string
	for _, id := range []string{"p1", "p2", "p3"} {
		f.submitted(t, "wake-"+id, id, "check the build")
		f.submitted(t, "typed-"+id, "typed-"+id, "check the build")
		body = append(body, wakeRow(id, "check the build"))
	}
	want := "wake-p1:system,typed-p1:user,wake-p2:system,typed-p2:user,wake-p3:system,typed-p3:user"
	if got := f.labelled(t, strings.Join(body, "\n")); got != want {
		t.Fatal(got)
	}
}

func TestWithoutTheHookEventOrItsIdNothingIsRewritten(t *testing.T) {
	f := newGrokFixture(t, nil)
	f.turn(t, "nohook", "completed", "check the build", "hook")
	f.exec(t, "UPDATE turns SET origin = 'external'")
	f.submitted(t, "pruned", "p-wake", "check the build")
	f.exec(t, "DELETE FROM hook_events")
	f.submitted(t, "noid", "", "check the build")
	f.submitted(t, "pane", "p-other", "check the build")
	f.exec(t, "UPDATE messages SET content = 'what I typed' WHERE turn_id = 'pane'")
	body := wakeRow("p-wake", "check the build") + "\n" + wakeRow("", "check the build") + "\n" + wakeRow("p-other", "check the build")
	if got := f.labelled(t, body); got != "nohook:user,pruned:user,noid:user,pane:user" {
		t.Fatal(got)
	}
}

func TestALostStopStillRecoversTheWakeupsReplyOntoItsTurn(t *testing.T) {
	f := newGrokFixture(t, nil)
	f.submitted(t, "typed", "p-typed", "check the build")
	f.submittedAs(t, "in_flight", "woken", "p-wake", "check the build")
	body := cLog(cAssistant("unrelated", "end_turn", false), wakeRow("p-wake", "check the build"), cAssistant("green", "end_turn", false))
	f.labelled(t, body)
	run, bot, ok, err := f.env.loadRun(context.Background(), f.runID)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	for range 2 {
		if _, err := f.env.syncExchanges(context.Background(), bot, run, "local", "sid", ParseClaudeExchanges(body), false); err != nil {
			t.Fatal(err)
		}
	}
	got := f.text(t, "SELECT status || ':' || (SELECT group_concat(content, '|') FROM messages WHERE turn_id = t.id AND role = 'assistant') FROM turns t WHERE id = 'woken'")
	if got != "completed:green" || f.count(t, "SELECT COUNT(*) FROM turns") != 2 || f.count(t, "SELECT COUNT(*) FROM messages WHERE turn_id = 'typed' AND role = 'assistant'") != 0 {
		t.Fatal(got)
	}
}
