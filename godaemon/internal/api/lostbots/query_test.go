package lostbots

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"testing"

	_ "modernc.org/sqlite"
)

func open(t *testing.T) *sql.DB {
	t.Helper()
	d, err := sql.Open("sqlite", t.TempDir()+"/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	schema, err := os.ReadFile("../../schemaguard/fresh.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	return d
}

func exec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

const stamp = "2026-01-02T10:00:"

func project(t *testing.T, d *sql.DB, id, host string, handed, deputy any) {
	exec(t, d, "INSERT INTO projects (id,path,label,host,created_at,handed_off_to,deputy_bot_id) VALUES (?,?,?,?,?,?,?)",
		id, "/p/"+id, id, host, stamp+"00.000Z", handed, deputy)
}

func bot(t *testing.T, d *sql.DB, id, project, sec string) {
	exec(t, d, "INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,?,?,?,?,?)",
		id, project, id, "claude", "x", stamp+"00.000Z")
	run(t, d, id+"-1", id, "exited", lostReason, "00", sec)
}

func run(t *testing.T, d *sql.DB, id, botID, state string, reason any, started, ended string) {
	var end any
	if ended != "" {
		end = stamp + ended + ".000Z"
	}
	exec(t, d, "INSERT INTO runs (id,bot_id,state,exit_reason,started_at,ended_at) VALUES (?,?,?,?,?,?)",
		id, botID, state, reason, stamp+started+".000Z", end)
}

func ids(h Host) []string {
	out := []string{}
	for _, b := range h.Bots {
		out = append(out, b.BotID)
	}
	slices.Sort(out)
	return out
}

func get(t *testing.T, d *sql.DB) []Host {
	t.Helper()
	h, err := query(context.Background(), d, "2026-01-01T00:00:00.000Z")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestWaveThreshold(t *testing.T) {
	d := open(t)
	project(t, d, "p", "gpu", nil, nil)
	bot(t, d, "a", "p", "10")
	bot(t, d, "b", "p", "10")
	if got := get(t, d); len(got) != 0 {
		t.Fatalf("two bots offered: %+v", got)
	}
	exec(t, d, "INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('late','p','late','claude','x','z')")
	run(t, d, "late-1", "late", "exited", lostReason, "00", "")
	exec(t, d, "UPDATE runs SET ended_at = '2026-01-02T10:01:11.000Z' WHERE id = 'late-1'")
	if got := get(t, d); len(got) != 0 {
		t.Fatalf("bot 61s later counted into the wave: %+v", got)
	}
	bot(t, d, "c", "p", "11")
	got := get(t, d)
	if len(got) != 1 || got[0].Host != "gpu" || got[0].LostAt != stamp+"10.000Z" || !slices.Equal(ids(got[0]), []string{"a", "b", "c"}) {
		t.Fatalf("wave: %+v", got)
	}
}

func TestOnlyLostBotsCount(t *testing.T) {
	d := open(t)
	project(t, d, "p", "gpu", nil, "a")
	project(t, d, "handed", "gpu", "elsewhere", nil)
	for _, id := range []string{"a", "b", "c", "restarted", "stopped", "child", "sub", "deleted"} {
		bot(t, d, id, "p", "10")
	}
	bot(t, d, "moved", "handed", "10")
	run(t, d, "restarted-2", "restarted", "running", nil, "20", "")
	run(t, d, "stopped-2", "stopped", "stopped", nil, "20", "30")
	exec(t, d, "UPDATE bots SET managed_by = 'child' WHERE id = 'child'")
	exec(t, d, "UPDATE bots SET parent_bot_id = 'a' WHERE id = 'sub'")
	exec(t, d, "UPDATE bots SET deleted_at = 'z' WHERE id = 'deleted'")
	got := get(t, d)
	if len(got) != 1 || !slices.Equal(ids(got[0]), []string{"a", "b", "c"}) {
		t.Fatalf("got %+v", got)
	}
	for _, b := range got[0].Bots {
		if (b.BotID == "a") != (b.Role != nil && *b.Role == "deputy") {
			t.Fatalf("role of %s: %v", b.BotID, b.Role)
		}
	}
	if old, err := query(context.Background(), d, "2026-01-03T00:00:00.000Z"); err != nil || len(old) != 0 {
		t.Fatalf("beyond lookback: %v %+v", err, old)
	}
}

func TestNewestWavePerHost(t *testing.T) {
	d := open(t)
	project(t, d, "p", "gpu", nil, nil)
	for _, id := range []string{"a", "b", "c"} {
		bot(t, d, id, "p", "10")
	}
	for _, id := range []string{"x", "y", "z"} {
		bot(t, d, id, "p", "10")
		exec(t, d, "UPDATE runs SET ended_at = '2026-01-02T11:00:00.000Z' WHERE bot_id = ?", id)
	}
	if got := get(t, d); len(got) != 1 || !slices.Equal(ids(got[0]), []string{"x", "y", "z"}) {
		t.Fatalf("got %+v", got)
	}
}

func TestReadFailureIsAnError(t *testing.T) {
	d := open(t)
	d.Close()
	if got, err := query(context.Background(), d, ""); err == nil {
		t.Fatalf("closed db returned %+v", got)
	}
}
