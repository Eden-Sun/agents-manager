//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/promote"
)

type rollbackBoundary struct {
	*pr1LiveDeps
	at     string
	id     string
	intent promote.Intent
	stops  int
}

func (d *rollbackBoundary) interrupt(point string) {
	if d.at == point {
		panic(point)
	}
}

func (d *rollbackBoundary) StartResume(ctx context.Context, id string) (string, error) {
	d.id = id
	_, err := d.c.conn.ExecContext(ctx, "INSERT INTO runs(id,bot_id,state,started_at) VALUES('interrupted-run',?,'running',datetime('now'))", id)
	if err != nil {
		panic(err)
	}
	return "", errors.New("start interrupted")
}

func (d *rollbackBoundary) SavePromote(ctx context.Context, in promote.Intent, step string, p map[string]any) error {
	if err := d.Deps.SavePromote(ctx, in, step, p); err != nil {
		return err
	}
	if step == "preserve" {
		d.intent = in
		d.interrupt("preserve")
	}
	return nil
}

func (d *rollbackBoundary) StopBotLocked(ctx context.Context, g ports.BotLockGuard) error {
	if g.BotID() == "pr1child" {
		return d.pr1LiveDeps.StopBotLocked(ctx, g)
	}
	if !g.Held() || g.BotID() != d.id {
		return errors.New("wrong lock")
	}
	if _, err := d.c.conn.ExecContext(ctx, "UPDATE runs SET state='stopped',ended_at=datetime('now') WHERE bot_id=? AND state='running'", d.id); err != nil {
		return err
	}
	d.stops++
	d.interrupt("stopped")
	return nil
}

func (d *rollbackBoundary) DeleteBotFromConfig(ctx context.Context, id string) error {
	if d.at == "config" {
		if err := d.c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
			for i := range cfg.Projects {
				p := &cfg.Projects[i]
				for j, b := range p.Bots {
					if b.ID != nil && *b.ID == id {
						replacement := "01H00000000000000000000001"
						p.Bots[j].ID = &replacement
						return nil
					}
				}
			}
			return errors.New("target missing")
		}); err != nil {
			return err
		}
		d.interrupt("config")
	}
	if err := d.Deps.DeleteBotFromConfig(ctx, id); err != nil {
		return err
	}
	d.interrupt("projected")
	return nil
}

func (d *rollbackBoundary) NotifyPreserved(ctx context.Context, in promote.Intent, paths []string) error {
	d.interrupt("files")
	if err := d.Deps.NotifyPreserved(ctx, in, paths); err != nil {
		return err
	}
	d.interrupt("notified")
	return nil
}

func (d *rollbackBoundary) AbandonIntent(ctx context.Context, in promote.Intent, why string) error {
	if err := d.Deps.AbandonIntent(ctx, in, why); err != nil {
		return err
	}
	d.interrupt("abandoned")
	return nil
}

func TestPromoteRollbackResumesAtEveryBoundary(t *testing.T) {
	for _, point := range []string{"preserve", "stopped", "config", "projected", "side", "files", "notified", "abandoned"} {
		t.Run(point, func(t *testing.T) {
			var repo, cfg, data string
			c := shadowCore(t, pr1Options(t, &repo, &cfg, &data))
			raw, err := os.ReadFile(filepath.Join(data, "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(c.shadowRoot, "config.toml"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			src, body := pr1Seed(t, c, repo, cfg)
			sideFile := "nested/other.jsonl"
			pr5WriteTranscript(t, filepath.Join(strings.TrimSuffix(src, ".jsonl"), sideFile), "side")
			c.hosts.sessions.DefaultConnected.Store(true)
			svc := c.hostSvc.promoter
			live := &pr1LiveDeps{Deps: svc.D, c: c, src: src}
			d := &rollbackBoundary{pr1LiveDeps: live, at: point}
			svc.D = d
			dest := filepath.Join(cfg, "projects", promote.CwdKey(repo), pr1SID+".jsonl")
			side := strings.TrimSuffix(dest, ".jsonl")
			gate := svc.Allow
			svc.Allow = func(path string) error {
				if path == dest && d.intent.ID != "" {
					d.interrupt("side")
				}
				return gate(path)
			}
			ctx := context.Background()
			func() {
				defer func() {
					if got := recover(); got != point {
						t.Fatalf("expected cut at %s, got %v", point, got)
					}
				}()
				_, err := svc.Promote(ctx, "pr1child", promote.Request{})
				t.Fatalf("did not reach %s: %v", point, err)
			}()
			d.at = ""
			svc.Allow = gate
			if d.intent.ID == "" || d.id == "" {
				t.Fatal("missing rollback intent")
			}
			in, err := c.run.intents.Get(ctx, d.intent.ID)
			if err != nil || in == nil || in.Step == nil || *in.Step != "preserve" {
				t.Fatal(in, err)
			}
			if point != "abandoned" {
				pr1Exec(t, c, "UPDATE intents SET owner_boot='previous' WHERE id=?", in.ID)
			}
			if point == "stopped" {
				pr1Exec(t, c, "INSERT INTO runs(id,bot_id,state,started_at) VALUES('autostart',?,'running',datetime('now'))", d.id)
			}
			if point == "config" {
				if pr1QueryInt(t, c, "SELECT count(*) FROM bots WHERE id=? AND deleted_at IS NULL", d.id) != 1 {
					t.Fatal("missing config/DB gap")
				}
			}
			if point == "notified" {
				pr5WriteTranscript(t, dest, body)
				pr5WriteTranscript(t, filepath.Join(side, "other"), "new owner")
			}
			if point == "preserve" {
				guard, ok := c.rt.BotLock.TryLockBot(d.id)
				if !ok {
					t.Fatal("leaked lock")
				}
				out := c.run.reconcile.promote.DriveOnce(ctx, in.ID)
				guard.Unlock()
				if !out.Retry() || d.stops != 0 {
					t.Fatal("target lock not respected", out)
				}
			}
			for i := 0; i < 2; i++ {
				if out := c.run.reconcile.promote.DriveOnce(ctx, in.ID); !out.Finished() {
					t.Fatal(out)
				}
			}
			if point == "stopped" && d.stops != 2 {
				t.Fatal("autostart not stopped again", d.stops)
			}
			if pr1QueryInt(t, c, "SELECT count(*) FROM runs WHERE bot_id=? AND state IN ('starting','running','stopping')", d.id) != 0 || pr1QueryInt(t, c, "SELECT count(*) FROM bots WHERE id=? AND deleted_at IS NULL", d.id) != 0 || pr1QueryInt(t, c, "SELECT count(*) FROM intents WHERE id=? AND status='abandoned'", in.ID) != 1 {
				t.Fatal("rollback incomplete")
			}
			if (&reconcileWorld{c: c}).ConfigHasBot(ctx, d.id) {
				t.Fatal("new bot still configured")
			}
			if point == "config" && !(&reconcileWorld{c: c}).ConfigHasBot(ctx, "01H00000000000000000000001") {
				t.Fatal("same-name bot removed")
			}
			for original, want := range map[string]string{dest: body, side: "side"} {
				matches, e := filepath.Glob(original + ".preserved-*")
				if e != nil || len(matches) != 1 {
					t.Fatal(original, matches, e)
				}
				path := matches[0]
				if pr1QueryInt(t, c, "SELECT count(*) FROM supervisor_inbox WHERE json_extract(payload_json,'$.path')=?", path) != 1 {
					t.Fatal("missing or duplicate notice", path)
				}
				if original == side {
					path = filepath.Join(path, sideFile)
				}
				if got, e := os.ReadFile(path); e != nil || string(got) != want {
					t.Fatal(path, string(got), e)
				}
			}
			if point == "notified" {
				if got, e := os.ReadFile(filepath.Join(side, "other")); e != nil || string(got) != "new owner" {
					t.Fatal("moved replacement", e)
				}
				if got, e := os.ReadFile(dest); e != nil || string(got) != body {
					t.Fatal("moved replacement file", e)
				}
			}
			if got, e := os.ReadFile(src); e != nil || string(got) != body {
				t.Fatal("source changed", e)
			}
			svc.D = live
			name := "promoted-again"
			if _, err := svc.Promote(ctx, "pr1child", promote.Request{Name: &name}); err != nil {
				t.Fatal("cannot promote same child again", err)
			}
		})
	}
}
