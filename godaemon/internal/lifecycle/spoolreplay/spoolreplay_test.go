package spoolreplay

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

type sshFake struct {
	mu      sync.Mutex
	scripts []string
	answer  func(script string) (ports.ExecResult, error)
}

func (s *sshFake) PortMode() ports.Mode { return ports.ModeReplay }

func (s *sshFake) Exec(_ context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	s.mu.Lock()
	s.scripts = append(s.scripts, script)
	s.mu.Unlock()
	return s.answer(script)
}

func (s *sshFake) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return errors.New("unused")
}

func (s *sshFake) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("unused")
}

func (s *sshFake) ran(part string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, script := range s.scripts {
		if strings.Contains(script, part) {
			n++
		}
	}
	return n
}

type fakeHosts struct{ connected []string }

func (h *fakeHosts) Fence(_ context.Context, host string) (ports.HostFence, bool) {
	for _, c := range h.connected {
		if c == host {
			return ports.HostFence{HostID: ports.HostID(host)}, true
		}
	}
	return ports.HostFence{}, false
}

func (h *fakeHosts) ConnectedRemotes(context.Context) []string { return h.connected }

type processed struct {
	mu     sync.Mutex
	bodies []hookrecv.HookBody
	held   []bool
}

func (p *processed) ProcessLocked(_ context.Context, g ports.BotLockGuard, b hookrecv.HookBody) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bodies = append(p.bodies, b)
	p.held = append(p.held, g.Held())
	return nil
}

type env struct {
	*Replayer
	t     *testing.T
	raw   *sql.DB
	data  string
	ssh   *sshFake
	hosts *fakeHosts
	locks *portstest.FakeBotLock
	clock *portstest.FakeClock
	bg    *portstest.FakeBgTasks
	proc  *processed
	wakes *atomic.Int32
	stop  context.CancelFunc
}

func setup(t *testing.T) env {
	t.Helper()
	store, path := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t'), ('rp','/rp','rp','mac','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
 ('a','p','a','claude','h1','1'), ('b','p','b','claude','h2','2'), ('c','rp','c','claude','h3','3'), ('d','rp','d','claude','h4','4');
`)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	life, stop := context.WithCancel(ctx)
	e := env{
		t: t, raw: raw, data: t.TempDir(), hosts: &fakeHosts{}, locks: portstest.NewFakeBotLock(),
		clock: portstest.NewFakeClock(1_790_000_000_000), bg: &portstest.FakeBgTasks{}, proc: &processed{}, wakes: &atomic.Int32{}, stop: stop,
		ssh: &sshFake{answer: func(string) (ports.ExecResult, error) { return ports.ExecResult{}, nil }},
	}
	e.Replayer = New(life, Deps{
		DB: store, FS: localfs.New(), Exec: e.ssh, Hosts: e.hosts, Locks: e.locks, Clock: e.clock, Bg: e.bg,
		Process: e.proc, Wake: func() { e.wakes.Add(1) }, DataDir: e.data,
	})
	t.Cleanup(func() { stop(); e.bg.Wait() })
	return e
}

func (e env) path(bot, name string) string {
	dir := filepath.Join(e.data, "bots", bot)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	return filepath.Join(dir, name)
}

func (e env) write(path, text string) {
	e.t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) rows(bot string) (n int) {
	e.t.Helper()
	if err := e.raw.QueryRow("SELECT COUNT(*) FROM hook_events WHERE bot_id = ?", bot).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e env) replay(bot string, want int) {
	e.t.Helper()
	got, err := e.ReplaySpool(ctx, bot)
	if err != nil || got != want {
		e.t.Fatalf("replay %s = %d, %v; want %d", bot, got, err, want)
	}
}

func line(bot, id string) string {
	return fmt.Sprintf(`{"bot_id":%q,"provider":"claude","payload":{"hook_event_name":"Stop","session_id":"s1","prompt_id":%q,"last_assistant_message":"done"},"received_at":"2026-10-10T00:00:00.000Z"}`, bot, id) + "\n"
}

func gone(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s is still there: %v", p, err)
		}
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestALineAppendedBetweenClaimAndAckSurvives(t *testing.T) {
	e := setup(t)
	spool, stage := e.path("a", spoolName), e.path("a", stageName)
	e.write(stage, line("a", "s0"))
	e.write(spool, line("a", "s1"))
	var once sync.Once
	e.claimed = func(string) { once.Do(func() { e.write(spool, line("a", "s2")) }) }
	e.replay("a", 2)
	if read(t, spool) != line("a", "s2") {
		t.Fatal("the late line must stay in the live spool")
	}
	e.replay("a", 1)
	if e.rows("a") != 3 || e.wakes.Load() != 2 {
		t.Fatal(e.rows("a"), e.wakes.Load())
	}
}

func TestALeftoverClaimOrReplayingFileIsStillReplayed(t *testing.T) {
	e := setup(t)
	claim := e.path("a", claimName)
	e.write(claim, line("a", "s0"))
	e.replay("a", 1)
	stage := e.path("a", stageName)
	e.write(stage, line("a", "s1"))
	e.replay("a", 1)
	gone(t, claim, stage)
	if e.rows("a") != 2 {
		t.Fatal(e.rows("a"))
	}
}

func TestATornUTF8TailInReplayingIsMergedNotOverwritten(t *testing.T) {
	e := setup(t)
	e.write(e.path("a", stageName), line("a", "s1")+"{\"bot_id\":\"x\",\"note\":\"\xe4\xb8")
	e.write(e.path("a", spoolName), line("a", "s2"))
	e.replay("a", 2)
	if e.rows("a") != 2 {
		t.Fatal(e.rows("a"))
	}
}

func TestABotWhoseHostCannotBeReadIsNotReplayedAsLocal(t *testing.T) {
	e := setup(t)
	spool := e.path("a", spoolName)
	e.write(spool, line("a", "s1"))
	rename := func(from, to string) {
		if _, err := e.raw.Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
			t.Fatal(err)
		}
	}
	rename("projects", "projects_gone")
	if n, err := e.ReplaySpool(ctx, "a"); err == nil {
		t.Fatal("must fail", n)
	}
	rename("projects_gone", "projects")
	if read(t, spool) == "" || e.rows("a") != 0 {
		t.Fatal("the spool must be untouched")
	}
	e.replay("a", 1)
}

func TestAHostPassThatCannotEnumerateBotsRetriesUntilTheSpoolIsDrained(t *testing.T) {
	e := setup(t)
	spool, claim, stage := e.path("a", spoolName), e.path("a", claimName), e.path("a", stageName)
	e.write(spool, line("a", "s1"))
	if _, err := e.raw.Exec("ALTER TABLE projects RENAME TO projects_gone"); err != nil {
		t.Fatal(err)
	}
	e.ReplayHost(ctx, localHost)
	e.clock.BlockUntilWaiters(1)
	if read(t, spool) == "" {
		t.Fatal("nothing may move while the bots cannot be listed")
	}
	if _, err := e.raw.Exec("ALTER TABLE projects_gone RENAME TO projects"); err != nil {
		t.Fatal(err)
	}
	var paused [3]bool
	e.claimed = func(string) {
		paused = [3]bool{e.exists(ctx, claim), !e.exists(ctx, spool), !e.exists(ctx, stage)}
	}
	e.clock.Advance(replayRetryEvery)
	e.bg.Wait()
	if paused != [3]bool{true, true, true} {
		t.Fatal("between claim and fold the claim copy is the only one", paused)
	}
	gone(t, spool, claim, stage)
	if e.rows("a") != 1 {
		t.Fatal(e.rows("a"))
	}
}

func TestAPendingRetryJoinsOnShutdown(t *testing.T) {
	e := setup(t)
	e.write(e.path("a", spoolName), line("a", "s1"))
	if _, err := e.raw.Exec("ALTER TABLE bots RENAME TO bots_gone"); err != nil {
		t.Fatal(err)
	}
	e.ReplayHost(ctx, "mac")
	e.clock.BlockUntilWaiters(1)
	e.stop()
	e.bg.Wait()
}

func TestTheScannerAndTheRetryStopOnShutdown(t *testing.T) {
	e := setup(t)
	life, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { e.RunScanner(life); close(done) }()
	e.clock.BlockUntilWaiters(1)
	stop()
	<-done
	if _, err := e.raw.Exec("ALTER TABLE bots RENAME TO bots_gone"); err != nil {
		t.Fatal(err)
	}
	e.ReplayHost(ctx, "mac")
	e.stop()
	e.bg.Wait()
}

func TestTheStuckCounterOnlyCountsConsecutiveRounds(t *testing.T) {
	e := setup(t)
	n := func(v int64) *int64 { return &v }
	e.NoteFoldStuck("mac2", "b1", n(8))
	e.NoteFoldStuck("mac2", "b1", n(16))
	if s, _ := e.FoldStuck("mac2", "b1"); s != (Stuck{Rounds: 2, Bytes: 16}) {
		t.Fatal(s)
	}
	e.NoteFoldStuck("mac2", "b1", nil)
	if _, ok := e.FoldStuck("mac2", "b1"); ok {
		t.Fatal("cleared")
	}
	e.NoteFoldStuck("mac2", "b1", n(8))
	if s, _ := e.FoldStuck("mac2", "b1"); s.Rounds != 1 {
		t.Fatal(s)
	}
}

func TestFoldAppendsWithoutTruncating(t *testing.T) {
	e := setup(t)
	src, dst := e.path("a", claimName), e.path("a", stageName)
	e.write(dst, "OLD1\nOLD2-half")
	for _, c := range []struct{ add, want string }{
		{"NEW1\nNEW2\n", "OLD1\nOLD2-half\nNEW1\nNEW2\n"},
		{"NEW3\n", "OLD1\nOLD2-half\nNEW1\nNEW2\nNEW3\n"},
	} {
		e.write(src, c.add)
		if err := e.fold(ctx, src, dst); err != nil {
			t.Fatal(err)
		}
		if got := read(t, dst); got != c.want {
			t.Fatalf("%q", got)
		}
		gone(t, src)
	}
	fresh := e.path("a", "fresh.replaying")
	e.write(src, "ONLY\n")
	if err := e.fold(ctx, src, fresh); err != nil || read(t, fresh) != "ONLY\n" {
		t.Fatal(err)
	}
	gone(t, src)
}

func TestFoldKeepsTheDestinationWhenTheSourceIsUnreadable(t *testing.T) {
	e := setup(t)
	src, dst := e.path("a", claimName), e.path("a", stageName)
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	e.write(dst, "KEEP-ME\n")
	if err := e.fold(ctx, src, dst); err == nil {
		t.Fatal("must fail")
	}
	if read(t, dst) != "KEEP-ME\n" || !e.exists(ctx, src) {
		t.Fatal("changed")
	}
}

func TestAnOversizedLineIsDroppedAndTheRestStillReplays(t *testing.T) {
	e := setup(t)
	big := strings.Replace(line("a", "p-big"), `"done"`, `"`+string(bytes.Repeat([]byte("x"), 9<<20))+`"`, 1)
	stage := e.path("a", stageName)
	e.write(stage, big+line("a", "p-after"))
	e.replay("a", 1)
	gone(t, stage)
}

func TestASpoolLineForAnotherBotIsSkipped(t *testing.T) {
	e := setup(t)
	e.write(e.path("a", spoolName), line("b", "s1")+"not json\n\n"+line("a", "s2"))
	e.replay("a", 1)
	if e.rows("b") != 0 {
		t.Fatal("borrowed identity")
	}
}

func TestABotHoldingItsLockDoesNotStallTheLocalOrRemoteScan(t *testing.T) {
	e := setup(t)
	e.hosts.connected = []string{"mac"}
	e.write(e.path("a", spoolName), line("a", "pa"))
	e.write(e.path("b", spoolName), line("b", "pb1"))
	e.ssh.answer = func(script string) (ports.ExecResult, error) {
		switch {
		case strings.Contains(script, "am_pending"):
			return ports.ExecResult{Stdout: "c\nd\n"}, nil
		case strings.Contains(script, "umask 077") && strings.Contains(script, "'c'"):
			return ports.ExecResult{Stdout: line("c", "pc")}, nil
		case strings.Contains(script, "umask 077"):
			return ports.ExecResult{Stdout: line("d", "pd")}, nil
		}
		return ports.ExecResult{}, nil
	}
	var held []ports.BotLockGuard
	for _, id := range []ports.BotID{"a", "c"} {
		g, err := e.locks.LockBot(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, g)
	}
	e.ScanOnce(ctx)
	if e.rows("b") != 1 || e.rows("d") != 1 || e.rows("a") != 0 || e.rows("c") != 0 {
		t.Fatal(e.rows("a"), e.rows("b"), e.rows("c"), e.rows("d"))
	}
	e.write(e.path("b", spoolName), line("b", "pb2"))
	e.ScanOnce(ctx)
	if e.rows("b") != 2 || e.rows("c") != 0 {
		t.Fatal(e.rows("b"), e.rows("c"))
	}
	for _, g := range held {
		g.Unlock()
	}
	e.ScanOnce(ctx)
	if e.rows("a") != 1 || e.rows("c") != 1 {
		t.Fatal("after unlock", e.rows("a"), e.rows("c"))
	}
}

func TestTheRemoteCopyIsAckedOnlyAfterEveryLineIsStored(t *testing.T) {
	e := setup(t)
	e.hosts.connected = []string{"mac"}
	e.ssh.answer = func(script string) (ports.ExecResult, error) {
		if strings.Contains(script, "umask 077") {
			return ports.ExecResult{Stdout: line("c", "p1") + "\n---AM-STATUS---\n{\"session_id\":\"s\"}\n"}, nil
		}
		return ports.ExecResult{}, nil
	}
	if _, err := e.raw.Exec("CREATE TRIGGER no_hooks BEFORE INSERT ON hook_events BEGIN SELECT RAISE(ABORT, 'full'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DrainRemote(ctx, "mac", "c"); err == nil {
		t.Fatal("must fail")
	}
	if e.ssh.ran("rm -f \"$d/hook-spool.jsonl.replaying\"") != 0 {
		t.Fatal("acked before storing")
	}
	if _, err := e.raw.Exec("DROP TRIGGER no_hooks"); err != nil {
		t.Fatal(err)
	}
	if n, err := e.DrainRemote(ctx, "mac", "c"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if e.ssh.ran("rm -f \"$d/hook-spool.jsonl.replaying\"") != 1 || len(e.proc.bodies) != 1 || !e.proc.held[0] {
		t.Fatalf("ack/status: %d %v", len(e.proc.bodies), e.proc.held)
	}
}

func TestATruncatedOrFailedClaimIsNeverAcked(t *testing.T) {
	e := setup(t)
	e.hosts.connected = []string{"mac"}
	for _, res := range []ports.ExecResult{{Stdout: line("c", "p1"), StdoutTruncated: true}, {ExitCode: 255, Stderr: "gone"}} {
		e.ssh.answer = func(string) (ports.ExecResult, error) { return res, nil }
		if _, err := e.DrainRemote(ctx, "mac", "c"); err == nil {
			t.Fatal("must fail")
		}
	}
	if e.ssh.ran("rm -f \"$d/hook-spool.jsonl.replaying\"") != 0 || e.rows("c") != 0 {
		t.Fatal("acked or stored")
	}
	if s, stuck := e.FoldStuck("mac", "c"); !stuck || s.Rounds != 1 || s.Bytes != int64(len(line("c", "p1"))) {
		t.Fatal("a truncated claim must be counted as stuck", s, stuck)
	}
}

func TestCollectingReportsWhetherAnythingIsStillWaiting(t *testing.T) {
	e := setup(t)
	g, err := e.locks.LockBot(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if clear, err := e.CollectLocked(ctx, g); err != nil || !clear {
		t.Fatal(clear, err)
	}
	e.write(e.path("a", spoolName), line("a", "p1"))
	if clear, err := e.CollectLocked(ctx, g); err != nil || clear {
		t.Fatal(clear, err)
	}
	g.Unlock()
	if _, err := e.CollectLocked(ctx, g); err == nil {
		t.Fatal("a released guard must be refused")
	}
	remote, err := e.locks.LockBot(ctx, "c")
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Unlock()
	if _, err := e.CollectLocked(ctx, remote); err == nil {
		t.Fatal("a disconnected host cannot be collected")
	}
}

func TestTriggersInsideTheWindowMergeIntoOneFollowUp(t *testing.T) {
	e := setup(t)
	e.hosts.connected = []string{"mac"}
	e.ssh.answer = func(script string) (ports.ExecResult, error) {
		if strings.Contains(script, "umask 077") {
			return ports.ExecResult{Stdout: line("c", "p1")}, nil
		}
		return ports.ExecResult{}, nil
	}
	if !e.admit("c") || e.admit("c") {
		t.Fatal("second trigger must merge")
	}
	e.finishDrain("mac", "c", 1)
	e.clock.BlockUntilWaiters(1)
	e.clock.Advance(hookrecv.DrainWindow)
	e.bg.Wait()
	if e.ssh.ran("umask 077") != 1 {
		t.Fatal(e.ssh.ran("umask 077"))
	}
	e.clock.Advance(time.Hour)
	if n, err := e.DrainCoalesced(ctx, "mac", "c"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestARealShellDrainsAndAcksARemoteSpool(t *testing.T) {
	e := setup(t)
	e.hosts.connected = []string{"mac"}
	home := t.TempDir()
	dir := filepath.Join(home, hosts.RemoteRootFor("", false), "bots", "c")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	e.write(filepath.Join(dir, spoolName), line("c", "p1"))
	e.ssh.answer = func(script string) (ports.ExecResult, error) {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.Output()
		return ports.ExecResult{Stdout: string(out)}, err
	}
	e.ScanOnce(ctx)
	if e.rows("c") != 1 {
		t.Fatal(e.rows("c"))
	}
	gone(t, filepath.Join(dir, spoolName), filepath.Join(dir, claimName), filepath.Join(dir, stageName))
}

func TestARemoteBacklogOverTheDefaultOutputCapIsDrainedAndAckedInOneRound(t *testing.T) {
	e := setup(t)
	e.hosts.connected = []string{"mac"}
	home := t.TempDir()
	dir := filepath.Join(home, hosts.RemoteRootFor("", false), "bots", "c")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var backlog strings.Builder
	const lines = 40
	for i := range lines {
		backlog.WriteString(strings.Replace(line("c", fmt.Sprintf("p%d", i)), "done", strings.Repeat("x", 256<<10), 1))
	}
	if backlog.Len() <= 8<<20 {
		t.Fatal("the backlog must exceed the default cap", backlog.Len())
	}
	e.write(filepath.Join(dir, spoolName), backlog.String())
	ssh := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nHOME='"+home+"' exec /bin/sh -s\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.Replayer.Exec = hostexec.New(hostexec.Config{
		Local: localfs.New(), SSHBinary: ssh,
		Resolve: func(ports.HostID) (hostexec.HostEntry, bool) {
			return hostexec.HostEntry{Cfg: hosts.HostCfg{Name: "mac", SSH: "u@mac"}}, true
		},
	})
	if n, err := e.DrainRemote(ctx, "mac", "c"); err != nil || n != lines || e.rows("c") != lines {
		t.Fatal(n, err, e.rows("c"))
	}
	gone(t, filepath.Join(dir, spoolName), filepath.Join(dir, claimName), filepath.Join(dir, stageName))
}

func TestAPanickingHostScanDoesNotTakeTheScannerDown(t *testing.T) {
	e := setup(t)
	e.hosts.connected = []string{"mac"}
	e.ssh.answer = func(string) (ports.ExecResult, error) { panic("boom") }
	e.ScanOnce(ctx)
	if e.ssh.ran("") != 1 {
		t.Fatal("the scan never ran")
	}
}

func TestALocalSpoolIsReplayedByTheScanAndNotAgain(t *testing.T) {
	e := setup(t)
	e.write(e.path("a", spoolName), line("a", "p1"))
	e.ScanOnce(ctx)
	if e.rows("a") != 1 {
		t.Fatal("the scan must replay a local spool without a restart", e.rows("a"))
	}
	gone(t, e.path("a", spoolName), e.path("a", claimName), e.path("a", stageName))
	e.ScanOnce(ctx)
	if e.rows("a") != 1 {
		t.Fatal("an acknowledged spool must not replay again", e.rows("a"))
	}
}

func TestTheFoldStuckSinkSeesEveryRoundAndTheClear(t *testing.T) {
	e := setup(t)
	var seen []string
	e.OnFoldStuck(func(key string, v *ports.SpoolFoldStuck) {
		if v == nil {
			seen = append(seen, key+" clear")
			return
		}
		seen = append(seen, fmt.Sprintf("%s %d %d", key, v.Rounds, v.Bytes))
	})
	n := func(v int64) *int64 { return &v }
	e.NoteFoldStuck("mac2", "b1", n(8))
	e.NoteFoldStuck("mac2", "b1", n(16))
	e.NoteFoldStuck("mac2", "b1", nil)
	if want := []string{"mac2/b1 1 8", "mac2/b1 2 16", "mac2/b1 clear"}; !slices.Equal(seen, want) {
		t.Fatalf("sink saw %v, want %v", seen, want)
	}
}

func TestRemoteDrainResumesAfterInterruptedLargeEvent(t *testing.T) {
	e := setup(t)
	e.hosts.connected = []string{"mac"}
	home := t.TempDir()
	dir := filepath.Join(home, hosts.RemoteRootFor("", false), "bots", "c")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	large := strings.Replace(line("c", "two"), "done", strings.Repeat("界", 230000), 1)
	e.write(filepath.Join(dir, spoolName), line("c", "one")+large+line("c", "three"))
	cut := true
	e.ssh.answer = func(script string) (ports.ExecResult, error) {
		cmd := exec.Command("/bin/sh", "-s")
		cmd.Stdin = strings.NewReader(script)
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.Output()
		if len(out) > hookrecv.BatchBytes+64 {
			t.Fatal("transfer exceeded budget", len(out))
		}
		if cut && strings.Contains(script, "tail -c +524289") {
			cut = false
			out = out[:len(out)-1]
		}
		return ports.ExecResult{Stdout: string(out)}, err
	}
	if _, err := e.DrainRemote(ctx, "mac", "c"); err == nil || cut || e.rows("c") != 1 {
		t.Fatal(err, cut, e.rows("c"))
	}
	if n, err := e.DrainRemote(ctx, "mac", "c"); err != nil || n != 2 || e.rows("c") != 3 {
		t.Fatal(n, err, e.rows("c"))
	}
	if n, err := e.DrainRemote(ctx, "mac", "c"); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestPartialRemoteDrainReturnsAcknowledgedProgress(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		want    int
	}{
		{"elapsed", 6 * time.Second, 2}, {"boundary", 10 * time.Second, 1}, {"count", 0, 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.hosts.connected = []string{"mac"}
			claims, acks := 0, 0
			e.ssh.answer = func(script string) (ports.ExecResult, error) {
				if strings.Contains(script, "umask 077") {
					claims++
					return ports.ExecResult{Stdout: line("c", fmt.Sprint(claims)) + "AM_MORE\n"}, nil
				}
				acks++
				e.clock.Advance(tc.elapsed)
				return ports.ExecResult{}, nil
			}
			drain := e.DrainCoalesced
			if tc.name == "boundary" {
				drain = e.DrainCoalescedIfIdle
			}
			n, err := drain(ctx, "mac", "c")
			if err != nil || n != tc.want || claims != n || acks != n || e.rows("c") != n {
				t.Fatal(n, err, claims, acks, e.rows("c"))
			}
			g, ok := e.locks.TryLockBot("c")
			if !ok {
				t.Fatal("bot still locked")
			}
			g.Unlock()
		})
	}
}

func TestCollectLockedDoesNotDeclarePartialDrainClear(t *testing.T) {
	e := setup(t)
	e.hosts.connected = []string{"mac"}
	e.ssh.answer = func(script string) (ports.ExecResult, error) {
		if strings.Contains(script, "umask 077") {
			e.clock.Advance(10 * time.Second)
			return ports.ExecResult{Stdout: "AM_MORE\n"}, nil
		}
		return ports.ExecResult{}, nil
	}
	g, err := e.locks.LockBot(ctx, "c")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Unlock()
	if clear, err := e.CollectLocked(ctx, g); err != nil || clear {
		t.Fatal(clear, err)
	}
}
