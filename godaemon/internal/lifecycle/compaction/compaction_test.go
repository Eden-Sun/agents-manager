package compaction

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

type host struct {
	warm   *time.Time
	events []string
}

func (h *host) LocalTranscriptAllowed(context.Context, db.Bot, string) bool { return false }
func (h *host) LastWarmCompactAt(context.Context, string) (*time.Time, error) {
	return h.warm, nil
}
func (h *host) EmitMessageAdded(context.Context, string, db.Message) {
	h.events = append(h.events, "message")
}
func (h *host) EmitTurn(context.Context, string)      { h.events = append(h.events, "turn") }
func (h *host) ScheduleFlushQueued(string)            { h.events = append(h.events, "flush") }
func (h *host) EmitBotStatus(context.Context, string) { h.events = append(h.events, "status") }

type env struct {
	Recorder
	t    *testing.T
	raw  *sql.DB
	host *host
}

func setup(t *testing.T, turns string) env {
	t.Helper()
	store, path := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');
`+turns)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	h := &host{}
	clock := portstest.NewFakeClock(time.Now().UnixMilli())
	return env{Recorder: Recorder{DB: store, Clock: clock, Files: localfs.New(), Host: h}, t: t, raw: raw, host: h}
}

func turn(origin, prompt string) string {
	return "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, prompt_text) VALUES ('t','c','r','" + origin + "','in_flight','ok','t'," + prompt + ");"
}

func (e env) record(payload string) {
	e.t.Helper()
	v, err := serdejson.DecodeAny(payload)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.Record(ctx, db.Bot{ID: "b", Name: "b"}, db.Run{ID: "r", BotID: "b"}, v, nil); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) state() (status string, notes []string) {
	e.t.Helper()
	_ = e.raw.QueryRow("SELECT status FROM turns WHERE id='t'").Scan(&status)
	rows, err := e.raw.Query("SELECT content FROM messages WHERE role='system' ORDER BY rowid")
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		notes = append(notes, s)
	}
	return status, notes
}

func (e env) want(status string, notes []string, events ...string) {
	e.t.Helper()
	gotStatus, gotNotes := e.state()
	if gotStatus != status || !slices.Equal(gotNotes, notes) || !slices.Equal(e.host.events, events) {
		e.t.Fatalf("status %q notes %q events %q", gotStatus, gotNotes, e.host.events)
	}
}

const auto = `{"agm_compact":{"trigger":"auto","pre_tokens":286047,"post_tokens":11362}}`
const autoNote = "Claude 自動壓縮（context 快滿） · 已壓縮 28.6 萬 → 1.1 萬"

func TestAnEmptyExternalTurnIsClosedWithTheNoteAndAReplayAddsNothing(t *testing.T) {
	e := setup(t, turn("external", "NULL"))
	e.record(auto)
	e.want("completed", []string{autoNote}, "message", "turn", "flush", "status")
	e.host.events = nil
	e.record(auto)
	e.want("completed", []string{autoNote}, "status")
}

func TestARealPromptTurnStaysOpen(t *testing.T) {
	e := setup(t, turn("web", "'fix the bug'"))
	e.record(auto)
	e.want("in_flight", []string{autoNote}, "message", "status")
}

func TestACompactCommandTurnIsClosedAndCalledManual(t *testing.T) {
	e := setup(t, turn("web", "'/compact keep the plan'"))
	e.record(`{}`)
	e.want("completed", []string{"手動 /compact。"}, "message", "turn", "flush", "status")
}

func TestAWarmCompactAlreadyHasItsNoteButTheTurnStillCloses(t *testing.T) {
	e := setup(t, turn("external", "NULL"))
	at := e.Clock.Now().Add(-warmCompactWindow)
	e.host.warm = &at
	e.record(`{}`)
	e.want("completed", nil, "turn", "flush", "status")
	if _, ok, err := e.CodexScreenNote(ctx, "b", "c", "3s", 0); err != nil || ok {
		t.Fatal(ok, err)
	}
}

func TestTheCodexScreenNoteIsWrittenOncePerWindow(t *testing.T) {
	e := setup(t, "")
	for duration, want := range map[string]string{"": "Codex 已壓縮對話。", "3s": "Codex 已壓縮 · 3s"} {
		if got, ok, err := e.CodexScreenNote(ctx, "b", "c", duration, 0); err != nil || !ok || got != want {
			t.Fatal(got, ok, err)
		}
	}
	if _, err := e.raw.Exec("INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES ('m','c','system','Codex 已壓縮 · 3s','system',?)", db.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := e.CodexScreenNote(ctx, "b", "c", "3s", 0); err != nil || ok {
		t.Fatal(ok, err)
	}
}
