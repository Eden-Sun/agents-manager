package composerdraft

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type fakePane struct {
	id         string
	kind       string
	screen     string
	transcript []string
	composer   []string
	spinner    int
	truncated  bool
	keys       [][]string
	reads      int
	keyErr     error
	onEnter    func()
	noSize     bool
}

func (p *fakePane) render() string {
	if p.screen != "" {
		return p.screen
	}
	var b strings.Builder
	if p.spinner > 0 {
		b.WriteString("✻ Crunching… (" + strings.Repeat("1", p.spinner) + "s · esc to interrupt)\n")
	}
	for _, r := range p.transcript {
		b.WriteString(r + "\n")
	}
	switch p.kind {
	case "grok":
		b.WriteString("  ╭" + strings.Repeat("─", 40) + "╮\n")
		if len(p.composer) == 0 {
			b.WriteString("  │ ❯" + strings.Repeat(" ", 38) + "│\n")
		}
		for i, l := range p.composer {
			lead := "  │   "
			if i == 0 {
				lead = "  │ ❯ "
			}
			b.WriteString(lead + l + strings.Repeat(" ", max(0, 36-len([]rune(l)))) + "│\n")
		}
		b.WriteString("  ╰" + strings.Repeat("─", 40) + "╯\n\n  Enter:send  │  Shift+Enter/Opt+Enter:newline\n")
	default:
		b.WriteString("────────────────────\n")
		if len(p.composer) == 0 {
			b.WriteString("❯ \n")
		}
		for i, l := range p.composer {
			if i == 0 {
				b.WriteString("❯ " + l + "\n")
			} else {
				b.WriteString("  " + l + "\n")
			}
		}
		b.WriteString("────────────────────\n  ? for shortcuts\n")
	}
	return b.String()
}

func (p *fakePane) ReadSnapshot(_ context.Context, pane, source string, _ uint32) (Read, error) {
	p.reads++
	text := p.render()
	if p.spinner > 0 {
		p.spinner++
	}
	return Read{PaneID: pane, Source: source, Format: "ansi", Text: text, Truncated: p.truncated}, nil
}

func (p *fakePane) SendKeys(_ context.Context, _ string, keys []string) error {
	if p.keyErr != nil {
		return p.keyErr
	}
	p.keys = append(p.keys, keys)
	switch keys[0] {
	case "ctrl+c":
		p.composer = nil
	case "Enter":
		if len(p.composer) > 0 {
			p.transcript = append(p.transcript, "❯ "+strings.Join(p.composer, " "))
		}
		p.composer = nil
		if p.onEnter != nil {
			p.onEnter()
		}
	}
	return nil
}

func (p *fakePane) PaneSize(context.Context, string) (uint32, bool, error) {
	return 120, !p.noSize, nil
}

type fakeHost struct {
	local     bool
	hostErr   error
	allowed   bool
	codexHome string
}

func (h fakeHost) ProjectHostIsLocal(context.Context, string) (bool, error) {
	return h.local, h.hostErr
}
func (h fakeHost) LocalTranscriptAllowed(context.Context, db.Bot, string) bool { return h.allowed }
func (h fakeHost) CodexHome(context.Context, db.Bot) (string, bool) {
	return h.codexHome, h.codexHome != ""
}

type fakeDialogs struct{}

func (fakeDialogs) AgentPromptReason(kind, plain string) (string, bool) {
	if kind == "agy" && strings.Contains(plain, "Do you trust the contents of this project?") {
		return "agy_dialog", true
	}
	if kind == "codex" && delivery.ReviewOpen(plain) {
		return delivery.CodexHookReviewReason, true
	}
	return "", false
}

type autoClock struct{ *portstest.FakeClock }

func (c autoClock) Sleep(_ context.Context, d time.Duration) error {
	c.Advance(d)
	return nil
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, inject_hooks, hook_token, created_at) VALUES ('b','p','draft-bot','claude',1,'h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, herdr_session, pane_typed, started_at) VALUES ('r','b','running','idle','ws-1','pane-d','test',1,'t');`

var (
	templateOnce sync.Once
	template     []byte
)

func buildTemplate(t *testing.T) []byte {
	t.Helper()
	live, _ := testdb.Fresh(t, seed)
	path := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func shadowStore(t *testing.T) (*db.CoreStore, string) {
	t.Helper()
	templateOnce.Do(func() { template = buildTemplate(t) })
	live := t.TempDir()
	path := filepath.Join(t.TempDir(), db.FileName)
	if err := errors.Join(os.WriteFile(path, template, 0o600), os.WriteFile(db.Path(live), template, 0o600)); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	store, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}

type fx struct {
	t     *testing.T
	store *db.CoreStore
	path  string
	svc   Service
	pane  *fakePane
	run   db.Run
	bot   db.Bot
}

func newFx(t *testing.T, kind string, composer ...string) *fx {
	t.Helper()
	store, path := shadowStore(t)
	f := &fx{t: t, store: store, path: path, pane: &fakePane{id: "pane-d", kind: kind, composer: composer}}
	f.exec("UPDATE bots SET kind=? WHERE id='b'", kind)
	f.svc = Service{Store: store, Files: localfs.New(), Clock: autoClock{portstest.NewFakeClock(0)}, Host: fakeHost{local: true, allowed: true}, Dialogs: fakeDialogs{}}
	f.reload()
	return f
}

func (f *fx) exec(q string, args ...any) {
	f.t.Helper()
	if err := f.store.Write(context.Background(), func(c db.CoreConn) error {
		_, err := c.ExecContext(context.Background(), q, args...)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fx) rawExec(q string) {
	f.t.Helper()
	rawExec(f.t, f.path, q)
}

func rawExec(t *testing.T, path, q string) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(q); err != nil {
		t.Fatal(err)
	}
}

func (f *fx) reload() {
	f.t.Helper()
	ctx := context.Background()
	if err := f.store.Read(func(q db.CoreConn) error {
		run, err := db.ActiveRun(ctx, q, "b")
		if err != nil {
			return err
		}
		if run != nil {
			f.run = *run
		}
		bot, err := db.Fetch[db.Bot](ctx, q, "b")
		if err != nil {
			return err
		}
		f.bot = *bot
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fx) token() string {
	f.t.Helper()
	_, d, _, err := f.svc.ReadDraft(context.Background(), f.pane, "pane-d", f.bot.Kind)
	if err != nil || d == nil {
		f.t.Fatalf("no draft to token: %v", err)
	}
	return DraftToken(f.run.ID, "pane-d", *d)
}

func (f *fx) clear(token string, busy bool) error {
	return f.svc.Clear(context.Background(), f.pane, f.run, f.bot, token, busy)
}

func (f *fx) race(point string, fn func()) {
	f.svc.OnRace = func(p, _ string) {
		if p == point {
			fn()
		}
	}
}

func conflictBody(t *testing.T, err error) map[string]any {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		t.Fatalf("expected a 409, got %v", err)
	}
	return lc.Body
}

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", msg, got, want)
	}
}
