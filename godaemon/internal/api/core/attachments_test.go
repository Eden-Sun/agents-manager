package core

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type attachRig struct {
	e    *coreEnv
	up   *depstest.Unhandled
	dir  string
	proj string
}

func newAttachRig(t *testing.T) *attachRig {
	t.Helper()
	e, up := routedEnv(t)
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	proj := filepath.Join(t.TempDir(), "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE projects SET path=? WHERE id='p1'", proj+"/")
	e.rt.Mode = ports.ModeReplay
	e.rt.Attach = ShadowAttachments{Root: root, RootDir: dir, Hosts: func(_ context.Context, name string) (bool, bool) {
		return name == "local", name == "local" || name == "far"
	}}
	e.bot("b1", "alfa", "tok-b1")
	return &attachRig{e: e, up: up, dir: dir, proj: proj}
}

func upload(path, ctype string, body []byte, h http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	for k, vs := range h {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func (g *attachRig) row(id string) map[string]any {
	g.e.t.Helper()
	var name, mime, local, agent, host, state string
	var size int64
	if err := g.e.conn.QueryRow("SELECT name,mime,size,local_path,agent_path,host,state FROM attachments WHERE id=?", id).Scan(&name, &mime, &size, &local, &agent, &host, &state); err != nil {
		g.e.t.Fatal(err)
	}
	return map[string]any{"name": name, "mime": mime, "size": size, "local": local, "agent": agent, "host": host, "state": state}
}

func (g *attachRig) count() int64 {
	var n int64
	if err := g.e.conn.QueryRow("SELECT COUNT(*) FROM attachments").Scan(&n); err != nil {
		g.e.t.Fatal(err)
	}
	return n
}

func decodeAttachment(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if w.Code != 200 {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestUploadAttachmentWritesTheRustRowAndOnlyTheShadowTree(t *testing.T) {
	g := newAttachRig(t)
	w := upload("/api/bots/b1/attachments?name=run.log", "text/plain", []byte("boom\n"), userHeaders())
	a := decodeAttachment(t, w)
	id := a["id"].(string)
	file := id + "-run.log"
	want := `{"id":"` + id + `","mime":"text/plain","name":"run.log","path":"` + g.proj + `/.agents-manager/attachments/` + file + `","size":5}`
	if w.Body.String() != want || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("got  %s\nwant %s", w.Body.String(), want)
	}
	r := g.row(id)
	if r["state"] != "ready" || r["name"] != "run.log" || r["local"] != a["path"] || r["agent"] != a["path"] || r["host"] != "local" || r["size"] != int64(5) || r["mime"] != "text/plain" {
		t.Fatalf("row %v", r)
	}
	mirror := filepath.Join(g.dir, "attachfs", g.proj, ".agents-manager", "attachments")
	if got, err := os.ReadFile(filepath.Join(mirror, file)); err != nil || string(got) != "boom\n" {
		t.Fatalf("shadow file %q %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(mirror, ".gitignore")); err != nil || string(got) != "*\n" {
		t.Fatalf(".gitignore %q %v", got, err)
	}
	if ents, err := os.ReadDir(g.proj); err != nil || len(ents) != 0 {
		t.Fatalf("the real project dir was touched: %v %v", ents, err)
	}
	if n := liveCount(t, g.e.live, "attachments"); n != 0 {
		t.Fatalf("the live DB got %d attachments", n)
	}
	if len(g.up.Seen()) != 0 {
		t.Fatalf("forwarded %d times", len(g.up.Seen()))
	}
}

func TestUploadAttachmentNameAndMimeFollowRust(t *testing.T) {
	g := newAttachRig(t)
	for _, c := range []struct {
		query, ctype     string
		name, mime, tail string
	}{
		{"name=notes.md", "", "notes.md", "application/octet-stream", "-notes.md"},
		{"", "image/png", "file", "image/png", "-file.png"},
		{"name=%20%20", "", "file", "application/octet-stream", "-file.bin"},
		{"name=" + "%E5%A0%B1%E5%91%8A+final.PDF", "application/pdf", "報告 final.PDF", "application/pdf", "-final.pdf"},
		{"name=x&name=last.TXT", " Text/Plain ; charset=utf-8", "last.TXT", "Text/Plain", "-last.txt"},
		{"name=a%2Bb%zz.c", "", "a+b%zz.c", "application/octet-stream", "-a-b-zz.c"},
		{"name=%FF.json", "\x01x", "\uFFFD.json", "application/octet-stream", "-file.json"},
		{"name=%E2%82%FF%FF.md", "image/png\x80", "\uFFFD\uFFFD\uFFFD.md", "application/octet-stream", "-file.md"},
		{"name=a.txt", "\timage/gif\t;x", "a.txt", "image/gif", "-a.txt"},
		{"name=a%4zb", "image/x\x7f", "a%4zb", "application/octet-stream", "-a-4zb.bin"},
		{"name=" + strings.Repeat("%20", 10) + strings.Repeat("a", 300), "", strings.Repeat("a", 255), "application/octet-stream", "-" + strings.Repeat("a", 48) + ".bin"},
		{"name=..%5C..%E2%80%AE/ev%00il.png", "", "..\\../evil.png", "application/octet-stream", "-evil.png"},
		{"name=archive.tar.GZ", "application/zip", "archive.tar.GZ", "application/zip", "-archive-tar.gz"},
		{"name=noext", "image/svg+xml", "noext", "image/svg+xml", "-noext.svg"},
		{"name=.bashrc", "", ".bashrc", "application/octet-stream", "-file.bashrc"},
		{"name=x.%E5%A0%B1", "text/csv", "x.報", "text/csv", "-x.csv"},
		{"name=" + strings.Repeat("a", 60) + ".abcdefghij", "", strings.Repeat("a", 60) + ".abcdefghij", "application/octet-stream", "-" + strings.Repeat("a", 48) + ".abcdefgh"},
	} {
		w := upload("/api/bots/b1/attachments?"+c.query, c.ctype, []byte("x"), userHeaders())
		a := decodeAttachment(t, w)
		path := a["path"].(string)
		if a["name"] != c.name || a["mime"] != c.mime || path != g.proj+"/.agents-manager/attachments/"+a["id"].(string)+c.tail {
			t.Errorf("%q %q: got %s", c.query, c.ctype, w.Body.String())
		}
	}
}

func TestUploadAttachmentErrorsKeepTheRustShape(t *testing.T) {
	g := newAttachRig(t)
	g.e.bot("gone", "gone", "t")
	g.e.exec("UPDATE bots SET deleted_at=? WHERE id='gone'", db.Now())
	g.e.exec("INSERT INTO projects (id,path,label,host,created_at,deleted_at) VALUES ('p2','/tmp/p2','P2','local',?,?)", db.Now(), db.Now())
	g.e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('orph','p2','orph','claude','t',?)", db.Now())
	g.e.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('p3','/srv/x','P3','nowhere',?)", db.Now())
	g.e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('lost','p3','lost','claude','t',?)", db.Now())
	g.e.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('p4','/srv/y','P4','far',?)", db.Now())
	g.e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('remote','p4','remote','claude','t',?)", db.Now())
	for _, c := range []struct {
		bot  string
		body []byte
		code int
		want string
	}{
		{"missing", nil, 400, `{"error":"bad_request","message":"attachment is empty"}`},
		{"missing", make([]byte, AttachMaxBytes+1), 400, `{"error":"bad_request","message":"attachment is 52428801 bytes; the limit is 52428800"}`},
		{"missing", make([]byte, attachBodyLimit), 400, `{"error":"bad_request","message":"attachment is 52432896 bytes; the limit is 52428800"}`},
		{"missing", []byte("png"), 404, `{"error":"not_found","what":"bot"}`},
		{"gone", []byte("png"), 404, `{"error":"not_found","what":"bot"}`},
		{"orph", []byte("png"), 404, `{"error":"not_found","what":"bot"}`},
		{"lost", []byte("png"), 502, "{\"error\":\"upstream\",\"message\":\"host `nowhere` is not configured\"}"},
		{"remote", []byte("png"), 503, `{"error":"unavailable","reason":"not_wired","retryable":false,"what":"attachments_remote_host"}`},
	} {
		w := upload("/api/bots/"+c.bot+"/attachments", "image/png", c.body, userHeaders())
		if w.Code != c.code || w.Body.String() != c.want {
			t.Errorf("%s %d bytes: got %d %s, want %d %s", c.bot, len(c.body), w.Code, w.Body.String(), c.code, c.want)
		}
	}
	w := upload("/api/bots/b1/attachments", "image/png", make([]byte, attachBodyLimit+1), userHeaders())
	if w.Code != 413 || w.Body.String() != "Failed to buffer the request body: length limit exceeded" || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("over the body limit: %d %q %q", w.Code, w.Body.String(), w.Header().Get("Content-Type"))
	}
	if g.count() != 0 {
		t.Fatalf("a refused upload left %d rows", g.count())
	}
	a := decodeAttachment(t, upload("/api/bots/b1/attachments", "", make([]byte, AttachMaxBytes), userHeaders()))
	if a["size"] != float64(AttachMaxBytes) {
		t.Fatalf("exactly the limit: %v", a)
	}
}

func TestAFailedShadowWriteMarksTheRowFailedAndLeavesNoFile(t *testing.T) {
	g := newAttachRig(t)
	block := filepath.Join(g.dir, "attachfs", g.proj, ".agents-manager")
	if err := os.MkdirAll(filepath.Dir(block), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(block, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := upload("/api/bots/b1/attachments?name=a.png", "image/png", []byte("png"), userHeaders())
	if w.Code != 502 || !strings.Contains(w.Body.String(), `"message":"create `+g.proj+`/.agents-manager/attachments: `) {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	var state string
	if err := g.e.conn.QueryRow("SELECT state FROM attachments WHERE bot_id='b1'").Scan(&state); err != nil || state != "failed" {
		t.Fatalf("state %q %v", state, err)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(block, "attachments"), 0o755); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(g.dir, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(block, elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, filepath.Join(block, "attachments2")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(block, "attachments")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(block, "attachments2"), filepath.Join(block, "attachments")); err != nil {
		t.Fatal(err)
	}
	if w := upload("/api/bots/b1/attachments?name=b.png", "image/png", []byte("png"), userHeaders()); w.Code != 502 {
		t.Fatalf("a symlinked attachments dir must not be written through: %d %s", w.Code, w.Body.String())
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Fatalf("wrote through the symlink: %v", ents)
	}
}

func TestAProjectPathThatIsNotARealDirFailsLikeRust(t *testing.T) {
	g := newAttachRig(t)
	if err := os.Remove(g.proj); err != nil {
		t.Fatal(err)
	}
	w := upload("/api/bots/b1/attachments?name=a.png", "image/png", []byte("png"), userHeaders())
	if w.Code != 502 || !strings.Contains(w.Body.String(), `"message":"create `+g.proj+`/.agents-manager/attachments: stat `+g.proj+`: no such file`) {
		t.Fatalf("missing project dir: %d %s", w.Code, w.Body.String())
	}
	if err := os.WriteFile(g.proj, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	w = upload("/api/bots/b1/attachments?name=a.png", "image/png", []byte("png"), userHeaders())
	if w.Code != 502 || w.Body.String() != `{"error":"upstream","message":"create `+g.proj+`/.agents-manager/attachments: not a directory"}` {
		t.Fatalf("project path is a file: %d %s", w.Code, w.Body.String())
	}
	var failed int64
	if err := g.e.conn.QueryRow("SELECT COUNT(*) FROM attachments WHERE state='failed'").Scan(&failed); err != nil || failed != 2 {
		t.Fatalf("failed rows %d %v", failed, err)
	}
	if _, err := os.Stat(filepath.Join(g.dir, "attachfs")); !os.IsNotExist(err) {
		t.Fatalf("a mirror was created for a project dir that does not exist: %v", err)
	}
}

func TestAFailedFileWriteIsCleanedUp(t *testing.T) {
	g := newAttachRig(t)
	var cleaned []string
	g.e.rt.Attach = failingFiles{ShadowAttachments: g.e.rt.Attach.(ShadowAttachments), cleaned: &cleaned}
	w := upload("/api/bots/b1/attachments?name=a.png", "image/png", []byte("png"), userHeaders())
	if w.Code != 502 || w.Body.String() != `{"error":"upstream","message":"write boom"}` {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	var id, state, local string
	if err := g.e.conn.QueryRow("SELECT id,state,local_path FROM attachments WHERE bot_id='b1'").Scan(&id, &state, &local); err != nil || state != "failed" {
		t.Fatalf("state %q %v", state, err)
	}
	if len(cleaned) != 1 || cleaned[0] != local || !strings.HasSuffix(local, "/"+id+"-a.png") {
		t.Fatalf("cleanup %v for %s", cleaned, local)
	}
}

type failingFiles struct {
	ShadowAttachments
	cleaned *[]string
}

func (failingFiles) Write(context.Context, AttachmentWrite) error { return errString("write boom") }
func (f failingFiles) Cleanup(_ context.Context, w AttachmentWrite) {
	*f.cleaned = append(*f.cleaned, w.LocalPath)
}

type errString string

func (e errString) Error() string { return string(e) }

func TestUploadAttachmentIsUserOnlyAndCapsConcurrentUploads(t *testing.T) {
	g := newAttachRig(t)
	if w := upload("/api/bots/b1/attachments?name=x.txt", "text/plain", []byte("x"), botHeaders("b1", "tok-b1")); w.Code != 403 {
		t.Fatalf("a bot credential uploaded: %d %s", w.Code, w.Body.String())
	}
	for range UploadConcurrency {
		uploadSlots <- struct{}{}
	}
	w := upload("/api/bots/b1/attachments?name=x.txt", "text/plain", []byte("x"), userHeaders())
	for range UploadConcurrency {
		<-uploadSlots
	}
	if w.Code != 429 || w.Header().Get("Retry-After") != "2" || w.Body.String() != `{"error":"too_many_uploads","max":4,"message":"同時上傳的附件太多，請稍後重試"}` {
		t.Fatalf("full slots: %d %q %s", w.Code, w.Header().Get("Retry-After"), w.Body.String())
	}
	if g.count() != 0 {
		t.Fatal("a refused upload wrote a row")
	}
	for range UploadConcurrency + 1 {
		if w := upload("/api/bots/b1/attachments?name=x.txt", "text/plain", []byte("x"), userHeaders()); w.Code != 200 {
			t.Fatalf("a slot was not given back: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestUploadAttachmentWithoutItsPortIsNotWiredAndUnconfiguredAnswersNotWired(t *testing.T) {
	g := newAttachRig(t)
	g.e.rt.Attach = nil
	w := upload("/api/bots/b1/attachments", "image/png", []byte("png"), userHeaders())
	if w.Code != 503 || w.Body.String() != `{"error":"unavailable","reason":"not_wired","retryable":false,"what":"attachments"}` {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	g.e.rt.Attach = liveFiles{}
	if w := upload("/api/bots/b1/attachments", "image/png", []byte("png"), userHeaders()); w.Code != 503 || !strings.Contains(w.Body.String(), `"what":"attachments"`) {
		t.Fatalf("a port not marked replay must not be used: %d %s", w.Code, w.Body.String())
	}
	g.e.rt.Attach = otherMarked{g.e.rt.Attach.(liveFiles)}
	if w := upload("/api/bots/b1/attachments", "image/png", []byte("png"), userHeaders()); w.Code != 503 {
		t.Fatalf("a port with an unknown mode must not be used: %d %s", w.Code, w.Body.String())
	}
	liveWrite := &liveMarked{}
	g.e.rt.Attach = liveWrite
	g.e.rt.Mode = ports.ModeLive
	if w := upload("/api/bots/b1/attachments", "image/png", []byte("png"), userHeaders()); w.Code != 200 || !liveWrite.wrote {
		t.Fatalf("a live-marked port must be used: %d wrote=%v %s", w.Code, liveWrite.wrote, w.Body.String())
	}
	g.e.rt.Mode = ports.ModeReplay
	rows := g.count()
	reset()
	if w := upload("/api/bots/b1/attachments", "image/png", []byte("png"), userHeaders()); w.Code != http.StatusServiceUnavailable || w.Body.String() != `{"error":"unavailable","reason":"live_not_wired"}` || len(g.up.Seen()) != 0 {
		t.Fatalf("an unconfigured runtime answers live_not_wired: %d %s unhandled %v", w.Code, w.Body, g.up.Seen())
	}
	if g.count() != rows {
		t.Fatal("rows written")
	}
}

func TestAttachmentNamingHelpersMatchRust(t *testing.T) {
	for in, want := range map[string]string{
		"evil\u202Egnp.exe":            "evilgnp.exe",
		"a\x00b\nc\rd\te.png":          "abcde.png",
		"\u2066x\u2069\u200E.txt":      "x.txt",
		"  \n ":                        "file",
		"報告 final.pdf":                 "報告 final.pdf",
		"\u0085 x \u00A0":              "x",
		"a\u200Fb\u202Ac\u2067d\u009f": "abcd",
	} {
		if got := attachCleanName(in); got != want {
			t.Errorf("clean %q = %q, want %q", in, got, want)
		}
	}
	if got := attachCleanName(strings.Repeat("長", 1000)); got != strings.Repeat("長", 255) {
		t.Errorf("clean is not bounded to 255 chars: %d", len([]rune(got)))
	}
	if got := attachCleanName(strings.Repeat("\x01", 300) + "ok"); got != "ok" {
		t.Errorf("removed characters do not count toward the bound: %q", got)
	}
	for _, c := range [][3]string{{"report.PDF", "application/pdf", "pdf"}, {"report", "application/pdf", "pdf"}, {"blob", "application/octet-stream", "bin"},
		{"a.b/c", "", "bc"}, {"x.", "image/gif", "gif"}, {"x.-_", "image/webp", "webp"}, {"y", "image/jpeg", "jpg"}, {"y", "image/heic", "heic"},
		{"y", "image/bmp", "bmp"}, {"y", "application/json", "json"}, {"y", "text/markdown", "md"}, {"y", "text/html", "html"}, {"y", "text/plain", "txt"}, {"y", "Image/png", "bin"}, {"y", "application/zip", "zip"}} {
		if got := attachExtFor(c[0], c[1]); got != c[2] {
			t.Errorf("ext %q %q = %q, want %q", c[0], c[1], got, c[2])
		}
	}
	for in, want := range map[string]string{"../../etc/passwd": "passwd", "???": "file", "a b.c.d": "a-b-c", "-_x_-.y": "_x_", "dir/": "file", "é.png": "file",
		strings.Repeat("z", 50): strings.Repeat("z", 48)} {
		if got := attachSafeStem(in); got != want {
			t.Errorf("stem %q = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]map[string]string{
		"name=a&&b=&=c&name=z": {"name": "z", "b": "", "": "c"},
		"=c&&b":                {"": "c", "b": ""},
		"k=1=2+3%2":            {"k": "1=2 3%2"},
		"%6e%61me=%41":         {"name": "A"},
	} {
		got := formQuery(in)
		if len(got) != len(want) {
			t.Errorf("query %q = %v", in, got)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("query %q[%q] = %q, want %q", in, k, got[k], v)
			}
		}
	}
}

type liveFiles struct{}

func (liveFiles) Host(context.Context, string) (bool, bool) { return true, true }
func (liveFiles) Writes(bool) bool                          { return true }
func (liveFiles) DataDir() string                           { return "/nonexistent" }
func (liveFiles) Write(context.Context, AttachmentWrite) error {
	panic("an unmarked attachment port was written to")
}
func (liveFiles) Cleanup(context.Context, AttachmentWrite) {}

type otherMarked struct{ liveFiles }

func (otherMarked) PortMode() ports.Mode { return ports.Mode("other") }

type liveMarked struct {
	liveFiles
	wrote bool
}

func (*liveMarked) PortMode() ports.Mode { return ports.ModeLive }
func (l *liveMarked) Write(context.Context, AttachmentWrite) error {
	l.wrote = true
	return nil
}

func TestShadowAttachmentsCleanupAndDefaultHosts(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	s := ShadowAttachments{Root: root, RootDir: dir}
	for name, want := range map[string][2]bool{"local": {true, true}, "far": {false, false}, "": {false, false}} {
		if l, c := s.Host(context.Background(), name); l != want[0] || c != want[1] {
			t.Errorf("default host %q = %v %v", name, l, c)
		}
	}
	if s.Writes(false) || !s.Writes(true) || s.DataDir() != dir {
		t.Fatal("shadow writes only local hosts")
	}
	if err := s.Write(context.Background(), AttachmentWrite{Local: false}); err == nil {
		t.Fatal("a remote write reached the shadow writer")
	}
	keep := filepath.Join(dir, "attachfs", "p", "keep")
	gone := filepath.Join(dir, "attachfs", "p", "gone")
	for _, f := range []string{keep, gone} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s.Cleanup(context.Background(), AttachmentWrite{LocalPath: "/p/gone", AgentPath: "/p/keep"})
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatalf("cleanup left the local copy: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("cleanup removed something else: %v", err)
	}
}
