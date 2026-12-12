package main

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const l14Banner = "You've hit your 5-hour limit · resets 5pm (UTC)"

func TestAQueuedPromptGetsTheOriginalClaudeHitAfterItsFirstStampFailed(t *testing.T) {
	w := l12Core(t, `INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('q','c','r','web','queued','pending','t');`)
	defer l12Stop(t, w)
	l12DDL(t, w.core, "CREATE TRIGGER miss_stamp BEFORE UPDATE OF quota_hold ON turns BEGIN SELECT RAISE(ABORT,'stamp refused'); END")
	bot := db.Bot{ID: "b", Kind: "claude"}
	m := w.lcErr.marks
	if err := m.MarkClaudeLimitHit(t.Context(), bot, l14Banner); err == nil {
		t.Fatal("stamp failure disappeared")
	}
	q, ok := w.run.quotaStore.Get("claude")
	if !ok || q.LimitHit == nil || q.LimitHit.Message != l14Banner || q.LimitHit.At == "" {
		t.Fatalf("quota was not stored before the stamp: %+v", q)
	}
	l12Want(t, "failed stamp", l12Rows(t, w.core, "SELECT id FROM turns WHERE quota_hold IS NOT NULL"))
	if hit := m.OwedLimitHit(t.Context(), bot, nil); hit == nil || hit.At != q.LimitHit.At {
		t.Fatalf("outstanding hit = %+v", hit)
	}
	l12DDL(t, w.core, "DROP TRIGGER miss_stamp")
	if hit, err := w.lcErr.hits.TryLimitHitForBot(t.Context(), bot); err != nil || hit == nil || hit.At != q.LimitHit.At {
		t.Fatalf("quota after repair = %+v, %v", hit, err)
	}
	const stamp = "SELECT json_extract(quota_hold,'$.at') || ' ' || json_extract(quota_hold,'$.message') FROM turns WHERE id='q'"
	l12Want(t, "repaired stamp", l12Rows(t, w.core, stamp), q.LimitHit.At+" "+l14Banner)
	l12Want(t, "stamp ownership", l12Rows(t, w.core, "SELECT json_extract(quota_hold,'$.boot') FROM turns WHERE id='q' AND json_type(quota_hold,'$.identity')='null'"), w.state.BootID())
	l12Exec(t, w.core, "UPDATE turns SET quota_hold=NULL WHERE id='q'")
	if hit := m.OwedLimitHit(t.Context(), bot, nil); hit != nil {
		t.Fatalf("paid twice: %+v", hit)
	}
	l12Want(t, "no second stamp", l12Rows(t, w.core, "SELECT id FROM turns WHERE quota_hold IS NOT NULL"))
}

type l14Config struct {
	ports.LocalFS
	data []byte
}

func (f *l14Config) ReadFile(context.Context, string, int64) ([]byte, error) { return f.data, nil }

type l14Tasks struct {
	ports.BgTasks
	sends atomic.Int32
}

func (b *l14Tasks) Go(ctx context.Context, name string, fn func(context.Context)) {
	if name == "auto-low-priority" {
		b.sends.Add(1)
	}
	b.BgTasks.Go(ctx, name, fn)
}

func TestOnlyAFreshEnabledClaudeFiveHourHitSendsLowPriorityOnce(t *testing.T) {
	for _, tc := range []struct {
		name, value, line string
		want              int32
	}{
		{"enabled", "true", l14Banner, 1}, {"disabled", "false", l14Banner, 0}, {"unreadable", "true", l14Banner, 0}, {"weekly", "true", "You've hit your weekly limit · resets 5pm (UTC)", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := l12Core(t, "")
			defer l12Stop(t, w)
			w.clock.hurry()
			lowpriority.MarkStopped("b")
			t.Cleanup(func() { lowpriority.MarkStopped("b") })
			path := filepath.Join(t.TempDir(), "config.toml")
			f := &l14Config{LocalFS: w.rt.LocalFS, data: []byte("[[projects]]\nid='p'\npath='/p'\nlabel='p'\n[[projects.bots]]\nid='b'\nname='l3'\nkind='claude'\nauto_low_priority=" + tc.value + "\n")}
			if err := os.WriteFile(path, f.data, 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.OpenShadowStore(t.Context(), path, f)
			if err != nil {
				t.Fatal(err)
			}
			w.core.hosts.cfg = cfg
			if tc.name == "unreadable" {
				f.data[0] = '!'
				if _, err := cfg.Get(); err == nil {
					t.Fatal("expected the config read to fail")
				}
			}
			tasks := &l14Tasks{BgTasks: w.rt.BgTasks}
			w.rt.BgTasks = tasks
			role := "executor"
			bot := db.Bot{ID: "b", Kind: "claude", Role: &role}
			for range 2 {
				if err := w.lcErr.marks.MarkClaudeLimitHit(t.Context(), bot, tc.line); err != nil {
					t.Fatal(err)
				}
			}
			if got := tasks.sends.Load(); got != tc.want {
				t.Fatalf("scheduled sends = %d, want %d", got, tc.want)
			}
			if left := w.state.Background.WaitFor(10 * time.Second); len(left) != 0 {
				t.Fatalf("unfinished: %v", left)
			}
			if tc.want == 1 {
				l12Want(t, "commands", w.pane.got(), "/low-priority")
				l12Want(t, "keys", w.pane.keyed, "enter")
			} else {
				l12Want(t, "text", w.pane.typed)
				l12Want(t, "keys", w.pane.keyed)
			}
		})
	}
}
