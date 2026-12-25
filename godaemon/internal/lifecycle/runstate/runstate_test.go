package runstate

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','tok','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r','b','running','idle','t');
`

func open(t *testing.T) (*db.CoreStore, *sql.DB) {
	t.Helper()
	live, _ := testdb.Fresh(t, seed)
	path := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		t.Fatal(err)
	}
	shadow, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shadow.Close() })
	store, err := db.NewCoreStore(shadow)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return store, raw
}

func refuse(t *testing.T, conn *sql.DB, state string) {
	t.Helper()
	if _, err := conn.Exec("CREATE TRIGGER refuse_" + state + " BEFORE UPDATE OF state ON runs WHEN NEW.state = '" + state + "' BEGIN SELECT RAISE(ABORT, 'injected'); END"); err != nil {
		t.Fatal(err)
	}
}

func TestATransitionTellsAppliedLostAndAFailedWriteApart(t *testing.T) {
	ctx := context.Background()
	store, conn := open(t)
	move := func(from []string, to string) (m Moved, err error) {
		err = store.Write(ctx, func(q db.CoreConn) (err error) {
			m, err = Transition(ctx, q, "r", from, to, nil)
			return err
		})
		return m, err
	}
	if m, err := move([]string{"starting"}, "running"); err != nil || m != Lost {
		t.Fatal(m, err)
	}
	refuse(t, conn, "stopping")
	if _, err := move(Live, "stopping"); err == nil {
		t.Fatal("a failed write is an error, not a lost race")
	}
	if _, err := conn.Exec("DROP TRIGGER refuse_stopping"); err != nil {
		t.Fatal(err)
	}
	if m, err := move(Live, "stopped"); err != nil || m != Applied {
		t.Fatal(m, err)
	}
	var ended sql.NullString
	if err := conn.QueryRow("SELECT ended_at FROM runs WHERE id='r'").Scan(&ended); err != nil || !ended.Valid {
		t.Fatal("a terminal state records ended_at", err)
	}
}

func TestARelabelTellsAppliedLostAndAFailedWriteApart(t *testing.T) {
	ctx := context.Background()
	store, conn := open(t)
	relabel := func() (m Moved, err error) {
		err = store.Write(ctx, func(q db.CoreConn) (err error) {
			m, err = Relabel(ctx, q, "r", "exited", "stopped")
			return err
		})
		return m, err
	}
	if m, err := relabel(); err != nil || m != Lost {
		t.Fatal(m, err)
	}
	if _, err := conn.Exec("UPDATE runs SET state='exited' WHERE id='r'"); err != nil {
		t.Fatal(err)
	}
	refuse(t, conn, "stopped")
	if _, err := relabel(); err == nil {
		t.Fatal("a failed write is an error")
	}
	if _, err := conn.Exec("DROP TRIGGER refuse_stopped; INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r2','b','running','idle','t')"); err != nil {
		t.Fatal(err)
	}
	if m, err := relabel(); err != nil || m != Lost {
		t.Fatal("a newer active run keeps the old label", m, err)
	}
}

func TestARunComingUpIsRecordedAndToldOnceAfterTheCommit(t *testing.T) {
	ctx := context.Background()
	store, conn := open(t)
	if _, err := conn.Exec("UPDATE runs SET state='exited'; INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('n','b','starting','idle','t'); INSERT INTO bot_sleeps (bot_id, idle_minutes, slept_at) VALUES ('b',90,'t')"); err != nil {
		t.Fatal(err)
	}
	upAt := func() (at sql.NullString) {
		if err := conn.QueryRow("SELECT up_at FROM runs WHERE id='n'").Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	var told []string
	store.OnRunUp(func(bot string) {
		if !upAt().Valid {
			t.Error("told before the commit")
		}
		told = append(told, bot)
	})
	move := func(from, to string, fail error) error {
		return store.Write(ctx, func(q db.CoreConn) error {
			if m, err := Transition(ctx, q, "n", []string{from}, to, nil); err != nil || m != Applied {
				t.Fatal(m, err)
			}
			return fail
		})
	}
	if err := move("starting", "running", context.Canceled); err == nil || len(told) != 0 || upAt().Valid {
		t.Fatal("a rolled back start is no start", err, told, upAt())
	}
	if err := move("starting", "running", nil); err != nil || len(told) != 1 || told[0] != "b" {
		t.Fatal(err, told)
	}
	first := upAt()
	for _, step := range [][2]string{{"running", "stopping"}, {"stopping", "running"}} {
		if err := move(step[0], step[1], nil); err != nil {
			t.Fatal(err)
		}
	}
	var sleeps int
	if err := conn.QueryRow("SELECT COUNT(*) FROM bot_sleeps").Scan(&sleeps); err != nil || sleeps != 0 {
		t.Fatal(sleeps, err)
	}
	if len(told) != 1 || upAt() != first {
		t.Fatal("a stop that was taken back is not another start", told, first, upAt())
	}
}

func TestAKeptRunComesUpOnlyWhenItWasStillStarting(t *testing.T) {
	ctx := context.Background()
	for was, want := range map[string]int{"starting": 1, "running": 0, "stopping": 0} {
		store, conn := open(t)
		told := 0
		store.OnRunUp(func(string) { told++ })
		if err := store.Write(ctx, func(q db.CoreConn) error { return Kept(ctx, q, "r", was) }); err != nil {
			t.Fatal(err)
		}
		var up int
		if err := conn.QueryRow("SELECT up_at IS NOT NULL FROM runs WHERE id='r'").Scan(&up); err != nil || told != want || up != want {
			t.Fatal(was, told, up, err)
		}
	}
}
