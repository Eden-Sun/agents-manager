package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/promote"
)

const pr1SID = "pr1-session-4242"

func pr1Exec(t *testing.T, c *core, query string, args ...any) {
	t.Helper()
	if _, err := c.conn.ExecContext(wireCtx, query, args...); err != nil {
		t.Fatalf("seed %s: %v", query, err)
	}
}

func pr1QueryInt(t *testing.T, c *core, query string, args ...any) int {
	t.Helper()
	var n int
	if err := c.conn.QueryRowContext(wireCtx, query, args...).Scan(&n); err != nil {
		t.Fatalf("query %s: %v", query, err)
	}
	return n
}

func pr1Options(t *testing.T, repo, cfgDir, dataDir *string) func(*options) {
	t.Helper()
	return func(o *options) {
		root, err := filepath.EvalSymlinks(filepath.Dir(o.shadowDB))
		if err != nil {
			t.Fatal(err)
		}
		*cfgDir = filepath.Join(root, "claude-cc1")
		*dataDir = o.dataDir
		*repo = filepath.Join(t.TempDir(), "repo")
		if err := os.MkdirAll(*repo, 0o755); err != nil {
			t.Fatal(err)
		}
		toml := "[server]\nherdr_session = \"default\"\n" +
			"[[identities]]\nname = \"cc1\"\nkind = \"claude\"\nhost = \"local\"\n[identities.env]\nCLAUDE_CONFIG_DIR = \"" + *cfgDir + "\"\n" +
			"[[projects]]\nid = \"pr1proj\"\npath = \"" + *repo + "\"\nlabel = \"P\"\nhost = \"local\"\n" +
			"[[projects.bots]]\nid = \"pr1parent\"\nname = \"parent\"\nkind = \"claude\"\n[[projects.bots]]\nid = \"pr1child\"\nname = \"kid\"\nkind = \"claude\"\n"
		if err := os.WriteFile(filepath.Join(o.dataDir, "config.toml"), []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = *cfgDir
	}
}

func pr1Seed(t *testing.T, c *core, repo, cfgDir string) (string, string) {
	t.Helper()
	src := filepath.Join(cfgDir, "projects", "pr1childcwd", pr1SID+".jsonl")
	body := "{\"type\":\"user\",\"message\":\"先做 X\"}\n{\"type\":\"assistant\",\"message\":\"好\"}\n"
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	pr1Exec(t, c, "INSERT INTO projects(id,path,label,host,created_at) VALUES('pr1proj',?,'P','local','t')", repo)
	pr1Exec(t, c, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('pr1parent','pr1proj','parent','claude','tok0','t')")
	pr1Exec(t, c, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,parent_bot_id,identity) VALUES('pr1child','pr1proj','kid','claude','tok1','t','child','pr1parent','cc1')")
	pr1Exec(t, c, "INSERT INTO runs(id,bot_id,state,started_at,native_session_id,transcript_path) VALUES('pr1run','pr1child','exited','2026-01-01T00:00:00Z',?,?)", pr1SID, src)
	return src, body
}

type pr1StartDeps struct {
	promote.Deps
	c *core
}

func (d pr1StartDeps) StartResume(ctx context.Context, botID string) (string, error) {
	runID := "pr1newrun"
	if _, err := d.c.conn.ExecContext(ctx, "INSERT INTO runs(id,bot_id,state,started_at) VALUES(?,?, 'running', datetime('now'))", runID, botID); err != nil {
		return "", err
	}
	return runID, nil
}

func TestPR1PromoteFullFlowOnRealShadowSQLite(t *testing.T) {
	var repo, cfgDir, dataDir string
	c := shadowCore(t, pr1Options(t, &repo, &cfgDir, &dataDir))
	if raw, err := os.ReadFile(filepath.Join(dataDir, "config.toml")); err == nil {
		if err := os.WriteFile(filepath.Join(c.shadowRoot, "config.toml"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	src, body := pr1Seed(t, c, repo, cfgDir)
	c.hosts.sessions.DefaultConnected.Store(true)
	c.hostSvc.promoter.D = pr1StartDeps{Deps: c.hostSvc.promoter.D, c: c}

	rx := c.bus.Subscribe()
	defer rx.Close()

	resp, err := c.hostSvc.promoter.Promote(wireCtx, "pr1child", promote.Request{})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	newID, _ := resp["bot_id"].(string)
	if newID == "" || newID == "pr1child" {
		t.Fatalf("new bot id = %q", newID)
	}
	dest, _ := resp["transcript_path"].(string)
	if dest == "" {
		t.Fatalf("no transcript_path in %v", resp)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("dest transcript: %v", err)
	}
	if string(got) != body {
		t.Fatalf("dest transcript = %q, want %q", got, body)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source transcript must be retained: %v", err)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id=? AND managed_by='user' AND parent_bot_id IS NULL", newID); n != 1 {
		t.Fatalf("new bot row as top-level user bot = %d", n)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM bots WHERE id='pr1child' AND deleted_at IS NULL"); n != 0 {
		t.Fatalf("old child must be retired, live rows = %d", n)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM runs WHERE bot_id='pr1child' AND state='running'"); n != 0 {
		t.Fatalf("old child must have no live run, got %d", n)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM runs WHERE bot_id=? AND state='running'", newID); n != 1 {
		t.Fatalf("new bot must have a started run, got %d", n)
	}
	if n := pr1QueryInt(t, c, "SELECT COUNT(*) FROM intents WHERE kind='promote' AND subject_id='pr1child' AND status IN ('pending','running')"); n != 0 {
		t.Fatalf("promote intent must be completed, open = %d", n)
	}
	cfg, err := os.ReadFile(filepath.Join(c.shadowRoot, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	name, _ := resp["name"].(string)
	if name == "" || !strings.Contains(string(cfg), name) {
		t.Fatalf("new bot %q not in config:\n%s", name, cfg)
	}

	var kinds, bots []string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ctx, stop := context.WithTimeout(wireCtx, time.Second)
		ev, err := rx.Recv(ctx)
		stop()
		if err != nil {
			break
		}
		switch ev.Kind {
		case "bot_changed":
			kinds = append(kinds, ev.Kind+"("+string(ev.Data())+")")
			bots = append(bots, string(ev.Data()))
		case "project_changed":
			kinds = append(kinds, ev.Kind)
		}
		if len(bots) == 2 && len(kinds) == 3 {
			break
		}
	}
	projects := 0
	for _, k := range kinds {
		if k == "project_changed" {
			projects++
		}
	}
	if len(kinds) != 3 || len(bots) != 2 || projects != 1 || !strings.Contains(bots[0], "pr1child") || !strings.Contains(bots[1], newID) {
		t.Fatalf("events = %v bots=%v, want bot_changed(child), bot_changed(new), project_changed x1", kinds, bots)
	}
}
