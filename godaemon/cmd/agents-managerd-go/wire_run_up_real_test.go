//go:build linux

package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func crashedWithAWaitingMessage(t *testing.T) *phoneEnv {
	t.Helper()
	e := phoneCore(t, phoneHome(t), nil)
	log := filepath.Join(e.home, "session.jsonl")
	if err := os.WriteFile(log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.h.mu.Lock()
	e.h.log = log
	e.h.at = func(event string) {
		if event == "agent launched" {
			apibotExec(t, e.c, "UPDATE runs SET transcript_path='"+log+"' WHERE state='starting'")
		}
	}
	delete(e.h.agents, "w72-pane")
	e.h.mu.Unlock()
	conv := apibotScalar(t, e.c, "SELECT id FROM conversations WHERE bot_id='w72-b'")
	apibotExec(t, e.c, "UPDATE runs SET state='exited', ended_at='2026-12-12T01:00:00.000Z', native_session_id=NULL")
	apibotExec(t, e.c, "INSERT INTO turns(id,conversation_id,origin,status,delivery,prompt_text,awaits_start,created_at) VALUES('m2',?,'web','queued','pending','the waiting one',1,'2026-12-12T00:30:00.000Z')", conv)
	apibotExec(t, e.c, "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('m2-m',?,'m2','user','the waiting one','web','2026-12-12T00:30:00.000Z')", conv)
	return e
}

func (e *phoneEnv) sentLines() []string {
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	return slices.Clone(e.h.typed)
}

func (e *phoneEnv) waitSent(text string) {
	e.t.Helper()
	e.wait(text, func() bool { return slices.Contains(e.sentLines(), text) })
}

func TestAManualStartAfterACrashSendsTheWaitingMessageBeforeAPlainOne(t *testing.T) {
	e := crashedWithAWaitingMessage(t)
	if w := e.send(http.MethodPost, "/api/bots/w72-b/start", `{}`); w.Code/100 != 2 {
		t.Fatal(w.Code, w.Body)
	}
	if up := apibotScalar(t, e.c, "SELECT up_at IS NOT NULL FROM runs WHERE state='running'"); up != "1" {
		t.Fatal("up_at was not recorded", e.runs())
	}
	w := e.send(http.MethodPost, "/api/bots/w72-b/prompt", `{"text":"the plain one"}`)
	if out := e.json(w); out["delivery"] != "queued" && (w.Code != http.StatusConflict || out["turn_id"] != "m2") {
		t.Fatal(w.Code, w.Body)
	}
	e.waitSent("the waiting one")
	if typed := e.sentLines(); slices.Contains(typed, "the plain one") {
		t.Fatalf("typed %q", typed)
	}
}

func TestARunReconcileFindsStillBootingGetsTheWaitingMessageOnlyOnceItsPaneIsIdle(t *testing.T) {
	e := crashedWithAWaitingMessage(t)
	agent := ports.HerdrAgentInfo{Name: "w72-agent", Kind: "claude", PaneID: "w72-pane", Status: "unknown"}
	report := func(status string) {
		e.h.mu.Lock()
		defer e.h.mu.Unlock()
		agent.Status = status
		e.h.agents["w72-pane"] = agent
	}
	report("unknown")
	apibotExec(t, e.c, "INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,herdr_session,native_session_id,transcript_path,started_at) SELECT 'booting',bot_id,'starting','unknown',pane_id,agent_name,herdr_session,?,?,'2026-12-12T02:00:00.000Z' FROM runs WHERE id='w72-run'", phoneSession, filepath.Join(e.home, "session.jsonl"))
	if err := e.c.reconcileRunner().ReconcileHost(t.Context(), "local"); err != nil {
		t.Fatal(err)
	}
	if got := apibotScalar(t, e.c, "SELECT state||' '||agent_status FROM runs WHERE id='booting'"); got != "running unknown" {
		t.Fatal(got)
	}
	time.Sleep(time.Second)
	if typed := e.sentLines(); len(typed) != 0 || e.count("SELECT COUNT(*) FROM turns WHERE id='m2' AND status='queued'") != 1 {
		t.Fatalf("typed %q while the agent was booting", typed)
	}
	report("idle")
	e.waitSent("the waiting one")
}

func TestADueScheduleDoesNotStartAFailingBotOnEveryTick(t *testing.T) {
	for name, behind := range map[string]bool{"behind a waiting message": true, "with its own turn waiting": false} {
		t.Run(name, func(t *testing.T) {
			e := crashedWithAWaitingMessage(t)
			if !behind {
				apibotExec(t, e.c, "DELETE FROM messages; DELETE FROM turns")
			}
			now := db.Now()
			apibotExec(t, e.c, `INSERT INTO schedules (id,project_id,bot_id,name,prompt,mode,tz,spec_json,enabled,generation,notify,created_at,updated_at)
				SELECT 'ss',project_id,id,'s','the scheduled one','daily','UTC','{"mode":"daily","time":"09:00"}',1,1,'none',?,? FROM bots WHERE id='w72-b'`, now, now)
			apibotExec(t, e.c, `INSERT INTO schedule_occurrences (id,schedule_id,source,scheduled_for,generation,bot_id,prompt,status,attempt_no,created_at,updated_at)
				VALUES ('so','ss','scheduled',?,1,'w72-b','the scheduled one','pending',1,?,?)`, now, now, now)
			e.h.mu.Lock()
			e.h.fail = func(phoneStart) error { return errors.New("no login") }
			e.h.mu.Unlock()
			starts := func() int {
				e.h.mu.Lock()
				defer e.h.mu.Unlock()
				return len(e.h.starts)
			}
			ticks := func() {
				t.Helper()
				for range 4 {
					if err := e.c.schedules.live.runner.Tick(t.Context()); err != nil {
						t.Fatal(err)
					}
					e.wait("the start to end", func() bool { return !e.c.lcRun.start.InProgress("w72-b") })
				}
			}
			byHand := func() int { return e.send(http.MethodPost, "/api/bots/w72-b/start", `{}`).Code / 100 }
			ticks()
			first := starts()
			if first == 0 || e.count("SELECT COUNT(*) FROM turns WHERE status='queued' AND awaits_start=1 AND start_error IS NOT NULL") != 1 {
				t.Fatal("the schedule must have tried once", first, e.runs())
			}
			ticks()
			if starts() != first {
				t.Fatal("tried again on the next ticks", first, starts())
			}
			if byHand() == 2 || starts() != 2*first {
				t.Fatal("a start by hand is tried at once and fails", first, starts())
			}
			ticks()
			if starts() != 3*first {
				t.Fatal("a start by hand lifts the pause for one more try", first, starts())
			}
			e.h.mu.Lock()
			e.h.fail = nil
			e.h.mu.Unlock()
			apibotExec(t, e.c, "UPDATE runs SET native_session_id=NULL")
			if byHand() != 2 {
				t.Fatal(e.runs())
			}
			if behind {
				e.waitSent("the waiting one")
			} else {
				e.waitSent("the scheduled one")
			}
		})
	}
}
