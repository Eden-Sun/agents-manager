package remoterollout

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const lines = "one\ntwo\nthr"

func rollout(t *testing.T, body []byte) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	day := filepath.Join(home, "sessions/2026/10/24")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(day, "rollout-x-abc.jsonl"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func fakeSSH(t *testing.T, script string) string {
	t.Helper()
	out, _ := exec.Command("sh", "-c", script).Output()
	return string(out)
}

func read(t *testing.T, home string, offset uint64) *ports.RemoteRollout {
	got, _ := ParseDelta(fakeSSH(t, DeltaScript(home, "abc", offset, TailBytes)))
	return got
}

func same(t *testing.T, got *ports.RemoteRollout, text string, next uint64) {
	t.Helper()
	if got == nil || got.Text != text || got.Next != next {
		t.Fatalf("got %+v, want text %q next %d", got, text, next)
	}
}

func needPython(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
}

func TestTheDeltaReadsWholeLinesFromTheOffsetAndResumesAtNext(t *testing.T) {
	needPython(t)
	home := rollout(t, []byte(lines))
	same(t, read(t, home, 0), "one\ntwo\n", 8)
	same(t, read(t, home, 8), "", 8)
	same(t, read(t, home, 2), "two\n", 8)
	if err := os.WriteFile(filepath.Join(home, "sessions/2026/10/24/rollout-x-abc.jsonl"), []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	same(t, read(t, home, 8), "three\n", 14)
}

func TestAShrunkOrReplacedFileIsReadFromTheStart(t *testing.T) {
	needPython(t)
	same(t, read(t, rollout(t, []byte("new-a\nnew-b\n")), 500), "new-a\nnew-b\n", 12)
}

func bigBody() (string, string) {
	line := strings.Repeat("x", 99) + "\n"
	return line, strings.Repeat(line, 9*1024*1024/len(line))
}

func TestADeltaNeverReadsMoreThanTheCapAndKeepsLineAlignment(t *testing.T) {
	needPython(t)
	line, body := bigBody()
	got := read(t, rollout(t, []byte(body)), 0)
	if got == nil || uint64(len(got.Text)) > TailBytes || !strings.HasPrefix(got.Text, "xxxx") || !strings.HasSuffix(got.Text, "x\n") {
		t.Fatalf("got %d bytes", len(got.Text))
	}
	if got.Next != uint64(len(body)) || len(got.Text)%len(line) != 0 {
		t.Fatalf("next %d, len %d", got.Next, len(got.Text))
	}
}

func TestABadOffsetOrABadChannelIsNoneNotAGuess(t *testing.T) {
	needPython(t)
	home := rollout(t, []byte(lines))
	for _, bad := range []string{"-1", "1x", "+3", " 3"} {
		if _, ok := ParseDelta(fakeSSH(t, Script(home, "abc")+" "+herdr.ShQuote(bad))); ok {
			t.Errorf("%q must be none", bad)
		}
	}
	for _, s := range []string{"nope", "../abc"} {
		if _, ok := ParseDelta(fakeSSH(t, DeltaScript(home, s, 0, TailBytes))); ok {
			t.Errorf("session %q must be none", s)
		}
	}
	for _, out := range []string{"", "AM_ROLLOUT 8", "AM_ROLLOUT x\none\n"} {
		if _, ok := ParseDelta(out); ok {
			t.Errorf("%q must be none", out)
		}
	}
}

func TestAFirstContextReadTransfersAtMostTheContextCap(t *testing.T) {
	needPython(t)
	line, body := bigBody()
	const capBytes = 256 * 1024
	out := fakeSSH(t, DeltaScript(rollout(t, []byte(body)), "abc", 0, capBytes))
	if uint64(len(out)) > capBytes+64 {
		t.Fatalf("transferred %d", len(out))
	}
	got, ok := ParseDelta(out)
	if !ok || got.Next != uint64(len(body)) || len(got.Text)%len(line) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestTheLegacyTailWithoutOffsetIsUnchanged(t *testing.T) {
	needPython(t)
	if out := fakeSSH(t, Script(rollout(t, []byte(lines)), "abc")); out != lines {
		t.Fatalf("out = %q", out)
	}
}

func TestTheTailScriptIsTheRustOne(t *testing.T) {
	raw, err := os.ReadFile("../../../../daemon/src/runners/codex_async_question_tail.py")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, []byte(tailScript)) {
		t.Fatal("codex_async_question_tail.py differs from the Rust copy")
	}
}

type fakeHosts struct {
	connected, current, noFence bool
	remotePath                  string
	isCurrentCalls              int
}

func (h fakeHosts) Fence(_ context.Context, host string) (ports.HostFence, bool, error) {
	return ports.HostFence{HostID: ports.HostID(host), Generation: 1}, !h.noFence, nil
}
func (h fakeHosts) RemotePath(context.Context, ports.HostFence) string { return h.remotePath }
func (h fakeHosts) Connected(context.Context, ports.HostFence) bool    { return h.connected }
func (h *fakeHosts) IsCurrent(context.Context, ports.HostFence) bool {
	h.isCurrentCalls++
	return h.current
}

type fakeExec struct {
	mu   sync.Mutex
	cmds []string
	out  string
	err  error
	res  ports.ExecResult
	hook func(ctx context.Context)
}

func (*fakeExec) PortMode() ports.Mode { return ports.ModeReplay }
func (f *fakeExec) Exec(ctx context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	f.mu.Lock()
	f.cmds = append(f.cmds, cmd)
	res, hook := f.res, f.hook
	res.Stdout = f.out
	f.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	return res, f.err
}
func (*fakeExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return nil
}
func (*fakeExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, nil
}

type env struct {
	t     *testing.T
	store *db.CoreStore
	hosts *fakeHosts
	exec  *fakeExec
	r     *Reader
	ids   map[string]map[string]string
	live  string
	bound bool
	reach bool
	revs  func(db.Bot) string
}

func setup(t *testing.T) *env {
	store, _ := testdb.ShadowStore(t, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','mac-builder-test','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, identity) VALUES ('b','p','home-setting','codex','h','t','cx-test');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at, runtime_identity, native_session_id, launch_rev) VALUES ('r','b','running','idle','pane','2026-01-01T00:00:00.000Z','cx-test','abc','rev:cx-test:{}');`)
	e := &env{t: t, store: store, hosts: &fakeHosts{connected: true, current: true}, exec: &fakeExec{out: "AM_ROLLOUT 8\none\ntwo\n"},
		ids: map[string]map[string]string{"mac-builder-test/cx-test": {"CODEX_HOME": "$HOME/.codex-remote"}}, live: "abc", bound: true, reach: true}
	e.revs = func(b db.Bot) string {
		id := ""
		if b.Identity != nil {
			id = *b.Identity
		}
		return "rev:" + id + ":" + b.EnvJSON
	}
	e.r = New(Deps{Store: store, Hosts: e.hosts, Exec: e.exec, Tasks: appstate.NewBackground(),
		LiveSession: func(context.Context, db.Run, string) (string, bool, bool) { return e.live, e.bound, e.reach },
		IdentityEnv: func(_ context.Context, host, name string) (map[string]string, bool) {
			v, ok := e.ids[host+"/"+name]
			return v, ok
		},
		LaunchRev: func(b db.Bot) string { return e.revs(b) },
	})
	return e
}

func (e *env) bot() db.Bot {
	var b *db.Bot
	_ = e.store.Read(func(q db.CoreConn) (err error) { b, err = db.Fetch[db.Bot](context.Background(), q, "b"); return err })
	return *b
}

func (e *env) run() db.Run {
	var r *db.Run
	_ = e.store.Read(func(q db.CoreConn) (err error) { r, err = db.Fetch[db.Run](context.Background(), q, "r"); return err })
	return *r
}

func sp(s string) *string { return &s }

func TestARunStartedWithoutAnIdentityDoesNotSwitchToTheNewConfiguredIdentity(t *testing.T) {
	e := setup(t)
	bot := e.bot()
	bot.Identity = nil
	run := e.run()
	run.RuntimeIdentity = sp("")
	run.LaunchRev = sp(e.revs(bot))
	bot.Identity = sp("new-identity")
	if got, ok := e.r.homeSetting(context.Background(), bot, run, "mac-builder-test"); !ok || got != "~/.codex" {
		t.Fatalf("got %q %v", got, ok)
	}
	run.LaunchRev = nil
	if _, ok := e.r.homeSetting(context.Background(), bot, run, "mac-builder-test"); ok {
		t.Fatal("no launch snapshot, no home")
	}
}

func TestRemoteHomeUsesThatHostsIdentityThenBotOverride(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	bot, run := e.bot(), e.run()
	if got, ok := e.r.homeSetting(ctx, bot, run, "mac-builder-test"); !ok || got != "$HOME/.codex-remote" {
		t.Fatalf("got %q %v", got, ok)
	}
	if _, ok := e.r.homeSetting(ctx, bot, run, "another-host"); ok {
		t.Fatal("another host does not know the identity")
	}
	bot.EnvJSON = `{"CODEX_HOME":"~/bot override's home"}`
	if _, ok := e.r.homeSetting(ctx, bot, run, "mac-builder-test"); ok {
		t.Fatal("changed env has no proven launch snapshot")
	}
	run.LaunchRev = sp(e.revs(bot))
	if got, ok := e.r.homeSetting(ctx, bot, run, "mac-builder-test"); !ok || got != "~/bot override's home" {
		t.Fatalf("got %q %v", got, ok)
	}
	if !strings.Contains(Script("~/bot override's home", "safe-session"), `'\''`) {
		t.Fatal("the home is shell-quoted")
	}
}

func TestARemoteReadRunsTheDeltaScriptOnlyForTheLiveSession(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	off := uint64(3)
	got, ok, err := e.r.Read(ctx, "r", "b", "abc", &off, 256*1024)
	if err != nil || !ok || got.Text != "one\ntwo\n" || got.Next != 8 {
		t.Fatalf("got %+v %v %v", got, ok, err)
	}
	if len(e.exec.cmds) != 1 || e.exec.cmds[0] != DeltaScript("$HOME/.codex-remote", "abc", 3, 256*1024) {
		t.Fatalf("cmds = %v", e.exec.cmds)
	}
	cases := []struct {
		name string
		edit func()
	}{
		{"bad session", func() {}},
		{"disconnected", func() { e.hosts.connected = false }},
		{"another session bound", func() { e.live = "zzz" }},
		{"herdr unreachable", func() { e.reach = false }},
		{"host moved during the read", func() { e.hosts.current = false }},
		{"ssh failed", func() { e.exec.err = errors.New("ssh") }},
		{"bad output", func() { e.exec.out = "garbage" }},
	}
	for i, c := range cases {
		e.hosts.connected, e.hosts.current, e.live, e.reach, e.exec.err, e.exec.out = true, true, "abc", true, nil, "AM_ROLLOUT 8\none\ntwo\n"
		c.edit()
		session := ports.SessionID("abc")
		if i == 0 {
			session = "../abc"
		}
		if got, ok, err := e.r.Read(ctx, "r", "b", session, nil, 1024); err != nil || ok || got != nil {
			t.Errorf("%s: got %+v %v %v", c.name, got, ok, err)
		}
	}
	e.hosts.connected, e.hosts.current, e.live, e.exec.err, e.exec.out = true, true, "abc", nil, "AM_ROLLOUT 8\none\ntwo\n"
	e.bound = false
	if _, ok, _ := e.r.Read(ctx, "r", "b", "abc", nil, 1024); !ok {
		t.Fatal("an unbound pane falls back to the run's native session")
	}
	if _, ok, _ := e.r.Read(ctx, "missing", "b", "abc", nil, 1024); ok {
		t.Fatal("an unknown run reads nothing")
	}
}
