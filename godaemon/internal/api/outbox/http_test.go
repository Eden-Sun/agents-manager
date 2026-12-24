package outbox_test

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apioutbox "github.com/Eden-Sun/agents-manager/godaemon/internal/api/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const token = "ui-test-token"

const seed = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','PROJECT','p','local','t');
INSERT INTO projects(id,path,label,host,created_at) VALUES('pr','/remote/path','r','m4p','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,identity,cwd) VALUES('b1','p1','b1','claude','tok1','t','cc0','CWD');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,identity) VALUES('br','pr','br','claude','tok2','t','cc0');
`

type fx struct {
	t         *testing.T
	dir       string
	project   string
	handler   http.Handler
	forwarded *depstest.Unhandled
}

func setup(t *testing.T) fx {
	t.Helper()
	project := t.TempDir()
	dir, ro := testdb.Fresh(t, strings.NewReplacer("PROJECT", project, "CWD", filepath.Join(project, "sub")).Replace(seed))
	t.Setenv("HOME", t.TempDir())
	unhandled := depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(token)})
	apioutbox.ConfigureRemote(liveEnv{ro: ro})
	t.Cleanup(apioutbox.ResetRemote)
	return fx{t, dir, project, routes.Handler(http.NotFoundHandler()), unhandled}
}

func (f fx) do(method, target string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
	r.Header.Set("X-AM-Token", token)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f fx) outbox(botDir string) string {
	d := filepath.Join(f.dir, "outbox", botDir)
	if err := os.MkdirAll(d, 0o755); err != nil {
		f.t.Fatal(err)
	}
	return d
}

func TestLocalListServedByGo(t *testing.T) {
	f := setup(t)
	d := f.outbox("b1")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := f.do(http.MethodGet, "/api/bots/b1/outbox")
	if w.Code != http.StatusOK || len(f.forwarded.Seen()) != 0 {
		t.Fatalf("list code=%d forwarded=%d body=%s", w.Code, len(f.forwarded.Seen()), w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"name":"a.txt"`) || !strings.Contains(w.Body.String(), `"ttl_secs":3600`) {
		t.Fatalf("list body = %s", w.Body.String())
	}
}

func TestRemoteAndUnknownBotsAreAnsweredHereWithoutLocalFiles(t *testing.T) {
	f := setup(t)
	for _, c := range []struct {
		target string
		status int
		body   string
	}{
		{"/api/bots/br/outbox", 200, `{"files":[],"host":"m4p","reason":"outbox_remote_unreachable","ttl_secs":3600}`},
		{"/api/bots/nope/outbox", 404, `{"error":"not_found","what":"bot"}`},
		{"/api/bots/nope/outbox/file?path=a.txt", 404, `{"error":"not_found","what":"bot"}`},
		{"/api/bots/nope/local-image?path=a.png", 404, `{"error":"not_found","what":"bot"}`},
	} {
		if w := f.do(http.MethodGet, c.target); w.Code != c.status || w.Body.String() != c.body || len(f.forwarded.Seen()) != 0 {
			t.Fatalf("%s: %d %s unhandled=%v", c.target, w.Code, w.Body.String(), f.forwarded.Seen())
		}
	}
}

func TestTraversalAndAgyAreRefusedNotServed(t *testing.T) {
	f := setup(t)
	d := f.outbox("b1")
	if err := os.WriteFile(filepath.Join(f.dir, "secret.txt"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	const noFile = `{"error":"not_found","what":"file"}`
	for _, c := range []struct {
		target string
		status int
		body   string
	}{
		{"/api/bots/b1/outbox/file?path=../../secret.txt", 404, noFile},
		{"/api/bots/b1/outbox/file?path=/etc/passwd", 404, noFile},
		{"/api/bots/b1/outbox/file?path=.env", 404, noFile},
		{"/api/bots/b1/outbox/file?path=agy-images/x.png", 404, noFile},
		{"/api/bots/b1/outbox/file?path=a.txt&path=a.txt", 200, "ok"},
		{"/api/bots/b1/outbox/file", 400, `{"error":"bad_request","message":"path required"}`},
	} {
		if w := f.do(http.MethodGet, c.target); w.Code != c.status || w.Body.String() != c.body || len(f.forwarded.Seen()) != 0 {
			t.Fatalf("%s: %d %s unhandled=%v", c.target, w.Code, w.Body.String(), f.forwarded.Seen())
		}
	}
}

func TestFileDownloadHeadersAndBody(t *testing.T) {
	f := setup(t)
	d := f.outbox("b1")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := f.do(http.MethodGet, "/api/bots/b1/outbox/file?path=a.txt")
	body, _ := io.ReadAll(w.Body)
	if w.Code != http.StatusOK || string(body) != "hello" {
		t.Fatalf("download code=%d body=%q", w.Code, body)
	}
	if w.Header().Get("Content-Disposition") != `attachment; filename="a.txt"; filename*=UTF-8''a.txt` {
		t.Fatalf("disposition = %q", w.Header().Get("Content-Disposition"))
	}
	if w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Length") != "5" {
		t.Fatalf("headers = %v", w.Header())
	}
}

func TestDeleteServedByGo(t *testing.T) {
	f := setup(t)
	d := f.outbox("b1")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := f.do(http.MethodDelete, "/api/bots/b1/outbox/file?path=a.txt"); w.Code != http.StatusNoContent || len(f.forwarded.Seen()) != 0 {
		t.Fatalf("delete code=%d forwarded=%d", w.Code, len(f.forwarded.Seen()))
	}
	if _, err := os.Stat(filepath.Join(d, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("file still there")
	}
}

func TestLocalImageServedByGo(t *testing.T) {
	f := setup(t)
	if err := os.MkdirAll(filepath.Join(f.project, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.project, "sub", "pic.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.project, "outside.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := f.do(http.MethodGet, "/api/bots/b1/local-image?path=pic.png")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Cache-Control") != "private, no-cache" || len(f.forwarded.Seen()) != 0 {
		t.Fatalf("image code=%d type=%q forwarded=%d", w.Code, w.Header().Get("Content-Type"), len(f.forwarded.Seen()))
	}
	if w := f.do(http.MethodGet, "/api/bots/b1/local-image?path=../outside.png"); w.Code != http.StatusNotFound || w.Body.String() != `{"error":"not_found","what":"image"}` || len(f.forwarded.Seen()) != 0 {
		t.Fatalf("escape not refused: %d %s unhandled=%v", w.Code, w.Body.String(), f.forwarded.Seen())
	}
}

func TestDeleteShapesAxumRejectsAreRefusedNotDeleted(t *testing.T) {
	f := setup(t)
	d := f.outbox("b1")
	for _, name := range []string{"a.txt", "sub/dbl.txt", "sub/dot.txt"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(d, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, name), []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"/api/bots/b1/outbox/file?path=" + filepath.Join(d, "a.txt"), "/api/bots/b1/outbox/file?path=sub//dbl.txt", "/api/bots/b1/outbox/file?path=sub/./dot.txt"} {
		if w := f.do(http.MethodDelete, q); w.Code != http.StatusBadRequest || w.Body.String() != `{"error":"bad_request","reason":"outbox_untrusted"}` || len(f.forwarded.Seen()) != 0 {
			t.Fatalf("%s: %d %s unhandled=%v", q, w.Code, w.Body.String(), f.forwarded.Seen())
		}
	}
	for _, name := range []string{"a.txt", "sub/dbl.txt", "sub/dot.txt"} {
		if _, err := os.Stat(filepath.Join(d, name)); err != nil {
			t.Fatalf("%s removed: %v", name, err)
		}
	}
}
