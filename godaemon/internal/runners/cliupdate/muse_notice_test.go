package cliupdate

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestAMuseRunIsNoticedOnlyWhenItsRunningVersionIsOlderThanTheInstalled(t *testing.T) {
	e := newCliEnv(t)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot-mu','p1','mu','muse','tok',?)", db.Now())
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at, pane_id) VALUES ('run-mu','bot-mu','running','idle',?,'pane-mu')", db.Now())
	fence := e.fence(t, "local")
	running := ""
	e.svc.d.MuseVersion = func(context.Context, db.Run) (*string, error) {
		if running == "" {
			return nil, nil
		}
		return &running, nil
	}
	for _, c := range []struct {
		name, running, after, want string
		count                      int
	}{
		{"unknown running version", "", "1.4.29", "", 0},
		{"same version", "1.4.28", "1.4.28", "", 0},
		{"installed is older", "1.4.28", "1.4.27", "", 0},
		{"installed is newer", "1.4.28", "1.4.29", "muse 有新版 1.4.29（這個 run 跑的是 1.4.28），已安裝，重啟套用", 1},
	} {
		running = c.running
		count, _, err := e.svc.markMuseInstalled(context.Background(), "local", c.after, fence)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if count != c.count {
			t.Fatalf("%s: marked %d runs, want %d", c.name, count, c.count)
		}
		got := e.noticeOf(t, "run-mu")
		if c.want == "" {
			if got != nil {
				t.Fatalf("%s: wrote notice %q", c.name, *got)
			}
			continue
		}
		if got == nil || *got != c.want {
			t.Fatalf("%s: notice = %v, want %q", c.name, got, c.want)
		}
	}
}
