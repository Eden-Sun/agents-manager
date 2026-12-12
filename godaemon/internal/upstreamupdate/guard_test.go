package upstreamupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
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
		Fence: again.Fence, IsCurrent: again.IsCurrent, Lifetime: again.Lifetime,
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
	e.idleHost("codex")
	if r := e.r.Prelogin(ctx, "local", "codex"); r.State != "failed" || !strings.Contains(r.Reason, "shadow") {
		t.Fatalf("%+v", r)
	}
	if len(e.install.calls) != 0 || len(e.failures()) != 0 {
		t.Fatalf("shadow mode must not install or announce a failure: %v %v", e.install.calls, e.failures())
	}
}

func (e *runnerEnv) idleHost(kind string) {
	e.liveEnv.mu.Lock()
	defer e.liveEnv.mu.Unlock()
	e.tools["local"].Tools[kind] = tools.ToolInfo{Installed: true, LoggedIn: bp(false)}
}

func (e *runnerEnv) cliUpdate(id, status, result string) {
	e.exec("INSERT INTO cli_updates(id,host,kind,target_version,status,phase,boot,result,started_at,updated_at) VALUES(?,'local','codex','x',?,'x','x',?,'t','t')", id, status, result)
}

func TestPreloginNeverUpdatesAKindThatIsInUse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.r.TickAndAutoInstall(ctx)
	if r := e.r.Prelogin(ctx, "local", "codex"); r.State != "in_use" {
		t.Fatalf("logged in means in use: %+v", r)
	}
	e.idleHost("codex")
	e.run("r1", "codex", "local", "running")
	if r := e.r.Prelogin(ctx, "local", "codex"); r.State != "in_use" {
		t.Fatalf("a live run means in use: %+v", r)
	}
	if r := e.r.Prelogin(ctx, "local", "herdr"); r.State != "skipped" {
		t.Fatalf("%+v", r)
	}
	if len(e.install.calls) != 0 {
		t.Fatalf("%v", e.install.calls)
	}
}

func TestPreloginWaitsForTheCLIUpdateRowAndCorrectsTheSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newRunnerEnv(t)
	e.idleHost("codex")
	e.r.TickAndAutoInstall(ctx)
	e.r.poll = time.Millisecond
	e.install.detected = "0.157.0"
	e.cliUpdate("u1", "running", "")
	got := make(chan PreloginResult, 1)
	go func() { got <- e.r.Prelogin(ctx, "local", "codex") }()
	select {
	case r := <-got:
		t.Fatalf("a running update is waited for: %+v", r)
	case <-time.After(30 * time.Millisecond):
	}
	e.exec("UPDATE cli_updates SET status='done' WHERE id='u1'")
	if r := <-got; r.State != "updated" || val(r.From) != "0.156.1" || val(r.To) != "0.157.0" {
		t.Fatalf("%+v", r)
	}
	if s, _ := e.r.Watch.status("codex"); val(s.Hosts[0].InstalledVersion) != "0.157.0" {
		t.Fatalf("%+v", s.Hosts)
	}
	if !reflect.DeepEqual(e.install.calls, []string{"cli:local:codex:0.157.0", "detect:local:codex"}) {
		t.Fatalf("%v", e.install.calls)
	}
}

func TestPreloginReportsHowTheUpdateEnded(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		setup         func(*runnerEnv)
		state, reason string
	}{
		{"failed row", func(e *runnerEnv) { e.cliUpdate("u1", "failed", "npm exit 1") }, "failed", "更新失敗：npm exit 1"},
		{"missing row", func(*runnerEnv) {}, "failed", "更新失敗：安裝紀錄不見了"},
		{"busy", func(e *runnerEnv) { e.install.cliErr = ErrInstallBusy }, "busy", "這台的安裝正在進行中"},
		{"refused", func(e *runnerEnv) { e.install.cliErr = errors.New("no npm") }, "failed", "更新失敗：no npm"},
	}
	for _, c := range cases {
		e := newRunnerEnv(t)
		e.idleHost("codex")
		e.r.TickAndAutoInstall(context.Background())
		c.setup(e)
		if r := e.r.Prelogin(context.Background(), "local", "codex"); r.State != c.state || r.Reason != c.reason {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestPreloginStopsWhenTheHostReconnectedFirst(t *testing.T) {
	t.Parallel()
	e := newRunnerEnv(t)
	e.idleHost("grok")
	e.r.TickAndAutoInstall(context.Background())
	stale := e.r.IsCurrent
	e.r.IsCurrent = func(ctx context.Context, f ports.HostFence) bool {
		e.reconnect("local")
		return stale(ctx, f)
	}
	if r := e.r.Prelogin(context.Background(), "local", "grok"); r.State != "failed" || len(e.install.calls) != 0 {
		t.Fatalf("%+v %v", r, e.install.calls)
	}
}

func TestMuseIsReadFromItsChannelAndOnlyTheNumericCoreCounts(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`{"channel":"muse-stable","version":"1.4.28-R10562.1","urgency":"none","min_version":null}`: "1.4.28",
		`{"version":"2.0.0"}`: "2.0.0",
	} {
		if v, err := MuseLatest(in); err != nil || v != want {
			t.Errorf("%s: %q, %v", in, v, err)
		}
	}
	for _, bad := range []string{`{"version":"<!doctype html>"}`, `{"version":"1.4"}`, `{"version":"1.4.x-R1"}`, `{"version":"1.4.1234567890"}`, `{"version":""}`, `{"channel":"muse-stable"}`, "<html>"} {
		if v, err := MuseLatest(bad); err == nil {
			t.Errorf("%s: accepted as %q", bad, v)
		}
	}
	raw, err := os.ReadFile("../../../crates/am-base/src/muse_identity.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`pub const CHANNEL_URL: &str = "` + MuseChannelURL + `";`,
		`"` + MuseInstall + `"`,
		`"MUSE_NO_AUTO_UPDATE=1"`,
		`anyhow!("讀 muse channel 回應失敗：{e}")`,
		`anyhow!("muse channel 回應沒有 version")`,
		`raw.chars().take(60)`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("Rust changed, update the Go side: %s", want)
		}
	}
	e := newRunnerEnv(t)
	e.liveEnv.mu.Lock()
	e.tools["local"].Tools["muse"] = tools.ToolInfo{Installed: true, LoggedIn: bp(true)}
	e.bodies["disk:muse"] = "muse 1.4.20"
	e.liveEnv.mu.Unlock()
	e.auto = []string{"muse"}
	evs := e.r.TickAndAutoInstall(context.Background())
	if last := evs[len(evs)-1]; last["kind"] != "muse" || !strings.Contains(last["text"].(string), "muse 上游有新版 1.4.28（local 磁碟上是 1.4.20）：由 AG Man 安裝（`MUSE_NO_AUTO_UPDATE=0 ") {
		t.Fatalf("%v", last)
	}
	if !reflect.DeepEqual(e.install.calls, []string{"cli:local:muse:1.4.28"}) {
		t.Fatalf("%v", e.install.calls)
	}
}
