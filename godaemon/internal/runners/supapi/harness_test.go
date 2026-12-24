package supapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const harnessSeed = `INSERT INTO projects (id,path,label,created_at) VALUES ('p-agm','/tmp','AGM','2026-01-01T00:00:00.000Z');`

type chanLock struct {
	sem chan struct{}
}

func newChanLock() *chanLock { return &chanLock{sem: make(chan struct{}, 1)} }

func (l *chanLock) Lock(ctx context.Context) (func(), error) {
	select {
	case l.sem <- struct{}{}:
		return func() { <-l.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type env struct {
	t     *testing.T
	ctx   context.Context
	store *db.CoreStore
	conn  *sql.DB
	live  string
	path  string
	dir   string
	rt    *Runtime
	setup *fakeSetup
	emits *emitLog
}

type emitLog struct {
	mu    sync.Mutex
	kinds []string
	all   []map[string]any
}

func (e *emitLog) emit(kind string, payload map[string]any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.kinds = append(e.kinds, kind)
	e.all = append(e.all, payload)
}

func (e *emitLog) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.kinds)
}

func newEnv(t *testing.T) *env {
	t.Helper()
	live, ro := testdb.Fresh(t, harnessSeed)
	_ = ro.Close()
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ctx: context.Background(), store: s, conn: rw, live: live, path: shadowPath, dir: t.TempDir(), emits: &emitLog{}}
	e.setup = &fakeSetup{agmDir: filepath.Join(e.dir, "agm"), persona: "embedded persona body", projected: map[string]string{}}
	e.rt = &Runtime{
		Store: s,
		Lock:  newChanLock(),
		Emit:  e.emits.emit,
		Setup: e.setup,
		Reads: sqlReads{s: s},
	}
	if _, err := store.GetOrInit(e.ctx, s); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) exec(stmt string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(stmt, args...); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) ddl(stmt string) {
	e.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(stmt); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
}

func (e *env) scalarString(stmt string, args ...any) string {
	e.t.Helper()
	var v sql.NullString
	if err := e.conn.QueryRow(stmt, args...).Scan(&v); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
	return v.String
}

func (e *env) scalarInt(stmt string, args ...any) int64 {
	e.t.Helper()
	var v int64
	if err := e.conn.QueryRow(stmt, args...).Scan(&v); err != nil {
		e.t.Fatalf("%s: %v", stmt, err)
	}
	return v
}

func (e *env) bot(id, name, token string) {
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p-agm',?,'claude',?,?)", id, name, token, db.Now())
}

func (e *env) agmRole() http.Header {
	e.t.Helper()
	id := db.NewULID()
	e.bot(id, "AGM", "agm-tok")
	if err := store.SetEnv(e.ctx, e.store, id, "p-agm", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	if err := store.SetRoleEnv(e.ctx, e.store, store.RolePatrol, id, "p-agm", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	return botHeaders(id, "agm-tok")
}

func botHeaders(id, token string) http.Header {
	h := http.Header{}
	h.Set("X-AM-Bot-Id", id)
	h.Set("X-AM-Bot-Token", token)
	return h
}

func (e *env) call(h handlerFunc, method, path string, headers http.Header, body any) (map[string]any, error) {
	return e.callAs(auth.Principal{Kind: auth.User}, h, method, path, headers, body)
}

func (e *env) callAs(p auth.Principal, h handlerFunc, method, path string, headers http.Header, body any) (map[string]any, error) {
	e.t.Helper()
	var raw string
	switch b := body.(type) {
	case nil:
	case string:
		raw = b
	default:
		j, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		raw = string(j)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	for k, vs := range headers {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	if pv := pathValue(path); pv != "" {
		r.SetPathValue(pathKey(path), pv)
	}
	ctx := withPrincipal(r.Context(), p)
	return h(ctx, e.rt, r.WithContext(ctx))
}

func pathKey(path string) string {
	if strings.Contains(path, "/leases/") {
		return "resource"
	}
	return "id"
}

func pathValue(path string) string {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	for i, s := range segs {
		switch s {
		case "inbox", "assignments", "approvals", "leases":
			if i+1 < len(segs) {
				return segs[i+1]
			}
		}
	}
	return ""
}

func lcOf(t *testing.T, err error) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("expected LcError, got %v", err)
	}
	return lc
}

func wantLc(t *testing.T, err error, kind ports.LcErrorKind, reason string) *ports.LcError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s/%s, got success", kind, reason)
	}
	lc := lcOf(t, err)
	if lc.Kind != kind {
		t.Fatalf("kind = %s, want %s (%v)", lc.Kind, kind, err)
	}
	if reason != "" && lc.Body["reason"] != reason {
		t.Fatalf("reason = %v, want %s (%v)", lc.Body["reason"], reason, lc.Body)
	}
	return lc
}

type fakeSetup struct {
	mu        sync.Mutex
	agmDir    string
	persona   string
	projected map[string]string
	projErr   error
}

func (f *fakeSetup) EnsureEnv(context.Context) (string, string, any, error) {
	return "", "", nil, errors.New("not used")
}

func (f *fakeSetup) EffectivePersona(ctx context.Context) (string, error) {
	return "", nil
}

func (f *fakeSetup) PersonaBody() string { return f.persona }
func (f *fakeSetup) AgmDir() string      { return f.agmDir }

func (f *fakeSetup) WriteFile(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}

func (f *fakeSetup) ProjectPersona(_ context.Context, botID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.projErr != nil {
		return f.projErr
	}
	f.projected[botID] = text
	return nil
}

type sqlReads struct{ s *db.CoreStore }

func (r sqlReads) Reviews(ctx context.Context, assignmentID string) ([]map[string]any, error) {
	var out []map[string]any
	err := r.s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id, decision, from_status, to_status, actor, source, reason, evidence, followup_assignment_id, created_at FROM supervisor_reviews WHERE assignment_id=? ORDER BY created_at ASC", assignmentID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, decision, from, to, actor, source, at string
			var reason, evidence, followup sql.NullString
			if err := rows.Scan(&id, &decision, &from, &to, &actor, &source, &reason, &evidence, &followup, &at); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": id, "decision": decision, "from_status": from, "to_status": to, "actor": actor,
				"source": source, "reason": nullable(reason), "evidence": nullable(evidence), "followup_assignment_id": nullable(followup), "created_at": at})
		}
		return rows.Err()
	})
	return out, err
}

func nullable(v sql.NullString) any {
	if !v.Valid {
		return nil
	}
	return v.String
}

func (r sqlReads) AmendReviewEvidence(ctx context.Context, reviewID string, expected, evidence *string) (bool, error) {
	var n int64
	err := r.s.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, "UPDATE supervisor_reviews SET evidence=? WHERE id=? AND evidence IS ?", evidence, reviewID, expected)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n > 0, err
}

func (r sqlReads) Inbox(ctx context.Context, limit int64) ([]store.InboxRow, error) {
	return store.ListFor(ctx, r.s, nil, true, limit)
}

func (r sqlReads) OpenInboxCount(ctx context.Context) (int64, error) {
	var n int64
	err := r.s.Read(func(q db.CoreConn) error {
		return scanOne(ctx, q, "SELECT COUNT(*) FROM supervisor_inbox WHERE supervisor_id=? AND state!='handled'", []any{store.SupervisorID}, &n)
	})
	return n, err
}

func (r sqlReads) PendingCount(ctx context.Context) (int64, error) {
	open, err := r.OpenInboxCount(ctx)
	if err != nil {
		return 0, err
	}
	var n int64
	err = r.s.Read(func(q db.CoreConn) error {
		return scanOne(ctx, q, "SELECT COUNT(*) FROM supervisor_assignments WHERE supervisor_id=? AND status IN ('queued','delivered','unknown','awaiting_review','blocked','quota_blocked')", []any{store.SupervisorID}, &n)
	})
	return open + n, err
}
