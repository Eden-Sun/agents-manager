package health

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestAnExplicitlyStoppedAutostartBotIsNotAnOutageButAnExitedOneIs(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	seedBot(t, s, "b", "b", 1)
	now := db.Now()
	execSQL(t, s, "INSERT INTO runs (id, bot_id, state, started_at, ended_at) VALUES ('r','b','stopped',?,?)", now, now)
	stopped := func() bool {
		for _, o := range Observe(ctx, s, observeSources(time.Now()), testThresholds()).Seen {
			if o.Kind == KindBotStopped && o.Resource == "b" {
				return true
			}
		}
		return false
	}
	if stopped() {
		t.Fatal("a run the user stopped is not an outage")
	}
	execSQL(t, s, "UPDATE runs SET state='exited' WHERE id='r'")
	if !stopped() {
		t.Fatal("an autostart bot whose last run exited is an outage")
	}
}
