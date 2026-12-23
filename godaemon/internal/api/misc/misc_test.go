package misc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const uiToken = "ui-test-token"

type fx struct {
	t         *testing.T
	dir       string
	home      string
	handler   http.Handler
	forwarded *[]string
}

func setup(t *testing.T, seed string) fx {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_GO_P2_GROUPS", "misc")
	var forwarded []string
	deps.Configure(deps.Deps{
		DB:      ro,
		DataDir: dir,
		UIToken: auth.Fixed(uiToken),
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/healthz" {
				w.WriteHeader(http.StatusOK)
				return
			}
			body, _ := io.ReadAll(r.Body)
			forwarded = append(forwarded, r.Method+" "+r.URL.RequestURI()+" "+string(body))
			w.WriteHeader(http.StatusTeapot)
		}),
	})
	t.Cleanup(deps.Reset)
	return fx{t: t, dir: dir, home: home, handler: routes.Handler(http.NotFoundHandler()), forwarded: &forwarded}
}

func (f fx) doRaw(method, target, body string, headers ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	var rd io.Reader
	if body != "" || method == http.MethodPost || method == http.MethodPut {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, "http://127.0.0.1"+target, rd)
	if method == http.MethodPost || method == http.MethodPut {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("X-AM-Token", uiToken)
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i+1] == "" {
			r.Header.Del(headers[i])
		} else {
			r.Header.Set(headers[i], headers[i+1])
		}
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f fx) doJSON(method, target, body string, headers ...string) (int, map[string]any, http.Header) {
	f.t.Helper()
	w := f.doRaw(method, target, body, headers...)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Header()
}

func TestPutModelModeReturnsDeprecatedConflictAndProxiesNonUserOrBadJSON(t *testing.T) {
	f := setup(t, "")
	code, out, _ := f.doJSON(http.MethodPut, "/api/model-mode", `{"mode":"claude_codex"}`)
	if code != http.StatusConflict || out["error"] != "deprecated" || out["effective"] != false || out["message"] != modelModeMessage {
		t.Fatalf("code=%d out=%v", code, out)
	}
	for _, body := range []string{`{}`, `null`, `[1,2]`, `"str"`} {
		code, out, _ := f.doJSON(http.MethodPut, "/api/model-mode", body)
		if code != http.StatusConflict || out["error"] != "deprecated" {
			t.Fatalf("body=%s code=%d out=%v", body, code, out)
		}
	}
	if len(*f.forwarded) != 0 {
		t.Fatalf("unexpected forward: %v", *f.forwarded)
	}

	cases := []struct {
		body    string
		headers []string
		want    int
	}{
		{`{"mode":"claude_codex"}`, []string{"X-AM-Token", "", "X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "tok"}, http.StatusUnauthorized},
		{`{"mode":"claude_codex"}`, []string{"X-AM-Token", "", "X-AM-Service-Id", "daemon-swap", "X-AM-Service-Token", "tok"}, http.StatusUnauthorized},
		{`{"mode":"claude_codex"}`, []string{"X-AM-Token", "", "X-AM-Child-Spawn-Id", "c1", "X-AM-Child-Token", "tok"}, http.StatusForbidden},
		{`{"mode":"claude_codex"}`, []string{"X-AM-Token", "wrong"}, http.StatusUnauthorized},
		{`{"mode":"claude_codex"}`, []string{"Content-Type", "text/plain"}, http.StatusTeapot},
		{`{`, nil, http.StatusTeapot},
		{`{"a":1}{}`, nil, http.StatusTeapot},
		{`{"a":"\ud800"}`, nil, http.StatusTeapot},
		{strings.Repeat(`"x"`, 1<<20), nil, http.StatusTeapot},
	}
	forwards := 0
	for i, c := range cases {
		before := len(*f.forwarded)
		code, _, _ := f.doJSON(http.MethodPut, "/api/model-mode", c.body, c.headers...)
		if code != c.want {
			t.Fatalf("case %d: code=%d want %d", i, code, c.want)
		}
		if c.want == http.StatusTeapot && len(*f.forwarded) != before+1 {
			t.Fatalf("case %d: not forwarded to upstream", i)
		}
		if c.want == http.StatusForbidden && len(*f.forwarded) != before {
			t.Fatalf("case %d: service principal was forwarded past the UserOnly gate", i)
		}
		if c.want == http.StatusTeapot {
			forwards++
		}
	}
	if len(*f.forwarded) != forwards {
		t.Fatalf("forwarded=%d want %d", len(*f.forwarded), forwards)
	}
}

func TestDirsPathExpandsOnlyTildeAndTildeSlash(t *testing.T) {
	home := "/h/me"
	for _, blank := range []*string{nil, strPtr(""), strPtr("  "), strPtr("~")} {
		got, err := expandDirPath(blank, home)
		if err != nil || got != "/h/me" {
			t.Fatalf("expandDirPath(%v) = %q, %v", blank, got, err)
		}
	}
	if got, err := expandDirPath(strPtr("~/a/b"), home); err != nil || got != "/h/me/a/b" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	if got, err := expandDirPath(strPtr("  ~/a/b "), home); err != nil || got != "/h/me/a/b" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	if got, err := expandDirPath(strPtr("/abs/x"), home); err != nil || got != "/abs/x" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	for _, bad := range []string{"~2", "~backup/x", "rel/dir", "./x", ".."} {
		if _, err := expandDirPath(strPtr(bad), home); err == nil || err.Status != 400 {
			t.Fatalf("%q want 400, got %v", bad, err)
		}
	}
}

func strPtr(s string) *string {
	return &s
}

func TestDirsListingRefusesTildeUserAndRelativePaths(t *testing.T) {
	f := setup(t, "")
	for _, bad := range []string{"~no-such", "relative"} {
		code, out, _ := f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(bad), "")
		if code != 400 || out["error"] != "bad_request" || !strings.Contains(fmt.Sprint(out["message"]), "absolute") {
			t.Fatalf("GET %q: code=%d out=%v", bad, code, out)
		}
		code, out, _ = f.doJSON(http.MethodPost, "/api/fs/dirs", fmt.Sprintf(`{"parent":%q,"name":"n"}`, bad))
		if code != 400 || out["error"] != "bad_request" || !strings.Contains(fmt.Sprint(out["message"]), "absolute") {
			t.Fatalf("POST %q: code=%d out=%v", bad, code, out)
		}
	}
}

func TestDirsCredentialAndDaemonDirectoriesAreNotListed(t *testing.T) {
	home := "/home/u"
	data := "/srv/am-data"
	denied := []string{
		"/home/u/.ssh", "/home/u/.ssh/keys", "/home/u/.gnupg", "/home/u/.aws", "/home/u/.kube",
		"/home/u/.config/agents-manager", "/home/u/.config/agents-manager/bots/B1",
		"/home/u/.claude", "/home/u/.claude-cc1/projects", "/home/u/.codex", "/home/u/.grok",
		"/home/u/.gemini", "/home/u/.gemini/antigravity-cli",
		"/srv/am-data", "/srv/am-data/bots",
	}
	for _, p := range denied {
		if !fsDirDenied(p, home, data) {
			t.Fatalf("%s must be denied", p)
		}
	}
	allowed := []string{
		"/", "/home", "/home/u", "/home/u/project", "/home/u/.config",
		"/home/u/.sshx", "/home/u/.claudeish", "/home/u/.geminix", "/srv", "/srv/am-data2",
	}
	for _, p := range allowed {
		if fsDirDenied(p, home, data) {
			t.Fatalf("%s must not be denied", p)
		}
	}

	f := setup(t, "")
	code, out, _ := f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(f.dir), "")
	if code != 403 || out["error"] != "forbidden" || out["reason"] != "directory_not_browsable" {
		t.Fatalf("code=%d out=%v", code, out)
	}

	secret := filepath.Join(f.home, "secret-store")
	if err := os.MkdirAll(filepath.Join(secret, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(f.home, ".ssh")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"~/secret-store", "~/secret-store/inner"} {
		code, out, _ := f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(p), "")
		if code != 403 || out["reason"] != "directory_not_browsable" {
			t.Fatalf("symlink alias %s: code=%d out=%v", p, code, out)
		}
	}
}

func TestDirsAHugeDirectoryIsCappedAndSaysSo(t *testing.T) {
	f := setup(t, "")
	many := filepath.Join(f.home, "many")
	for i := 0; i < 2100; i++ {
		if err := os.MkdirAll(filepath.Join(many, fmt.Sprintf("d%04d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	code, out, _ := f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(many), "")
	if code != 200 || len(out["entries"].([]any)) != 2000 || out["truncated"] != true {
		t.Fatalf("many: code=%d len=%d truncated=%v", code, len(out["entries"].([]any)), out["truncated"])
	}

	small := filepath.Join(f.home, "small")
	if err := os.MkdirAll(filepath.Join(small, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, _ = f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(small), "")
	if code != 200 || out["truncated"] != false {
		t.Fatalf("small: code=%d out=%v", code, out)
	}
}

func TestDirsDoesNotFollowAPathReplacedByASymlinkAfterAuthorization(t *testing.T) {
	base := t.TempDir()
	browse := filepath.Join(base, "browse")
	protected := filepath.Join(base, "protected")
	if err := os.MkdirAll(filepath.Join(browse, "visible"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(protected, "credential-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	authorizedPath, err := canonicalize(browse)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(browse, filepath.Join(base, "browse-before-swap")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(protected, browse); err != nil {
		t.Fatal(err)
	}
	if _, _, err := localDirEntries(authorizedPath, false); err == nil {
		t.Fatal("reopened path must refuse the swapped symlink")
	}
}

func TestDirsNotADirectoryErrorDoesNotRevealSymlinkTarget(t *testing.T) {
	f := setup(t, "")
	tmp := filepath.Join(f.home, "linktest")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(tmp, "secret-target-file.txt")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmp, "innocent-link")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	code, out, _ := f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(link), "")
	if code != 400 || out["error"] != "bad_request" {
		t.Fatalf("code=%d out=%v", code, out)
	}
	if strings.Contains(fmt.Sprint(out["message"]), "secret-target-file") {
		t.Fatalf("error revealed symlink target: %v", out["message"])
	}

	broken := filepath.Join(tmp, "broken-link")
	if err := os.Symlink(filepath.Join(tmp, "secret-missing-target"), broken); err != nil {
		t.Fatal(err)
	}
	code, out, _ = f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(broken), "")
	if code != 400 || strings.Contains(fmt.Sprint(out["message"]), "secret-missing-target") {
		t.Fatalf("broken symlink revealed target: code=%d out=%v", code, out)
	}
}

func TestDirsListsGitHiddenAndSymlinkDirs(t *testing.T) {
	f := setup(t, "")
	root := filepath.Join(f.home, "proj")
	if err := os.MkdirAll(filepath.Join(root, "repo", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "repo"), filepath.Join(root, "sym-repo")); err != nil {
		t.Fatal(err)
	}

	code, out, _ := f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape("~/proj"), "")
	if code != 200 {
		t.Fatalf("code=%d out=%v", code, out)
	}
	entries := out["entries"].([]any)
	if len(entries) != 3 {
		t.Fatalf("entries=%v", entries)
	}
	byName := map[string]map[string]any{}
	for _, e := range entries {
		m := e.(map[string]any)
		byName[m["name"].(string)] = m
	}
	if byName["plain"]["git"] != false || byName["repo"]["git"] != true || byName["sym-repo"]["git"] != false {
		t.Fatalf("unexpected git flags: %v", byName)
	}

	code, out, _ = f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape("~/proj")+"&hidden=true", "")
	if code != 200 || len(out["entries"].([]any)) != 4 {
		t.Fatalf("hidden=true: code=%d out=%v", code, out)
	}
}

func TestNewDirNameIsASinglePlainPathSegment(t *testing.T) {
	bad := []string{"", "  ", ".", "..", "a/b", "../x", "/", "a\nb", "a\x00b", "\u202ertl", strings.Repeat("x", 256)}
	for _, n := range bad {
		if _, err := checkNewDirName(n); err == nil || err.Status != 400 {
			t.Fatalf("%q want 400, got %v", n, err)
		}
	}
	good := [][2]string{{"proj", "proj"}, {"  proj  ", "proj"}, {"新 專案", "新 專案"}, {".hidden", ".hidden"}, {"-dash", "-dash"}, {"a..b", "a..b"}}
	for _, c := range good {
		got, err := checkNewDirName(c[0])
		if err != nil || got != c[1] {
			t.Fatalf("%q = %q, %v want %q", c[0], got, err, c[1])
		}
	}
	if _, err := checkNewDirName(strings.Repeat("x", 255)); err != nil {
		t.Fatal(err)
	}
}

func TestMkdirCreatesFolderUnderBrowsedParentAndReturnsPath(t *testing.T) {
	f := setup(t, "")
	parent, err := canonicalize(f.home)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"new-proj", "新 專案", ".hidden", "-dash", "  padded  "} {
		body, _ := json.Marshal(map[string]any{"parent": parent, "name": name})
		code, out, _ := f.doJSON(http.MethodPost, "/api/fs/dirs", string(body))
		trimmed := strings.TrimSpace(name)
		want := filepath.Join(parent, trimmed)
		if code != 200 || out["path"] != want || out["name"] != trimmed || out["parent"] != parent {
			t.Fatalf("%q: code=%d out=%v", name, code, out)
		}
		st, err := os.Stat(want)
		if err != nil || !st.IsDir() {
			t.Fatalf("%s not created: %v", want, err)
		}
	}
	code, listing, _ := f.doJSON(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(parent), "")
	if code != 200 {
		t.Fatalf("listing code=%d", code)
	}
	found := false
	for _, e := range listing["entries"].([]any) {
		if e.(map[string]any)["name"] == "new-proj" {
			found = true
		}
	}
	if !found {
		t.Fatalf("new-proj missing from listing: %v", listing)
	}
}

func TestMkdirConflictWhenNameExistsAndTouchesNothing(t *testing.T) {
	f := setup(t, "")
	tmp, _ := canonicalize(f.home)
	if err := os.Mkdir(filepath.Join(tmp, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "file"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(tmp, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dir", "file", "link"} {
		body, _ := json.Marshal(map[string]any{"parent": tmp, "name": name})
		code, out, _ := f.doJSON(http.MethodPost, "/api/fs/dirs", string(body))
		if code != 409 || out["error"] != "conflict" || out["reason"] != "already_exists" || !strings.Contains(fmt.Sprint(out["message"]), name) {
			t.Fatalf("%s: code=%d out=%v", name, code, out)
		}
	}
	data, err := os.ReadFile(filepath.Join(tmp, "file"))
	if err != nil || string(data) != "keep" {
		t.Fatalf("file touched: %q %v", data, err)
	}
	entries, err := os.ReadDir(elsewhere)
	if err != nil || len(entries) != 0 {
		t.Fatalf("symlink target touched: %v %v", entries, err)
	}
}

func TestMkdirRefusesBadNamesAndNeverEscapesParent(t *testing.T) {
	f := setup(t, "")
	tmp, _ := canonicalize(f.home)
	inner := filepath.Join(tmp, "inner")
	if err := os.Mkdir(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := []string{"", "   ", ".", "..", "../escaped", "a/b", "/abs", "a\nb", "a\x00b", "tab\tname", strings.Repeat("x", 256)}
	for _, name := range bad {
		body, _ := json.Marshal(map[string]any{"parent": inner, "name": name})
		code, out, _ := f.doJSON(http.MethodPost, "/api/fs/dirs", string(body))
		if code != 400 || out["error"] != "bad_request" {
			t.Fatalf("%q: code=%d out=%v", name, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, "escaped")); !os.IsNotExist(err) {
		t.Fatal("escaped dir must not exist")
	}
	entries, _ := os.ReadDir(inner)
	if len(entries) != 0 {
		t.Fatalf("inner not empty: %v", entries)
	}
}

func TestMkdirDenylistAndNeedsExistingDirAsParent(t *testing.T) {
	f := setup(t, "")
	code, out, _ := f.doJSON(http.MethodPost, "/api/fs/dirs", fmt.Sprintf(`{"parent":%q,"name":"x"}`, f.dir))
	if code != 403 || out["reason"] != "directory_not_browsable" {
		t.Fatalf("data_dir mkdir: code=%d out=%v", code, out)
	}
	code, out, _ = f.doJSON(http.MethodPost, "/api/fs/dirs", `{"parent":"~","name":".claude-new"}`)
	if code != 403 || out["reason"] != "directory_not_browsable" {
		t.Fatalf(".claude-new mkdir: code=%d out=%v", code, out)
	}
	if _, err := os.Stat(filepath.Join(f.home, ".claude-new")); !os.IsNotExist(err) {
		t.Fatal(".claude-new must not be created")
	}

	tmp, _ := canonicalize(f.home)
	if err := os.WriteFile(filepath.Join(tmp, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, parent := range []string{filepath.Join(tmp, "missing"), filepath.Join(tmp, "f")} {
		body, _ := json.Marshal(map[string]any{"parent": parent, "name": "n"})
		code, _, _ := f.doJSON(http.MethodPost, "/api/fs/dirs", string(body))
		if code != 400 {
			t.Fatalf("parent=%s code=%d want 400", parent, code)
		}
	}
	realDir := filepath.Join(tmp, "real")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmp, "lnk")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"parent": link, "name": "via-link"})
	code, out, _ = f.doJSON(http.MethodPost, "/api/fs/dirs", string(body))
	if code != 200 || out["path"] != filepath.Join(realDir, "via-link") {
		t.Fatalf("symlink parent: code=%d out=%v", code, out)
	}
}

func TestFsDirsErrorMessagesMatchRust(t *testing.T) {
	f := setup(t, "")
	base, err := canonicalize(f.home)
	if err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(base, "file")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	missingPath := filepath.Join(base, "missing")
	notDirSubPath := filepath.Join(filePath, "sub")

	wantMissing := rustio.Format(syscall.ENOENT)
	wantNotDir := rustio.Format(syscall.ENOTDIR)
	wantPerm := rustio.Format(syscall.EACCES)
	if runtime.GOOS == "linux" {
		wantMissing = "No such file or directory (os error 2)"
		wantNotDir = "Not a directory (os error 20)"
		wantPerm = "Permission denied (os error 13)"
	}

	assertBadMsg := func(method, reqPath, body, want string) {
		t.Helper()
		code, out, _ := f.doJSON(method, reqPath, body)
		if code != 400 || out["error"] != "bad_request" || out["message"] != want {
			t.Fatalf("%s %s: code=%d err=%v msg=%q, want %q", method, reqPath, code, out["error"], out["message"], want)
		}
	}

	assertBadMsg(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(missingPath), "", missingPath+": "+wantMissing)
	assertBadMsg(http.MethodPost, "/api/fs/dirs", fmt.Sprintf(`{"parent":%q,"name":"child"}`, missingPath), missingPath+": "+wantMissing)

	assertBadMsg(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(filePath), "", filePath+" is not a directory")
	assertBadMsg(http.MethodPost, "/api/fs/dirs", fmt.Sprintf(`{"parent":%q,"name":"child"}`, filePath), filePath+" is not a directory")

	assertBadMsg(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(notDirSubPath), "", notDirSubPath+": "+wantNotDir)
	assertBadMsg(http.MethodPost, "/api/fs/dirs", fmt.Sprintf(`{"parent":%q,"name":"child"}`, notDirSubPath), notDirSubPath+": "+wantNotDir)

	loopPath := filepath.Join(base, "loop")
	if err := os.Symlink(loopPath, loopPath); err != nil {
		t.Fatal(err)
	}
	wantLoop := rustio.Format(symlinkLoopErr())
	if runtime.GOOS == "linux" {
		wantLoop = "Too many levels of symbolic links (os error 40)"
	}
	assertBadMsg(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(loopPath), "", loopPath+": "+wantLoop)

	if os.Geteuid() != 0 {
		noperm := filepath.Join(base, "noperm")
		if err := os.MkdirAll(filepath.Join(noperm, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(noperm, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(noperm, 0o755) })

		ro := filepath.Join(base, "ro")
		if err := os.Mkdir(ro, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })

		assertBadMsg(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(noperm), "", noperm+": "+wantPerm)
		nopermSub := filepath.Join(noperm, "sub")
		assertBadMsg(http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(nopermSub), "", nopermSub+": "+wantPerm)
		roChild := filepath.Join(ro, "child")
		assertBadMsg(http.MethodPost, "/api/fs/dirs", fmt.Sprintf(`{"parent":%q,"name":"child"}`, ro), "cannot create "+roChild+": "+wantPerm)
	}
}

func TestServedMIMEWhitelistAndInlinePolicy(t *testing.T) {
	cases := [][2]string{
		{"image/png", "image/png"},
		{"image/jpeg; charset=binary", "image/jpeg"},
		{"IMAGE/PNG", "image/png"},
		{"application/pdf", "application/pdf"},
		{"text/plain", "text/plain; charset=utf-8"},
		{"text/html", "application/octet-stream"},
		{"application/xhtml+xml", "application/octet-stream"},
		{"", "application/octet-stream"},
		{"image/svg+xml", "image/svg+xml"},
	}
	for _, c := range cases {
		if got := servedMIME(c[0]); got != c[1] {
			t.Fatalf("servedMIME(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	if !isInline(servedMIME("image/png")) {
		t.Fatal("png must be inline")
	}
	if !isInline(servedMIME("image/svg+xml")) {
		t.Fatal("svg must be inline")
	}
	if isInline(servedMIME("text/html")) {
		t.Fatal("html must not be inline")
	}
	if isInline(servedMIME("application/pdf")) {
		t.Fatal("pdf must not be inline")
	}
}

func TestGetAttachmentServesHeadersTrashAndSecurityGuards(t *testing.T) {
	projDir := t.TempDir()
	attDir := filepath.Join(projDir, ".agents-manager", "attachments")
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localPNG := filepath.Join(attDir, "a.png")
	if err := os.WriteFile(localPNG, []byte("png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	htmlFile := filepath.Join(attDir, "page.html")
	if err := os.WriteFile(htmlFile, []byte("<script>alert(1)</script>"), 0o600); err != nil {
		t.Fatal(err)
	}
	genFile := filepath.Join(attDir, "gen.png")
	if err := os.WriteFile(genFile, []byte("gen-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideSecret := filepath.Join(projDir, "outside-secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("TOP SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	symFile := filepath.Join(attDir, "sym.png")
	if err := os.Symlink(outsideSecret, symFile); err != nil {
		t.Fatal(err)
	}
	hardTarget := filepath.Join(projDir, "hard-target.txt")
	if err := os.WriteFile(hardTarget, []byte("HARD"), 0o600); err != nil {
		t.Fatal(err)
	}
	hardFile := filepath.Join(attDir, "hard.png")
	if err := os.Link(hardTarget, hardFile); err != nil {
		t.Fatal(err)
	}
	bigFile := filepath.Join(attDir, "big.bin")
	if err := os.WriteFile(bigFile, make([]byte, maxAttachBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}

	seedBase := fmt.Sprintf(`
INSERT INTO projects(id,path,label,created_at) VALUES('p1',%q,'p1','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','tok','t');
INSERT INTO attachments(id,bot_id,name,mime,size,local_path,agent_path,host,state,created_at) VALUES
  ('att-png','b1','a.png','image/png',9,%q,%q,'local','ready','t'),
  ('att-html','b1','page.html','text/html',25,%q,%q,'local','ready','t'),
  ('att-gen','b1','gen.png','image/png',9,%q,%q,'local','ready','t'),
  ('att-sym','b1','sym.png','image/png',10,%q,%q,'local','ready','t'),
  ('att-hard','b1','hard.png','image/png',4,%q,%q,'local','ready','t'),
  ('att-big','b1','big.bin','application/octet-stream',%d,%q,%q,'local','ready','t'),
  ('att-badloc','b1','secret.txt','text/plain',10,%q,%q,'local','ready','t'),
  ('att-staging','b1','st.png','image/png',9,%q,%q,'local','staging','t'),
  ('att-failed','b1','fa.png','image/png',9,%q,%q,'local','failed','t');
INSERT INTO agy_images(bot_id,sha256,attachment_id,size,created_at) VALUES('b1','sha1','att-gen',9,'t');
`, projDir, localPNG, localPNG, htmlFile, htmlFile, genFile, genFile, symFile, symFile, hardFile, hardFile, maxAttachBytes+1, bigFile, bigFile, outsideSecret, outsideSecret, localPNG, localPNG, localPNG, localPNG)

	f := setup(t, seedBase)

	w := f.doRaw(http.MethodGet, "/api/attachments/att-png", "")
	if w.Code != 200 || w.Body.String() != "png-bytes" {
		t.Fatalf("att-png: code=%d body=%q", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Type") != "image/png" ||
		w.Header().Get("Content-Disposition") != "inline" ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		w.Header().Get("Content-Security-Policy") != "sandbox; default-src 'none'" ||
		w.Header().Get("Cache-Control") != "private, max-age=31536000" {
		t.Fatalf("unexpected headers: %v", w.Header())
	}

	w = f.doRaw(http.MethodGet, "/api/attachments/att-html", "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("Content-Disposition") != "attachment" {
		t.Fatalf("att-html: code=%d headers=%v", w.Code, w.Header())
	}

	w = f.doRaw(http.MethodGet, "/api/attachments/att-gen", "")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("att-gen: code=%d headers=%v", w.Code, w.Header())
	}

	for _, id := range []string{"att-sym", "att-hard", "att-big", "att-badloc", "att-staging", "att-failed", "no-such"} {
		code, out, _ := f.doJSON(http.MethodGet, "/api/attachments/"+id, "")
		if code != 404 || out["error"] != "not_found" || out["what"] != "attachment" {
			t.Fatalf("%s: code=%d out=%v", id, code, out)
		}
	}

	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "a.png"), []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(attDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, attDir); err != nil {
		t.Fatal(err)
	}
	code, out, _ := f.doJSON(http.MethodGet, "/api/attachments/att-png", "")
	if code != 404 || out["error"] != "not_found" || out["what"] != "attachment" {
		t.Fatalf("symlinked attachments dir: code=%d out=%v", code, out)
	}
}

func TestRemoteAttachmentReadableAfterMovedToTrash(t *testing.T) {
	dir, ro := testdb.Fresh(t, "")
	orig := filepath.Join(dir, "attachments", "b1", "a.png")
	if err := os.MkdirAll(filepath.Dir(orig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orig, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir2, ro2 := testdb.Fresh(t, fmt.Sprintf(`
INSERT INTO projects(id,path,label,created_at) VALUES('p1','/tmp/p1','p1','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','tok','t');
INSERT INTO attachments(id,bot_id,name,mime,size,local_path,agent_path,host,state,created_at) VALUES
  ('att1','b1','a.png','image/png',5,%q,'/remote/a.png','zz','ready','t');
`, orig))
	_ = dir2
	_ = ro

	t.Setenv("AM_GO_P2_GROUPS", "misc")
	deps.Configure(deps.Deps{
		DB:      ro2,
		DataDir: dir,
		UIToken: auth.Fixed(uiToken),
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTeapot)
		}),
	})
	t.Cleanup(deps.Reset)
	h := routes.Handler(http.NotFoundHandler())

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/attachments/att1", nil)
	req.Header.Set("X-AM-Token", uiToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != "bytes" {
		t.Fatalf("before trash: code=%d body=%q", w.Code, w.Body.String())
	}

	if err := os.MkdirAll(filepath.Join(dir, "bots-trash"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Dir(orig), filepath.Join(dir, "bots-trash", "b1.attachments.12345")); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != "bytes" {
		t.Fatalf("after trash: code=%d body=%q", w.Code, w.Body.String())
	}
}

func TestGroupSwitchAndNonLocalOrNonUserForwardToRust(t *testing.T) {
	f := setup(t, "")
	for _, env := range []string{"", "lineage", "fs"} {
		t.Setenv("AM_GO_P2_GROUPS", env)
		for _, tc := range [][3]string{
			{http.MethodPut, "/api/model-mode", `{"mode":"claude"}`},
			{http.MethodGet, "/api/fs/dirs", ""},
			{http.MethodPost, "/api/fs/dirs", `{"name":"x"}`},
			{http.MethodGet, "/api/attachments/a1", ""},
		} {
			if w := f.doRaw(tc[0], tc[1], tc[2]); w.Code != http.StatusTeapot {
				t.Fatalf("env=%q %v code=%d want 418", env, tc, w.Code)
			}
		}
	}

	t.Setenv("AM_GO_P2_GROUPS", "misc")
	*f.forwarded = nil
	remoteCases := []struct {
		method, target, body string
		headers              []string
	}{
		{http.MethodGet, "/api/fs/dirs?host=m4p", "", nil},
		{http.MethodPost, "/api/fs/dirs", `{"host":"m4p","name":"x"}`, nil},
		{http.MethodGet, "/api/fs/dirs?path=%FF", "", nil},
		{http.MethodGet, "/api/fs/dirs?path=a&path=b", "", nil},
		{http.MethodPost, "/api/fs/dirs", `{"name":"x","extra":1}`, nil},
		{http.MethodPost, "/api/fs/dirs", `{"name":null}`, nil},
		{http.MethodPost, "/api/fs/dirs", `{}`, nil},
		{http.MethodPost, "/api/fs/dirs", `{"name":"x","name":"y"}`, nil},
		{http.MethodPost, "/api/fs/dirs", `{"name":"x"}`, []string{"Content-Type", "text/plain"}},
	}
	for i, c := range remoteCases {
		w := f.doRaw(c.method, c.target, c.body, c.headers...)
		if w.Code != http.StatusTeapot {
			t.Fatalf("case %d (%s %s): code=%d want 418", i, c.method, c.target, w.Code)
		}
		if !strings.HasSuffix((*f.forwarded)[i], c.body) && !bytes.Contains([]byte((*f.forwarded)[i]), []byte(c.body)) {
			t.Fatalf("case %d body not forwarded: %q", i, (*f.forwarded)[i])
		}
	}
	if len(*f.forwarded) != len(remoteCases) {
		t.Fatalf("forwarded=%d want %d", len(*f.forwarded), len(remoteCases))
	}
	unknownBot := []string{"X-AM-Token", "", "X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "tok"}
	for _, c := range [][3]string{{http.MethodGet, "/api/fs/dirs", ""}, {http.MethodPost, "/api/fs/dirs", `{"name":"x"}`}, {http.MethodGet, "/api/attachments/a1", ""}} {
		if w := f.doRaw(c[0], c[1], c[2], unknownBot...); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s with a bot identity that does not resolve: code=%d want 401", c[0], c[1], w.Code)
		}
	}
	if len(*f.forwarded) != len(remoteCases) {
		t.Fatalf("a refused bot was forwarded: %v", (*f.forwarded)[len(remoteCases):])
	}
}

func TestBrowserRequestsWithOriginAreServedByGo(t *testing.T) {
	f := setup(t, "")
	code, out, _ := f.doJSON(http.MethodPut, "/api/model-mode", `{"mode":"claude"}`, "Origin", "http://127.0.0.1:7788")
	if code != http.StatusConflict || out["error"] != "deprecated" {
		t.Fatalf("PUT model-mode origin: code=%d out=%v", code, out)
	}
	code, _, _ = f.doJSON(http.MethodGet, "/api/fs/dirs", "", "Origin", "http://127.0.0.1:7788")
	if code != http.StatusOK {
		t.Fatalf("GET fs/dirs origin: code=%d", code)
	}
	code, out, _ = f.doJSON(http.MethodPost, "/api/fs/dirs", `{"name":"from-origin"}`, "Origin", "http://127.0.0.1:7788")
	if code != http.StatusOK || out["name"] != "from-origin" {
		t.Fatalf("POST fs/dirs origin: code=%d out=%v", code, out)
	}
	if len(*f.forwarded) != 0 {
		t.Fatalf("browser origin requests must be served by Go, got forwarded: %v", *f.forwarded)
	}
}
