package relay

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestAScheduledWakeupEndsTheFollowupWindowLikeAUserBubbleDid(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	woken := f.own("completed", -1*time.Second, ptrS("wakeup reply"))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'system',?,'hook',?)",
		db.NewULID(), f.p.bc, woken, `{"type":"scheduled","text":"check the build"}`, at(-1*time.Second))
	if err := f.deps.followup(f.ctx, f.id, FollowCfg{WindowSec: 7200}); err != nil || len(f.list()) != 0 {
		t.Fatal(err, f.list())
	}
}
