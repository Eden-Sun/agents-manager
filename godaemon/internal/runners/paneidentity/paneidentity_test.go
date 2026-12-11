package paneidentity

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func idn(name, kind string, dir *string) config.IdentityCfg {
	env := map[string]string{}
	if dir != nil {
		v, _ := quota.ConfigDirVar(kind)
		env[v] = *dir
	}
	return config.IdentityCfg{Name: name, Kind: kind, Env: env}
}

func sp(v string) *string { return &v }

func TestTheEnvironmentIsReadOutOfAPsLineAndTheCommandLineIsNot(t *testing.T) {
	t.Parallel()
	out := "  PID   TT  STAT      TIME COMMAND\n 4924 s026  S+     0:10.72 claude --model opus --settings=NOPE=1 AM_KIND=claude CLAUDE_CONFIG_DIR=/Users/me/.claude-cc2 PATH=/usr/bin\n"
	env := ParsePsEnv(out)
	if env["CLAUDE_CONFIG_DIR"] != "/Users/me/.claude-cc2" || env["AM_KIND"] != "claude" || env["PATH"] != "/usr/bin" || len(env) != 3 {
		t.Fatal(env)
	}
	got := ParsePsEnv("_X9=a lower=b 9A=c A-B=d =e Aa=f A=b=c B= noeq")
	if want := map[string]string{"_X9": "a", "A": "b=c", "B": ""}; len(got) != len(want) || got["_X9"] != "a" || got["A"] != "b=c" || got["B"] != "" {
		t.Fatal(got)
	}
	if _, ok := got["B"]; !ok {
		t.Fatal("an empty value is still a variable")
	}
	if PsCmd(4924) != "ps eww -p 4924 2>/dev/null" {
		t.Fatal(PsCmd(4924))
	}
}

func TestATrailingSlashOrAPrivatePrefixIsTheSameDirectory(t *testing.T) {
	t.Parallel()
	if NormDir("/tmp/x/") != NormDir("/private/tmp/x") || NormDir("/Users/me/.claude-cc2//") != "/Users/me/.claude-cc2" {
		t.Fatal(NormDir("/tmp/x/"), NormDir("/private/tmp/x"))
	}
	for in, want := range map[string]string{"": "/", "/": "/", "  /a/ ": "/a", "/private": "/private", "/privatex/a": "/privatex/a", "/private/": ""} {
		if want == "" {
			want = "/"
		}
		if got := NormDir(in); got != want {
			t.Fatalf("%q = %q, want %q", in, got, want)
		}
	}
}

func TestTheAccountDirectoryNamesTheIdentityItBelongsTo(t *testing.T) {
	t.Parallel()
	ids := []config.IdentityCfg{idn("cc1", "claude", sp("$HOME/.claude-ccompany")), idn("cc2", "claude", sp("~/.claude-cc2")), idn("dup", "claude", sp("~/.claude-cc2"))}
	v := "CLAUDE_CONFIG_DIR"
	for _, c := range []struct {
		kind, v, dir, want string
		ok                 bool
	}{
		{"claude", v, "/Users/me/.claude-cc2/", "cc2", true},
		{"claude", v, "/Users/me/.claude-ccompany", "cc1", true},
		{"claude", v, "/Users/me/.claude-other", "", false},
		{"codex", "CODEX_HOME", "/Users/me/.claude-cc2", "", false},
		{"claude", "CODEX_HOME", "/Users/me/.claude-cc2", "", false},
	} {
		if got, ok := IdentityNamed(ids, c.kind, c.v, "/Users/me", c.dir); got != c.want || ok != c.ok {
			t.Fatalf("%+v = %q %v", c, got, ok)
		}
	}
}

func TestTheDefaultAccountDirectoryOrNoVariableIsTheEmptyEnvIdentity(t *testing.T) {
	t.Parallel()
	v, h := "CLAUDE_CONFIG_DIR", "/Users/me"
	ids := []config.IdentityCfg{idn("cc0", "claude", nil), idn("cc1", "claude", sp("$HOME/.claude-ccompany"))}
	for _, c := range []struct {
		ids  []config.IdentityCfg
		dir  *string
		want string
		ok   bool
	}{
		{ids, sp("/Users/me/.claude"), "cc0", true},
		{ids, sp("/Users/me/.claude/"), "cc0", true},
		{ids, nil, "cc0", true},
		{ids, sp("/Users/me/.claude-ccompany"), "cc1", true},
		{ids, sp("/Users/me/.claude-other"), "", false},
		{ids[1:], nil, "", true},
		{append([]config.IdentityCfg{idn("cx0", "codex", nil)}, ids[1:]...), nil, "", true},
	} {
		if got, ok := ChildIdentity(c.ids, "claude", v, h, c.dir); got != c.want || ok != c.ok {
			t.Fatalf("%v = %q %v, want %q %v", c.dir, got, ok, c.want, c.ok)
		}
	}
}

func TestAnAgyChildIsMatchedByItsHome(t *testing.T) {
	t.Parallel()
	ids := []config.IdentityCfg{{Name: "ag0", Kind: "agy", Env: map[string]string{}}, {Name: "ag2", Kind: "agy", Env: map[string]string{"HOME": "$HOME/.agy-ag2"}}}
	if v, ok := quota.ConfigDirVar("agy"); v != "HOME" || !ok {
		t.Fatal(v)
	}
	for dir, want := range map[string]string{"/home/u/.agy-ag2": "ag2", "/home/u": "ag0"} {
		if got, ok := ChildIdentity(ids, "agy", "HOME", "/home/u", sp(dir)); got != want || !ok {
			t.Fatal(dir, got, ok)
		}
	}
	if _, ok := ChildIdentity(ids, "agy", "HOME", "/home/u", sp("/elsewhere")); ok {
		t.Fatal("an unknown directory keeps the inherited identity")
	}
}

func TestAChildOnItsKindsDefaultDirectoryIsTheDefaultAccountNotUnknown(t *testing.T) {
	t.Parallel()
	agy := []config.IdentityCfg{{Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "$HOME/.agy-"}}}
	codex := []config.IdentityCfg{{Name: "cx1", Kind: "codex", Env: map[string]string{"CODEX_HOME": "$HOME/.codex-cx1"}}}
	for _, c := range []struct {
		ids     []config.IdentityCfg
		kind, v string
		home    string
		dir     *string
		want    string
		ok      bool
	}{
		{agy, "agy", "HOME", "/Users/m4p", sp("/Users/m4p"), "", true},
		{agy, "agy", "HOME", "/Users/m4p", sp("/Users/m4p/.agy-"), "ag1", true},
		{agy, "agy", "HOME", "/Users/m4p", sp("/Users/m4p/.agy-ag9"), "", false},
		{codex, "codex", "CODEX_HOME", "/home/u", sp("/home/u/.codex"), "", true},
		{codex, "codex", "CODEX_HOME", "/home/u", nil, "", true},
		{nil, "grok", "GROK_HOME", "/home/u", nil, "", true},
		{nil, "grok", "GROK_HOME", "/home/u", sp("/home/u/.grok-x"), "", false},
		{nil, "grok", "GROK_HOME", "/home/u", sp("/home/u"), "", false},
	} {
		if got, ok := ChildIdentity(c.ids, c.kind, c.v, c.home, c.dir); got != c.want || ok != c.ok {
			t.Fatalf("%s %v = %q %v", c.kind, c.dir, got, ok)
		}
	}
}

func TestLinuxRealPsEwwShowsTheEnvironmentOfOurOwnProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("procps only")
	}
	child := exec.Command("sleep", "30")
	child.Env = append(os.Environ(), "CLAUDE_CONFIG_DIR=/home/u/.claude-cc2")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("/bin/sh", "-c", PsCmd(int64(child.Process.Pid))).Output()
	_ = child.Process.Kill()
	_ = child.Wait()
	if env := ParsePsEnv(string(out)); env["CLAUDE_CONFIG_DIR"] != "/home/u/.claude-cc2" {
		t.Fatal(string(out))
	}
}

func TestAProbeIsAskedOncePerPaneAndAFailedOneIsRetried(t *testing.T) {
	t.Parallel()
	p := NewProbes()
	if ProbeKey("h", "b", "p") != "h\x01b\x01p" || !p.Due("h", "b", "p") {
		t.Fatal(ProbeKey("h", "b", "p"))
	}
	token, ok := p.Begin("h", "b", "p")
	if !ok || token != 1 || p.Due("h", "b", "p") {
		t.Fatal(token, ok)
	}
	if _, again := p.Begin("h", "b", "p"); again {
		t.Fatal("a probe in flight is not claimed twice")
	}
	p.Release("h", "b", "p", token+1)
	if p.Due("h", "b", "p") || p.Mark("h", "b", "p", token+1) {
		t.Fatal("someone else's token neither releases nor completes the claim")
	}
	p.Release("h", "b", "p", token)
	if !p.Due("h", "b", "p") || p.Mark("h", "b", "p", token) {
		t.Fatal("a released claim is retryable and can no longer be completed")
	}
	second, ok := p.Begin("h", "b", "p")
	if !ok || second != 2 || !p.Mark("h", "b", "p", second) || p.Due("h", "b", "p") {
		t.Fatal(second, ok)
	}
	if _, again := p.Begin("h", "b", "p"); again {
		t.Fatal("a settled pane is not probed again")
	}
	p.Reset("h", "b", "p")
	if !p.Due("h", "b", "p") {
		t.Fatal("a kind change asks again")
	}
	busy, _ := p.Begin("h", "b", "p")
	p.Reset("h", "b", "p")
	if !p.Due("h", "b", "p") || p.Mark("h", "b", "p", busy) {
		t.Fatal("reset also drops the claim in flight")
	}
}

func TestHostAndBotCleanupOnlyDropTheirOwnProbes(t *testing.T) {
	t.Parallel()
	p := NewProbes()
	settle := func(host, bot, pane string) {
		token, _ := p.Begin(host, bot, pane)
		p.Mark(host, bot, pane, token)
	}
	settle("h", "b1", "p")
	settle("h2", "b1", "p")
	settle("h", "b2", "p")
	p.Begin("h", "b3", "p")
	p.Begin("h2", "b3", "p")
	p.ResetHost("h")
	if !p.Due("h", "b1", "p") || !p.Due("h", "b2", "p") || !p.Due("h", "b3", "p") || p.Due("h2", "b1", "p") || p.Due("h2", "b3", "p") {
		t.Fatal("only the replaced host forgets")
	}
	settle("h", "b1", "p")
	settle("h", "b2", "p")
	p.Begin("h", "b3", "p")
	p.RetainBots([]string{"b1"})
	if p.Due("h", "b1", "p") || p.Due("h2", "b1", "p") || !p.Due("h", "b2", "p") || !p.Due("h", "b3", "p") || !p.Due("h2", "b3", "p") {
		t.Fatal("only live bots keep their probe records")
	}
	p.done["broken"] = struct{}{}
	p.inFlight["broken"] = 9
	p.RetainBots([]string{"b1", "broken"})
	if len(p.done) != 2 || len(p.inFlight) != 0 {
		t.Fatalf("%v %v", p.done, p.inFlight)
	}
}

type fakeHosts struct {
	fence      *ports.HostFence
	home       string
	homeErr    error
	current    []bool
	currentErr error
	asked      int
	gate       sync.RWMutex
	mu         sync.Mutex
	superseded bool
}

func (h *fakeHosts) reconnect() {
	h.gate.Lock()
	defer h.gate.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.superseded = true
}

func (h *fakeHosts) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	h.gate.RLock()
	defer h.gate.RUnlock()
	if ok, err := h.IsCurrent(ctx, fence); err != nil || !ok {
		return false, err
	}
	return true, fn(ctx)
}

func (h *fakeHosts) Fence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return h.fence, nil
}

func (h *fakeHosts) IsCurrent(context.Context, ports.HostFence) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked++
	if h.superseded {
		return false, nil
	}
	if h.currentErr != nil {
		return false, h.currentErr
	}
	if h.asked <= len(h.current) {
		return h.current[h.asked-1], nil
	}
	return true, nil
}

func (h *fakeHosts) Home(context.Context, ports.HostFence) (string, error) { return h.home, h.homeErr }

type fixedProcEnv struct {
	reads  int
	pids   []int64
	env    map[string]string
	none   bool
	onRead func()
}

func (p *fixedProcEnv) EnvOf(_ context.Context, _ string, pid int64) (map[string]string, bool) {
	p.reads++
	if p.onRead != nil {
		p.onRead()
	}
	p.pids = append(p.pids, pid)
	return p.env, !p.none
}

type fakeIdentities struct {
	lists [][]config.IdentityCfg
	calls int
}

func (i *fakeIdentities) IdentitiesForHost(context.Context, string) []config.IdentityCfg {
	i.calls++
	if i.calls <= len(i.lists) {
		return i.lists[i.calls-1]
	}
	return i.lists[len(i.lists)-1]
}

type fakeAdmit struct {
	asked    []string
	released int
	waiting  func()
}

func (a *fakeAdmit) Admit(_ context.Context, host, kind, identity string) (func(), bool) {
	a.asked = append(a.asked, host+"/"+kind+"/"+identity)
	if a.waiting != nil {
		a.waiting()
	}
	if strings.TrimSpace(identity) == "" {
		return nil, false
	}
	return func() { a.released++ }, true
}

type fakeEvents struct {
	kinds  []string
	status []string
}

func (e *fakeEvents) Emit(_ context.Context, kind string, payload any) error {
	e.kinds = append(e.kinds, kind+":"+payload.(map[string]any)["bot_id"].(string))
	return nil
}

func (e *fakeEvents) EmitBotStatus(_ context.Context, botID string) {
	e.status = append(e.status, botID)
}

type syncEnv struct {
	t      *testing.T
	store  *db.CoreStore
	raw    *sql.DB
	s      *Service
	hosts  *fakeHosts
	proc   *fixedProcEnv
	ids    *fakeIdentities
	admit  *fakeAdmit
	events *fakeEvents
	bot    db.Bot
	pid    int64
}

const syncSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p', '/tmp', 'p', 'far', '2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at, managed_by, identity)
  VALUES ('kid', 'p', 'kid', 'claude', '[]', 0, 1, 'tok', '2026-01-01T00:00:00.000Z', 'child', 'cc1');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r1', 'kid', 'running', 'idle', 'w1:p1', '2026-01-01T00:00:00.000Z');
`

func newSyncEnv(t *testing.T) *syncEnv {
	t.Helper()
	t.Parallel()
	store, path := testdb.ShadowStore(t, syncSeed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	e := &syncEnv{
		t: t, store: store, raw: raw, pid: 901,
		hosts: &fakeHosts{fence: &ports.HostFence{HostID: "far", Generation: 1}, home: "/home/remote-child"},
		proc:  &fixedProcEnv{env: map[string]string{"CLAUDE_CONFIG_DIR": "/home/remote-child/.claude-cc2"}},
		ids: &fakeIdentities{lists: [][]config.IdentityCfg{{
			{Name: "cc1", Kind: "claude", Host: "far", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1"}},
			{Name: "cc2", Kind: "claude", Host: "far", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc2"}},
		}}},
		admit: &fakeAdmit{}, events: &fakeEvents{},
	}
	e.s, err = New(e.deps())
	if err != nil {
		t.Fatal(err)
	}
	e.bot = e.load()
	return e
}

func (e *syncEnv) deps() Deps {
	return Deps{Store: e.store, Hosts: e.hosts, ProcEnv: e.proc, Identities: e.ids, Admit: e.admit, Events: e.events, Status: e.events, Probes: NewProbes()}
}

func (e *syncEnv) load() db.Bot {
	e.t.Helper()
	var bot *db.Bot
	if err := e.store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](context.Background(), q, "kid")
		return err
	}); err != nil || bot == nil {
		e.t.Fatal(err)
	}
	return *bot
}

func (e *syncEnv) exec(stmt string, args ...any) {
	e.t.Helper()
	if _, err := e.raw.Exec(stmt, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *syncEnv) runIdentity() any {
	e.t.Helper()
	var got sql.NullString
	if err := e.raw.QueryRow("SELECT runtime_identity FROM runs WHERE id='r1'").Scan(&got); err != nil {
		e.t.Fatal(err)
	}
	if !got.Valid {
		return nil
	}
	return got.String
}

func (e *syncEnv) identity() string {
	if id := e.load().Identity; id != nil {
		return *id
	}
	return "<nil>"
}

func (e *syncEnv) sync() {
	e.s.SyncChildIdentity(context.Background(), "far", e.bot, "w1:p1", &e.pid)
}

func (e *syncEnv) due() bool { return e.s.ProbeDue("far", "kid", "w1:p1") }

func TestChildIdentityWaitsForRemoteHomeAndRetriesAfterRecovery(t *testing.T) {
	e := newSyncEnv(t)
	e.hosts.homeErr = errors.New("injected remote HOME read failure")
	e.sync()
	if e.identity() != "cc1" || !e.due() || e.proc.reads != 0 {
		t.Fatal("an unreadable HOME leaves the inherited identity, stays retryable and reads no pane env")
	}
	e.hosts.homeErr = nil
	e.sync()
	if e.identity() != "cc2" || e.due() || e.proc.reads != 1 || e.runIdentity() != "cc2" {
		t.Fatal(e.identity(), e.due(), e.proc.reads, e.runIdentity())
	}
	if !slices.Equal(e.events.kinds, []string{"bot_changed:kid"}) || !slices.Equal(e.events.status, []string{"kid"}) ||
		!slices.Equal(e.admit.asked, []string{"far/claude/cc2"}) || e.admit.released != 1 || !slices.Equal(e.proc.pids, []int64{901}) {
		t.Fatalf("%+v %+v %+v", e.events, e.admit, e.proc.pids)
	}
	e.sync()
	if e.proc.reads != 1 {
		t.Fatal("a settled pane costs no second read")
	}
}

func TestReplacingAHostReprobesAChildWithTheSamePaneID(t *testing.T) {
	e := newSyncEnv(t)
	e.proc.env = map[string]string{"CLAUDE_CONFIG_DIR": "/home/remote-child/.claude-cc1"}
	e.sync()
	if e.proc.reads != 1 || e.identity() != "cc1" || e.runIdentity() != "cc1" || len(e.events.kinds) != 0 || e.due() {
		t.Fatal(e.proc.reads, e.identity(), e.runIdentity(), e.events.kinds)
	}
	e.s.deps.Probes.ResetHost("far")
	e.hosts.fence = &ports.HostFence{HostID: "far", Generation: 2}
	e.proc.env = map[string]string{"CLAUDE_CONFIG_DIR": "/home/remote-child/.claude-cc2"}
	e.pid = 902
	e.sync()
	if e.identity() != "cc2" || e.proc.reads != 2 {
		t.Fatalf("the replacement host is sampled despite the reused pane id: %s %d", e.identity(), e.proc.reads)
	}
	if e.runIdentity() != "cc1" || len(e.events.status) != 1 {
		t.Fatal("a run that already carries an identity is not restamped")
	}
}

func TestAHostReplacedWhileTheWriteWaitsForAdmissionCannotOvertakeIt(t *testing.T) {
	e := newSyncEnv(t)
	replaced := make(chan struct{})
	overtook := false
	e.admit.waiting = func() {
		go func() {
			e.hosts.reconnect()
			close(replaced)
		}()
		select {
		case <-replaced:
			overtook = true
		case <-time.After(200 * time.Millisecond):
		}
	}
	e.sync()
	if overtook {
		t.Fatalf("the host moved to its next generation between the currency check and the writes; the stale probe then wrote bot=%s run=%v", e.identity(), e.runIdentity())
	}
	<-replaced
	if e.identity() != "cc2" || e.runIdentity() != "cc2" || e.due() {
		t.Fatal("the writes finished under the generation they were checked against", e.identity(), e.runIdentity())
	}
}

func TestAProbeThatFinishesAfterItsHostWasReplacedWritesNothing(t *testing.T) {
	e := newSyncEnv(t)
	e.proc.onRead = e.hosts.reconnect
	e.sync()
	if e.identity() != "cc1" || e.runIdentity() != nil || len(e.admit.asked) != 0 || len(e.events.kinds) != 0 || len(e.events.status) != 0 {
		t.Fatal("a superseded probe must not stamp the run or the bot", e.identity(), e.runIdentity(), e.admit.asked)
	}
	if !e.due() {
		t.Fatal("the replacement host still has to be sampled")
	}
}

func TestAFailedRunIdentityWriteIsRetriedWithoutRestartingTheChild(t *testing.T) {
	e := newSyncEnv(t)
	e.exec("CREATE TRIGGER fail_run_identity BEFORE UPDATE OF runtime_identity ON runs WHEN OLD.bot_id = 'kid' BEGIN SELECT RAISE(ABORT, 'injected run identity failure'); END")
	e.sync()
	if !e.due() || e.identity() != "cc1" || e.runIdentity() != nil || len(e.events.kinds)+len(e.events.status) != 0 || e.admit.released != 1 {
		t.Fatal("a failed run write stays retryable and writes nothing")
	}
	e.exec("DROP TRIGGER fail_run_identity")
	e.sync()
	if e.identity() != "cc2" || e.runIdentity() != "cc2" || e.due() {
		t.Fatal(e.identity(), e.runIdentity())
	}
}

func TestAFailedBotIdentityWriteIsRetriedWithoutRestartingTheChild(t *testing.T) {
	e := newSyncEnv(t)
	e.exec("CREATE TRIGGER fail_bot_identity BEFORE UPDATE OF identity ON bots WHEN OLD.id = 'kid' BEGIN SELECT RAISE(ABORT, 'injected bot identity failure'); END")
	e.sync()
	if !e.due() || e.identity() != "cc1" || e.runIdentity() != "cc2" || len(e.events.kinds) != 0 {
		t.Fatal("a failed bot write stays retryable; the run stamp already landed")
	}
	e.exec("DROP TRIGGER fail_bot_identity")
	e.sync()
	if e.identity() != "cc2" || e.runIdentity() != "cc2" || e.due() || !slices.Equal(e.events.kinds, []string{"bot_changed:kid"}) || len(e.events.status) != 1 {
		t.Fatal(e.identity(), e.runIdentity(), e.events)
	}
}

func TestOnlyAChildWithAKnownKindAndAPidIsProbed(t *testing.T) {
	e := newSyncEnv(t)
	zero, neg := int64(0), int64(-3)
	user, odd := e.bot, e.bot
	user.ManagedBy = "user"
	odd.Kind = "mystery"
	for _, c := range []struct {
		bot db.Bot
		pid *int64
	}{{user, &e.pid}, {odd, &e.pid}, {e.bot, nil}, {e.bot, &zero}, {e.bot, &neg}} {
		e.s.SyncChildIdentity(context.Background(), "far", c.bot, "w1:p1", c.pid)
	}
	if e.proc.reads != 0 || !e.due() || e.identity() != "cc1" {
		t.Fatal("nothing is read for a user bot, an unknown kind or a missing pid")
	}
	e.s.deps.Probes.Begin("far", "kid", "w1:p1")
	e.sync()
	if e.proc.reads != 0 {
		t.Fatal("a probe in flight suppresses a concurrent pass")
	}
	e.s.ResetProbe("far", "kid", "w1:p1")
	if !e.due() {
		t.Fatal("reset")
	}
}

func TestATransientFailureLeavesTheProbeDue(t *testing.T) {
	for name, breakIt := range map[string]func(e *syncEnv){
		"no fence":             func(e *syncEnv) { e.hosts.fence = nil },
		"stale before reading": func(e *syncEnv) { e.hosts.current = []bool{false} },
		"authority unreadable": func(e *syncEnv) { e.hosts.currentErr = errors.New("down") },
		"env unreadable":       func(e *syncEnv) { e.proc.none = true },
		"no identities of this kind yet": func(e *syncEnv) {
			e.ids.lists = [][]config.IdentityCfg{{{Name: "cx1", Kind: "codex", Env: map[string]string{}}}}
		},
		"stale before writing": func(e *syncEnv) { e.hosts.current = []bool{true, false} },
		"identity deleted while admitted": func(e *syncEnv) {
			e.ids.lists = append(e.ids.lists, []config.IdentityCfg{{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1"}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSyncEnv(t)
			breakIt(e)
			e.sync()
			if !e.due() || e.identity() != "cc1" || e.runIdentity() != nil || len(e.events.kinds)+len(e.events.status) != 0 {
				t.Fatal(e.due(), e.identity(), e.runIdentity(), e.events)
			}
			if (name == "no fence" || name == "stale before reading" || name == "authority unreadable") && e.proc.reads != 0 {
				t.Fatal("the pane env is not read without a current host")
			}
			if name == "identity deleted while admitted" && e.admit.released != 1 {
				t.Fatal("the admission is released")
			}
		})
	}
}

func TestAnUnknownOrDefaultAccountSettlesWithoutRewritingTheBot(t *testing.T) {
	e := newSyncEnv(t)
	e.proc.env = map[string]string{"CLAUDE_CONFIG_DIR": "/home/remote-child/.claude-other"}
	e.sync()
	if e.due() || e.identity() != "cc1" || e.runIdentity() != nil || len(e.admit.asked) != 0 {
		t.Fatal("no identity owns the directory: the inherited one is kept and the pane is settled")
	}
	e.s.ResetProbe("far", "kid", "w1:p1")
	e.proc.env = map[string]string{"PATH": "/usr/bin"}
	e.sync()
	if e.due() || e.identity() != "cc1" || e.runIdentity() != "" || len(e.events.kinds) != 0 || !slices.Equal(e.events.status, []string{"kid"}) {
		t.Fatalf("the default account is recorded on the run only: %s %v %+v", e.identity(), e.runIdentity(), e.events)
	}
	if !slices.Equal(e.admit.asked, []string{"far/claude/"}) || e.admit.released != 0 || e.ids.calls != 2 {
		t.Fatalf("the default account never enters the identity fence: %+v %d", e.admit, e.ids.calls)
	}
	e.s.ResetProbe("far", "kid", "w1:p1")
	e.exec("UPDATE runs SET runtime_identity=NULL, pane_id='w1:other'")
	e.proc.env = map[string]string{"CLAUDE_CONFIG_DIR": "/home/remote-child/.claude-cc1/"}
	e.sync()
	if e.due() || e.runIdentity() != nil || len(e.events.kinds) != 0 || len(e.events.status) != 1 {
		t.Fatal("the same identity settles without a bot write; a run in another pane is not stamped")
	}
	e.s.ResetProbe("far", "kid", "w1:p1")
	e.exec("UPDATE runs SET pane_id='w1:p1', state='exited'")
	e.sync()
	if e.runIdentity() != nil {
		t.Fatal("an ended run is not stamped")
	}
	e.s.ResetProbe("far", "kid", "w1:p1")
	e.ids.calls = 0
	e.ids.lists = [][]config.IdentityCfg{{{Name: "agy", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc2"}}}, {}}
	e.proc.env = map[string]string{"CLAUDE_CONFIG_DIR": "/home/remote-child/.claude-cc2"}
	e.sync()
	if e.identity() != "agy" {
		t.Fatalf("the built-in agy name is always a known identity: %s", e.identity())
	}
}

func TestPsProcEnvRunsPsThroughTheHostExecPort(t *testing.T) {
	t.Parallel()
	log := portstest.NewCallLog()
	ex := portstest.NewFakeHostExecPort(log)
	hosts := &fakeHosts{fence: &ports.HostFence{HostID: "far", Generation: 1}}
	reader := PsProcEnv{Hosts: hosts, Exec: ex}
	ex.SetExecResult(PsCmd(7), ports.ExecResult{Stdout: " 7 s0 S 0:00 claude CLAUDE_CONFIG_DIR=/h/.claude-cc2\n"})
	if env, ok := reader.EnvOf(context.Background(), "far", 7); !ok || env["CLAUDE_CONFIG_DIR"] != "/h/.claude-cc2" {
		t.Fatal(env, ok)
	}
	ex.SetExecResult(PsCmd(8), ports.ExecResult{Stdout: " 8 s0 S 0:00 claude A=b\n", ExitCode: 1})
	ex.SetExecResult(PsCmd(9), ports.ExecResult{Stdout: "  PID TT STAT TIME COMMAND\n"})
	for _, pid := range []int64{8, 9, 10} {
		if env, ok := reader.EnvOf(context.Background(), "far", pid); ok {
			t.Fatalf("pid %d: %v", pid, env)
		}
	}
	hosts.fence = nil
	if _, ok := reader.EnvOf(context.Background(), "far", 7); ok {
		t.Fatal("no host, no read")
	}
}

func TestAnIncompleteServiceFailsClosed(t *testing.T) {
	e := newSyncEnv(t)
	for i, strip := range []func(*Deps){
		func(d *Deps) { d.Store = nil }, func(d *Deps) { d.Hosts = nil }, func(d *Deps) { d.ProcEnv = nil }, func(d *Deps) { d.Identities = nil },
		func(d *Deps) { d.Admit = nil }, func(d *Deps) { d.Events = nil }, func(d *Deps) { d.Status = nil }, func(d *Deps) { d.Probes = nil },
	} {
		deps := e.deps()
		strip(&deps)
		if s, err := New(deps); !errors.Is(err, ErrNotReady) || s != nil {
			t.Fatalf("case %d: %v", i, err)
		}
	}
}

func TestPaneIdentityMatchesTheRustCoreVerbatim(t *testing.T) {
	t.Parallel()
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	rust := read("../../../../daemon/src/runners/pane_identity.rs") + read("../../../../crates/am-base/src/pane_identity.rs")
	for name, want := range map[string]string{
		"sqlStampRunIdentity": sqlStampRunIdentity, "sqlSetBotIdentity": sqlSetBotIdentity,
		"ps": `format!("ps eww -p {pid} 2>/dev/null")`, "key": `format!("{host}\u{1}{bot_id}\u{1}{pane_id}")`,
		"private": `d.starts_with("/private/")`, "claude default": `"claude" => Some("~/.claude")`, "codex default": `"codex" => Some("~/.codex")`,
		"agy default": `"agy" => Some("~")`, "child only": `bot.managed_by != "child"`, "event": `app.emit("bot_changed", json!({"bot_id": bot.id}))`,
		"first token": "AtomicU64::new(1)",
	} {
		if !strings.Contains(rust, want) {
			t.Errorf("%s is no longer in the Rust core: %q", name, want)
		}
	}
}
