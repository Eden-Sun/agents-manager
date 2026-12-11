package turnerror

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const captureSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','hooky','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r1','b1','running','idle','w1:p1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','b1','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t1','c1','r1','web','in_flight','ok','2026-01-01T00:00:00Z');
`

type captureHost struct {
	screen  string
	added   []db.Message
	changed []ports.TurnID
	cleared []ports.TurnID
	status  int
}

func (h *captureHost) ReadRunPaneRecentUnwrapped(context.Context, db.Run, string, int) (string, bool, error) {
	return h.screen, true, nil
}
func (h *captureHost) TurnEchoTexts(context.Context, ports.TurnID) ([]string, error) { return nil, nil }
func (h *captureHost) CodexPartialReply(string, []string) (string, bool)             { return "", false }
func (h *captureHost) MarkClaudeLimitHit(context.Context, db.Bot, string) error      { return nil }
func (h *captureHost) MarkAgyLimitHit(context.Context, db.Bot, string) error         { return nil }
func (h *captureHost) ClearAgyBusyForFailedTurn(_ context.Context, t ports.TurnID) error {
	h.cleared = append(h.cleared, t)
	return nil
}
func (h *captureHost) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	h.added = append(h.added, m)
}
func (h *captureHost) TurnChanged(_ context.Context, t ports.TurnID) error {
	h.changed = append(h.changed, t)
	return nil
}
func (h *captureHost) EmitBotStatus(context.Context, ports.BotID) { h.status++ }

func TestCaptureRecordsTheScreenErrorFailsTheTurnAndIsIdempotent(t *testing.T) {
	store, path := testdb.ShadowStore(t, captureSeed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	h := &captureHost{screen: "⏺ working\n  ⎿  API Error: Connection lost mid-response. Please try again.\n"}
	ok, err := Capture(context.Background(), store, h, "b1", "r1")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	var te sql.NullString
	var status string
	if err := raw.QueryRow("SELECT turn_error, (SELECT status FROM turns WHERE id='t1') FROM runs WHERE id='r1'").Scan(&te, &status); err != nil {
		t.Fatal(err)
	}
	if !te.Valid || status != "failed" || len(h.added) != 1 || h.added[0].Role != "system" || len(h.changed) != 1 || len(h.cleared) != 1 || h.status != 1 {
		t.Fatal(te, status, h.added, h.changed, h.cleared, h.status)
	}
	again, err := Capture(context.Background(), store, h, "b1", "r1")
	if err != nil || again {
		t.Fatal("the same line is captured once", again, err)
	}
	if other, err := Capture(context.Background(), store, h, "b1", "r0"); err != nil || other {
		t.Fatal("another run's capture is ignored", other, err)
	}
}
