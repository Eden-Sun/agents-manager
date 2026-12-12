package deploy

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
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploywait"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type recordingActions struct {
	kicks, writes, removes, fetches int
}

func (a *recordingActions) Kick(context.Context) error {
	a.kicks++
	return nil
}

func (a *recordingActions) FetchMain(context.Context, string) error {
	a.fetches++
	return nil
}

func (a *recordingActions) WriteRequest(context.Context, string, []byte) error {
	a.writes++
	return nil
}

func (a *recordingActions) RemoveRequest(context.Context, string) error {
	a.removes++
	return nil
}

type refusingGit struct{ calls int }

func (g *refusingGit) Run(context.Context, string, ...string) (deploynow.Output, error) {
	g.calls++
	return deploynow.Output{}, errors.New("git must not run in this test")
}

type unusedPrompt struct{ Prompter }

type nowEnv struct {
	t       *testing.T
	dataDir string
	rw      *sql.DB
	acts    *recordingActions
	git     *refusingGit
	handler http.Handler
}

func shadowConn(t *testing.T) (*sql.DB, *db.CoreStore) {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, "")
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(shadowPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatalf("OpenShadowRW: %v", err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	st, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return rw, st
}

func newNowEnv(t *testing.T) *nowEnv {
	t.Helper()
	rw, st := shadowConn(t)
	t.Cleanup(Reset)
	env := &nowEnv{t: t, dataDir: t.TempDir(), rw: rw, acts: &recordingActions{}, git: &refusingGit{}}
	svc := &deploynow.Service{
		Store:   st,
		Git:     env.git,
		Actions: env.acts,
		FS:      localfs.New(),
		Exe:     func() string { return "" },
		DataDir: env.dataDir,
		LiveSHA: "abcdef12",
	}
	Configure(Runtime{
		Store:   st,
		Now:     svc,
		Wait:    &deploywait.Service{},
		Acquire: func(context.Context, maint.AcquireRequest) (map[string]any, error) { return nil, nil },
		Prompt:  unusedPrompt{},
	})
	resolver := auth.Resolver{DB: rw, UIToken: auth.Fixed("ui-token")}
	env.handler = auth.Middleware(resolver)(serve(RouteNow, postNow))
	return env
}

func (e *nowEnv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.rw.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *nowEnv) post(h http.Header) (int, map[string]any) {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, RouteNow, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	for k, vs := range h {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		e.t.Fatalf("response body %q is not JSON: %v", rec.Body.String(), err)
	}
	return rec.Code, body
}

func (e *nowEnv) requestFileExists() bool {
	_, err := os.Stat(filepath.Join(deploynow.AgmDir(e.dataDir), deploynow.RequestFile))
	return err == nil
}

func TestABotCallerIsRefusedWithUiOnlyAndNeitherWritesNorKicks(t *testing.T) {
	env := newNowEnv(t)
	env.exec("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1', ?, 'p', 'local', 't')", env.dataDir)
	env.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1', 'p1', 'b1', 'claude', 'b1-tok', 't')")

	h := http.Header{}
	h.Set("X-AM-Bot-Id", "b1")
	h.Set("X-AM-Bot-Token", "b1-tok")
	code, body := env.post(h)
	if body["reason"] != "ui_only" || code != http.StatusForbidden {
		t.Fatalf("bot caller got %d %v, want 403 with reason ui_only", code, body)
	}
	if env.acts.kicks != 0 || env.acts.writes != 0 || env.acts.removes != 0 {
		t.Fatalf("refused bot caller caused kicks=%d writes=%d removes=%d", env.acts.kicks, env.acts.writes, env.acts.removes)
	}
	if env.git.calls != 0 {
		t.Fatalf("refused bot caller ran git %d times", env.git.calls)
	}
	if env.requestFileExists() {
		t.Fatal("refused bot caller left a request file behind")
	}
}

func TestAUiCallerPassesTheGateAndReachesTheStartChecks(t *testing.T) {
	env := newNowEnv(t)
	h := http.Header{}
	h.Set("X-AM-Token", "ui-token")
	code, body := env.post(h)
	if body["reason"] != "kick_not_installed" {
		t.Fatalf("UI caller got %d %v, want it to reach Start and stop at kick_not_installed", code, body)
	}
	if env.acts.kicks != 0 || env.acts.writes != 0 || env.git.calls != 0 {
		t.Fatalf("UI caller with no kick script caused kicks=%d writes=%d git=%d", env.acts.kicks, env.acts.writes, env.git.calls)
	}
}
