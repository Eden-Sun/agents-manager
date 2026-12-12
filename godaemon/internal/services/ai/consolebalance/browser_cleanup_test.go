//go:build unix

package consolebalance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"golang.org/x/sys/unix"
)

type lateBrowser struct {
	*fakeBrowser
	muLate sync.Mutex
	tmp    string
	calls  []string
	closes int
	late   bool
	wide   bool
}

func (b *lateBrowser) Exec(ctx context.Context, f ports.HostFence, script string, stdin []byte) (ports.ExecResult, error) {
	b.muLate.Lock()
	b.calls = append(b.calls, script)
	if strings.Contains(script, "'state' 'save'") {
		_, line, _ := strings.Cut(script, "; exec ")
		words := strings.Split(strings.ReplaceAll(line, "'", ""), " ")
		b.tmp = words[len(words)-1]
	}
	if strings.HasSuffix(script, "'close'") {
		b.closes++
		if b.closes == 2 && b.late {
			if err := os.WriteFile(b.tmp, []byte("fake delayed state"), 0o644); err != nil {
				b.muLate.Unlock()
				return ports.ExecResult{}, err
			}
		}
	}
	b.muLate.Unlock()
	res, err := b.fakeBrowser.Exec(ctx, f, script, stdin)
	if err == nil && b.wide && strings.Contains(script, "'state' 'save'") {
		err = os.Chmod(b.tmp, 0o644)
	}
	return res, err
}

func TestLateBrowserWriteIsRemovedAfterFinalClose(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.write(t, oldState, 0o600)
		b := &lateBrowser{fakeBrowser: g.browser, late: true}
		g.Exec = b
		g.browser.fail["save"] = []error{errHang}
		g.browser.reached = make(chan string)
		stop := g.start(t, g.RunClaude)
		<-g.browser.reached
		stop()
		if got := g.saved(t); got != oldState {
			t.Fatal("original changed")
		}
		g.onlyTheStateFile(t)
	})
}

func TestStaleStateCleanupOnlyRemovesMatchingRegularFiles(t *testing.T) {
	g := newRig(t)
	g.write(t, oldState, 0o600)
	dir := filepath.Dir(g.path)
	names := []string{fmt.Sprintf(".state.json.tmp%d0", os.Getpid()), ".state.json.tmpx", ".state.json.tmp", ".other.tmp123"}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("fake"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	own := filepath.Join(dir, fmt.Sprintf(".state.json.tmp%d", os.Getpid()))
	markStateAge(t, filepath.Join(dir, names[0]), 11*time.Minute)
	for _, name := range names[1:] {
		markStateAge(t, filepath.Join(dir, name), 11*time.Minute)
	}
	if err := os.WriteFile(own, []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".state.json.tmp987654321987654321")
	if err := os.Symlink(g.path, link); err != nil {
		t.Fatal(err)
	}
	g.cleanStale(t.Context(), g.path, false)
	if _, err := os.Lstat(filepath.Join(dir, names[0])); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale: %v", err)
	}
	for _, p := range []string{own, filepath.Join(dir, names[1]), filepath.Join(dir, names[2]), filepath.Join(dir, names[3]), link} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatal(err)
		}
	}
	if g.saved(t) != oldState {
		t.Fatal("original changed")
	}
}

func TestFinalCloseStopsAfterItsBudget(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.write(t, oldState, 0o600)
		g.browser.fail["close"] = []error{nil, errHang}
		started := time.Now()
		done := make(chan struct{})
		go func() { defer close(done); g.fetchClaude(t.Context(), target{statePath: g.path}) }()
		<-done
		if elapsed := time.Since(started); elapsed != 21*time.Second {
			t.Fatalf("elapsed=%s", elapsed)
		}
		g.onlyTheStateFile(t)
	})
}

func TestBrowserCommandsUseTheExpectedSessionAndArguments(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.write(t, oldState, 0o600)
		b := &lateBrowser{fakeBrowser: g.browser}
		g.Exec = b
		g.fetchClaude(t.Context(), target{statePath: g.path})
		want := []string{"'--session' 'agm-console-balance' 'close'", "'--session' 'agm-console-balance' '--state' '" + g.path + "' 'open' '" + billingURL + "'", "'--session' 'agm-console-balance' 'get' 'text' 'body'", "'--session' 'agm-console-balance' 'state' 'save' '" + b.tmp + "'", "'--session' 'agm-console-balance' 'close'"}
		if filepath.Dir(filepath.Dir(b.tmp)) != filepath.Dir(g.path) || filepath.Base(b.tmp) != "state.json" {
			t.Fatalf("invalid state save location %q", b.tmp)
		}
		if len(b.calls) != len(want) {
			t.Fatalf("commands=%v", b.calls)
		}
		for i, w := range want {
			if !strings.HasSuffix(b.calls[i], w) {
				t.Fatalf("command %d = %q", i, b.calls[i])
			}
		}
	})
}

type browserReply struct {
	ports.HostExecPort
	result ports.ExecResult
}

func (b browserReply) PortMode() ports.Mode { return ports.ModeLive }
func (b browserReply) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	return b.result, nil
}

func TestBrowserReportsMissingExecutableAndOnlyExitCode(t *testing.T) {
	g := newRig(t)
	for _, row := range []struct {
		result ports.ExecResult
		want   string
	}{
		{ports.ExecResult{ExitCode: 127, Stderr: notInstalled + "\n"}, "agent-browser spawn failed: No such file or directory (os error 2)"},
		{ports.ExecResult{ExitCode: 1, Stderr: "first line\nprivate second line"}, "agent-browser exited 1"},
	} {
		g.Exec = browserReply{result: row.result}
		_, err := g.newBrowser(t.Context()).run(t.Context(), time.Second, "close")
		if err == nil || err.Error() != row.want {
			t.Fatalf("error=%v want=%q", err, row.want)
		}
	}
}

func TestBrowserBuildsTheSearchPathFromTheExecutableChain(t *testing.T) {
	g := newRig(t)
	root := filepath.Dir(filepath.Dir(g.path))
	local := filepath.Join(root, ".local", "bin")
	node := filepath.Join(root, "node", "bin")
	pkg := filepath.Join(root, "package")
	for _, dir := range []string{local, node, pkg} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	real := filepath.Join(pkg, "browser")
	if err := os.WriteFile(real, []byte("fake executable"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(node, "browser")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(node, "browser"), filepath.Join(local, "agent-browser")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", node+":"+pkg+":"+local+":/fake/extra:/fake/extra")
	b := g.newBrowser(t.Context())
	if want := strings.Join([]string{local, node, pkg, "/fake/extra"}, ":"); b.path != want {
		t.Fatalf("path=%q want=%q", b.path, want)
	}
	t.Setenv("PATH", "")
	b = g.newBrowser(t.Context())
	if want := strings.Join([]string{local, node, pkg, ""}, ":"); b.path != want {
		t.Fatalf("path=%q want=%q", b.path, want)
	}
}

func TestSavedStateIsPrivateEvenWhenBrowserWidensIt(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.write(t, oldState, 0o600)
		g.Exec = &lateBrowser{fakeBrowser: g.browser, wide: true}
		g.fetchClaude(t.Context(), target{statePath: g.path})
		info, err := os.Stat(g.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 || g.saved(t) != freshState {
			t.Fatalf("mode=%v", info.Mode())
		}
	})
}

func TestInitialCloseStopsWhenTheContextIsCanceled(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.write(t, oldState, 0o600)
		g.browser.fail["close"] = []error{errHang, nil}
		g.browser.reached = make(chan string)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); g.fetchClaude(ctx, target{statePath: g.path}) }()
		<-g.browser.reached
		started := time.Now()
		cancel()
		<-done
		if elapsed := time.Since(started); elapsed != 0 {
			t.Fatalf("cancellation took %s", elapsed)
		}
		if g.browser.count("close") != 2 {
			t.Fatalf("steps=%v", g.browser.taken())
		}
		g.onlyTheStateFile(t)
	})
}

type failedCredits struct{ *fakeOpenAI }

func (f failedCredits) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/credit_grants") {
		return &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("fake private response")), Request: r}, nil
	}
	return f.fakeOpenAI.RoundTrip(r)
}

func TestCreditGrantFailureNeverReturnsTheResponseBody(t *testing.T) {
	g := newRig(t)
	g.login(t, 5*24*time.Hour, "fake-refresh")
	g.HTTP = failedCredits{g.openai}
	snap := g.fetchOpenAI(t.Context(), target{statePath: g.path, zone: time.UTC})
	if snap.reason != "credit_grants_http_500" || strings.Contains(fmt.Sprint(snap), "fake private response") {
		t.Fatalf("snapshot=%+v", snap)
	}
}

func TestBrowserResolvesRelativeExecutableLinks(t *testing.T) {
	g := newRig(t)
	root := filepath.Dir(filepath.Dir(g.path))
	local := filepath.Join(root, ".local", "bin")
	node := filepath.Join(root, "node", "bin")
	pkg := filepath.Join(root, "node", "lib", "pkg")
	for _, dir := range []string{local, node, pkg} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pkg, "browser"), []byte("fake"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../lib/pkg/browser", filepath.Join(node, "browser")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(node, "browser"), filepath.Join(local, "agent-browser")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/fake/bin")
	b := g.newBrowser(t.Context())
	want := strings.Join([]string{local, node, node + "/../lib/pkg", "/fake/bin"}, ":")
	if b.path != want {
		t.Fatalf("path=%q want=%q", b.path, want)
	}
}

func TestBrowserWithoutExecutableChainLeavesTheSearchPathAlone(t *testing.T) {
	g := newRig(t)
	t.Setenv("PATH", "/fake/bin")
	b := g.newBrowser(t.Context())
	if b.exe != "agent-browser" || b.path != "" {
		t.Fatalf("exe=%q path=%q", b.exe, b.path)
	}
}

func TestShutdownWithAStuckFinalCloseFinishesWithinFifteenSeconds(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.write(t, oldState, 0o600)
		g.browser.fail["save"] = []error{errHang}
		g.browser.fail["close"] = []error{nil, errHang}
		g.browser.reached = make(chan string, 2)
		stop := g.start(t, g.RunClaude)
		if step := <-g.browser.reached; step != "save" {
			t.Fatalf("step=%q", step)
		}
		start := time.Now()
		stop()
		if elapsed := time.Since(start); elapsed != 15*time.Second {
			t.Fatalf("shutdown took %s", elapsed)
		}
		g.onlyTheStateFile(t)
	})
}

func markStateAge(t *testing.T, path string, age time.Duration) {
	t.Helper()
	stamp := time.Now().Add(-age)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func TestStartupCleansOnlyOldRecognizedStateWithoutFetching(t *testing.T) {
	for _, vendor := range []string{"claude", "openai"} {
		for _, enabled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", vendor, enabled), func(t *testing.T) {
				g := newRig(t)
				g.cfg.ClaudeAPI.ConsoleBalanceEnabled = enabled
				g.cfg.OpenAIAPI.ConsoleBalanceEnabled = enabled
				run := g.RunClaude
				if vendor == "openai" {
					run = g.RunOpenAI
				}
				synctest.Test(t, func(t *testing.T) {
					root := filepath.Dir(g.path)
					if !enabled {
						g.write(t, oldState, 0o600)
					}
					old := filepath.Join(root, ".state.json.tmp123")
					recent := filepath.Join(root, ".state.json.tmp456")
					invalid := filepath.Join(root, ".state.json.tmp123extra")
					target := filepath.Join(root, "fake-unrelated")
					link := filepath.Join(root, ".state.json.tmp-"+strings.Repeat("a", 32))
					legacyLink := filepath.Join(root, ".state.json.tmp789")
					staleDir := filepath.Join(root, ".state.json.tmp-"+strings.Repeat("b", 32))
					recentDir := filepath.Join(root, ".state.json.tmp-"+strings.Repeat("c", 32))
					badDir := filepath.Join(root, ".state.json.tmp-"+strings.Repeat("d", 33))
					for _, path := range []string{old, recent, invalid} {
						if err := os.WriteFile(path, []byte("fake"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					for _, path := range []string{staleDir, recentDir, badDir, target} {
						if err := os.Mkdir(path, 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(path, "fake-state"), []byte("fake"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.Symlink(target, link); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(filepath.Join(target, "fake-state"), legacyLink); err != nil {
						t.Fatal(err)
					}
					for _, path := range []string{old, invalid, staleDir, badDir, target} {
						markStateAge(t, path, 11*time.Minute)
					}
					markStateAge(t, recent, 9*time.Minute)
					markStateAge(t, recentDir, 9*time.Minute)
					markStateAge(t, filepath.Join(target, "fake-state"), 11*time.Minute)
					stamp := time.Now().Add(-11 * time.Minute)
					ts := unix.NsecToTimespec(stamp.UnixNano())
					for _, path := range []string{link, legacyLink} {
						if err := unix.UtimesNanoAt(unix.AT_FDCWD, path, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
							t.Fatal(err)
						}
					}

					stop := g.start(t, run)
					synctest.Wait()
					stop()
					if len(g.browser.taken()) != 0 || len(g.openai.calls) != 0 {
						t.Fatal("startup cleanup started a query")
					}
					for _, path := range []string{old, staleDir} {
						if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("stale path still present or inaccessible: %v", err)
						}
					}
					for _, path := range []string{recent, invalid, link, legacyLink, target, recentDir, badDir} {
						if _, err := os.Lstat(path); err != nil {
							t.Fatal(err)
						}
					}
				})
			})
		}
	}
}

func TestSaveAndCloseTimeoutRejectsLateWrite(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.write(t, oldState, 0o600)
		b := &lateBrowser{fakeBrowser: g.browser}
		g.Exec = b
		g.browser.fail["save"] = []error{errHang}
		g.browser.fail["close"] = []error{nil, errHang}
		g.browser.reached = make(chan string, 2)
		done := make(chan snapshot, 1)
		start := time.Now()
		go func() { done <- g.fetchClaude(t.Context(), target{statePath: g.path}) }()
		if step := <-g.browser.reached; step != "save" {
			t.Fatalf("step=%q", step)
		}
		if step := <-g.browser.reached; step != "close" {
			t.Fatalf("step=%q", step)
		}
		if info, err := os.Stat(filepath.Dir(b.tmp)); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("private save directory: info=%v err=%v", info, err)
		}
		if got := <-done; got.status != statusOK || time.Since(start) != 75*time.Second {
			t.Fatalf("status=%s elapsed=%s", got.status, time.Since(start))
		}
		if err := os.WriteFile(b.tmp, []byte("fake state after both timeouts"), 0o600); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("late write should fail: %v", err)
		}
		if g.saved(t) != oldState {
			t.Fatal("original changed")
		}
		g.onlyTheStateFile(t)
	})
}

func TestBrowserFailureKeepsFakeCredentialsOutOfLogAndResponse(t *testing.T) {
	for _, stage := range []string{"open", "get", "save", "close"} {
		t.Run(stage, func(t *testing.T) {
			g := newRig(t)
			synctest.Test(t, func(t *testing.T) {
				g.write(t, oldState, 0o600)
				marker := "fake-console-private-fragment"
				failure := fmt.Errorf("%s %s\nfake-second-line", g.path, marker)
				g.browser.fail[stage] = []error{failure}
				if stage == "close" {
					g.browser.fail[stage] = []error{nil, failure}
				}
				g.oneRound(t, g.RunClaude)
				body := g.ClaudeBody(t.Context(), g.cfg)
				for _, value := range []string{g.log.String(), fmt.Sprint(body)} {
					if strings.Contains(value, marker) || strings.Contains(value, g.path) || strings.Contains(value, "fake-second-line") {
						t.Fatal("browser error text reached an output")
					}
				}
				if !strings.Contains(g.log.String(), "agent-browser exited 1") {
					t.Fatal("error classification missing from log")
				}
				if (stage == "open" || stage == "get") && body["error"] != "agent-browser exited 1" {
					t.Fatalf("response=%v", body)
				}
			})
		})
	}
}

func TestBareStateFilenameUsesAbsolutePathForBothVendors(t *testing.T) {
	g := newRig(t)
	t.Chdir(filepath.Dir(g.path))
	g.write(t, oldState, 0o600)
	g.cfg.ClaudeAPI.ConsoleStateFile = "state.json"
	g.cfg.OpenAIAPI.ConsoleStateFile = "state.json"
	for _, got := range []*target{g.claudeTarget(t.Context(), g.cfg), g.openAITarget(t.Context(), g.cfg)} {
		if got == nil || got.statePath != g.path {
			t.Fatalf("target=%+v, want %s", got, g.path)
		}
	}
}

type linkedSaveBrowser struct {
	*fakeBrowser
	target string
}

func (b linkedSaveBrowser) Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (ports.ExecResult, error) {
	if !strings.Contains(script, "'state' 'save'") {
		return b.fakeBrowser.Exec(ctx, fence, script, stdin)
	}
	tmp := strings.Split(strings.TrimSuffix(script, "'"), "'")
	path := tmp[len(tmp)-1]
	if err := os.Remove(path); err != nil {
		return ports.ExecResult{}, err
	}
	return ports.ExecResult{}, os.Symlink(b.target, path)
}

func TestSavedSymlinkCannotReplaceOriginalState(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.write(t, oldState, 0o600)
		ref := filepath.Join(t.TempDir(), "fake-linked-state")
		if err := os.WriteFile(ref, []byte(freshState), 0o644); err != nil {
			t.Fatal(err)
		}
		g.Exec = linkedSaveBrowser{fakeBrowser: g.browser, target: ref}
		g.oneRound(t, g.RunClaude)
		if g.saved(t) != oldState || !strings.Contains(g.log.String(), "state_temp_type") {
			t.Fatal("symlink was not rejected")
		}
		info, err := os.Stat(ref)
		if err != nil || info.Mode().Perm() != 0o644 {
			t.Fatalf("link target changed: %v %v", info, err)
		}
		g.onlyTheStateFile(t)
	})
}

type failRenameFiles struct {
	ports.LocalFS
	dest string
}

func (f failRenameFiles) Rename(ctx context.Context, from, to string) error {
	if to == f.dest {
		return errors.New("fake rename failure")
	}
	return f.LocalFS.Rename(ctx, from, to)
}

func TestAtomicReplacementFailureKeepsEveryOriginalByte(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.write(t, oldState, 0o600)
		g.Files = failRenameFiles{LocalFS: g.files, dest: g.path}
		g.oneRound(t, g.RunClaude)
		if g.saved(t) != oldState || !strings.Contains(g.log.String(), "state_replace") {
			t.Fatal("Claude changed state or failed to classify a rename failure")
		}
		g.onlyTheStateFile(t)
		if err := g.writeOpenAIState(t.Context(), g.path, []byte("fake OpenAI replacement")); err == nil || g.saved(t) != oldState {
			t.Fatal("OpenAI changed state or missed the rename failure")
		}
		g.onlyTheStateFile(t)
	})
}

func TestStateDirectoriesAreUniqueAndPrivate(t *testing.T) {
	g := newRig(t)
	a, err := g.newStateDir(t.Context(), g.path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.newStateDir(t.Context(), g.path)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("queries share a temporary directory")
	}
	for _, dir := range []string{a, b} {
		if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 || filepath.Dir(dir) != filepath.Dir(g.path) {
			t.Fatalf("unexpected save directory: %v %v", st, err)
		}
	}
	removeStateDir(a)
	if _, err := os.Stat(b); err != nil {
		t.Fatal(err)
	}
}

type retryRemoveFiles struct {
	ports.LocalFS
	failed bool
}

func (f *retryRemoveFiles) Remove(ctx context.Context, path string) error {
	if !f.failed {
		f.failed = true
		return errors.New("fake removal error")
	}
	return f.LocalFS.Remove(ctx, path)
}

func TestAFailedCleanupIsLoggedAndRetriedOnTheNextRound(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		old := filepath.Join(filepath.Dir(g.path), ".state.json.tmp101")
		if err := os.WriteFile(old, []byte("fake old state"), 0o600); err != nil {
			t.Fatal(err)
		}
		markStateAge(t, old, 11*time.Minute)
		g.Files = &retryRemoveFiles{LocalFS: g.files}
		stop := g.start(t, g.RunClaude)
		synctest.Wait()
		if _, err := os.Stat(old); err != nil || !strings.Contains(g.log.String(), "state_temp_cleanup") {
			t.Fatal("failed removal was not logged and retained")
		}
		stop()
		stop = g.start(t, g.RunClaude)
		synctest.Wait()
		stop()
		if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cleanup was not retried: %v", err)
		}
	})
}

func TestOpenAIStartupCleansOnlyAbandonedAtomicStateFiles(t *testing.T) {
	g := newRig(t)
	g.cfg.OpenAIAPI.ConsoleBalanceEnabled = false
	g.cfg.ClaudeAPI.ConsoleBalanceEnabled = false
	writer := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	if err := writer.Run(); err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		root := filepath.Dir(g.path)
		dead := fmt.Sprintf(".state.json.am-tmp.%d.", writer.Process.Pid)
		live := fmt.Sprintf(".state.json.am-tmp.%d.1", os.Getpid())
		checked := map[string]struct {
			age    time.Duration
			remove bool
		}{
			dead + "1":       {11 * time.Minute, true},
			dead + "2":       {9 * time.Minute, false},
			live:             {11 * time.Minute, false},
			dead + "3.extra": {11 * time.Minute, false},
			dead + "04":      {11 * time.Minute, false},
			dead:             {11 * time.Minute, false},
			fmt.Sprintf(".other.json.am-tmp.%d.1", writer.Process.Pid): {11 * time.Minute, false},
			".state.json.am-tmp.0.8":                                   {11 * time.Minute, false},
		}
		for name, c := range checked {
			path := filepath.Join(root, name)
			if err := os.WriteFile(path, []byte("fake old state"), 0o600); err != nil {
				t.Fatal(err)
			}
			markStateAge(t, path, c.age)
		}
		dir := filepath.Join(root, dead+"5")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		markStateAge(t, dir, 11*time.Minute)
		link := filepath.Join(root, dead+"6")
		if err := os.Symlink(filepath.Join(root, live), link); err != nil {
			t.Fatal(err)
		}
		ts := unix.NsecToTimespec(time.Now().Add(-11 * time.Minute).UnixNano())
		if err := unix.UtimesNanoAt(unix.AT_FDCWD, link, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			t.Fatal(err)
		}

		stop := g.start(t, g.RunClaude)
		synctest.Wait()
		stop()
		if _, err := os.Lstat(filepath.Join(root, dead+"1")); err != nil {
			t.Fatalf("Claude changed the OpenAI file: %v", err)
		}

		stop = g.start(t, g.RunOpenAI)
		synctest.Wait()
		stop()
		for name, c := range checked {
			if _, err := os.Lstat(filepath.Join(root, name)); !c.remove && err != nil || c.remove && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: remove=%t, stat=%v", name, c.remove, err)
			}
		}
		for _, path := range []string{dir, link} {
			if _, err := os.Lstat(path); err != nil {
				t.Error(err)
			}
		}
		if len(g.openai.calls) != 0 || len(g.browser.taken()) != 0 {
			t.Fatal("startup cleanup started a query")
		}
	})
}
