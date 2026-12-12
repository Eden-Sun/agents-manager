package consolebalance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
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
	own := stateTempPath(g.path)
	if err := os.WriteFile(own, []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".state.json.tmp987654321987654321")
	if err := os.Symlink(g.path, link); err != nil {
		t.Fatal(err)
	}
	g.newBrowser(t.Context()).cleanStale(t.Context(), g.path)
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
		want := []string{"'--session' 'agm-console-balance' 'close'", "'--session' 'agm-console-balance' '--state' '" + g.path + "' 'open' '" + billingURL + "'", "'--session' 'agm-console-balance' 'get' 'text' 'body'", "'--session' 'agm-console-balance' 'state' 'save' '" + stateTempPath(g.path) + "'", "'--session' 'agm-console-balance' 'close'"}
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

func TestBrowserReportsMissingExecutableAndOnlyFirstErrorLine(t *testing.T) {
	g := newRig(t)
	for _, row := range []struct {
		result ports.ExecResult
		want   string
	}{
		{ports.ExecResult{ExitCode: 127, Stderr: notInstalled + "\n"}, "agent-browser spawn failed: No such file or directory (os error 2)"},
		{ports.ExecResult{ExitCode: 1, Stderr: "first line\nprivate second line"}, "agent-browser exited 1: first line"},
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
