package upstreamupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func (e *runnerEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if err := e.live.Store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), sql, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *runnerEnv) run(id, kind, host, state string) {
	e.exec("INSERT OR IGNORE INTO projects(id,path,label,host,created_at) VALUES(?,?,'x',?,'t')", "p-"+host, "/"+host, host)
	e.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES(?,?,?,?,?,'t')", "b-"+id, "p-"+host, id, kind, "k-"+id)
	e.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES(?,?,?,'t')", id, "b-"+id, state)
}

func TestAnAutoInstallWaitsUntilNoRunUsesThatKindOnThatHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, state := range []string{"starting", "running", "stopping"} {
		e := newRunnerEnv(t)
		e.auto = []string{"codex"}
		e.run("r1", "codex", "local", state)
		e.run("other-kind", "claude", "local", "running")
		e.r.TickAndAutoInstall(ctx)
		if len(e.install.calls) != 0 {
			t.Fatalf("%s: a run still uses codex here: %v", state, e.install.calls)
		}
		if e.r.Attempts.Has(ctx, "local", "codex", "0.157.0") {
			t.Fatalf("%s: holding back is not an attempt", state)
		}
		e.exec("UPDATE runs SET state='exited' WHERE id='r1'")
		e.r.TickAndAutoInstall(ctx)
		if !reflect.DeepEqual(e.install.calls, []string{"cli:local:codex:0.157.0"}) {
			t.Fatalf("%s: once the run ended the update goes ahead: %v", state, e.install.calls)
		}
	}
}

func TestAnUnreadableRunCountHoldsTheInstallBack(t *testing.T) {
	t.Parallel()
	e := newRunnerEnv(t)
	e.auto = []string{"codex"}
	e.r.TickAndAutoInstall(context.Background())
	e.r.Attempts.Clear(context.Background(), "local", "codex")
	e.install.calls = nil
	_, path := testdb.ShadowStore(t, "")
	_, live := testdb.ShadowStore(t, "")
	rw, err := db.OpenShadowRW(path, filepath.Dir(live))
	if err != nil {
		t.Fatal(err)
	}
	if e.r.Live.Store, err = db.NewCoreStore(rw); err != nil {
		t.Fatal(err)
	}
	rw.Close()
	if _, err := e.r.Live.Running(context.Background(), "local", "codex"); err == nil {
		t.Fatal("the count must be unreadable for this test")
	}
	e.installs()
	if len(e.install.calls) != 0 {
		t.Fatalf("not knowing who runs is treated as in use: %v", e.install.calls)
	}
}

func TestAFailedTargetIsNeverRetriedEvenAcrossRestarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.auto = []string{"claude", "agy", "grok"}
	e.install.cliErr, e.install.agyErr, e.install.grokErr = errors.New("x"), errors.New("x"), errors.New("x")
	e.r.TickAndAutoInstall(ctx)
	first := len(e.install.calls)
	if first != 3 {
		t.Fatalf("every kind is tried once: %v", e.install.calls)
	}
	e.r.TickAndAutoInstall(ctx)
	again := e.r
	restarted, err := NewRunner(&Runner{
		Watch: &Watch{}, Emit: again.Emit, Live: again.Live, Last: again.Last, Attempts: again.Attempts, Installer: again.Installer,
		AutoKinds: again.AutoKinds, KindDisabled: again.KindDisabled, KickDetected: again.KickDetected,
		Fence: again.Fence, IsCurrent: again.IsCurrent,
	})
	if err != nil {
		t.Fatal(err)
	}
	restarted.TickAndAutoInstall(ctx)
	if len(e.install.calls) != first || len(e.failures()) != 3 {
		t.Fatalf("a failed target is not tried again: %v, %d failures", e.install.calls, len(e.failures()))
	}
	e.liveEnv.mu.Lock()
	e.bodies[NpmClaudeLatest] = `{"version":"2.1.290"}`
	e.liveEnv.mu.Unlock()
	e.r.Watch.ForgetUpstream()
	e.r.TickAndAutoInstall(ctx)
	if got := e.install.calls[len(e.install.calls)-1]; got != "cli:local:claude:2.1.290" || len(e.install.calls) != first+1 {
		t.Fatalf("a newer target gets its own try: %v", e.install.calls)
	}
}

type readOnlyFS struct{ ports.LocalFS }

func (readOnlyFS) WriteFileAtomic(context.Context, string, []byte, os.FileMode) error {
	return errors.New("read-only file system")
}

func TestNothingIsInstalledWhenTheAttemptCannotBeRecorded(t *testing.T) {
	t.Parallel()
	e := newRunnerEnv(t)
	e.auto = []string{"codex"}
	e.r.Attempts.FS = readOnlyFS{localfs.New()}
	e.r.TickAndAutoInstall(context.Background())
	if len(e.install.calls) != 0 {
		t.Fatalf("an install that cannot be remembered would repeat every round: %v", e.install.calls)
	}
}

func TestAHostThatReconnectedDuringTheRoundIsNotInstalledOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.auto = []string{"codex", "grok"}
	read := e.r.Live.InstalledVersion
	e.r.Live.InstalledVersion = func(ctx context.Context, host, kind string) (string, error) {
		if kind == "codex" {
			e.reconnect(host)
		}
		return read(ctx, host, kind)
	}
	e.r.TickAndAutoInstall(ctx)
	if len(e.install.calls) != 0 || e.r.Attempts.Has(ctx, "local", "codex", "0.157.0") {
		t.Fatalf("the versions were read from the previous host generation: %v", e.install.calls)
	}
	e.r.Live.InstalledVersion = read
	e.r.TickAndAutoInstall(ctx)
	if len(e.install.calls) == 0 {
		t.Fatal("the next round belongs to the new generation and installs")
	}
}

func TestAHostThatReconnectedDuringTheInstallKeepsItsSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, change := range []bool{false, true} {
		e := newRunnerEnv(t)
		e.auto = []string{"grok"}
		e.install.detected = "1.0.47"
		if change {
			e.install.during = func() { e.reconnect("local") }
		}
		e.r.TickAndAutoInstall(ctx)
		s, _ := e.r.Watch.status("grok")
		want := "1.0.47"
		if change {
			want = "1.0.46"
		}
		if got := val(s.Hosts[0].InstalledVersion); got != want {
			t.Fatalf("reconnected=%v: snapshot says %s, want %s", change, got, want)
		}
	}
}

func TestShadowModeNeverReachesAnInstaller(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.r.Shadow = true
	e.auto = Kinds[:]
	e.r.TickAndAutoInstall(ctx)
	for _, kind := range []string{"claude", "codex", "grok", "agy"} {
		if e.r.Attempts.Has(ctx, "local", kind, "0.157.0") {
			t.Fatal("shadow mode records no attempt")
		}
	}
	if len(e.install.calls) != 0 || len(e.failures()) != 0 {
		t.Fatalf("shadow mode must not install or announce a failure: %v %v", e.install.calls, e.failures())
	}
}
