package botops

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

const l35DeletedAt = "2026-12-12T00:00:00.000Z"

type l35World struct {
	*rotateWorld
	path    string
	remote  []string
	revoked []string
}

func newL35World(t *testing.T, includeProject bool) *l35World {
	t.Helper()
	w := newRotateWorld(t, false)
	project := t.TempDir()
	w.exec("UPDATE projects SET path=? WHERE id='p1'", project)
	w.exec("UPDATE bots SET deleted_at=?, deleted_cfg_json='{' WHERE id='b1'", l35DeletedAt)
	w.exec(`INSERT INTO intents (id,kind,subject_id,host,payload_json,status,created_at,updated_at,expires_at)
		VALUES ('restart','restart','b1','local','{}','pending',?,?,'2099-12-12T00:00:00.000Z')`, l35DeletedAt, l35DeletedAt)

	text := "[server]\nlisten = '127.0.0.1:7788'\n\n"
	if includeProject {
		text += fmt.Sprintf("[[projects]]\nid = 'p1'\npath = %q\nlabel = 'p1'\n\n", project)
	} else {
		w.exec("UPDATE projects SET deleted_at=? WHERE id='p1'", l35DeletedAt)
	}
	cfg, path := openBotopsConfig(t, text)
	env := &l35World{rotateWorld: w, path: path}
	w.rt.Config = &projection.Service{Config: cfg, Store: w.store, Owned: botopsOwned{}}
	w.rt.RefuseHandedOff = func(ctx context.Context, id string) error {
		to, err := read(w.rt, func(q db.CoreConn) (*string, error) { return db.BotHandedOffTo(ctx, q, id) })
		if err != nil {
			return err
		}
		if to != nil {
			return conflict("handed_off", map[string]any{"handed_off_to": *to})
		}
		return nil
	}
	w.rt.RevokeShare = func(_ context.Context, id string) error {
		env.revoked = append(env.revoked, id)
		return nil
	}
	root := t.TempDir()
	w.rt.Files = Files{DataDir: root,
		BotDir: func(id string) (string, error) { return filepath.Join(root, "bots", id), nil },
		Allow:  func(path string) error { return fmt.Errorf("unexpected restricted workspace: %q", path) },
	}
	w.rt.RestoreRemote = func(_ context.Context, id string) { env.remote = append(env.remote, id) }
	return env
}

func (w *l35World) request(ctx context.Context) request {
	return botopsRequest(w.t, ctx, http.MethodPost, "b1", "restore", "{}", auth.Principal{Kind: auth.User})
}

func (w *l35World) stillDeleted(before []byte) {
	w.t.Helper()
	if got := w.scalar("SELECT deleted_at FROM bots WHERE id='b1'"); got != l35DeletedAt {
		w.t.Errorf("deleted_at=%q want %s", got, l35DeletedAt)
	}
	if !bytes.Equal(botopsConfigBytes(w.t, w.path), before) || w.scalar("SELECT deleted_cfg_json FROM bots WHERE id='b1'") != "{" ||
		w.scalar("SELECT status FROM intents WHERE id='restart'") != "pending" || len(w.remote) != 0 || len(w.emits) != 0 {
		w.t.Fatal("a refused restore changed config, saved snapshot, restart intent or restore side effects")
	}
}

func (w *l35World) asChild() {
	w.t.Helper()
	w.exec(`INSERT INTO bots (id,project_id,name,kind,hook_token,created_at)
		VALUES ('parent','p1','parent','claude','fixture-parent','t');
		UPDATE bots SET managed_by='child', parent_bot_id='parent' WHERE id='b1';`)
}

func TestRestoreRefusesARivalNameOrDeletedOwnerWithoutChangingEitherStore(t *testing.T) {
	for _, tc := range []struct {
		name           string
		includeProject bool
		prepare        func(*l35World)
		reason         string
	}{
		{"same_name", true, func(w *l35World) {
			w.asChild()
			w.exec(`INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,managed_by,parent_bot_id)
				VALUES ('rival','p1','rot','claude','fixture-rival','t','child','parent')`)
		}, "bot name already in use in this project"},
		{"deleted_child_project", true, func(w *l35World) {
			w.asChild()
			w.exec("UPDATE projects SET deleted_at=? WHERE id='p1'", l35DeletedAt)
		}, "the project or parent bot of this child is deleted"},
		{"deleted_child_parent", true, func(w *l35World) {
			w.asChild()
			w.exec("UPDATE bots SET deleted_at=? WHERE id='parent'", l35DeletedAt)
		}, "the project or parent bot of this child is deleted"},
		{"deleted_user_project", false, nil, "the project of this bot is deleted"},
		{"handed_off", true, func(w *l35World) {
			w.exec("UPDATE projects SET handed_off_to='test-owner' WHERE id='p1'")
		}, "handed_off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newL35World(t, tc.includeProject)
			if tc.prepare != nil {
				tc.prepare(w)
			}
			before := botopsConfigBytes(t, w.path)
			status, body := botopsResponse(t, w.request(t.Context()), w.rt, restoreBot)
			if status != http.StatusConflict || body["reason"] != tc.reason {
				t.Errorf("status=%d response=%v want conflict %q", status, body, tc.reason)
			}
			if tc.name == "same_name" && (body["taken_by"] != "rival" || w.scalar("SELECT count(*) FROM bots WHERE id='rival' AND deleted_at IS NULL") != "1") {
				t.Error("the rival bot did not keep its name")
			}
			var wantRevoked []string
			if tc.name != "handed_off" {
				wantRevoked = []string{"b1"}
			}
			if !reflect.DeepEqual(w.revoked, wantRevoked) {
				t.Errorf("share revocations=%v want=%v", w.revoked, wantRevoked)
			}
			w.stillDeleted(before)
		})
	}
}

func TestRestoreRechecksChildOwnershipInsideTheWriteTransaction(t *testing.T) {
	for _, tc := range []struct{ name, deletion string }{
		{"project", "UPDATE projects SET deleted_at=? WHERE id='p1'"},
		{"parent", "UPDATE bots SET deleted_at=? WHERE id='parent'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newL35World(t, true)
			w.asChild()
			ctx, hooks := racepoint.With(t.Context())
			hooks.Arm(pointRestoreChildAfterLiveness, "b1", func(context.Context) { w.exec(tc.deletion, l35DeletedAt) })
			before := botopsConfigBytes(t, w.path)
			status, body := botopsResponse(t, w.request(ctx), w.rt, restoreBot)
			if hooks.Hits(pointRestoreChildAfterLiveness, "b1") != 1 || status != http.StatusConflict ||
				body["reason"] != "the project or parent bot of this child is deleted" ||
				w.scalar("SELECT count(*) FROM supervisor_notes WHERE supervisor_id='b1' AND kind='child_retirement_grace'") != "0" {
				t.Errorf("status=%d response=%v, grace was not rolled back or the race was missed", status, body)
			}
			w.stillDeleted(before)
		})
	}
}

func TestRestoreRebuildsFromDatabaseFieldsWhenTheSavedConfigIsUnreadable(t *testing.T) {
	w := newL35World(t, true)
	w.exec(`UPDATE bots SET role='executor', persona='fixture persona', args_json='["--verbose"]',
		env_json='{"LANG":"C"}', manager_use=0 WHERE id='b1'`)
	status, body := botopsResponse(t, w.request(t.Context()), w.rt, restoreBot)
	if status != http.StatusOK || body["bot_id"] != "b1" {
		t.Fatalf("status=%d response=%v", status, body)
	}
	cfg, err := config.OpenShadowStore(t.Context(), w.path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := cfg.Get()
	if err != nil {
		t.Fatal(err)
	}
	p := projectEntry(&loaded, "p1")
	if p == nil || len(p.Bots) != 1 {
		t.Fatalf("restored project=%+v", p)
	}
	b := p.Bots[0]
	if b.ID == nil || *b.ID != "b1" || b.Name != "rot" || b.Kind != "claude" || b.Role == nil || *b.Role != "executor" ||
		b.Persona == nil || *b.Persona != "fixture persona" || !reflect.DeepEqual(b.Args, []string{"--verbose"}) || b.Env["LANG"] != "C" || b.ManagerUse {
		t.Fatalf("incorrect fallback config entry: %+v", b)
	}
	if w.scalar("SELECT deleted_at FROM bots WHERE id='b1'") != "" || w.scalar("SELECT deleted_cfg_json FROM bots WHERE id='b1'") != "" ||
		w.scalar("SELECT status FROM intents WHERE id='restart'") != "abandoned" ||
		w.scalar("SELECT count(*) FROM runs WHERE bot_id='b1'") != "0" || !reflect.DeepEqual(w.remote, []string{"b1"}) ||
		!reflect.DeepEqual(w.revoked, []string{"b1"}) || len(w.emits) != 2 {
		t.Fatal("restore did not clear the snapshot and abandon the pending restart without starting a run")
	}
}

func TestRestoreRevivesAChildWithoutStartingARunOrWritingConfig(t *testing.T) {
	w := newL35World(t, true)
	w.asChild()
	before := botopsConfigBytes(t, w.path)
	status, body := botopsResponse(t, w.request(t.Context()), w.rt, restoreBot)
	if status != http.StatusOK || body["bot_id"] != "b1" ||
		w.scalar("SELECT count(*) FROM bots WHERE id='b1' AND deleted_at IS NULL AND managed_by='child' AND parent_bot_id='parent'") != "1" ||
		w.scalar("SELECT count(*) FROM runs WHERE bot_id='b1'") != "0" ||
		w.scalar("SELECT count(*) FROM supervisor_notes WHERE supervisor_id='b1' AND kind='child_retirement_grace'") != "1" ||
		w.scalar("SELECT status FROM intents WHERE id='restart'") != "abandoned" ||
		!bytes.Equal(botopsConfigBytes(t, w.path), before) || !reflect.DeepEqual(w.remote, []string{"b1"}) {
		t.Fatalf("status=%d response=%v, child was not restored in place", status, body)
	}
}

type l35FailedFileWrite struct {
	ports.LocalFS
	paths []string
	data  []byte
}

func (f *l35FailedFileWrite) WriteFileAtomic(_ context.Context, path string, data []byte, _ fs.FileMode) error {
	f.paths = append(f.paths, path)
	f.data = bytes.Clone(data)
	return fs.ErrPermission
}

func TestRestoreLeavesTheBotDeletedAndConfigBytesUntouchedOnAtomicWriteFailure(t *testing.T) {
	w := newL35World(t, true)
	fault := &l35FailedFileWrite{LocalFS: localfs.New()}
	store, err := config.OpenShadowStore(t.Context(), w.path, fault)
	if err != nil {
		t.Fatal(err)
	}
	w.rt.Config = &projection.Service{Config: store, Store: w.store, Owned: botopsOwned{}}
	before := botopsConfigBytes(t, w.path)
	status, body := botopsResponse(t, w.request(t.Context()), w.rt, restoreBot)
	msg, _ := body["message"].(string)
	if status != http.StatusBadGateway || body["error"] != "upstream" || !strings.Contains(msg, fs.ErrPermission.Error()) ||
		!reflect.DeepEqual(fault.paths, []string{w.path}) || !bytes.Contains(fault.data, []byte(`id = "b1"`)) {
		t.Errorf("status=%d response=%v write attempts=%v proposed config=%q", status, body, fault.paths, fault.data)
	}
	w.stillDeleted(before)
}

func TestRestoreRunsTheFileAndRemoteStepsWhenAWriteAfterTheConfigCommitFails(t *testing.T) {
	w := newL35World(t, true)
	w.exec("CREATE TRIGGER boom BEFORE UPDATE OF status ON intents BEGIN SELECT RAISE(ABORT,'no abandon'); END")
	status, body := botopsResponse(t, w.request(t.Context()), w.rt, restoreBot)
	if status != http.StatusBadGateway {
		t.Fatalf("status=%d body=%v", status, body)
	}
	if got := w.scalar("SELECT COALESCE(deleted_at,'') FROM bots WHERE id='b1'"); got != "" {
		t.Fatalf("the restore was committed before the failing write: deleted_at=%q", got)
	}
	if !reflect.DeepEqual(w.remote, []string{"b1"}) || len(w.emits) != 2 {
		t.Fatalf("a committed restore must still run its remaining steps: remote=%v emits=%+v", w.remote, w.emits)
	}
}

func TestRestoreAcceptsASavedConfigThatStillHasTheRetiredAutoLowPriorityKey(t *testing.T) {
	w := newL35World(t, true)
	w.exec(`UPDATE bots SET deleted_cfg_json='{"name":"rot","kind":"claude","persona":"saved persona","auto_low_priority":true}' WHERE id='b1'`)
	status, body := botopsResponse(t, w.request(t.Context()), w.rt, restoreBot)
	if status != http.StatusOK || body["bot_id"] != "b1" {
		t.Fatalf("status=%d response=%v", status, body)
	}
	cfg, err := config.OpenShadowStore(t.Context(), w.path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := cfg.Get()
	if err != nil {
		t.Fatal(err)
	}
	p := projectEntry(&loaded, "p1")
	if p == nil || len(p.Bots) != 1 || p.Bots[0].Persona == nil || *p.Bots[0].Persona != "saved persona" {
		t.Fatalf("the saved entry was not used: %+v", p)
	}
	if strings.Contains(string(botopsConfigBytes(t, w.path)), "auto_low_priority") {
		t.Fatal("the retired key was written back")
	}
}
