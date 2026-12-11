package portal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var bg = context.Background()

const seed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/tmp/p1','p1','t');
`

type fakeEnv struct {
	store   *db.CoreStore
	locks   *appstate.BotLocks
	base    atomic.Pointer[string]
	full    atomic.Bool
	fullErr atomic.Bool
	status  atomic.Pointer[string]
	mu      sync.Mutex
	sent    []string
	attach  SiteAttachments
}

func (f *fakeEnv) ShareBaseURL(context.Context) *string { return f.base.Load() }
func (f *fakeEnv) ShareStatus(context.Context, string) (string, error) {
	if s := f.status.Load(); s != nil {
		return *s, nil
	}
	return "offline", nil
}
func (f *fakeEnv) StorageFull(context.Context, string) (bool, error) {
	if f.fullErr.Load() {
		return false, os.ErrDeadlineExceeded
	}
	return f.full.Load(), nil
}
func (f *fakeEnv) CheckAttachments(ctx context.Context, botID string, names []string) AttachCheck {
	return f.attach.CheckAttachments(ctx, botID, names)
}

func (f *fakeEnv) WriteInbox(ctx context.Context, botID, stored string, data []byte) InboxResult {
	return f.attach.WriteInbox(ctx, botID, stored, data)
}

func (f *fakeEnv) ListShareFiles(ctx context.Context, botID string, now uint64) ([]ShareFile, ListResult) {
	return f.attach.ListShareFiles(ctx, botID, now)
}

func (f *fakeEnv) OpenShareFile(ctx context.Context, botID, name string) (*ShareDownload, FileResult) {
	return f.attach.OpenShareFile(ctx, botID, name)
}

func (f *fakeEnv) SendShareMessage(ctx context.Context, botID, composed, crid, token string) SendOutcome {
	g, err := f.locks.LockBot(ctx, botID)
	if err != nil {
		return SendOutcome{Kind: SendFailed, Detail: err.Error()}
	}
	defer g.Unlock()
	id, err := core.ResolveShare(ctx, f.store, token)
	if err != nil {
		return SendOutcome{Kind: SendFailed, Detail: err.Error()}
	}
	if id == nil || *id != botID {
		return SendOutcome{Kind: SendNotFound}
	}
	conv, err := db.EnsureConversationID(ctx, f.store, botID)
	if err != nil {
		return SendOutcome{Kind: SendFailed, Detail: err.Error()}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.sent {
		if c == botID {
			return SendOutcome{Kind: SendConflict, Detail: "turn pending for " + botID}
		}
	}
	mid := db.NewULID()
	if err := f.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO messages (id, conversation_id, role, content, source, relay_from, created_at) VALUES (?,?,'user',?,'web','share',?)", mid, conv, composed, db.Now())
		return err
	}); err != nil {
		return SendOutcome{Kind: SendFailed, Detail: err.Error()}
	}
	f.sent = append(f.sent, botID)
	return SendOutcome{Kind: SendAccepted, MessageID: mid, Delivery: "queued"}
}

type env struct {
	t      *testing.T
	store  *db.CoreStore
	fake   *fakeEnv
	locks  *appstate.BotLocks
	bus    *eventbus.Bus
	portal *Portal
	srv    *httptest.Server
	root   string
	path   string
	data   string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	s, path := testdb.ShadowStore(t, seed)
	locks := appstate.NewBotLocks()
	bus := eventbus.NewBus()
	f := &fakeEnv{store: s, locks: locks}
	data := t.TempDir()
	f.attach = SiteAttachments{Store: s, Sites: siteEnv{admin.Store{DB: s}}, DataDir: data}
	p := New(Deps{Store: s, Locks: locks, Bus: bus, Env: f})
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	return &env{t: t, store: s, fake: f, locks: locks, bus: bus, portal: p, srv: srv, root: t.TempDir(), path: path, data: data}
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(bg, func(c db.CoreConn) error {
		_, err := c.ExecContext(bg, q, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	n := 0
	if err := e.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(bg, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) shareBot(name, profile string) (string, string) {
	e.t.Helper()
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,'p1',?,'claude','tok','t')", id, name)
	ws := filepath.Join(e.root, name)
	if err := os.MkdirAll(filepath.Join(ws, "inbox"), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := core.InsertShareBot(bg, e.store, id, profile, ws); err != nil {
		e.t.Fatal(err)
	}
	tok, err := core.EnableShare(bg, e.store, id)
	if err != nil || tok == nil {
		e.t.Fatal(err)
	}
	return id, *tok
}

func (e *env) addMessage(botID string, turnID *string, role, content string, relayFrom *string) string {
	e.t.Helper()
	conv, err := db.EnsureConversationID(bg, e.store, botID)
	if err != nil {
		e.t.Fatal(err)
	}
	if turnID != nil {
		e.exec("INSERT OR IGNORE INTO turns (id, conversation_id, origin, status, created_at) VALUES (?,?,'web','completed',?)", *turnID, conv, db.Now())
	}
	id := db.NewULID()
	source := "web"
	if role == "system" {
		source = "system"
	}
	e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, terminal_snapshot, created_at) VALUES (?,?,?,?,?,?,?,?,?)",
		id, conv, turnID, role, content, source, relayFrom, "SECRET-SNAPSHOT", db.Now())
	return id
}

func sp(s string) *string { return &s }

func client() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type siteEnv struct{ admin.Store }

func (siteEnv) HostConn(context.Context, string) (*admin.FencedConn, bool) { return nil, false }
func (siteEnv) LocalOutbox(string) (string, bool)                          { return "", false }
func (siteEnv) Instance() (string, bool)                                   { return "", false }
func (siteEnv) RemoteWired() error                                         { return nil }
