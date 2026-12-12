package rewind

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	rw "github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const rewindSeed = `INSERT INTO projects(id,path,label,created_at) VALUES('p1','/p1','p1','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','rw','claude','tok','t');
INSERT INTO runs(id,bot_id,state,agent_status,pane_id,started_at) VALUES('run-b1','b1','running','idle','pane-1','t');`

type paneLog struct {
	mu    sync.Mutex
	keys  []string
	texts []string
	pane  int
}

type recordingPane struct{ log *paneLog }

func (p recordingPane) Read() (string, error) { return "", nil }

func (p recordingPane) SendText(text string) error {
	p.log.mu.Lock()
	defer p.log.mu.Unlock()
	p.log.texts = append(p.log.texts, text)
	return nil
}

func (p recordingPane) SendKeys(keys []string) error {
	p.log.mu.Lock()
	defer p.log.mu.Unlock()
	p.log.keys = append(p.log.keys, keys...)
	return nil
}

func (l *paneLog) sent() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.keys) + len(l.texts)
}

func (l *paneLog) resolved() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pane
}

func newRewindRig(t *testing.T, emitter bool) (*paneLog, *[]string) {
	t.Helper()
	log := &paneLog{}
	forwards := &[]string{}
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*forwards = append(*forwards, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})
	_, ro := testdb.Fresh(t, "")
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed("ui"), Upstream: upstream})
	t.Cleanup(deps.Reset)
	if emitter {
		deps.SetEmitter(&deps.Emitter{Local: func(context.Context, string, any) error { return nil }})
		t.Cleanup(func() { deps.SetEmitter(nil) })
	}
	t.Cleanup(func() { runtime.Store(nil) })
	return log, forwards
}

func fullRuntime(t *testing.T, log *paneLog) string {
	t.Helper()
	store, _ := testdb.ShadowStore(t, rewindSeed)
	conv, err := db.EnsureConversationID(context.Background(), store, "b1")
	if err != nil {
		t.Fatal(err)
	}
	msg := db.NewULID()
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES(?,?,'user','hello there','web','t')", msg, conv)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	Configure(Runtime{
		Ready: func() bool { return true },
		Store: store,
		Locks: appstate.NewBotLocks(),
		PaneFor: func(context.Context, db.Run) (rw.Pane, error) {
			log.mu.Lock()
			log.pane++
			log.mu.Unlock()
			return recordingPane{log}, nil
		},
	})
	return msg
}

func postRewind(t *testing.T, msgID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/bots/b1/rewind", strings.NewReader(`{"message_id":"`+msgID+`"}`))
	req.SetPathValue("id", "b1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	serve(w, req)
	return w
}

func TestWithoutAConfiguredRuntimeTheRewindIsForwardedAndNothingIsSent(t *testing.T) {
	log, forwards := newRewindRig(t, true)
	runtime.Store(nil)
	postRewind(t, "m1")
	if len(*forwards) != 1 || log.resolved() != 0 || log.sent() != 0 {
		t.Fatalf("forwards=%v pane=%d sent=%d", *forwards, log.resolved(), log.sent())
	}
}

func TestInShadowModeTheRewindIsForwardedEvenWithAFullRuntime(t *testing.T) {
	log, forwards := newRewindRig(t, false)
	msg := fullRuntime(t, log)
	w := postRewind(t, msg)
	if w.Code != http.StatusTeapot || len(*forwards) != 1 || log.resolved() != 0 || log.sent() != 0 {
		t.Fatalf("code=%d forwards=%v pane=%d sent=%d", w.Code, *forwards, log.resolved(), log.sent())
	}
}

func TestAMissingDependencyNeverSendsAKey(t *testing.T) {
	for _, missing := range []string{"Store", "Locks", "PaneFor", "Ready"} {
		t.Run(missing, func(t *testing.T) {
			log, _ := newRewindRig(t, true)
			msg := fullRuntime(t, log)
			rt := runtime.Load()
			switch missing {
			case "Store":
				rt.Store = nil
			case "Ready":
				rt.Ready = nil
			case "Locks":
				rt.Locks = nil
			case "PaneFor":
				rt.PaneFor = nil
			}
			w := postRewind(t, msg)
			if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "not_wired") || log.resolved() != 0 || log.sent() != 0 {
				t.Fatalf("code=%d body=%s pane=%d sent=%d", w.Code, w.Body, log.resolved(), log.sent())
			}
		})
	}
}
