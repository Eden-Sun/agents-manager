package prompt

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if !testing.Verbose() {
		slog.SetDefault(slog.New(slog.DiscardHandler))
	}
	os.Exit(m.Run())
}

var testCtx = db.WithWriteTxBudget(context.TODO(), 30*time.Second)

const rustDir = "../../../../crates/am-lifecycle/src/lifecycle/"

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(rustDir + "fixtures/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func rustSource(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func requireSQL(t *testing.T, src, sql string) {
	t.Helper()
	if !strings.Contains(src, sql) {
		t.Fatalf("SQL 與 Rust 原始碼不一致：%q", sql)
	}
}

type autoClock struct {
	mu  sync.Mutex
	now int64
}

func (c *autoClock) PortMode() ports.Mode        { return ports.ModeReplay }
func (c *autoClock) Now() time.Time              { return time.UnixMilli(c.ms()) }
func (c *autoClock) NowUnixMS() ports.UnixMillis { return ports.UnixMillis(c.ms()) }
func (c *autoClock) ms() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return 1_700_000_000_000 + c.now/int64(time.Millisecond)
}
func (c *autoClock) MonoNow() ports.MonoTime {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ports.MonoTime(c.now)
}
func (c *autoClock) Since(t ports.MonoTime) time.Duration {
	return time.Duration(int64(c.MonoNow()) - int64(t))
}
func (c *autoClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	return nil
}
func (c *autoClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now += int64(d)
	c.mu.Unlock()
}
func (c *autoClock) Set(d time.Duration) {
	c.mu.Lock()
	c.now = int64(d)
	c.mu.Unlock()
}
func (c *autoClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Now()
	return ch
}
func (c *autoClock) NewTimer(time.Duration) ports.Timer { return nil }

type fakeClient struct {
	mu        sync.Mutex
	fence     ports.HostFence
	screen    string
	onEnter   func(screen string) string
	onKey     func(screen string, key string) string
	keys      [][]string
	texts     []string
	calls     []string
	reads     int
	failReads map[int]bool
	onRead    func(n int)
	truncated bool
	readPane  *string
	readSrc   *string
	refuse    bool
	agent     *herdr.AgentInfo
	agentErr  error
}

func (c *fakeClient) Fence() ports.HostFence { return c.fence }

func (c *fakeClient) setScreen(s string) {
	c.mu.Lock()
	c.screen = s
	c.mu.Unlock()
}

func (c *fakeClient) PaneRead(_ context.Context, pane, source string, _ uint32) (PaneRead, error) {
	c.mu.Lock()
	c.reads++
	n := c.reads
	hook := c.onRead
	fail := c.failReads[n] || c.refuse
	c.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	if fail {
		return PaneRead{}, errors.New("pane.read refused")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "pane.read")
	out := PaneRead{PaneID: pane, Source: source, Text: c.screen, Truncated: c.truncated}
	if c.readPane != nil {
		out.PaneID = *c.readPane
	}
	if c.readSrc != nil {
		out.Source = *c.readSrc
	}
	return out, nil
}

func (c *fakeClient) ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error) {
	r, err := c.PaneRead(ctx, pane, source, lines)
	return r.Text, err
}

func (c *fakeClient) PaneSendKeys(_ context.Context, _ string, keys []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keys = append(c.keys, keys)
	c.calls = append(c.calls, "pane.send_keys")
	if c.onKey != nil {
		c.screen = c.onKey(c.screen, keys[0])
	} else if c.onEnter != nil {
		c.screen = c.onEnter(c.screen)
	}
	return nil
}

func (c *fakeClient) PaneSendText(_ context.Context, _ string, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.texts = append(c.texts, text)
	c.calls = append(c.calls, "pane.send_text")
	return nil
}

func (c *fakeClient) AgentGet(context.Context, string) (*herdr.AgentInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agent, c.agentErr
}

func (c *fakeClient) AgentSendKeys(_ context.Context, _ string, keys []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keys = append(c.keys, keys)
	c.calls = append(c.calls, "agent.send_keys")
	return nil
}

func (c *fakeClient) setRefuse(v bool) {
	c.mu.Lock()
	c.refuse = v
	c.mu.Unlock()
}

func (c *fakeClient) keyCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.keys)
}

type fakeHosts struct {
	mu         sync.Mutex
	generation uint64
}

func (h *fakeHosts) bump() {
	h.mu.Lock()
	h.generation++
	h.mu.Unlock()
}

func (h *fakeHosts) IsCurrent(_ context.Context, f ports.HostFence) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return f.HostID == "local" && f.Generation == h.generation
}

func (h *fakeHosts) RunIfCurrent(ctx context.Context, f ports.HostFence, fn func(context.Context) error) (bool, error) {
	if !h.IsCurrent(ctx, f) {
		return false, nil
	}
	return true, fn(ctx)
}

type fakeRuns struct {
	client    *fakeClient
	clientErr error
	stale     bool
	calls     int
	failOn    int
}

func (r *fakeRuns) ClientForRun(context.Context, db.Run) (Client, error) {
	r.calls++
	if r.clientErr != nil && (r.failOn == 0 || r.calls == r.failOn) {
		return nil, r.clientErr
	}
	return r.client, nil
}

func (r *fakeRuns) PaneTargetStale(context.Context, Client, db.Run) bool { return r.stale }

const baseSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','resume-menu','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
`

func newStore(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	store, _ := shadowStore(t, baseSeed+seed)
	return store
}

func exec(t *testing.T, store *db.CoreStore, q string, args ...any) {
	t.Helper()
	if err := store.Write(testCtx, func(c db.CoreConn) error {
		_, err := c.ExecContext(testCtx, q, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func scalarInt(t *testing.T, store *db.CoreStore, q string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(testCtx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func scalarString(t *testing.T, store *db.CoreStore, q string, args ...any) string {
	t.Helper()
	var s string
	if err := store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(testCtx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return errors.New("no row")
		}
		return rows.Scan(&s)
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func fetchRun(t *testing.T, store *db.CoreStore, id string) db.Run {
	t.Helper()
	var r *db.Run
	if err := store.Read(func(c db.CoreConn) (err error) {
		r, err = db.Fetch[db.Run](testCtx, c, id)
		return err
	}); err != nil || r == nil {
		t.Fatalf("run %s: %v", id, err)
	}
	return *r
}

func fetchBot(t *testing.T, store *db.CoreStore, id string) db.Bot {
	t.Helper()
	var b *db.Bot
	if err := store.Read(func(c db.CoreConn) (err error) {
		b, err = db.Fetch[db.Bot](testCtx, c, id)
		return err
	}); err != nil || b == nil {
		t.Fatalf("bot %s: %v", id, err)
	}
	return *b
}

func eq[T comparable](t *testing.T, got, want T, msg ...any) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v, want %v %v", got, want, msg)
	}
}

var (
	templateOnce sync.Once
	template     []byte
	templateErr  error
)

func buildTemplate(t *testing.T) ([]byte, error) {
	live, _ := testdb.Fresh(t, "")
	path := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func shadowStore(t *testing.T, seed string) (*db.CoreStore, string) {
	t.Helper()
	templateOnce.Do(func() { template, templateErr = buildTemplate(t) })
	if templateErr != nil {
		t.Fatal(templateErr)
	}
	live := t.TempDir()
	path := filepath.Join(t.TempDir(), db.FileName)
	if err := errors.Join(os.WriteFile(path, template, 0o600), os.WriteFile(db.Path(live), template, 0o600)); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	_, err = raw.Exec(seed)
	if err = errors.Join(err, raw.Close()); err != nil {
		t.Fatal(err)
	}
	shadow, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shadow.Close() })
	store, err := db.NewCoreStore(shadow)
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}
