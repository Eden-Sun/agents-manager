package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func setupStartupStep(t *testing.T, c *core, name string, order int) func(context.Context) error {
	t.Helper()
	var run func(context.Context) error
	for _, candidate := range c.recover {
		if candidate.name == name {
			if run != nil || candidate.order != order {
				t.Fatalf("unexpected duplicate or order for %q: %d", name, candidate.order)
			}
			run = candidate.run
		}
	}
	if run == nil {
		t.Fatalf("missing boot step %q", name)
	}
	return run
}

func TestSupervisorBootPropagatesARejectedSleepMarkerDeletion(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := t.Context()
	wireExec(t, c, `
  INSERT INTO projects(id,path,label,host,created_at) VALUES ('p','/fixture','p','local','2000-01-01');
  INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','fixture','2000-01-01');
  INSERT INTO runs(id,bot_id,state,agent_status,started_at,native_session_id) VALUES ('r','b','running','idle','2000-01-02T00:00:00Z','native');
  INSERT INTO bot_sleeps(bot_id,idle_minutes,slept_at) VALUES ('b',90,'2000-01-01T00:00:00Z');
  INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at) VALUES ('h','b','claude','http','{"run_id":"r","payload":{"hook_event_name":"SessionStart","session_id":"native"}}','2000-01-02T00:00:00Z');`)
	l3DDL(t, c, `CREATE TRIGGER block_boot_sleep_delete BEFORE DELETE ON bot_sleeps BEGIN SELECT RAISE(ABORT,'fixture sleep marker write failure'); END;`)
	step := setupStartupStep(t, c, stepRetireSleepMarkers, 1)
	if err := step(ctx); err == nil || !strings.Contains(err.Error(), "fixture sleep marker write failure") {
		t.Fatalf("boot error = %v", err)
	}
	if got := l3Rows(t, c, "SELECT bot_id FROM bot_sleeps"); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("failed delete changed the marker: %v", got)
	}
	l3DDL(t, c, "DROP TRIGGER block_boot_sleep_delete")
	if err := step(ctx); err != nil {
		t.Fatal(err)
	}
	if got := l3Rows(t, c, "SELECT bot_id FROM bot_sleeps"); len(got) != 0 {
		t.Fatalf("legacy marker survived: %v", got)
	}
}

func TestResponderBootMovesTheSameBotExactlyOnceAndKeepsItsDirectory(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := t.Context()
	patrolDir := filepath.Join(c.shadowRoot, "supervisor", "AGM")
	responderDir := responder.Dir(c.shadowRoot)
	for _, dir := range []string{patrolDir, responderDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	seed := fmt.Sprintf(`
 [[projects]]
 id = 'p-agm'
 label = 'AGM'
 path = %q
 [[projects.bots]]
 id = 'patrol'
 name = 'AGM'
 kind = 'claude'

 [[projects]]
 id = 'p-resp'
 label = 'AGM-responder'
 path = %q
 [[projects.bots]]
 id = 'responder'
 name = 'AGM-responder'
 kind = 'claude'
 `, patrolDir, responderDir)
	path := ledgerConfig(t, c, seed)
	c.hosts.project.Config = c.hosts.cfg
	if err := c.hosts.project.ProjectAtStartup(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetOrInit(ctx, c.store); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnv(ctx, c.store, "patrol", "p-agm", patrolDir); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRoleEnv(ctx, c.store, store.RoleResponder, "responder", "p-resp", responderDir); err != nil {
		t.Fatal(err)
	}
	step := setupStartupStep(t, c, stepResponderMerge, orderResponderMerge)
	before, ok := c.bus.Backlog(0)
	if !ok {
		t.Fatal("missing initial event cursor")
	}
	run := make(chan struct{})
	first := make(chan error, 1)
	go func() { <-run; first <- step(ctx) }()
	close(run)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if rows := l3Rows(t, c, "SELECT project_id || '|' || cwd FROM bots WHERE id='responder' AND deleted_at IS NULL"); !slices.Equal(rows, []string{"p-agm|" + responderDir}) {
		t.Fatalf("responder after boot = %v", rows)
	}
	if rows := l3Rows(t, c, "SELECT id FROM projects WHERE id='p-resp' AND deleted_at IS NOT NULL"); !slices.Equal(rows, []string{"p-resp"}) {
		t.Fatalf("old project = %v", rows)
	}
	cfg, err := c.hosts.cfg.Get()
	if err != nil || len(cfg.Projects) != 1 || cfg.Projects[0].ID == nil || *cfg.Projects[0].ID != "p-agm" || len(cfg.Projects[0].Bots) != 2 {
		t.Fatalf("project config = %+v, %v", cfg.Projects, err)
	}
	role, err := store.GetRole(ctx, c.store, store.RoleResponder)
	if err != nil || role.ProjectID == nil || *role.ProjectID != "p-agm" || role.Cwd == nil || *role.Cwd != responderDir {
		t.Fatalf("responder role = %+v, %v", role, err)
	}
	read := func() []byte {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	merged := read()
	if err := step(ctx); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(merged, read()) {
		t.Fatal("second boot rewrote the project")
	}
	after, ok := c.bus.Backlog(0)
	if !ok || len(after) < len(before) {
		t.Fatal("missing boot events")
	}
	moved := 0
	for _, ev := range after[len(before):] {
		if ev.Kind == "bot_changed" && bytes.Contains(ev.Data(), []byte(`"bot_id":"responder"`)) {
			moved++
		}
	}
	if moved != 1 {
		t.Fatalf("responder moved events = %d, want one", moved)
	}
}

type setupDeployGit struct{ calls [][]string }

func (g *setupDeployGit) Run(_ context.Context, repo string, args ...string) (deploynow.Output, error) {
	g.calls = append(g.calls, append([]string{repo}, args...))
	return deploynow.Output{Exited: true}, nil
}

func TestShadowDeployRejectsEachLiveActionBeforeAnySideEffect(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := t.Context()
	actions := c.deploy.now.Actions
	if _, ok := actions.(shadowDeployActions); !ok {
		t.Fatalf("shadow is wired to action port %T", actions)
	}
	git := &setupDeployGit{}
	c.deploy.now.Git = git
	dir := t.TempDir()
	original := filepath.Join(dir, "already-present")
	fresh := filepath.Join(dir, "no-request")
	if err := os.WriteFile(original, []byte("preserve this request"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := c.deny.Calls()
	for _, tc := range []struct {
		denial string
		invoke func() error
	}{
		{"deploy kick", func() error { return actions.Kick(ctx) }},
		{"deploy git fetch", func() error { return actions.FetchMain(ctx, dir) }},
		{"deploy request write", func() error { return actions.WriteRequest(ctx, fresh, []byte("fixture")) }},
		{"deploy request remove", func() error { return actions.RemoveRequest(ctx, original) }},
	} {
		prior := c.deny.CallsFor(tc.denial)
		var pe *ports.PortError
		if err := tc.invoke(); !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable || c.deny.CallsFor(tc.denial) != prior+1 || !strings.HasSuffix(err.Error(), tc.denial) {
			t.Errorf("%s: unexpected response %v", tc.denial, err)
		}
	}
	if c.deny.Calls() != before+4 || len(git.calls) != 0 {
		t.Fatalf("denials=%d, git calls=%v", c.deny.Calls()-before, git.calls)
	}
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Fatalf("shadow write created request: %v", err)
	}
	if raw, err := os.ReadFile(original); err != nil || string(raw) != "preserve this request" {
		t.Fatalf("shadow changed original request: %q %v", raw, err)
	}
}
