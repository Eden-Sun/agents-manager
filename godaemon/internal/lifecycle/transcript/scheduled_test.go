package transcript

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestSyncTurnsTheEchoOfAScheduledPromptIntoANoteOnce(t *testing.T) {
	f := newGrokFixture(t, nil)
	f.turn(t, "typed", "completed", "check the build", "web")
	f.turn(t, "woken", "completed", "check the build", "hook")
	at := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		if _, err := q.ExecContext(context.Background(), "UPDATE turns SET origin = 'external' WHERE id = 'woken'"); err != nil {
			return err
		}
		_, err := q.ExecContext(context.Background(), "UPDATE messages SET created_at = ?", at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	body := cjson(map[string]any{
		"type": "user", "uuid": "w1", "promptId": "p", "isMeta": true, "turnOrigin": "scheduled", "timestamp": at,
		"message": map[string]any{"role": "user", "content": "check the build"},
	})
	for range 2 {
		if err := f.env.markScheduled(context.Background(), BotRow{ID: f.botID}, body); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.text(t, "SELECT group_concat(turn_id || ':' || role, ',') FROM (SELECT turn_id, role FROM messages ORDER BY rowid)"); got != "typed:user,woken:system" {
		t.Fatal(got)
	}
	if len(f.sink.msgs) != 1 {
		t.Fatal(f.sink.msgs)
	}
}
