package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func (c *core) ledgerTitles(t *testing.T) (out []string) {
	t.Helper()
	if err := c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT title FROM ledger_items ORDER BY code_no")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func ledgerConfig(t *testing.T, c *core, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nlisten = '127.0.0.1:9'\n"+text), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	c.hosts.cfg = store
	return path
}

func ledgerBot(t *testing.T, c *core) {
	t.Helper()
	if err := c.store.Write(context.Background(), func(q db.CoreConn) error {
		for _, stmt := range []string{
			"INSERT INTO projects (id,path,label,host,created_at,mode) VALUES ('pl','/tmp/pl','pl','local','t','expert')",
			"INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role) VALUES ('lm','pl','lm','claude','t','t','manager')",
		} {
			if _, err := q.ExecContext(context.Background(), stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWordsForAStoppedManagerAreTakenInOnlyWhenAPersonTypedThem(t *testing.T) {
	c := shadowCore(t, nil)
	ledgerBot(t, c)
	prompts := apiPrompts{c}
	say := func(text string, relay prompt.RelaySrc) {
		t.Helper()
		if err := c.store.Write(context.Background(), func(q db.CoreConn) error {
			_, err := q.ExecContext(context.Background(), "UPDATE turns SET status='failed' WHERE status='queued'")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := prompts.PromptStartingOrQueue(context.Background(), "lm", text, db.NewULID(), nil, relay, false); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
	}
	say("關著", prompt.TrustedRelay(nil))
	if left := c.state.Background.WaitFor(20 * time.Second); len(left) != 0 {
		t.Fatalf("the bot start the first prompt spawned must end before the config is replaced under it: %v", left)
	}
	ledgerConfig(t, c, "\n[ledger]\nauto_ingest = true\n")
	say("保溫", prompt.DaemonSystemRelay())
	say("提醒", prompt.DaemonNoticeRelay(nil))
	if got := c.ledgerTitles(t); len(got) != 0 {
		t.Fatalf("the daemon's own turns are not promises to the user: %v", got)
	}
	say("請查 CI", prompt.TrustedRelay(nil))
	if got := c.ledgerTitles(t); !reflect.DeepEqual(got, []string{"請查 CI"}) {
		t.Fatal(got)
	}
}

func TestBothPromptPathsShareTheOneIngest(t *testing.T) {
	c := shadowCore(t, nil)
	in := c.projects.ingest
	if in == nil || c.lcSend.peers.IngestUserPrompt == nil {
		t.Fatal("ingest is not wired")
	}
	if got, want := reflect.ValueOf(c.lcSend.peers.IngestUserPrompt).Pointer(), reflect.ValueOf(in.IngestUserPrompt).Pointer(); got != want {
		t.Fatal("a running bot's prompts go somewhere else")
	}
}

func TestAutoIngestIsOffUnlessTheLoadedConfigTurnsItOn(t *testing.T) {
	c, ctx := shadowCore(t, nil), context.Background()
	if c.ledgerAutoIngest(ctx) {
		t.Fatal("off by default")
	}
	for text, want := range map[string]bool{"": false, "\n[ledger]\n": false, "\n[ledger]\nauto_ingest = false\n": false, "\n[ledger]\nauto_ingest = true\n": true} {
		ledgerConfig(t, c, text)
		if got := c.ledgerAutoIngest(ctx); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	path := ledgerConfig(t, c, "")
	for _, text := range []string{"[ledger]\nauto_ingest = true\n", "[ledger]\nauto_ingest = true\n[[[broken", ""} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if c.ledgerAutoIngest(ctx) {
			t.Errorf("%q: a hand edit or a broken file does not turn it on while running", text)
		}
	}
}
