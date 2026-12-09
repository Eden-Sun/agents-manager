package live_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const bootSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','boot-codex','codex','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
`

func bootEnv(t *testing.T) (*db.CoreStore, string) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, bootSeed)
	run := "run-" + t.Name()
	exec(t, store, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES (?,'b','running','idle','pane','test','t')", run)
	return store, run
}

func cliVersion(t *testing.T, store *db.CoreStore, runID string) *string {
	t.Helper()
	var v sql.NullString
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT cli_version FROM runs WHERE id = ?", runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&v)
	}); err != nil {
		t.Fatal(err)
	}
	if !v.Valid {
		return nil
	}
	return &v.String
}

func exec(t *testing.T, store *db.CoreStore, query string, args ...any) {
	t.Helper()
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func bootScreen(t *testing.T) string {
	t.Helper()
	return fixture(t, "codex-0.164-startup.txt")
}

func TestTheBootBannerIsRecordedEvenWhenItOnlyShowsOnALaterRead(t *testing.T) {
	store, run := bootEnv(t)
	reads := 0
	read := func(context.Context) (string, bool) {
		reads++
		if reads < 2 {
			return "", false
		}
		return bootScreen(t), true
	}
	live.RememberBootVersion(context.Background(), live.BootVersion{Store: store, Delay: time.Millisecond}, "codex", "b", run, read)
	if reads != 2 {
		t.Fatalf("first read did not show the banner yet; second read should stop: reads=%d", reads)
	}
	if v, ok := codexupdate.RunningVersionOf(run); !ok || v != "0.164.0" {
		t.Fatalf("running version = %q,%v", v, ok)
	}
	if v := cliVersion(t, store, run); v == nil || *v != "0.164.0" {
		t.Fatalf("stored cli_version = %v, want 0.164.0", v)
	}
	exec(t, store, "UPDATE runs SET cli_version = '0.100.0' WHERE id = ?", run)
	live.RememberBootVersion(context.Background(), live.BootVersion{Store: store, Delay: time.Millisecond}, "codex", "b", run,
		func(context.Context) (string, bool) { return bootScreen(t), true })
	if v := cliVersion(t, store, run); v == nil || *v != "0.164.0" {
		t.Fatalf("screen version must overwrite the stored value, got %v", v)
	}
}

func TestAnUnreadableBootScreenLeavesTheVersionUnknown(t *testing.T) {
	store, run := bootEnv(t)
	reads := 0
	noBanner := func(context.Context) (string, bool) {
		reads++
		return "› Ask Codex to do anything\n", true
	}
	live.RememberBootVersion(context.Background(), live.BootVersion{Store: store, Delay: time.Millisecond}, "codex", "b", run, noBanner)
	if reads != 3 {
		t.Fatalf("first read plus two retries, then stop: reads=%d", reads)
	}
	if _, ok := codexupdate.RunningVersionOf(run); ok {
		t.Fatal("no banner means the version stays unknown")
	}
	paneFailed := func(context.Context) (string, bool) { return "", false }
	live.RememberBootVersion(context.Background(), live.BootVersion{Store: store, Delay: time.Millisecond}, "codex", "b", run, paneFailed)
	if _, ok := codexupdate.RunningVersionOf(run); ok {
		t.Fatal("a failed pane read also leaves the version unknown")
	}
}

func TestOnlyCodexReadsTheBootScreen(t *testing.T) {
	store, run := bootEnv(t)
	reads := 0
	read := func(context.Context) (string, bool) {
		reads++
		return bootScreen(t), true
	}
	live.RememberBootVersion(context.Background(), live.BootVersion{Store: store, Delay: time.Millisecond}, "claude", "b", run, read)
	if reads != 0 {
		t.Fatalf("non-codex kinds never read the screen: reads=%d", reads)
	}
	if _, ok := codexupdate.RunningVersionOf(run); ok {
		t.Fatal("non-codex run must not get a codex version")
	}
}

func TestABootBannerIsNotRecordedOnceTheRunIsNoLongerTheCurrentOne(t *testing.T) {
	store, run := bootEnv(t)
	exec(t, store, "UPDATE runs SET state = 'exited' WHERE id = ?", run)
	read := func(context.Context) (string, bool) { return bootScreen(t), true }
	live.RememberBootVersion(context.Background(), live.BootVersion{Store: store, Delay: time.Millisecond}, "codex", "b", run, read)
	if _, ok := codexupdate.RunningVersionOf(run); ok {
		t.Fatal("a run that is no longer current is not recorded")
	}
}
