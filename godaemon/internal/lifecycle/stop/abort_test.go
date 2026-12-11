package stop

import (
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"slices"
	"strings"
	"testing"
)

func claudeWith(t *testing.T, composer []string, prompt string) (*env, string) {
	e, turn := busy(t)
	e.h.screens["p1"] = &paneState{transcript: []string{"history"}, composer: slices.Clone(composer)}
	e.exec("UPDATE turns SET prompt_text=? WHERE id=?", prompt, turn)
	return e, turn
}

func (e *env) cleared() bool { return e.h.count("pane.send_keys:ctrl+c") > 0 }

func (e *env) edit(fn func(*paneState)) {
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	fn(e.h.screens["p1"])
}

func (e *env) composer() string {
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	return strings.Join(e.h.screens["p1"].composer, "\n")
}

func (e *env) onRace(point string, fn func()) {
	e.s.race = func(p, _ string) {
		if p == point {
			fn()
		}
	}
}

func tallDraft() []string {
	var out []string
	for n := 1; n <= 30; n++ {
		out = append(out, fmt.Sprintf("fixture restored row %d", n))
	}
	return out
}

func TestAbortAndInterruptClearARestoredPromptTallerThanTheDefaultTail(t *testing.T) {
	draft := tallDraft()
	for _, abort := range []bool{true, false} {
		e, _ := claudeWith(t, draft, strings.Join(draft, "\n"))
		var err error
		if abort {
			_, err = e.s.AbortTurns(bg, "b", nil)
		} else {
			err = e.interrupt()
		}
		if err != nil || !e.cleared() || e.composer() != "" {
			t.Fatal(abort, err)
		}
	}
}

func TestAForceAbortKeepsWhateverChangedBeforeTheClearKey(t *testing.T) {
	const prompt = "aborted prompt A"
	for name, c := range map[string]struct {
		point  string
		change func(*env)
	}{
		"a new draft during the settle window": {"abort_after_settle", func(e *env) { e.edit(func(p *paneState) { p.composer = []string{"user draft B"} }) }},
		"the composer changed after the read":  {"abort_before_clear_key", func(e *env) { e.edit(func(p *paneState) { p.composer = []string{"user draft B"} }) }},
		"the frame moved": {"abort_before_clear_key", func(e *env) {
			e.edit(func(p *paneState) { p.transcript = append(p.transcript, "composer moved one row") })
		}},
		"the run and pane were replaced": {"abort_after_settle", func(e *env) {
			e.exec("UPDATE runs SET state='exited' WHERE id='r'")
			e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r2','b','running','idle','p2','s','t')")
		}},
		"the native session changed": {"abort_before_clear_key", func(e *env) { e.exec("UPDATE runs SET native_session_id='B' WHERE id='r'") }},
	} {
		e, _ := claudeWith(t, []string{prompt}, prompt)
		e.onRace(c.point, func() { c.change(e) })
		if _, err := e.s.AbortTurns(bg, "b", nil); err != nil || e.cleared() {
			t.Fatal(name, err, e.cleared())
		}
	}
}

func TestAForceAbortLeavesAnEmptyComposerAlone(t *testing.T) {
	e, _ := claudeWith(t, nil, "aborted prompt A")
	if _, err := e.s.AbortTurns(bg, "b", nil); err != nil || e.cleared() {
		t.Fatal(err)
	}
}

func (e *env) unknownTurn(id string) {
	e.turn(id, "failed")
	e.exec("UPDATE turns SET delivery='unknown' WHERE id=?", id)
}

func (e *env) systemNotes() string {
	return e.str("SELECT group_concat(content, '|') FROM (SELECT content FROM messages WHERE role='system' ORDER BY rowid)")
}

func TestAForceAbortOfManyTurnsLeavesOneNoteWithTheCount(t *testing.T) {
	e, _ := busy(t)
	for n := range 4 {
		e.unknownTurn(fmt.Sprint("u", n))
	}
	out, err := e.s.AbortTurns(bg, "b", nil)
	if err != nil || len(out.Aborted) != 5 || e.systemNotes() != "回合已由使用者強制中止（共 5 筆）" {
		t.Fatal(out, err, e.systemNotes())
	}
}

func TestLeftoverUnknownTurnsGetOneNote(t *testing.T) {
	e := newEnv(t)
	for n := range 3 {
		e.unknownTurn(fmt.Sprint("u", n))
	}
	out, err := e.s.AbortTurns(bg, "b", nil)
	if err != nil || len(out.Aborted) != 3 {
		t.Fatal(out, err)
	}
	e.unknownTurn("u9")
	if _, err := e.s.AbortTurns(bg, "b", nil); err != nil || e.systemNotes() != "回合已由使用者強制中止（共 3 筆）|回合已由使用者強制中止" {
		t.Fatal(err, e.systemNotes())
	}
}

func TestATargetedAbortRefusesWhenTheTargetChanged(t *testing.T) {
	e, turn := busy(t)
	_, err := e.s.AbortTurns(bg, "b", &AbortTarget{RunID: "r", TurnID: "other"})
	if body := reason(t, err, ports.LcConflict); body["reason"] != "abort_target_changed" || e.escs() != 0 {
		t.Fatal(body)
	}
	e.unknownTurn("u")
	out, err := e.s.AbortTurns(bg, "b", &AbortTarget{RunID: "r", TurnID: turn})
	if err != nil || len(out.Aborted) != 1 || e.delivery("u") != "unknown" || e.notes(turn) != "回合已由使用者強制中止" {
		t.Fatal(out, err)
	}
}

func (e *env) abortRows() string {
	return e.str("SELECT group_concat(r, ';') FROM (SELECT id||' '||status||' '||delivery AS r FROM turns UNION ALL SELECT 'message '||id||' '||content FROM messages ORDER BY 1)")
}

func TestUnlockingFromTheNoticeOnlyTouchesTheDiagnosedTurn(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.turn("first", "completed")
	second := e.turn("second", "in_flight")
	e.unknownTurn("other")
	before := e.abortRows()
	for _, target := range []AbortTarget{{RunID: "r", TurnID: "first"}, {RunID: "another-run", TurnID: ports.TurnID(second)}} {
		_, err := e.s.AbortTurns(bg, "b", &target)
		if body := reason(t, err, ports.LcConflict); body["reason"] != "abort_target_changed" {
			t.Fatal(body)
		}
	}
	if e.abortRows() != before || e.h.total() != 0 {
		t.Fatalf("a refused abort writes nothing and sends nothing: %d", e.h.total())
	}
	if _, err := e.s.AbortTurns(bg, "b", &AbortTarget{RunID: "r", TurnID: ports.TurnID(second)}); err != nil {
		t.Fatal(err)
	}
	if e.status(second) != "failed" || e.delivery("other") != "unknown" {
		t.Fatal(e.status(second), e.delivery("other"))
	}
	sent := false
	e.h.mu.Lock()
	for _, c := range e.h.calls {
		sent = sent || strings.Contains(c, "send_keys")
	}
	e.h.mu.Unlock()
	if !sent {
		t.Fatal("the targeted abort sends keys")
	}
	if _, err := e.s.AbortTurns(bg, "b", nil); err != nil || e.delivery("other") != "failed" {
		t.Fatal(err, e.delivery("other"))
	}
}
