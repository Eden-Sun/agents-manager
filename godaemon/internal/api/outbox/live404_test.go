package outbox_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apioutbox "github.com/Eden-Sun/agents-manager/godaemon/internal/api/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	outboxremote "github.com/Eden-Sun/agents-manager/godaemon/internal/outbox/remote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const liveSeed = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','PROJECT','p','local','t');
INSERT INTO projects(id,path,label,host,created_at) VALUES('pr','/remote/path','r','m4p','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,identity,cwd) VALUES('b1','p1','b1','claude','tok1','t','cc0','CWD');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,identity) VALUES('bs','p1','bs','claude','tok3','t','cc0');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,identity) VALUES('br','pr','br','claude','tok2','t','cc0');
INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES('bs','trusted','/w','t');
INSERT INTO attachments(id,bot_id,name,mime,size,local_path,agent_path,host,created_at) VALUES('att1','b1','x.png','image/png',3,'AGYPATH','AGYPATH','local','t');
INSERT INTO agy_images(bot_id,sha256,attachment_id,size,created_at) VALUES('b1','SHA','att1',3,'CREATED');
`

var agySha = strings.Repeat("a", 64)

type liveEnv struct{ ro *sql.DB }

func (e liveEnv) BotHost(ctx context.Context, botID string) (string, error) {
	var host string
	err := e.ro.QueryRowContext(ctx, `SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL`, botID).Scan(&host)
	return host, err
}

func (liveEnv) HostConn(context.Context, string) (outboxremote.Conn, bool) { return nil, false }

func (liveEnv) Instance() (string, bool) { return "", false }

func (e liveEnv) IsShareBot(ctx context.Context, botID string) (bool, error) {
	var shared bool
	err := e.ro.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM shared_bots WHERE bot_id = ?)`, botID).Scan(&shared)
	return shared, err
}

type liveFx struct {
	fx
	store *db.CoreStore
	agy   string
}

func setupLive(t *testing.T) liveFx {
	t.Helper()
	project := t.TempDir()
	dataDir := t.TempDir()
	agy := filepath.Join(dataDir, "attachments", "b1", "agy-"+agySha+".png")
	seed := strings.NewReplacer(
		"PROJECT", project,
		"CWD", filepath.Join(project, "sub"),
		"AGYPATH", agy,
		"SHA", agySha,
		"CREATED", time.Now().UTC().Add(-time.Minute).Format("2006-01-02T15:04:05.000Z"),
	).Replace(liveSeed)
	_, ro := testdb.Fresh(t, seed)
	store, _ := testdb.ShadowStore(t, seed)
	if err := os.MkdirAll(filepath.Dir(agy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agy, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_GO_P2_GROUPS", "outbox")
	t.Setenv("HOME", t.TempDir())
	deps.Configure(deps.Deps{DB: ro, LiveStore: store, DataDir: dataDir, UIToken: auth.Fixed(token), Live: true, Upstream: http.NotFoundHandler()})
	apioutbox.ConfigureRemote(liveEnv{ro: ro})
	t.Cleanup(apioutbox.ResetRemote)
	t.Cleanup(deps.Reset)
	forwarded := 0
	return liveFx{fx{t, dataDir, project, routes.Handler(http.NotFoundHandler()), &forwarded}, store, agy}
}

func (f liveFx) want(method, target string, status int) map[string]any {
	f.t.Helper()
	w := f.do(method, target)
	if w.Code != status || strings.Contains(w.Body.String(), "404 page not found") {
		f.t.Fatalf("%s %s: code %d body %q, want %d", method, target, w.Code, w.Body.String(), status)
	}
	out := map[string]any{}
	if strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			f.t.Fatalf("%s %s: %v", method, target, err)
		}
	}
	return out
}

func TestLiveOutboxListsSharedBotsAndAgyImagesInsteadOfAnsweringNotFound(t *testing.T) {
	f := setupLive(t)
	d := f.outbox("b1")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(d, "agy-images"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "agy-images", agySha+".png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := f.want(http.MethodGet, "/api/bots/b1/outbox", http.StatusOK)["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("files = %v", files)
	}
	first, second := files[0].(map[string]any), files[1].(map[string]any)
	if first["name"] != "a.txt" || second["name"] != "agy-images/"+agySha+".png" || second["source"] != "agy" {
		t.Fatalf("files = %v", files)
	}

	f.outbox("bs")
	shared := f.want(http.MethodGet, "/api/bots/bs/outbox", http.StatusOK)
	usage, _ := shared["share_usage"].(map[string]any)
	if shared["kept"] != true || shared["keep_days"] != float64(outbox.ShareKeepDays) || shared["ttl_secs"] != nil || usage["cap"] == nil {
		t.Fatalf("shared listing = %v", shared)
	}

	if got := f.want(http.MethodGet, "/api/bots/nope/outbox", http.StatusNotFound); got["what"] != "bot" {
		t.Fatalf("unknown bot = %v", got)
	}
	if got := f.want(http.MethodGet, "/api/bots/br/outbox", http.StatusOK); got["reason"] != "outbox_remote_unreachable" {
		t.Fatalf("remote bot = %v", got)
	}
}

func TestLiveOutboxFileDeleteAndImageAnswerLikeRustInsteadOfNotFound(t *testing.T) {
	f := setupLive(t)
	d := f.outbox("b1")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	big, err := os.Create(filepath.Join(d, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(outbox.MaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	big.Close()

	w := f.do(http.MethodGet, "/api/bots/b1/outbox/file?path=agy-images/"+agySha+".png")
	if w.Code != http.StatusOK || w.Body.String() != "png" || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("agy download: code %d type %q body %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	if w := f.do(http.MethodGet, "/api/bots/b1/outbox/file?path=a.txt&path=a.txt"); w.Code != http.StatusOK || w.Body.String() != "hello" {
		t.Fatalf("repeated path: code %d body %q", w.Code, w.Body.String())
	}
	for _, target := range []string{"/api/bots/b1/outbox/file?path=missing.txt", "/api/bots/b1/outbox/file?path=../../x.txt", "/api/bots/b1/outbox/file?path=agy-images/" + strings.Repeat("b", 64) + ".png"} {
		if got := f.want(http.MethodGet, target, http.StatusNotFound); got["what"] != "file" {
			t.Fatalf("%s = %v", target, got)
		}
	}
	if got := f.want(http.MethodGet, "/api/bots/b1/outbox/file?path=big.bin", http.StatusConflict); got["reason"] != "file_too_large" || got["max"] != float64(outbox.MaxBytes) {
		t.Fatalf("too large = %v", got)
	}

	if got := f.want(http.MethodDelete, "/api/bots/b1/outbox/file?path=sub//x.txt", http.StatusBadRequest); got["reason"] != "outbox_untrusted" {
		t.Fatalf("untrusted delete = %v", got)
	}
	if got := f.want(http.MethodDelete, "/api/bots/b1/outbox/file?path=missing.txt", http.StatusNotFound); got["reason"] != "outbox_file_gone" {
		t.Fatalf("gone delete = %v", got)
	}
	if got := f.want(http.MethodDelete, "/api/bots/b-1/outbox/file?path=a.txt", http.StatusNotFound); got["what"] != "bot" {
		t.Fatalf("bad bot delete = %v", got)
	}
	f.want(http.MethodDelete, "/api/bots/b1/outbox/file?path=a.txt", http.StatusNoContent)
	if _, err := os.Stat(filepath.Join(d, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("a.txt still there")
	}

	if got := f.want(http.MethodGet, "/api/bots/b1/local-image?path=../outside.png", http.StatusNotFound); got["what"] != "image" {
		t.Fatalf("image escape = %v", got)
	}
	if got := f.want(http.MethodGet, "/api/bots/nope/local-image?path=a.png", http.StatusNotFound); got["what"] != "bot" {
		t.Fatalf("image unknown bot = %v", got)
	}
	if got := f.want(http.MethodGet, "/api/bots/%ff/outbox", http.StatusBadRequest); got["message"] != "Invalid URL: Invalid UTF-8 in `id`" {
		t.Fatalf("invalid id = %v", got)
	}
}

func TestLiveOutboxDeletesAnAgyImageAndClearsItsAttachment(t *testing.T) {
	f := setupLive(t)
	target := "/api/bots/b1/outbox/file?path=agy-images/" + agySha + ".png"
	if got := f.want(http.MethodDelete, target, http.StatusOK); got["attachment_id"] != "att1" {
		t.Fatalf("agy delete = %v", got)
	}
	if _, err := os.Stat(f.agy); !os.IsNotExist(err) {
		t.Fatal("agy image still there")
	}
	var local string
	if err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), `SELECT local_path FROM attachments WHERE id = 'att1'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&local)
	}); err != nil || local != "" {
		t.Fatalf("local_path = %q, %v", local, err)
	}
	if got := f.want(http.MethodDelete, target, http.StatusNotFound); got["reason"] != "outbox_file_gone" || got["attachment_id"] != "att1" {
		t.Fatalf("second agy delete = %v", got)
	}
}
