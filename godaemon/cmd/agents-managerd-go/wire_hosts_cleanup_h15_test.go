package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func h15Seed(t *testing.T, c *core) {
	t.Helper()
	ctx := context.Background()
	if err := c.store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('h15p','/h15','h15','gpu','t')`); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `INSERT INTO bots (id, project_id, name, kind, hook_token, identity, managed_by, created_at) VALUES ('h15b','h15p','h15bot','claude','h15tok','cc1','child','t')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func h15Identity(t *testing.T, c *core) any {
	t.Helper()
	var v any
	if err := c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), `SELECT identity FROM bots WHERE id = 'h15b'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&v)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return v
}

func h15PublishGPU(t *testing.T, c *core, kind string) {
	t.Helper()
	ctx := context.Background()
	fence, err := c.hosts.auth.Fence(ctx, "gpu")
	if err != nil || fence == nil {
		t.Fatalf("gpu fence: %v %v", fence, err)
	}
	ht := tools.HostTools{CheckedAt: "t1",
		Tools:           map[string]tools.ToolInfo{},
		ShellIdentities: []tools.Identity{{Name: "cc1", Kind: kind}}}
	if !c.hosts.tools.Publish(ctx, c.hosts.auth, "gpu", ht, *fence) {
		t.Fatal("publish gpu tools")
	}
}

func TestH15WiringClearsOnlyTheBotWhoseKindChangedOnADetectedHost(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	h15Seed(t, c)
	h15PublishGPU(t, c, "codex")
	cleared, removed := c.hostSvc.identityKinds.CleanupHost(context.Background(), "gpu")
	if cleared != 1 || removed != 0 {
		t.Fatalf("want (1 bot, 0 keys), got (%d, %d)", cleared, removed)
	}
	if got := h15Identity(t, c); got != nil {
		t.Fatalf("the claude bot must lose the codex-kind cc1, got %v", got)
	}
}

func TestH15WiringLeavesTheBotAloneOnAHostWithNoDetection(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	h15Seed(t, c)
	cleared, removed := c.hostSvc.identityKinds.CleanupHost(context.Background(), "gpu")
	if cleared != 0 || removed != 0 {
		t.Fatalf("an undetected host must not change anything, got (%d, %d)", cleared, removed)
	}
	if got := h15Identity(t, c); got != "cc1" {
		t.Fatalf("the bot must keep cc1, got %v", got)
	}
}
