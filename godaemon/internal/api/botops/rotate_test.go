package botops

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const oldFakeToken = "FAKEOLD-hook-token-9f8e7d6c"

type emitRec struct {
	kind    string
	payload map[string]any
}

type fakeRestarts struct {
	raw      *sql.DB
	complete bool
	retried  []string
}

func (f *fakeRestarts) DriveOnce(_ context.Context, id string) reconcile.Outcome {
	if f.complete {
		mustExec(f.raw, "UPDATE runs SET state='stopped', ended_at='2026-12-12T01:00:00.000Z' WHERE id='r1' AND state='running'")
		mustExec(f.raw, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r2','b1','running','idle','pane2','2026-12-12T01:00:01.000Z')")
		mustExec(f.raw, "UPDATE intents SET status='done' WHERE id=?", id)
	}
	return reconcile.Outcome{}
}

func (f *fakeRestarts) RetryLater(id string) { f.retried = append(f.retried, id) }

type fakeIntents struct {
	raw *sql.DB
	err error
}

func (f *fakeIntents) Get(_ context.Context, id string) (*intents.Intent, error) {
	if f.err != nil {
		return nil, f.err
	}
	var status string
	var lastErr sql.NullString
	if err := f.raw.QueryRow("SELECT status, last_error FROM intents WHERE id=?", id).Scan(&status, &lastErr); err != nil {
		return nil, err
	}
	it := &intents.Intent{ID: id, Status: status}
	if lastErr.Valid {
		it.LastError = &lastErr.String
	}
	return it, nil
}

func mustExec(raw *sql.DB, q string, args ...any) {
	if _, err := raw.Exec(q, args...); err != nil {
		panic(err)
	}
}

type rotateWorld struct {
	t        *testing.T
	store    *db.CoreStore
	raw      *sql.DB
	rt       *Runtime
	gate     *relay.Gate
	restarts *fakeRestarts
	intents  *fakeIntents
	emits    []emitRec
}

func newRotateWorld(t *testing.T, withRun bool) *rotateWorld {
	t.Helper()
	seed := `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','rot','claude','` + oldFakeToken + `','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','b1','t');
`
	if withRun {
		seed += "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r1','b1','running','idle','pane1','t');\n"
	}
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	w := &rotateWorld{t: t, store: store, raw: raw, gate: relay.NewGate()}
	w.restarts = &fakeRestarts{raw: raw}
	w.intents = &fakeIntents{raw: raw}
	w.rt = &Runtime{
		Store:    store,
		Locks:    appstate.NewBotLocks(),
		Spawns:   w.gate,
		Restarts: w.restarts,
		Intents:  w.intents,
		Emit: func(kind string, payload map[string]any) {
			w.emits = append(w.emits, emitRec{kind, payload})
		},
	}
	return w
}

func (w *rotateWorld) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.raw.Exec(q, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *rotateWorld) token() string {
	w.t.Helper()
	var tok string
	if err := w.raw.QueryRow("SELECT hook_token FROM bots WHERE id='b1'").Scan(&tok); err != nil {
		w.t.Fatal(err)
	}
	return tok
}

func (w *rotateWorld) scalar(q string, args ...any) string {
	w.t.Helper()
	var v sql.NullString
	if err := w.raw.QueryRow(q, args...).Scan(&v); err != nil {
		w.t.Fatal(err)
	}
	return v.String
}

func (w *rotateWorld) rotate() (map[string]any, error) {
	w.t.Helper()
	return rotateCredential(context.Background(), w.rt, request{id: "b1", principal: auth.Principal{Kind: auth.User}})
}

func lcReason(t *testing.T, err error) (string, map[string]any) {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want LcError, got %T %v", err, err)
	}
	reason, _ := lc.Body["reason"].(string)
	return reason, lc.Body
}

func TestRotateWithoutActiveRunRotatesTokenOnly(t *testing.T) {
	w := newRotateWorld(t, false)
	out, err := w.rotate()
	if err != nil {
		t.Fatal(err)
	}
	if out["credential_rotated"] != true || out["restarted"] != false || out["run_id"] != nil {
		t.Fatalf("out=%v", out)
	}
	if w.token() == oldFakeToken || w.token() == "" {
		t.Fatal("token must be replaced")
	}
	if n := w.scalar("SELECT COUNT(*) FROM intents WHERE kind='restart' AND subject_id='b1'"); n != "0" {
		t.Fatalf("no restart intent without a run, got %s", n)
	}
	if len(w.emits) != 1 || w.emits[0].kind != "bot_changed" || w.emits[0].payload["bot_id"] != "b1" || len(w.emits[0].payload) != 1 {
		t.Fatalf("emits=%+v", w.emits)
	}
}

func TestRotateWithActiveRunRestartsAndReportsTheNewRun(t *testing.T) {
	w := newRotateWorld(t, true)
	w.restarts.complete = true
	out, err := w.rotate()
	if err != nil {
		t.Fatal(err)
	}
	if out["credential_rotated"] != true || out["restarted"] != true || out["run_id"] != "r2" {
		t.Fatalf("out=%v", out)
	}
	if w.token() == oldFakeToken {
		t.Fatal("token must be replaced")
	}
	payload := w.scalar("SELECT payload_json FROM intents WHERE kind='restart' AND subject_id='b1'")
	if !strings.Contains(payload, `"credential_rotation":true`) {
		t.Fatalf("intent payload=%s", payload)
	}
}

func TestRotateTokenAndIntentCommitTogetherOrNotAtAll(t *testing.T) {
	w := newRotateWorld(t, true)
	w.exec("CREATE TRIGGER refuse_token BEFORE UPDATE OF hook_token ON bots BEGIN SELECT RAISE(ABORT, 'injected'); END")
	if _, err := w.rotate(); err == nil {
		t.Fatal("token write failure must surface")
	}
	if w.token() != oldFakeToken {
		t.Fatal("old token untouched when the commit fails")
	}
	if n := w.scalar("SELECT COUNT(*) FROM intents WHERE kind='restart' AND subject_id='b1'"); n != "0" {
		t.Fatalf("no intent may survive the aborted commit, got %s", n)
	}
}

func TestRotateRestartPendingKeepsNewTokenAndRefusesASecondRotation(t *testing.T) {
	w := newRotateWorld(t, true)
	_, err := w.rotate()
	reason, body := lcReason(t, err)
	if reason != "restart_pending" || body["credential_rotated"] != true {
		t.Fatalf("reason=%s body=%v", reason, body)
	}
	newToken := w.token()
	if newToken == oldFakeToken {
		t.Fatal("the committed new token must not roll back to the old one")
	}
	_, err = w.rotate()
	reason, body = lcReason(t, err)
	if reason != "restart_pending" || body["credential_rotated"] != true || body["restart_pending"] != true {
		t.Fatalf("second rotation must report the pending restart: %s %v", reason, body)
	}
	if w.token() != newToken {
		t.Fatal("a second rotation must not rotate again while the restart is pending")
	}
}

func TestRotateIntentUnreadableKeepsTheNewToken(t *testing.T) {
	w := newRotateWorld(t, true)
	w.restarts.complete = true
	w.intents.err = errors.New("intents table unreadable")
	_, err := w.rotate()
	reason, body := lcReason(t, err)
	if reason != "restart_pending" || body["credential_rotated"] != true {
		t.Fatalf("reason=%s body=%v", reason, body)
	}
	if w.token() == oldFakeToken {
		t.Fatal("old token must never come back")
	}
}

func TestRotateRefusesLiveDescendantsAndInheritedPanes(t *testing.T) {
	t.Run("running child", func(t *testing.T) {
		w := newRotateWorld(t, true)
		w.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, managed_by, parent_bot_id, created_at) VALUES ('kid1','p1','kid','claude','tok-kid','child','b1','t')")
		w.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('rkid','kid1','running','idle','t')")
		_, err := w.rotate()
		reason, _ := lcReason(t, err)
		if reason != "live_children_use_credential" {
			t.Fatalf("reason=%s err=%v", reason, err)
		}
		if w.token() != oldFakeToken {
			t.Fatal("refused rotation must not change the token")
		}
	})
	t.Run("inherited pane", func(t *testing.T) {
		w := newRotateWorld(t, true)
		w.exec("INSERT INTO panes (pane_id, host, kind, owner_bot_id, last_output_at, first_seen, last_seen) VALUES ('pane-kid','local','shell','b1','t','t','t')")
		_, err := w.rotate()
		_, body := lcReason(t, err)
		if body["child_panes"] == nil {
			t.Fatalf("want child_panes refusal, body=%v err=%v", body, err)
		}
		if w.token() != oldFakeToken {
			t.Fatal("refused rotation must not change the token")
		}
	})
}

func TestRotateDrainsSpawnPermitThenRotates(t *testing.T) {
	w := newRotateWorld(t, true)
	if err := w.gate.Reserve("b1", "spawn-1", 200*time.Millisecond, nil); err != nil {
		t.Fatal(err)
	}
	_, err := w.rotate()
	if err != nil {
		if reason, _ := lcReason(t, err); reason != "restart_pending" {
			t.Fatalf("reason=%s err=%v", reason, err)
		}
	}
	if w.token() == oldFakeToken {
		t.Fatal("rotation after drain must change the token")
	}
}

func TestRotateRefusesChildBotsAndBotPrincipals(t *testing.T) {
	w := newRotateWorld(t, false)
	w.exec("UPDATE bots SET managed_by='child', parent_bot_id='parent1' WHERE id='b1'")
	_, err := w.rotate()
	if reason, _ := lcReason(t, err); reason != "child_uses_parent_credential" {
		t.Fatalf("reason=%s err=%v", reason, err)
	}
	w2 := newRotateWorld(t, false)
	_, err = rotateCredential(context.Background(), w2.rt, request{id: "b1", principal: auth.Principal{Kind: auth.Bot, BotID: "b1"}})
	if reason, _ := lcReason(t, err); reason != "user_only" {
		t.Fatalf("bot principal reason=%s err=%v", reason, err)
	}
	if w2.token() != oldFakeToken {
		t.Fatal("token untouched")
	}
}

func TestRotateNeverLeaksCredentialsToResponseLogEventsOrIntent(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	w := newRotateWorld(t, true)
	w.restarts.complete = true
	out, err := w.rotate()
	if err != nil {
		t.Fatal(err)
	}
	newToken := w.token()
	blob, _ := serdejson.MarshalString(out)
	for _, e := range w.emits {
		part, _ := serdejson.MarshalString(e.payload)
		blob += part
	}
	blob += buf.String()
	blob += w.scalar("SELECT payload_json FROM intents WHERE kind='restart' AND subject_id='b1'")
	for _, secret := range []string{oldFakeToken, newToken} {
		if strings.Contains(blob, secret) {
			t.Fatal("credential leaked into response, log, events or intent payload")
		}
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), oldFakeToken) {
		t.Fatal("response JSON carries a credential")
	}
}

func TestRotateDrainDoesNotBlockBotLock(t *testing.T) {
	w := newRotateWorld(t, false)
	if err := w.gate.Reserve("b1", "spawn-1", time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.rotate()
		done <- err
	}()
	lockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	guard, err := w.rt.Locks.LockBot(lockCtx, "b1")
	if err != nil {
		t.Fatalf("bot lock must be free while rotation drains: %v", err)
	}
	guard.Unlock()
	w.gate.Release("b1", "spawn-1")
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("rotate after release: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rotation never proceeded after drain")
	}
	if w.token() == oldFakeToken {
		t.Fatal("token must be replaced after drain")
	}
}

func TestRotateClientCancelDuringDrainAbortsCleanly(t *testing.T) {
	w := newRotateWorld(t, false)
	if err := w.gate.Reserve("b1", "spawn-1", time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err := rotateCredential(ctx, w.rt, request{id: "b1", principal: auth.Principal{Kind: auth.User}})
	reason, _ := lcReason(t, err)
	if reason != "credential_rotation_aborted" {
		t.Fatalf("reason=%s err=%v", reason, err)
	}
	if w.token() != oldFakeToken {
		t.Fatal("aborted rotation must not change the token")
	}
	if err := w.gate.Reserve("b1", "after-abort", time.Minute, nil); err != nil {
		t.Fatalf("fence must be cleared after abort: %v", err)
	}
}

func TestRotateRefusesAtOnceWhenAPermitIsOpen(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(w *rotateWorld)
		wantKind   ports.LcErrorKind
		wantReason string
	}{
		{
			name: "live child",
			setup: func(w *rotateWorld) {
				w.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, managed_by, parent_bot_id, created_at) VALUES ('kid1','p1','kid','claude','tok-kid','child','b1','t')")
				w.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('rkid','kid1','running','idle','t')")
			},
			wantKind:   ports.LcConflict,
			wantReason: "live_children_use_credential",
		},
		{
			name:     "bot gone",
			setup:    func(w *rotateWorld) { w.exec("UPDATE bots SET deleted_at='t' WHERE id='b1'") },
			wantKind: ports.LcNotFound,
		},
		{
			name: "default session",
			setup: func(w *rotateWorld) {
				w.exec("UPDATE bots SET herdr_session=? WHERE id='b1'", lcaux.DefaultSessionName)
			},
			wantKind:   ports.LcConflict,
			wantReason: "default_session",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newRotateWorld(t, true)
			tc.setup(w)
			if err := w.gate.Reserve("b1", "spawn-open", time.Minute, nil); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			start := time.Now()
			_, err := rotateCredential(ctx, w.rt, request{id: "b1", principal: auth.Principal{Kind: auth.User}})
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("refusal waited %s for the open permit; want it at once", elapsed)
			}
			var lc *ports.LcError
			if !errors.As(err, &lc) || lc.Kind != tc.wantKind {
				t.Fatalf("err=%v; want kind %s", err, tc.wantKind)
			}
			if tc.wantReason != "" {
				if reason, _ := lcReason(t, err); reason != tc.wantReason {
					t.Fatalf("reason=%s; want %s", reason, tc.wantReason)
				}
			}
			if w.token() != oldFakeToken {
				t.Fatal("refused rotation must not change the token")
			}
			if err := w.gate.Reserve("b1", "spawn-after", time.Minute, nil); err != nil {
				t.Fatalf("a refused rotation must not fence new permits: %v", err)
			}
		})
	}
}
