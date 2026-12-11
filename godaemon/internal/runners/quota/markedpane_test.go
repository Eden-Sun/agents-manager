package quota

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/probews"
)

type stepClock struct {
	*portstest.FakeClock
}

func (c stepClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	return nil
}

type fakeProbePane struct {
	mu         sync.Mutex
	next       int
	workspaces map[string]string
	screen     string
	readErr    error
	fail       map[string]error
	calls      map[string]int
	onCreate   func()
}

func newFakeProbePane() *fakeProbePane {
	return &fakeProbePane{workspaces: map[string]string{}, fail: map[string]error{}, calls: map[string]int{}}
}

func (f *fakeProbePane) Socket() string { return "/tmp/fake-herdr.sock" }

func (f *fakeProbePane) take(op string) error {
	f.calls[op]++
	err := f.fail[op]
	delete(f.fail, op)
	return err
}

func (f *fakeProbePane) WorkspaceCreate(_ context.Context, _, label string, _ map[string]string) (string, string, error) {
	f.mu.Lock()
	if err := f.take("workspace.create"); err != nil {
		f.mu.Unlock()
		return "", "", err
	}
	f.next++
	id := fmt.Sprintf("w%d", f.next)
	f.workspaces[id] = label
	hook := f.onCreate
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return id, id + "-p", nil
}

func (f *fakeProbePane) WorkspaceList(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.take("workspace.list"); err != nil {
		return nil, err
	}
	var ids []string
	for id := range f.workspaces {
		ids = append(ids, id)
	}
	return ids, nil
}

func (f *fakeProbePane) WorkspaceClose(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.take("workspace.close"); err != nil {
		return err
	}
	delete(f.workspaces, id)
	return nil
}

func (f *fakeProbePane) PaneSendText(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.take("pane.send_text")
}

func (f *fakeProbePane) PaneSendKeys(context.Context, string, []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.take("pane.send_keys")
}

func (f *fakeProbePane) PaneRead(context.Context, string, string, uint32) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.take("pane.read"); err != nil {
		return "", err
	}
	return f.screen, f.readErr
}

func (f *fakeProbePane) labels() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, l := range f.workspaces {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

const (
	testBegin = "AM_AUTH_BEGIN"
	testDone  = "AM_USAGE_DONE="
	testLabel = "am-quota-claude-zz92la"
)

func finishedScreen() string {
	return testBegin + "\n{\"loggedIn\":true}\nAM_AUTH_END\nTotal cost: $0\n" + testDone + "0\n"
}

func probeDone(s string) (string, bool) {
	i := strings.LastIndex(s, testDone)
	if i < 0 {
		return "", false
	}
	return s[:i], true
}

func never(string) bool { return false }

func markedEnv() (MarkedPane, *fakeProbePane) {
	clock := stepClock{portstest.NewFakeClock(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).UnixMilli())}
	return MarkedPane{Clock: clock, Probe: probews.New(clock, portstest.NewFakeLocalFS(nil))}, newFakeProbePane()
}

func run(ctx context.Context, m MarkedPane, c *fakeProbePane, label string, timeout time.Duration) (MarkedRun[string], error) {
	return RunMarkedPane(ctx, m, c, "/tmp", label, map[string]string{}, "true", timeout, testBegin, probeDone, never)
}

func TestAFinishedProbeClosesItsWorkspace(t *testing.T) {
	m, c := markedEnv()
	c.screen = finishedScreen()
	out, err := run(context.Background(), m, c, testLabel, 5*time.Second)
	if err != nil || out.Kind != MarkedDone || !strings.Contains(out.Value, "loggedIn") {
		t.Fatal(out, err)
	}
	if len(c.labels()) != 0 {
		t.Fatal("成功也要關", c.labels())
	}
}

func TestAFailedRPCStillClosesItsWorkspace(t *testing.T) {
	m, c := markedEnv()
	c.fail["pane.send_text"] = errors.New("refused")
	if _, err := run(context.Background(), m, c, testLabel, 5*time.Second); err == nil {
		t.Fatal("error")
	}
	if len(c.labels()) != 0 {
		t.Fatal("打字失敗（提早返回）也要關")
	}
}

func TestATimedOutProbeClosesItsWorkspace(t *testing.T) {
	m, c := markedEnv()
	out, err := run(context.Background(), m, c, testLabel, 800*time.Millisecond)
	if err != nil || out.Kind != MarkedTimedOut {
		t.Fatal(out, err)
	}
	if len(c.labels()) != 0 {
		t.Fatal("逾時也要關")
	}
}

func TestAnUnreadableProbeScreenDoesNotRetypeTheCommand(t *testing.T) {
	m, c := markedEnv()
	c.readErr = errors.New("read error")
	if _, err := run(context.Background(), m, c, testLabel, 6*time.Second); err == nil {
		t.Fatal("an unreadable pane is not evidence the command was swallowed")
	}
	if c.calls["pane.send_text"] != 1 {
		t.Fatal("a read failure must not authorize another command")
	}
	if c.calls["pane.send_keys"] != 1 {
		t.Fatal("no second Enter after an unreadable screen")
	}
	if len(c.labels()) != 0 {
		t.Fatal("read failure still closes the throwaway workspace")
	}
}

func TestADroppedProbeClosesItsWorkspace(t *testing.T) {
	m, c := markedEnv()
	ctx, cancel := context.WithCancel(context.Background())
	c.onCreate = cancel
	if _, err := run(ctx, m, c, testLabel, 5*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal("還在等殼起來就被取消", err)
	}
	if len(c.labels()) != 0 {
		t.Fatal("被取消的探測也要關")
	}
}

func TestASwallowedCommandIsRetypedAtMostTwiceMore(t *testing.T) {
	m, c := markedEnv()
	out, err := run(context.Background(), m, c, testLabel, 30*time.Second)
	if err != nil || out.Kind != MarkedTimedOut || c.calls["pane.send_text"] != 3 {
		t.Fatal(out, err, c.calls)
	}
}

func TestACommandWhoseBeginMarkerIsOnScreenIsNotRetypedWhileItRuns(t *testing.T) {
	m, c := markedEnv()
	c.screen = "$ true\n" + testBegin + "\n"
	out, err := run(context.Background(), m, c, testLabel, 30*time.Second)
	if err != nil || out.Kind != MarkedTimedOut || out.Screen != c.screen {
		t.Fatal(out, err)
	}
	if c.calls["pane.send_text"] != 1 || c.calls["pane.send_keys"] != 1 {
		t.Fatalf("the command started; waiting past the retype window must not press Enter again: %v", c.calls)
	}
	if len(c.labels()) != 0 {
		t.Fatal("the timed-out workspace is closed")
	}
}

func TestALeftoverFromAFailedCloseIsSweptByTheNextProbeByID(t *testing.T) {
	ctx := context.Background()
	m, c := markedEnv()
	_, _, _ = c.WorkspaceCreate(ctx, "/tmp", "proj", nil)
	_, _, _ = c.WorkspaceCreate(ctx, "/tmp", "am-quota-claude", nil)
	c.screen = finishedScreen()
	c.fail["workspace.close"] = errors.New("refused")
	if _, err := run(ctx, m, c, testLabel, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := c.labels(); !reflect.DeepEqual(got, []string{"am-quota-claude", "am-quota-claude-zz92la", "proj"}) {
		t.Fatal("前提：這一輪的 close 被拒", got)
	}
	c.mu.Lock()
	for id, l := range c.workspaces {
		if l == testLabel {
			c.workspaces[id] = "renamed-by-user"
		}
	}
	c.mu.Unlock()
	if _, err := run(ctx, m, c, "am-quota-claude", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := c.labels(); !reflect.DeepEqual(got, []string{"am-quota-claude", "proj"}) {
		t.Fatal("登記過的殘留（改名後）與這一輪的都收掉，同名的別人那顆不動", got)
	}
}

var _ ports.Clock = stepClock{}
