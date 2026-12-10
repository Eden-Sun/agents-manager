package quota

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const (
	testNowMS  = int64(1_700_000_000_000)
	testDayMS  = int64(24 * 60 * 60 * 1000)
	testHourMS = int64(60 * 60 * 1000)
)

type fakeFences struct {
	current bool
	homeErr error
}

func (f *fakeFences) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 1, Ticket: 1}, nil
}

func (f *fakeFences) IsCurrent(context.Context, ports.HostFence) (bool, error) {
	return f.current, nil
}

func (f *fakeFences) Home(context.Context, ports.HostFence) (string, error) {
	return "/home/u", f.homeErr
}

type pushCall struct {
	kind, host, account, stage string
	expiresAt                  int64
}

type recordPush struct{ calls []pushCall }

func (r *recordPush) Spawn(_ context.Context, host, account, stage string, expiresAtMS int64) {
	r.calls = append(r.calls, pushCall{"spawn", host, account, stage, expiresAtMS})
}

func (r *recordPush) Clear(_ context.Context, host, account string) {
	r.calls = append(r.calls, pushCall{kind: "clear", host: host, account: account})
}

type countEmit struct{ n int }

func (c *countEmit) EmitHostChanged(context.Context, ports.HostFence) bool {
	c.n++
	return true
}

type fakeExec struct {
	stdout string
	exit   int
	err    error
	calls  int
}

func (f *fakeExec) PortMode() ports.Mode { return ports.ModeLive }

func (f *fakeExec) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	f.calls++
	return ports.ExecResult{Stdout: f.stdout, ExitCode: f.exit}, f.err
}

func (f *fakeExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return errors.New("not used")
}

func (f *fakeExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}

func newExpiryHarness(f *fakeFences, exec ports.HostExecPort, dirs map[string]string, detected map[string]int64) (*LoginExpiry, *recordPush, *countEmit) {
	push := &recordPush{}
	emit := &countEmit{}
	l := NewLoginExpiry(ExpiryDeps{
		Fences:   f,
		FS:       localfs.New(),
		Exec:     exec,
		Clock:    portstest.NewFakeClock(ports.UnixMillis(testNowMS)),
		Dirs:     func(context.Context, string, string) map[string]string { return dirs },
		Detected: func(string) map[string]int64 { return detected },
		Push:     push,
		Emit:     emit,
	})
	return l, push, emit
}

func writeCred(t *testing.T, path, body string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func credBody(refreshExpiresAt int64) string {
	return fmt.Sprintf(`{"claudeAiOauth":{"refreshTokenExpiresAt":%d}}`, refreshExpiresAt)
}

func TestLocalExpiryRereadsOnlyWhenTheMtimeMovesAndPublishesTheChange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cred := filepath.Join(dir, ".credentials.json")
	near := testNowMS + 12*testHourMS
	fresh := testNowMS + 30*testDayMS
	t1 := time.Unix(1_700_000_000, 0)
	writeCred(t, cred, credBody(near), t1)

	l, push, emit := newExpiryHarness(&fakeFences{current: true}, &fakeExec{}, map[string]string{"ccmtime": dir}, nil)

	l.RefreshHostOnProbe(context.Background(), hosts.LocalHost)
	stage, _ := ExpiryStageOf(near, testNowMS)
	if want := []pushCall{{"spawn", hosts.LocalHost, "ccmtime", stage.String(), near}}; !reflect.DeepEqual(push.calls, want) {
		t.Fatalf("first read: pushes = %+v, want %+v", push.calls, want)
	}
	if emit.n != 1 {
		t.Fatalf("first read: emits = %d, want 1", emit.n)
	}

	writeCred(t, cred, credBody(fresh), t1)
	l.RefreshHostOnProbe(context.Background(), hosts.LocalHost)
	for _, c := range push.calls {
		if c.kind != "spawn" || c.expiresAt != near {
			t.Fatalf("mtime unchanged: pushes = %+v; want only the cached near expiry re-announced", push.calls)
		}
	}
	if emit.n != 1 {
		t.Fatalf("mtime unchanged: emits = %d, want 1 (no reread, no change)", emit.n)
	}

	writeCred(t, cred, credBody(fresh), t1.Add(2*time.Minute))
	l.RefreshHostOnProbe(context.Background(), hosts.LocalHost)
	if got := push.calls[len(push.calls)-1]; got != (pushCall{kind: "clear", host: hosts.LocalHost, account: "ccmtime"}) {
		t.Fatalf("mtime moved to a fresh expiry: last push = %+v, want clear", got)
	}
	if emit.n != 2 {
		t.Fatalf("mtime moved: emits = %d, want 2", emit.n)
	}
	if got := l.Expiries(hosts.LocalHost); !reflect.DeepEqual(got, map[string]int64{"ccmtime": fresh}) {
		t.Fatalf("state = %v, want the fresh expiry", got)
	}
}

func TestDetectedLoginExpiryFillsOnlyWhereTheFileHasNone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cred := filepath.Join(dir, ".credentials.json")
	fileFresh := testNowMS + 30*testDayMS
	detectedNear := testNowMS + 12*testHourMS
	writeCred(t, cred, credBody(fileFresh), time.Unix(1_700_000_000, 0))

	l, _, emit := newExpiryHarness(&fakeFences{current: true}, &fakeExec{},
		map[string]string{"ccfile": dir, "ccnone": t.TempDir()},
		map[string]int64{"ccfile": detectedNear, "ccnone": detectedNear})
	l.RefreshHost(context.Background(), hosts.LocalHost)
	want := map[string]int64{"ccfile": fileFresh, "ccnone": detectedNear}
	if got := l.Expiries(hosts.LocalHost); !reflect.DeepEqual(got, want) {
		t.Fatalf("state = %v, want %v (the file wins; detection fills the gap)", got, want)
	}
	if emit.n != 1 {
		t.Fatalf("emits = %d, want 1", emit.n)
	}
}

func TestANonCurrentFenceReadsAndPublishesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeCred(t, filepath.Join(dir, ".credentials.json"), credBody(testNowMS+testHourMS), time.Unix(1_700_000_000, 0))
	exec := &fakeExec{}
	l, push, emit := newExpiryHarness(&fakeFences{current: false}, exec, map[string]string{"ccmtime": dir}, nil)

	l.RefreshHost(context.Background(), hosts.LocalHost)
	if len(push.calls) != 0 || emit.n != 0 || len(l.Expiries(hosts.LocalHost)) != 0 {
		t.Fatalf("stale fence: pushes = %+v, emits = %d; want nothing", push.calls, emit.n)
	}
}

func TestARemoteReadFailureKeepsTheLastStateAndASuccessPublishes(t *testing.T) {
	t.Parallel()
	near := testNowMS + 12*testHourMS
	dirs := map[string]string{"ccremote": "/home/u/.claude"}
	exec := &fakeExec{err: errors.New("ssh down")}
	l, push, emit := newExpiryHarness(&fakeFences{current: true}, exec, dirs, nil)

	l.RefreshHost(context.Background(), "mac_builder")
	if len(push.calls) != 0 || emit.n != 0 || exec.calls != 1 {
		t.Fatalf("exec failed: pushes = %+v, emits = %d, execs = %d; want nothing published", push.calls, emit.n, exec.calls)
	}

	exec.err = nil
	exec.stdout = fmt.Sprintf("ccremote\t123\tSET\t%d\n", near)
	l.RefreshHost(context.Background(), "mac_builder")
	stage, _ := ExpiryStageOf(near, testNowMS)
	if want := []pushCall{{"spawn", "mac_builder", "ccremote", stage.String(), near}}; !reflect.DeepEqual(push.calls, want) {
		t.Fatalf("remote success: pushes = %+v, want %+v", push.calls, want)
	}
	if emit.n != 1 {
		t.Fatalf("remote success: emits = %d, want 1", emit.n)
	}
}

func TestARemoteNonzeroExitIsAFailedReadNotAnEmptyOne(t *testing.T) {
	t.Parallel()
	near := testNowMS + 12*testHourMS
	dirs := map[string]string{"ccremote": "/home/u/.claude"}
	exec := &fakeExec{stdout: fmt.Sprintf("ccremote\t123\tSET\t%d\n", near)}
	l, push, emit := newExpiryHarness(&fakeFences{current: true}, exec, dirs, nil)
	l.RefreshHost(context.Background(), "mac_builder")
	if emit.n != 1 || len(push.calls) != 1 {
		t.Fatalf("baseline success: pushes = %+v, emits = %d", push.calls, emit.n)
	}

	exec.exit = 255
	exec.stdout = fmt.Sprintf("ccremote\t124\tSET\t%d\n", near+testDayMS)
	l.RefreshHost(context.Background(), "mac_builder")
	if emit.n != 1 || len(push.calls) != 1 {
		t.Fatalf("nonzero exit: pushes = %+v, emits = %d; want the previous state kept, nothing published", push.calls, emit.n)
	}
	if got := l.Expiries("mac_builder"); !reflect.DeepEqual(got, map[string]int64{"ccremote": near}) {
		t.Fatalf("state = %v, want the previous expiry", got)
	}
}

func TestRefreshIfDueWaitsForThePollInterval(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cred := filepath.Join(dir, ".credentials.json")
	fresh := testNowMS + 30*testDayMS
	writeCred(t, cred, credBody(fresh), time.Unix(1_700_000_000, 0))
	clock := portstest.NewFakeClock(ports.UnixMillis(testNowMS))
	emit := &countEmit{}
	l := NewLoginExpiry(ExpiryDeps{
		Fences:   &fakeFences{current: true},
		FS:       localfs.New(),
		Exec:     &fakeExec{},
		Clock:    clock,
		Dirs:     func(context.Context, string, string) map[string]string { return map[string]string{"ccmtime": dir} },
		Detected: func(string) map[string]int64 { return nil },
		Push:     &recordPush{},
		Emit:     emit,
	})
	ctx := context.Background()
	l.RefreshHostIfDue(ctx, hosts.LocalHost)
	if emit.n != 1 {
		t.Fatalf("first check is always due: emits = %d, want 1 (state went from none to fresh)", emit.n)
	}
	writeCred(t, cred, credBody(testNowMS+60*testDayMS), time.Unix(1_700_000_500, 0))
	l.RefreshHostIfDue(ctx, hosts.LocalHost)
	if emit.n != 1 {
		t.Fatalf("within the 55s local cadence: emits = %d, want 1 (no reread)", emit.n)
	}
	l.mu.Lock()
	l.cacheLocked(hosts.LocalHost).checkedAt -= ports.MonoTime(56 * time.Second)
	l.mu.Unlock()
	l.RefreshHostIfDue(ctx, hosts.LocalHost)
	if emit.n != 2 {
		t.Fatalf("after the cadence: emits = %d, want 2 (reread on the moved mtime)", emit.n)
	}
	if pollInterval(hosts.LocalHost) != ExpiryPollLocal || pollInterval("mac_builder") != ExpiryPollRemote {
		t.Fatal("poll cadence: local 55s, remote 5m")
	}
}
