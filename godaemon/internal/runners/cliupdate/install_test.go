package cliupdate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeRunner struct {
	mu            sync.Mutex
	versions      []string
	installErr    error
	installOut    string
	busy          []bool
	restartPlan   map[string]any
	restartErr    error
	installs      int
	probes        int
	versionReads  int
	restarts      []reconcile.Scope
	installGate   chan struct{}
	installHit    chan struct{}
	restartGate   chan struct{}
	restartHit    chan struct{}
	probeGate     chan struct{}
	probeHit      chan struct{}
	versionHit    chan struct{}
	probeHoldOnce bool
}

func newFakeRunner(versions []string, installErr error) *fakeRunner {
	return &fakeRunner{versions: append([]string(nil), versions...), installOut: "installed", installErr: installErr,
		restartPlan: map[string]any{"batch_id": "b-1", "total": 1}}
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (f *fakeRunner) Version(context.Context, string, string, ports.HostFence) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versionReads++
	if len(f.versions) == 0 {
		return "", errors.New("no version left")
	}
	v := f.versions[0]
	f.versions = f.versions[1:]
	if f.versionHit != nil {
		signal(f.versionHit)
	}
	return v, nil
}

func (f *fakeRunner) Install(_ context.Context, _, _, _ string, _ ports.HostFence) (string, error) {
	f.mu.Lock()
	f.installs++
	gate, hit := f.installGate, f.installHit
	f.mu.Unlock()
	if hit != nil {
		signal(hit)
	}
	if gate != nil {
		<-gate
	}
	if f.installErr != nil {
		return "", f.installErr
	}
	return f.installOut, nil
}

func (f *fakeRunner) InstallerBusy(context.Context, string, string, ports.HostFence) (bool, error) {
	f.mu.Lock()
	f.probes++
	gate, hit := f.probeGate, f.probeHit
	busy := false
	if len(f.busy) > 0 {
		busy = f.busy[0]
		f.busy = f.busy[1:]
	}
	f.mu.Unlock()
	if hit != nil {
		signal(hit)
	}
	if gate != nil {
		<-gate
	}
	return busy, nil
}

func (f *fakeRunner) Restart(_ context.Context, scope reconcile.Scope, _ ports.HostFence) (map[string]any, error) {
	f.mu.Lock()
	gate, hit := f.restartGate, f.restartHit
	f.mu.Unlock()
	if hit != nil {
		signal(hit)
	}
	if gate != nil {
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts = append(f.restarts, scope)
	return f.restartPlan, f.restartErr
}

func (f *fakeRunner) restartScopes() []reconcile.Scope {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]reconcile.Scope(nil), f.restarts...)
}

func (f *fakeRunner) counts() (installs, probes, versionReads, restarts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installs, f.probes, f.versionReads, len(f.restarts)
}

type fakeHosts struct {
	mu        sync.Mutex
	entries   map[ports.HostID]hostexec.HostEntry
	gens      map[ports.HostID]uint64
	beforeRun func()
}

func newFakeHosts() *fakeHosts {
	return &fakeHosts{entries: map[ports.HostID]hostexec.HostEntry{}, gens: map[ports.HostID]uint64{hosts.LocalHost: 1}}
}

func (h *fakeHosts) Resolve(host ports.HostID) (hostexec.HostEntry, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	e, ok := h.entries[host]
	return e, ok
}

func (h *fakeHosts) set(host, ssh string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gens[host]++
	h.entries[host] = hostexec.HostEntry{
		Cfg:        hosts.HostCfg{Name: host, SSH: ssh, HerdrSession: "agents-manager"},
		Generation: h.gens[host],
	}
}

func (h *fakeHosts) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g, ok := h.gens[host]
	if !ok {
		return nil, nil
	}
	return &ports.HostFence{HostID: host, Generation: g}, nil
}

func (h *fakeHosts) IsCurrent(_ context.Context, fence ports.HostFence) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g, ok := h.gens[fence.HostID]
	return ok && g == fence.Generation, nil
}

func (h *fakeHosts) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	if hook := h.beforeRun; hook != nil {
		h.beforeRun = nil
		hook()
	}
	ok, err := h.IsCurrent(ctx, fence)
	if err != nil || !ok {
		return false, err
	}
	return true, fn(ctx)
}

type fakeEvents struct {
	mu     sync.Mutex
	events []map[string]any
	onDone func(id string) string
	notify chan struct{}
}

func (e *fakeEvents) Emit(_ context.Context, kind string, payload any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	m := map[string]any{"__kind": kind}
	if p, ok := payload.(map[string]any); ok {
		for k, v := range p {
			m[k] = v
		}
	}
	if kind == "cli_update_done" && e.onDone != nil {
		id, _ := m["update_id"].(string)
		m["__row_status"] = e.onDone(id)
	}
	e.events = append(e.events, m)
	if e.notify != nil {
		signal(e.notify)
	}
	return nil
}

func (e *fakeEvents) done() []map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []map[string]any
	for _, ev := range e.events {
		if ev["__kind"] == "cli_update_done" {
			out = append(out, ev)
		}
	}
	return out
}

type fakeUpstream struct {
	latest map[string]string
	behind map[string]string
}

func (u *fakeUpstream) LatestTargetForHost(kind, host string) (string, bool) {
	v, ok := u.latest[kind+"\x00"+host]
	return v, ok
}

func (u *fakeUpstream) BehindTargetForHost(kind, host string) (string, bool) {
	v, ok := u.behind[kind+"\x00"+host]
	return v, ok
}

type cliEnv struct {
	svc     *Service
	conn    *sql.DB
	plain   *sql.DB
	store   *db.CoreStore
	hosts   *fakeHosts
	events  *fakeEvents
	up      *fakeUpstream
	dataDir string
	status  []string
	noted   []string
	forgot  []string
	logs    chan string
}

func newCliEnv(t *testing.T) *cliEnv {
	t.Helper()
	live, ro := testdb.Fresh(t, "")
	_ = ro.Close()
	shadow := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadow + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadow, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	plain, err := sql.Open("sqlite", "file:"+shadow+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	store, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	e := &cliEnv{conn: rw, plain: plain, store: store, hosts: newFakeHosts(), events: &fakeEvents{notify: make(chan struct{}, 1)},
		up: &fakeUpstream{latest: map[string]string{}, behind: map[string]string{}}, dataDir: t.TempDir()}
	e.events.onDone = func(id string) string {
		var st string
		_ = rw.QueryRow("SELECT status FROM cli_updates WHERE id = ?", id).Scan(&st)
		return st
	}
	svc, err := New(context.Background(), Deps{
		Store: store, DataDir: e.dataDir, Hosts: e.hosts, Events: e.events,
		EmitBotStatus: func(_ context.Context, botID string) { e.status = append(e.status, botID) },
		Upstream:      e.up,
		NoteInstalled: func(_ context.Context, kind, host, version string) {
			e.noted = append(e.noted, kind+"@"+host+"="+version)
		},
		ForgetDiskVersion: func(host, kind string) { e.forgot = append(e.forgot, kind+"@"+host) },
		HerdrUpgrading:    func(string) bool { return false },
		MuseVersion:       func(context.Context, db.Run) (*string, error) { return nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
	t.Cleanup(svc.Close)
	e.exec(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/tmp','P1','local',?)", db.Now())
	return e
}

func (e *cliEnv) exec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if _, err := e.conn.Exec(stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func strptr(s string) *string { return &s }

func (e *cliEnv) codexBotWithNotice(t *testing.T, name, notice string) (string, string) {
	t.Helper()
	botID := "bot-" + name
	runID := "run-" + name
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,'p1',?,'codex','tok',?)", botID, name, db.Now())
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at, update_notice) VALUES (?,?,'running','working',?,?)", runID, botID, db.Now(), notice)
	return botID, runID
}

func (e *cliEnv) seedRunning(t *testing.T, id, host, kind, target, bootID string) {
	t.Helper()
	now := db.Now()
	e.exec(t, "INSERT INTO cli_updates (id, host, kind, target_version, status, phase, boot, started_at, updated_at) VALUES (?, ?, ?, ?, 'running', 'starting', ?, ?, ?)",
		id, host, kind, target, bootID, now, now)
}

func (e *cliEnv) noticeOf(t *testing.T, runID string) *string {
	t.Helper()
	var out *string
	if err := e.conn.QueryRow("SELECT update_notice FROM runs WHERE id = ?", runID).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (e *cliEnv) rowStatus(t *testing.T, id string) (string, map[string]any) {
	t.Helper()
	var st string
	var raw *string
	if err := e.conn.QueryRow("SELECT status, result FROM cli_updates WHERE id = ?", id).Scan(&st, &raw); err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	if raw != nil {
		if err := json.Unmarshal([]byte(*raw), &out); err != nil {
			t.Fatalf("stored result is not JSON: %v", err)
		}
	}
	return st, out
}

func (e *cliEnv) fence(t *testing.T, host string) ports.HostFence {
	t.Helper()
	f, err := e.hosts.Fence(context.Background(), ports.HostID(host))
	if err != nil || f == nil {
		t.Fatalf("no fence for %s: %v", host, err)
	}
	return *f
}

func waitFor(t *testing.T, what string, notify <-chan struct{}, ok func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		if ok() {
			return
		}
		select {
		case <-notify:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

type logCapture struct{ ch chan string }

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	select {
	case c.ch <- r.Message:
	default:
	}
	return nil
}

func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }

func (c *logCapture) WithGroup(string) slog.Handler { return c }

func captureLogs(t *testing.T) chan string {
	t.Helper()
	ch := make(chan string, 64)
	prev := slog.Default()
	slog.SetDefault(slog.New(&logCapture{ch: ch}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return ch
}

func (e *cliEnv) waitLog(t *testing.T, what, substr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		select {
		case msg := <-e.logs:
			if strings.Contains(msg, substr) {
				return
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func pendingCodex(from, to string) string {
	return codexupdate.PendingText(strptr(from), to)
}

func TestSuccessfulInstallFlipsTheNoticeAndStartsTheCodexBatchForThatHost(t *testing.T) {
	e := newCliEnv(t)
	_, run := e.codexBotWithNotice(t, "cx", pendingCodex("0.155.1", "0.157.0"))
	e.seedRunning(t, "u-1", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.1", "codex-cli 0.157.0"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-1", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["ok"] != true || v["from"] != "0.155.1" || v["to"] != "0.157.0" {
		t.Fatalf("result = %v", v)
	}
	if got, want := fake.restartScopes(), []reconcile.Scope{{Kind: "codex", Host: "local"}}; !slices.Equal(got, want) {
		t.Fatalf("restart scopes = %v, want exactly the codex batch on local: %v", got, want)
	}
	if v["restart"].(map[string]any)["batch_id"] != "b-1" {
		t.Fatalf("restart plan missing: %v", v["restart"])
	}
	n := e.noticeOf(t, run)
	if n == nil || !strings.Contains(*n, "已安裝") || !strings.Contains(*n, "0.157.0") || strings.Contains(*n, "需安裝") {
		t.Fatalf("notice was not flipped to installed: %v", n)
	}
	if v["notices_updated"] != 1 {
		t.Fatalf("notices_updated = %v, want 1", v["notices_updated"])
	}
	if len(e.events.done()) != 1 {
		t.Fatalf("done events = %v, want exactly one", e.events.done())
	}
	log, err := os.ReadFile(filepath.Join(e.dataDir, LogFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "installed") || !strings.Contains(string(log), "curl") {
		t.Fatalf("install output and command must reach the log: %s", log)
	}
	if st, stored := e.rowStatus(t, "u-1"); st != "done" || stored["ok"] != true {
		t.Fatalf("row = %s %v, want done ok", st, stored)
	}
}

func ptr(f ports.HostFence) *ports.HostFence { return &f }

func TestFailedInstallRestartsNothingAndSaysWhy(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedRunning(t, "u-2", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.1", "codex-cli 0.157.0"}, errors.New("curl: (6) Could not resolve host"))
	v := e.svc.run(context.Background(), fake, "local", "u-2", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["ok"] != false || v["reason"] != "install_failed" || !strings.Contains(fmt.Sprint(v["error"]), "Could not resolve host") {
		t.Fatalf("result = %v", v)
	}
	if _, _, _, restarts := fake.counts(); restarts != 0 {
		t.Fatalf("a failed install restarted %d batches", restarts)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("notice moved on a failed install: %v", n)
	}
	done := e.events.done()
	if len(done) != 1 || done[0]["reason"] != "install_failed" {
		t.Fatalf("done events = %v", done)
	}
	if st, stored := e.rowStatus(t, "u-2"); st != "failed" || stored["reason"] != "install_failed" {
		t.Fatalf("failure reason must reach the row: %s %v", st, stored)
	}
}

func TestInstallThatLeavesTheVersionUnchangedRestartsNothing(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedRunning(t, "u-3", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.1", "codex-cli 0.155.1"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-3", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["reason"] != "version_unchanged" {
		t.Fatalf("result = %v, want version_unchanged", v)
	}
	if _, _, _, restarts := fake.counts(); restarts != 0 {
		t.Fatalf("an unchanged version restarted %d batches", restarts)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("notice moved: %v", n)
	}
}

func TestUnreadableVersionsBeforeOrAfterRestartNothing(t *testing.T) {
	e := newCliEnv(t)
	e.seedRunning(t, "u-4", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner(nil, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-4", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["reason"] != "version_unreadable" {
		t.Fatalf("before version unreadable: %v", v)
	}
	if installs, _, _, _ := fake.counts(); installs != 0 {
		t.Fatalf("unknown current version still installed %d times", installs)
	}

	e.seedRunning(t, "u-5", "local", "codex", "0.157.0", boot())
	fake2 := newFakeRunner([]string{"codex-cli 0.155.1"}, nil)
	v = e.svc.run(context.Background(), fake2, "local", "u-5", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["reason"] != "verify_failed" {
		t.Fatalf("after version unreadable: %v, want verify_failed", v)
	}
	if _, _, _, restarts := fake2.counts(); restarts != 0 {
		t.Fatalf("unverifiable install restarted %d batches", restarts)
	}
}

func TestInstallBelowTheApprovedTargetRestartsNothing(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.0", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedRunning(t, "u-6", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.0", "codex-cli 0.156.0"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-6", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["ok"] != false || v["reason"] != "target_not_reached" || v["from"] != "0.155.0" || v["to"] != "0.156.0" || v["target_version"] != "0.157.0" {
		t.Fatalf("result = %v", v)
	}
	if installs, _, _, restarts := fake.counts(); installs != 1 || restarts != 0 {
		t.Fatalf("installs/restarts = %d/%d, want 1/0", installs, restarts)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("notice must stay at needs-install: %v", n)
	}
}

func TestAnInstallPastTheTargetIsAccepted(t *testing.T) {
	e := newCliEnv(t)
	_, run := e.codexBotWithNotice(t, "cx", pendingCodex("0.155.0", "0.157.0"))
	e.seedRunning(t, "u-7", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.0", "codex-cli 0.158.0"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-7", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["ok"] != true || v["to"] != "0.158.0" {
		t.Fatalf("result = %v", v)
	}
	if got, want := fake.restartScopes(), []reconcile.Scope{{Kind: "codex", Host: "local"}}; !slices.Equal(got, want) {
		t.Fatalf("restart scopes = %v, want exactly the codex batch on local: %v", got, want)
	}
	if n := e.noticeOf(t, run); n == nil || !strings.Contains(*n, "已安裝") {
		t.Fatalf("notice = %v", n)
	}
}

func TestADiskAlreadyAtTheTargetSkipsTheInstaller(t *testing.T) {
	e := newCliEnv(t)
	_, run := e.codexBotWithNotice(t, "cx", pendingCodex("0.155.0", "0.157.0"))
	e.seedRunning(t, "u-8", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-8", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["ok"] != true || v["already_installed"] != true {
		t.Fatalf("result = %v", v)
	}
	if installs, _, _, _ := fake.counts(); installs != 0 {
		t.Fatalf("installs = %d, want 0", installs)
	}
	if got, want := fake.restartScopes(), []reconcile.Scope{{Kind: "codex", Host: "local"}}; !slices.Equal(got, want) {
		t.Fatalf("restart scopes = %v, want exactly the codex batch on local: %v", got, want)
	}
	if n := e.noticeOf(t, run); n == nil || !strings.Contains(*n, "已安裝") {
		t.Fatalf("notice = %v", n)
	}
}

func TestOnlyCodexRunsOnThatHostThatStillNeedTheInstallAreFlipped(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, here := e.codexBotWithNotice(t, "cx-here", pending)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot-cl','p1','cl','claude','tok',?)", db.Now())
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at, update_notice) VALUES ('run-cl','bot-cl','running','working',?,'Update installed · Restart to update')", db.Now())
	e.exec(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('pfar','/x','far','far',?)", db.Now())
	farBot, farRun := e.codexBotWithNotice(t, "cx-far", pending)
	e.exec(t, "UPDATE bots SET project_id = 'pfar' WHERE id = ?", farBot)

	n, current, err := e.svc.markInstalled(context.Background(), "local", "codex", "0.155.1", "0.157.0", e.fence(t, "local"))
	if err != nil || !current || n != 1 {
		t.Fatalf("markInstalled = %d %v %v, want 1 flipped", n, current, err)
	}
	if got := e.noticeOf(t, here); got == nil || !strings.Contains(*got, "已安裝") {
		t.Fatalf("local codex notice = %v", got)
	}
	if got := e.noticeOf(t, farRun); got == nil || *got != pending {
		t.Fatalf("the other host's binary did not change, its notice must stay: %v", got)
	}
	if got := e.noticeOf(t, "run-cl"); got == nil || *got != "Update installed · Restart to update" {
		t.Fatalf("claude notice moved: %v", got)
	}
	empty, current, err := e.svc.markInstalled(context.Background(), "local", "codex", "0.155.1", "0.157.0", e.fence(t, "local"))
	if err != nil || !current || empty != 0 {
		t.Fatalf("a proven empty mark-installed set must be a valid noop: %d %v %v", empty, current, err)
	}
}

func TestAMissingDurableUpdateRowRunsNoCliCommands(t *testing.T) {
	e := newCliEnv(t)
	fake := newFakeRunner([]string{"codex-cli 0.155.1"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "missing-update", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["reason"] != "superseded" {
		t.Fatalf("a missing durable job must stop before using its kind: %v", v)
	}
	if installs, _, reads, _ := fake.counts(); installs != 0 || reads != 0 {
		t.Fatalf("missing row ran %d installs and %d version reads", installs, reads)
	}
}

func TestADurableKindMismatchFailsBeforeAnyCliCommand(t *testing.T) {
	e := newCliEnv(t)
	e.seedRunning(t, "u-kind-mismatch", "local", "codex", "2.1.284", boot())
	fake := newFakeRunner([]string{"2.1.281"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-kind-mismatch", "2.1.284", "claude", ptr(e.fence(t, "local")))
	if v["reason"] != "internal_error" || !strings.Contains(fmt.Sprint(v["error"]), "kind 不一致") {
		t.Fatalf("result = %v", v)
	}
	if installs, _, reads, _ := fake.counts(); installs != 0 || reads != 0 {
		t.Fatalf("kind mismatch ran %d installs and %d version reads", installs, reads)
	}
	if st, stored := e.rowStatus(t, "u-kind-mismatch"); st != "failed" || stored["reason"] != "internal_error" {
		t.Fatalf("row = %s %v, want failed internal_error", st, stored)
	}
}

func TestAHostLockHeldByAnotherInstallerIsAlreadyRunningNotInstallFailed(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedRunning(t, "u-9", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.1"}, nil)
	fake.installErr = &InstallError{Locked: true, Message: "locked pid=4242"}
	v := e.svc.run(context.Background(), fake, "local", "u-9", "0.157.0", "codex", ptr(e.fence(t, "local")))
	if v["reason"] != "already_running" || !strings.Contains(fmt.Sprint(v["error"]), "pid=4242") {
		t.Fatalf("result = %v, want already_running with the lock holder", v)
	}
	if _, _, _, restarts := fake.counts(); restarts != 0 {
		t.Fatalf("restarts = %d, want 0", restarts)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("notice moved: %v", n)
	}
}

func TestAnUpdateWhoseHostWasRepointedMidInstallTouchesNothingOnTheNewTarget(t *testing.T) {
	e := newCliEnv(t)
	host := "cx-347"
	e.hosts.set(host, "target-a")
	e.exec(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p347','/x','b',?,?)", host, db.Now())
	pending := pendingCodex("0.155.1", "0.157.0")
	botID, run := e.codexBotWithNotice(t, "cx-b", pending)
	e.exec(t, "UPDATE bots SET project_id = 'p347' WHERE id = ?", botID)
	e.seedRunning(t, "u-347", host, "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.1", "codex-cli 0.157.0"}, nil)
	fake.installGate = make(chan struct{})
	fake.installHit = make(chan struct{}, 1)
	out := make(chan map[string]any, 1)
	go func() {
		out <- e.svc.run(context.Background(), fake, host, "u-347", "0.157.0", "codex", ptr(e.fence(t, host)))
	}()
	<-fake.installHit
	e.hosts.set(host, "target-b")
	close(fake.installGate)
	v := <-out
	if v["ok"] != false || v["reason"] != "superseded" {
		t.Fatalf("result = %v, want superseded after the repoint", v)
	}
	if _, _, _, restarts := fake.counts(); restarts != 0 {
		t.Fatalf("the new target's codex was restarted %d times", restarts)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("the new target's notice moved: %v", n)
	}
}

func (e *cliEnv) phaseOf(t *testing.T, id string) string {
	t.Helper()
	var phase string
	if err := e.conn.QueryRow("SELECT phase FROM cli_updates WHERE id = ?", id).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	return phase
}

func (e *cliEnv) ddl(t *testing.T, stmt string) {
	t.Helper()
	if _, err := e.plain.Exec(stmt); err != nil {
		t.Fatalf("ddl %s: %v", stmt, err)
	}
}

func (e *cliEnv) failTerminal(t *testing.T) {
	t.Helper()
	e.ddl(t, "CREATE TRIGGER fail_cli_update_terminal BEFORE UPDATE OF status ON cli_updates WHEN NEW.status IN ('done', 'failed') BEGIN SELECT RAISE(ABORT, 'transient terminal write failure'); END")
}

func (e *cliEnv) restoreTerminal(t *testing.T) {
	t.Helper()
	e.ddl(t, "DROP TRIGGER fail_cli_update_terminal")
}

func (e *cliEnv) stampOf(t *testing.T, id string) string {
	t.Helper()
	var s string
	if err := e.conn.QueryRow("SELECT updated_at FROM cli_updates WHERE id = ?", id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *cliEnv) awaitTerminalRetry(t *testing.T, id string) {
	t.Helper()
	e.waitLog(t, "the first failed terminal write", "could not record the cli-update result")
	if ph := e.phaseOf(t, id); ph != "finishing" {
		t.Fatalf("phase = %s, want finishing after the first failed terminal write", ph)
	}
	first := e.stampOf(t, id)
	e.waitLog(t, "the terminal write retry loop", "could not record the cli-update result")
	if got := e.stampOf(t, id); got == first {
		t.Fatalf("the retry loop did not re-run setPhase: updated_at stayed %s", got)
	}
}

func (e *cliEnv) slotHeld(id string) bool {
	for _, r := range e.svc.RunningList(context.Background()) {
		if r["update_id"] == id {
			return true
		}
	}
	return false
}

func TestASuccessfulTerminalWriteIsRetriedBeforeDoneAndReleasesTheSlot(t *testing.T) {
	e := newCliEnv(t)
	e.codexBotWithNotice(t, "cx", pendingCodex("0.155.1", "0.157.0"))
	e.seedRunning(t, "u-finish-ok", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.1", "codex-cli 0.157.0"}, nil)
	fake.restartGate = make(chan struct{})
	fake.restartHit = make(chan struct{}, 1)
	e.logs = captureLogs(t)
	out := make(chan map[string]any, 1)
	go func() {
		out <- e.svc.run(context.Background(), fake, "local", "u-finish-ok", "0.157.0", "codex", ptr(e.fence(t, "local")))
	}()
	<-fake.restartHit
	e.failTerminal(t)
	close(fake.restartGate)
	e.awaitTerminalRetry(t, "u-finish-ok")
	if len(e.events.done()) != 0 {
		t.Fatalf("done must wait for the DB commit: %v", e.events.done())
	}
	if st, _ := e.rowStatus(t, "u-finish-ok"); st != "running" {
		t.Fatalf("row settled before the terminal write committed: %s", st)
	}
	if !e.slotHeld("u-finish-ok") {
		t.Fatal("the host slot must stay held while the terminal write is owed")
	}
	e.restoreTerminal(t)
	v := <-out
	if installs, _, _, _ := fake.counts(); installs != 1 {
		t.Fatalf("the retry reran the installer %d times", installs)
	}
	st, stored := e.rowStatus(t, "u-finish-ok")
	if st != "done" || stored["ok"] != true || stored["update_id"] != v["update_id"] {
		t.Fatalf("row = %s %v, want done matching %v", st, stored, v)
	}
	if done := e.events.done(); len(done) != 1 || done[0]["ok"] != true || done[0]["__row_status"] != "done" {
		t.Fatalf("done events after commit = %v, want exactly the result emitted after the row settled", done)
	}
	if e.slotHeld("u-finish-ok") {
		t.Fatal("the slot must be released after the terminal commit")
	}
}

func TestAFailedTerminalWriteIsRetriedBeforeDoneAndReleasesTheSlot(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedRunning(t, "u-finish-failed", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.1"}, errors.New("curl: (6) Could not resolve host"))
	fake.installGate = make(chan struct{})
	fake.installHit = make(chan struct{}, 1)
	e.logs = captureLogs(t)
	out := make(chan map[string]any, 1)
	go func() {
		out <- e.svc.run(context.Background(), fake, "local", "u-finish-failed", "0.157.0", "codex", ptr(e.fence(t, "local")))
	}()
	<-fake.installHit
	e.failTerminal(t)
	close(fake.installGate)
	e.awaitTerminalRetry(t, "u-finish-failed")
	if len(e.events.done()) != 0 {
		t.Fatalf("failure must wait for the DB commit: %v", e.events.done())
	}
	if st, _ := e.rowStatus(t, "u-finish-failed"); st != "running" || !e.slotHeld("u-finish-failed") {
		t.Fatalf("row/slot settled early: %s held=%v", st, e.slotHeld("u-finish-failed"))
	}
	e.restoreTerminal(t)
	v := <-out
	if v["reason"] != "install_failed" {
		t.Fatalf("result = %v", v)
	}
	if installs, _, _, _ := fake.counts(); installs != 1 {
		t.Fatalf("the retry reran the installer %d times", installs)
	}
	st, stored := e.rowStatus(t, "u-finish-failed")
	if st != "failed" || stored["reason"] != "install_failed" {
		t.Fatalf("row = %s %v, want failed install_failed", st, stored)
	}
	if done := e.events.done(); len(done) != 1 || done[0]["reason"] != "install_failed" || done[0]["__row_status"] != "failed" {
		t.Fatalf("done events = %v, want the failure emitted after the row settled", done)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("notice moved: %v", n)
	}
	if e.slotHeld("u-finish-failed") {
		t.Fatal("the slot must be released after the terminal commit")
	}
}

func TestATerminalCasLossPublishesOnlyTheDurableResult(t *testing.T) {
	e := newCliEnv(t)
	e.codexBotWithNotice(t, "cx", pendingCodex("0.155.1", "0.157.0"))
	e.seedRunning(t, "u-finish-cas", "local", "codex", "0.157.0", boot())
	fake := newFakeRunner([]string{"codex-cli 0.155.1", "codex-cli 0.157.0"}, nil)
	fake.restartGate = make(chan struct{})
	fake.restartHit = make(chan struct{}, 1)
	out := make(chan map[string]any, 1)
	go func() {
		out <- e.svc.run(context.Background(), fake, "local", "u-finish-cas", "0.157.0", "codex", ptr(e.fence(t, "local")))
	}()
	<-fake.restartHit
	durable := map[string]any{"update_id": "u-finish-cas", "host": "local", "kind": "codex",
		"target_version": "0.157.0", "ok": false, "reason": "other_terminalizer", "error": "stored result wins"}
	raw, err := json.Marshal(durable)
	if err != nil {
		t.Fatal(err)
	}
	now := db.Now()
	var n int64
	res, err := e.conn.Exec("UPDATE cli_updates SET status='failed', result=?, updated_at=?, finished_at=? WHERE id=? AND status='running'", string(raw), now, now, "u-finish-cas")
	if err != nil {
		t.Fatal(err)
	}
	n, _ = res.RowsAffected()
	if n != 1 {
		t.Fatalf("durable winner write affected %d rows", n)
	}
	close(fake.restartGate)
	v := <-out
	if v["reason"] != "other_terminalizer" || v["ok"] != false {
		t.Fatalf("a lost CAS must return the durable winner, got %v", v)
	}
	done := e.events.done()
	if len(done) != 1 || done[0]["reason"] != "other_terminalizer" {
		t.Fatalf("only the durable terminal result may be published: %v", done)
	}
	if st, stored := e.rowStatus(t, "u-finish-cas"); st != "failed" || stored["reason"] != "other_terminalizer" {
		t.Fatalf("row = %s %v", st, stored)
	}
}
