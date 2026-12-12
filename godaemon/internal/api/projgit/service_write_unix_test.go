//go:build unix

package projgit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	probeArgs     = "'status' '--porcelain=v2' '--branch'"
	plainArgs     = "'status' '--porcelain'"
	addArgs       = "'add' '-A'"
	pushArgs      = "'push'"
	firstPushArgs = "'push' '-u' 'origin' 'HEAD'"
	pullArgs      = "'pull' '--rebase' '--no-autostash'"
)

type liveAuth struct{ *portstest.FakeHostAuthority }

func (liveAuth) PortMode() ports.Mode { return ports.ModeLive }

type gitCall struct {
	args   string
	budget time.Duration
}

type gitExec struct {
	*hostexec.Port
	dir    string
	mu     sync.Mutex
	calls  []gitCall
	fences []uint64
	before func(args string) (ports.ExecResult, error, bool)
	after  func(args string)
	budget time.Duration
}

func (e *gitExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	_, args, _ := strings.Cut(cmd, "git -C "+hosts.SHQuote(e.dir)+" ")
	budget, _ := ports.ExecBudget(ctx)
	e.mu.Lock()
	e.calls = append(e.calls, gitCall{args, budget})
	e.fences = append(e.fences, fence.Generation)
	e.mu.Unlock()
	if e.before != nil {
		if res, err, stop := e.before(args); stop {
			return res, err
		}
	}
	if e.budget > 0 {
		ctx = ports.WithExecBudget(ctx, e.budget)
	}
	res, err := e.Port.Exec(ctx, fence, cmd, stdin)
	if e.after != nil {
		e.after(args)
	}
	return res, err
}

func (e *gitExec) ran() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []string{}
	for _, c := range e.calls {
		out = append(out, c.args)
	}
	return out
}

func (e *gitExec) forget() {
	e.mu.Lock()
	e.calls = nil
	e.fences = nil
	e.mu.Unlock()
}

func (e *gitExec) fenceGens() []uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]uint64(nil), e.fences...)
}

type gitWorld struct {
	svc    *Service
	exec   *gitExec
	dir    string
	remote string
	base   string
}

func rawGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func put(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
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

func newGitWorld(t *testing.T) *gitWorld {
	t.Helper()
	base := t.TempDir()
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "home", "xdg"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(base, "home", "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("LC_ALL", "C")
	put(t, filepath.Join(base, "home", "gitconfig"), "[user]\n\tname = Tester\n\temail = tester@example.invalid\n[init]\n\tdefaultBranch = main\n", 0o600)
	w := &gitWorld{base: base, dir: filepath.Join(base, "it's a repo"), remote: filepath.Join(base, "remote.git")}
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, ro := testdb.Fresh(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','"+strings.ReplaceAll(w.dir, "'", "''")+"','p','local','t')")
	auth := portstest.NewFakeHostAuthority(portstest.NewCallLog())
	auth.SetLive(hosts.LocalHost, 0)
	w.exec = &gitExec{Port: hostexec.New(hostexec.Config{}), dir: w.dir}
	svc, err := New(Deps{DB: ro, Auth: liveAuth{auth}, Exec: w.exec, Remote: func(ports.HostID) (hosts.HostCfg, bool) { return hosts.HostCfg{}, false }})
	if err != nil {
		t.Fatal(err)
	}
	w.svc = svc
	return w
}

func newGitRepo(t *testing.T) *gitWorld {
	t.Helper()
	w := newGitWorld(t)
	rawGit(t, w.base, "init", "-q", "--bare", w.remote)
	rawGit(t, w.dir, "init", "-q")
	put(t, filepath.Join(w.dir, "a.txt"), "one\n", 0o600)
	rawGit(t, w.dir, "add", "-A")
	rawGit(t, w.dir, "commit", "-qm", "first")
	rawGit(t, w.dir, "remote", "add", "origin", w.remote)
	return w
}

func (w *gitWorld) publish(t *testing.T) {
	t.Helper()
	rawGit(t, w.dir, "push", "-q", "-u", "origin", "HEAD")
}

func (w *gitWorld) colleaguePushes(t *testing.T, name string) {
	t.Helper()
	clone := filepath.Join(w.base, "colleague-"+name)
	rawGit(t, w.base, "clone", "-q", w.remote, clone)
	put(t, filepath.Join(clone, name), "theirs\n", 0o600)
	rawGit(t, clone, "add", "-A")
	rawGit(t, clone, "commit", "-qm", "theirs "+name)
	rawGit(t, clone, "push", "-q")
}

func wantUpstream(t *testing.T, err error, part string) {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !strings.Contains(lc.Message, part) {
		t.Fatalf("want an upstream error about %q, got %v", part, err)
	}
}

func wantConflict(t *testing.T, err error, reason string) map[string]any {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != reason {
		t.Fatalf("want conflict %s, got %v", reason, err)
	}
	return lc.Body
}

func wantRan(t *testing.T, w *gitWorld, want ...string) {
	t.Helper()
	if got := w.exec.ran(); !reflect.DeepEqual(got, append([]string{}, want...)) {
		t.Fatalf("git calls:\n got %q\nwant %q", got, want)
	}
}

func wantNoLock(t *testing.T, w *gitWorld) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(w.dir, ".git", "index.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("index.lock was left behind: %v", err)
	}
	rawGit(t, w.dir, "fsck", "--strict")
}

func TestAFailedStatusProbeIsAnErrorAndStopsTheWrite(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	_, err := w.svc.Commit(ctx, "p1", "message")
	wantUpstream(t, err, "not a git repository")
	wantRan(t, w, plainArgs)
	w.exec.forget()
	_, err = w.svc.Push(ctx, "p1")
	wantUpstream(t, err, "not a git repository")
	wantRan(t, w, probeArgs)

	w = newGitRepo(t)
	put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
	w.exec.before = func(string) (ports.ExecResult, error, bool) {
		return ports.ExecResult{}, errors.New("transport disconnected"), true
	}
	_, err = w.svc.Commit(ctx, "p1", "message")
	wantUpstream(t, err, "transport disconnected")
	_, err = w.svc.Push(ctx, "p1")
	wantUpstream(t, err, "transport disconnected")
	wantRan(t, w, plainArgs, probeArgs)
	if got := rawGit(t, w.dir, "log", "--format=%s"); got != "first" {
		t.Fatalf("a failed probe must not commit: %q", got)
	}
}

func TestCommitRefusesAnEmptyMessageAndACleanTreeAndRecordsEverythingElse(t *testing.T) {
	ctx := context.Background()
	w := newGitRepo(t)
	var lc *ports.LcError
	if _, err := w.svc.Commit(ctx, "p1", " \n\t"); !errors.As(err, &lc) || lc.Kind != ports.LcBad {
		t.Fatalf("an empty message is a bad request: %v", err)
	}
	wantRan(t, w)
	_, err := w.svc.Commit(ctx, "p1", "nothing")
	wantConflict(t, err, "nothing_to_commit")
	wantRan(t, w, plainArgs)
	w.exec.forget()

	put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
	put(t, filepath.Join(w.dir, "sub", "new file.txt"), "new\n", 0o600)
	msg := "fix: it's $(touch pwned) `touch pwned`"
	out, err := w.svc.Commit(ctx, "p1", "  "+msg+"\n")
	if err != nil || out["ok"] != true || !strings.Contains(out["output"].(string), "2 files changed") {
		t.Fatalf("%v %v", out, err)
	}
	wantRan(t, w, plainArgs, addArgs, "'commit' '-m' "+hosts.SHQuote(msg))
	if got := rawGit(t, w.dir, "log", "-1", "--format=%B"); got != msg {
		t.Fatalf("message %q", got)
	}
	if got := rawGit(t, w.dir, "status", "--porcelain"); got != "" {
		t.Fatalf("tracked and untracked changes must both be recorded and nothing else made: %q", got)
	}
	if n := strings.Count(rawGit(t, w.dir, "log", "--format=%h"), "\n") + 1; n != 2 {
		t.Fatalf("one commit per call, got %d commits", n)
	}

	put(t, filepath.Join(w.dir, ".git", "hooks", "pre-commit"), "#!/bin/sh\necho hook says no >&2\nexit 1\n", 0o700)
	put(t, filepath.Join(w.dir, "a.txt"), "three\n", 0o600)
	_, err = w.svc.Commit(ctx, "p1", "refused")
	if body := wantConflict(t, err, "git_commit_failed"); body["output"] != "hook says no" {
		t.Fatalf("the user must see why git refused: %v", body)
	}
}

func TestOnlyABranchWithoutAnUpstreamGetsTheFirstPushForm(t *testing.T) {
	ctx := context.Background()
	w := newGitRepo(t)
	rawGit(t, w.dir, "checkout", "-q", "-b", "feature/x")
	if _, err := w.svc.Push(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	wantRan(t, w, probeArgs, firstPushArgs)
	if got := rawGit(t, w.dir, "rev-parse", "--abbrev-ref", "@{upstream}"); got != "origin/feature/x" {
		t.Fatalf("the first push must set the upstream, got %q", got)
	}
	w.exec.forget()
	put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
	rawGit(t, w.dir, "commit", "-qam", "second")
	if _, err := w.svc.Push(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	wantRan(t, w, probeArgs, pushArgs)
	if local, remote := rawGit(t, w.dir, "rev-parse", "HEAD"), rawGit(t, w.remote, "rev-parse", "feature/x"); local != remote {
		t.Fatalf("the remote must have the second commit: %s %s", local, remote)
	}
	if _, err := exec.Command("git", "-C", w.remote, "rev-parse", "--verify", "-q", "main").Output(); err == nil {
		t.Fatal("only the current branch is pushed")
	}

	clone := filepath.Join(w.base, "ahead")
	rawGit(t, w.base, "clone", "-q", "-b", "feature/x", w.remote, clone)
	put(t, filepath.Join(clone, "b.txt"), "theirs\n", 0o600)
	rawGit(t, clone, "add", "-A")
	rawGit(t, clone, "commit", "-qm", "theirs")
	rawGit(t, clone, "push", "-q")
	theirs := rawGit(t, w.remote, "rev-parse", "feature/x")
	put(t, filepath.Join(w.dir, "a.txt"), "three\n", 0o600)
	rawGit(t, w.dir, "commit", "-qam", "third")
	_, err := w.svc.Push(ctx, "p1")
	if body := wantConflict(t, err, "git_push_failed"); !strings.Contains(body["output"].(string), "rejected") {
		t.Fatalf("%v", body)
	}
	if got := rawGit(t, w.remote, "rev-parse", "feature/x"); got != theirs {
		t.Fatal("a rejected push must never be forced")
	}
}

func TestPullNeverStashesSomeoneElsesWork(t *testing.T) {
	ctx := context.Background()
	w := newGitRepo(t)
	w.publish(t)
	w.colleaguePushes(t, "b.txt")
	rawGit(t, w.dir, "config", "rebase.autoStash", "true")
	rawGit(t, w.dir, "config", "pull.rebase", "false")
	put(t, filepath.Join(w.dir, "a.txt"), "work in progress\n", 0o600)
	head := rawGit(t, w.dir, "rev-parse", "HEAD")

	_, err := w.svc.Pull(ctx, "p1")
	if body := wantConflict(t, err, "git_pull_failed"); !strings.Contains(body["output"].(string), "unstaged changes") {
		t.Fatalf("%v", body)
	}
	wantRan(t, w, pullArgs)
	if got := read(t, filepath.Join(w.dir, "a.txt")); got != "work in progress\n" {
		t.Fatalf("the uncommitted work was touched: %q", got)
	}
	if rawGit(t, w.dir, "rev-parse", "HEAD") != head || rawGit(t, w.dir, "stash", "list") != "" {
		t.Fatal("a refused pull must not move HEAD or create a stash")
	}

	rawGit(t, w.dir, "commit", "-qam", "mine")
	if _, err := w.svc.Pull(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if got := rawGit(t, w.dir, "log", "--format=%s"); got != "mine\ntheirs b.txt\nfirst" {
		t.Fatalf("the pull must replay the local commit on top, without a merge: %q", got)
	}
}

func TestTheSummaryAsksForTheLineCountsOnlyWhenATrackedFileChanged(t *testing.T) {
	ctx := context.Background()
	w := newGitWorld(t)
	if s, err := w.svc.Summary(ctx, "p1"); err != nil || s != (Summary{}) {
		t.Fatalf("a folder that is no repository has no chip: %+v %v", s, err)
	}

	w = newGitRepo(t)
	w.publish(t)
	s, err := w.svc.Summary(ctx, "p1")
	if err != nil || !s.Git || s.Branch == nil || *s.Branch != "main" || s.Upstream == nil || *s.Upstream != "origin/main" || s.Changed+s.Untracked+s.Ahead+s.Behind != 0 {
		t.Fatalf("%+v %v", s, err)
	}
	put(t, filepath.Join(w.dir, "new.txt"), "x\n", 0o600)
	if s, err = w.svc.Summary(ctx, "p1"); err != nil || s.Changed != 0 || s.Untracked != 1 || s.Insertions != 0 {
		t.Fatalf("%+v %v", s, err)
	}
	wantRan(t, w, probeArgs, probeArgs)
	w.exec.forget()

	w.colleaguePushes(t, "b.txt")
	rawGit(t, w.dir, "fetch", "-q")
	put(t, filepath.Join(w.dir, "c.txt"), "c\n", 0o600)
	rawGit(t, w.dir, "add", "c.txt")
	rawGit(t, w.dir, "commit", "-qm", "mine")
	put(t, filepath.Join(w.dir, "a.txt"), "1\n2\n3\n", 0o600)
	if s, err = w.svc.Summary(ctx, "p1"); err != nil || s.Changed != 1 || s.Untracked != 1 || s.Insertions != 3 || s.Deletions != 1 || s.Ahead != 1 || s.Behind != 1 {
		t.Fatalf("%+v %v", s, err)
	}
	wantRan(t, w, probeArgs, "'diff' '--shortstat' 'HEAD'")

	rawGit(t, w.dir, "checkout", "-q", "--detach")
	if s, err = w.svc.Summary(ctx, "p1"); err != nil || !s.Git || s.Branch != nil || s.Upstream != nil {
		t.Fatalf("a detached head has no branch: %+v %v", s, err)
	}
}

func TestTheStatusParserReadsRenamesConflictsAndBothCounters(t *testing.T) {
	s := ParseSummary("# branch.oid abc\n# branch.head main\n# branch.upstream origin/main\n# branch.ab +2 -1\n1 .M N... 100644 100644 100644 x y web/a.ts\n2 R. N... 100644 100644 100644 x y R100 b.ts\tc.ts\nu UU N... 100644 100644 100644 100644 x y z d.ts\n? new.txt\n! ignored\n", " 2 files changed, 10 insertions(+), 3 deletions(-)\n")
	main, up := "main", "origin/main"
	if want := (Summary{Git: true, Branch: &main, Upstream: &up, Ahead: 2, Behind: 1, Changed: 3, Untracked: 1, Insertions: 10, Deletions: 3}); !reflect.DeepEqual(s, want) {
		t.Fatalf("got %+v want %+v", s, want)
	}
}

type gate struct{ started, release *os.File }

func newGate(t *testing.T, w *gitWorld) (*gate, string) {
	t.Helper()
	open := func(name string) (*os.File, string) {
		path := filepath.Join(w.base, name)
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f, path
	}
	started, sp := open("started")
	release, rp := open("release")
	return &gate{started, release}, "echo go > " + sp + "\nread _ < " + rp + "\n"
}

func (g *gate) wait(t *testing.T, result <-chan error) {
	t.Helper()
	ready := make(chan error, 1)
	go func() {
		_, err := g.started.Read(make([]byte, 8))
		ready <- err
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-result:
		t.Fatalf("git finished before it reached the gate: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("git never reached the gate")
	}
}

func (g *gate) open(t *testing.T) {
	t.Helper()
	if _, err := g.release.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
}

func result(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the git call never came back")
		return nil
	}
}

func TestAGitWriteInFlightFinishesAfterTheCallerIsGone(t *testing.T) {
	for _, c := range []struct {
		name, hook string
		run        func(context.Context, *Service) (map[string]any, error)
		prepare    func(*testing.T, *gitWorld)
		landed     func(*testing.T, *gitWorld) bool
	}{
		{"commit", "pre-commit", func(ctx context.Context, s *Service) (map[string]any, error) { return s.Commit(ctx, "p1", "kept") },
			func(t *testing.T, w *gitWorld) { put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600) },
			func(t *testing.T, w *gitWorld) bool {
				return rawGit(t, w.dir, "log", "-1", "--format=%s") == "kept" && rawGit(t, w.dir, "status", "--porcelain") == ""
			}},
		{"push", "pre-push", func(ctx context.Context, s *Service) (map[string]any, error) { return s.Push(ctx, "p1") },
			func(t *testing.T, w *gitWorld) {
				put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
				rawGit(t, w.dir, "commit", "-qam", "second")
			},
			func(t *testing.T, w *gitWorld) bool {
				return rawGit(t, w.remote, "rev-parse", "main") == rawGit(t, w.dir, "rev-parse", "HEAD")
			}},
		{"pull", "pre-rebase", func(ctx context.Context, s *Service) (map[string]any, error) { return s.Pull(ctx, "p1") },
			func(t *testing.T, w *gitWorld) {
				w.colleaguePushes(t, "b.txt")
				put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
				rawGit(t, w.dir, "commit", "-qam", "mine")
			},
			func(t *testing.T, w *gitWorld) bool {
				return rawGit(t, w.dir, "log", "--format=%s") == "mine\ntheirs b.txt\nfirst"
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newGitRepo(t)
			w.publish(t)
			c.prepare(t, w)
			g, block := newGate(t, w)
			put(t, filepath.Join(w.dir, ".git", "hooks", c.hook), "#!/bin/sh\n"+block, 0o700)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			got := make(chan error, 1)
			go func() {
				_, err := c.run(ctx, w.svc)
				got <- err
			}()
			g.wait(t, got)
			cancel()
			g.open(t)
			if err := result(t, got); err != nil {
				t.Fatalf("the command that was already running must finish: %v", err)
			}
			if !c.landed(t, w) {
				t.Fatalf("the %s did not land", c.name)
			}
			wantNoLock(t, w)
		})
	}
}

func TestACallerGoneDuringAddStillCommitsWhatWasStaged(t *testing.T) {
	w := newGitRepo(t)
	g, block := newGate(t, w)
	filter := filepath.Join(w.base, "slow-clean")
	started := hosts.SHQuote(filepath.Join(w.base, "clean-started"))
	put(t, filter, "#!/bin/sh\nif [ ! -f "+started+" ]; then\n: > "+started+"\n"+block+"fi\nexec cat\n", 0o700)
	put(t, filepath.Join(w.dir, ".git", "info", "attributes"), "*.slow filter=slow\n", 0o600)
	rawGit(t, w.dir, "config", "filter.slow.clean", filter)
	put(t, filepath.Join(w.dir, "big.slow"), "data\n", 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan error, 1)
	go func() {
		_, err := w.svc.Commit(ctx, "p1", "kept anyway")
		got <- err
	}()
	g.wait(t, got)
	wantRan(t, w, plainArgs, addArgs)
	cancel()
	g.open(t)
	if err := result(t, got); err != nil {
		t.Fatalf("the running add and following commit must finish after cancellation: %v", err)
	}
	wantRan(t, w, plainArgs, addArgs, "'commit' '-m' 'kept anyway'")
	if got := rawGit(t, w.dir, "log", "-1", "--format=%s"); got != "kept anyway" {
		t.Fatalf("HEAD subject = %q, want the commit to have landed", got)
	}
	if got := rawGit(t, w.dir, "show", "HEAD:big.slow"); got != "data" {
		t.Fatalf("committed file = %q, want data", got)
	}
	if got := rawGit(t, w.dir, "status", "--porcelain"); got != "" {
		t.Fatalf("tree must be clean after the landed commit: %q", got)
	}
	wantNoLock(t, w)
}

func TestACallerGoneAfterAddStillCommitsWhatWasStaged(t *testing.T) {
	w := newGitRepo(t)
	put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.exec.after = func(args string) {
		if args == addArgs {
			cancel()
		}
	}
	if _, err := w.svc.Commit(ctx, "p1", "kept anyway"); err != nil {
		t.Fatalf("once add has run, the commit must finish despite the caller being gone: %v", err)
	}
	wantRan(t, w, plainArgs, addArgs, "'commit' '-m' 'kept anyway'")
	if got := rawGit(t, w.dir, "log", "-1", "--format=%s"); got != "kept anyway" {
		t.Fatalf("HEAD subject = %q, want the commit to have landed", got)
	}
	if got := rawGit(t, w.dir, "status", "--porcelain"); got != "" {
		t.Fatalf("tree must be clean after the landed commit: %q", got)
	}
	wantNoLock(t, w)
}

func TestACallerGoneAfterTheProbeStartsNoWrite(t *testing.T) {
	for name, run := range map[string]func(context.Context, *Service) (map[string]any, error){
		"commit": func(ctx context.Context, s *Service) (map[string]any, error) {
			return s.Commit(ctx, "p1", "never made")
		},
		"push": func(ctx context.Context, s *Service) (map[string]any, error) { return s.Push(ctx, "p1") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newGitRepo(t)
			put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w.exec.after = func(string) { cancel() }
			_, err := run(ctx, w.svc)
			wantUpstream(t, err, "canceled")
			if got := w.exec.ran(); len(got) != 1 || !strings.HasPrefix(got[0], "'status'") {
				t.Fatalf("only the probe may have run: %q", got)
			}
			if got := rawGit(t, w.dir, "status", "--porcelain"); got != "M a.txt" {
				t.Fatalf("the tree must be as the user left it: %q", got)
			}
			if got := rawGit(t, w.remote, "for-each-ref"); got != "" {
				t.Fatalf("nothing may reach the remote: %q", got)
			}
		})
	}
}

func TestEveryGitStepKeepsItsOwnTimeLimitAndIsStoppedByIt(t *testing.T) {
	ctx := context.Background()
	w := newGitRepo(t)
	w.publish(t)
	put(t, filepath.Join(w.dir, "a.txt"), "two\n", 0o600)
	for _, run := range []func() (map[string]any, error){
		func() (map[string]any, error) { return w.svc.Commit(ctx, "p1", "x") },
		func() (map[string]any, error) { return w.svc.Push(ctx, "p1") },
		func() (map[string]any, error) { return w.svc.Pull(ctx, "p1") },
	} {
		if _, err := run(); err != nil {
			t.Fatal(err)
		}
	}
	want := []gitCall{{plainArgs, 60 * time.Second}, {addArgs, 60 * time.Second}, {"'commit' '-m' 'x'", 60 * time.Second}, {probeArgs, 60 * time.Second}, {pushArgs, 180 * time.Second}, {pullArgs, 180 * time.Second}}
	if !reflect.DeepEqual(w.exec.calls, want) {
		t.Fatalf("got %v\nwant %v", w.exec.calls, want)
	}

	_, block := newGate(t, w)
	put(t, filepath.Join(w.dir, ".git", "hooks", "pre-push"), "#!/bin/sh\n"+block, 0o700)
	put(t, filepath.Join(w.dir, "a.txt"), "three\n", 0o600)
	rawGit(t, w.dir, "commit", "-qam", "third")
	remote := rawGit(t, w.remote, "rev-parse", "main")
	w.exec.before = func(args string) (ports.ExecResult, error, bool) {
		if args == pushArgs {
			w.exec.budget = 300 * time.Millisecond
		}
		return ports.ExecResult{}, nil, false
	}
	_, err := w.svc.Push(ctx, "p1")
	wantUpstream(t, err, "git command timed out after 180s")
	if rawGit(t, w.remote, "rev-parse", "main") != remote {
		t.Fatal("a push that was stopped must not have landed")
	}
}
