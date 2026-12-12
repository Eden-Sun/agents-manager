package portal

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webui"
)

const mainUIMarker = "MAIN-UI-MARKER"

func staticAssetServer(t *testing.T) *httptest.Server {
	t.Helper()
	web := fstest.MapFS{
		"index.html":            {Data: []byte("<html>" + mainUIMarker + "</html>")},
		"share.html":            {Data: []byte("<html>share</html>")},
		"assets/app.js":         {Data: []byte("export const app = 1;\n")},
		"assets/.secret.js":     {Data: []byte("SECRET-HIDDEN")},
		"assets/.env":           {Data: []byte("SECRET-HIDDEN")},
		"assets/index.html":     {Data: []byte("<html>" + mainUIMarker + "</html>")},
		"assets/nested/.x/a.js": {Data: []byte("SECRET-HIDDEN")},
		"assets/tool.exe":       {Data: []byte("EXE-BYTES")},
		"assets/notes.txt":      {Data: []byte("TXT-BYTES")},
		"assets/nested/b.css":   {Data: []byte("body{}")},
	}
	p := New(Deps{Embedded: webui.NewFiles(web).Serve})
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func rawGet(t *testing.T, srv *httptest.Server, path string) (int, string) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req := "GET " + path + " HTTP/1.1\r\nHost: " + strings.TrimPrefix(srv.URL, "http://") + "\r\nConnection: close\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func TestTheShareListenerServesItsOwnAssetsButNeverTheMainUI(t *testing.T) {
	srv := staticAssetServer(t)
	status, body := rawGet(t, srv, "/assets/app.js")
	if status != http.StatusOK || !strings.Contains(body, "export const app") {
		t.Fatalf("a share asset must be served: %d %q", status, body)
	}
	for _, path := range []string{
		"/",
		"/index.html",
		"/share.html",
		"/assets/index.html",
		"/assets/../index.html",
		"/assets/%2e%2e/index.html",
		"/assets/%2e%2e%2findex.html",
		"/assets/..%2findex.html",
		"/assets/nested/../../index.html",
		"/assets//app.js",
		"/assets/",
		"/assets/nested/",
	} {
		status, body := rawGet(t, srv, path)
		if status != http.StatusNotFound || strings.Contains(body, mainUIMarker) {
			t.Errorf("GET %s: %d %q, want a plain 404 with no main UI", path, status, body)
		}
	}
}

func TestHiddenFilesUnderAssetsAreNeverServed(t *testing.T) {
	srv := staticAssetServer(t)
	for _, path := range []string{"/assets/.secret.js", "/assets/.env", "/assets/nested/.x/a.js", "/assets/nested/%2ex/a.js"} {
		status, body := rawGet(t, srv, path)
		if status != http.StatusNotFound || strings.Contains(body, "SECRET-HIDDEN") {
			t.Errorf("GET %s: %d %q, want 404 without the file", path, status, body)
		}
	}
	status, body := rawGet(t, srv, "/assets/nested/b.css")
	if status != http.StatusOK || body != "body{}" {
		t.Fatalf("a visible nested asset must still be served: %d %q", status, body)
	}
}

func TestAssetsOutsideTheAllowedExtensionsOrBadUTF8AreNotFound(t *testing.T) {
	srv := staticAssetServer(t)
	for _, path := range []string{"/assets/index", "/assets/app.exe", "/assets/tool.exe", "/assets/notes.txt", "/assets/%FF.js", "/assets/app.js%00"} {
		status, body := rawGet(t, srv, path)
		if status != http.StatusNotFound || strings.Contains(body, mainUIMarker) {
			t.Errorf("GET %s: %d %q, want 404", path, status, body)
		}
	}
}

func TestOnlyGetReachesTheAssetRoute(t *testing.T) {
	srv := staticAssetServer(t)
	res, err := http.Post(srv.URL+"/assets/app.js", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusNotFound || strings.Contains(string(body), "export const app") {
		t.Fatalf("POST /assets/app.js: %d %q, want 404", res.StatusCode, body)
	}
}

func TestAnAssetWithoutAPortalFileSystemIsNotFoundNotAPanic(t *testing.T) {
	p := New(Deps{})
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	res, err := http.Get(srv.URL + "/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 when nothing is embedded", res.StatusCode)
	}
}

const (
	rustShareCSP       = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'"
	rustImmutableCache = "public, max-age=31536000, immutable"
	rustNoStore        = "no-store"
	shareShellMarker   = "SHARE-SHELL-MARKER"
	appExeBytes        = "EXE-BYTES-REAL"
)

func embeddedWeb() fstest.MapFS {
	return fstest.MapFS{
		"index.html":        {Data: []byte("<html>" + mainUIMarker + "</html>")},
		"share.html":        {Data: []byte("<html>" + shareShellMarker + "</html>")},
		"assets/app.js":     {Data: []byte("export const app = 1;\n")},
		"assets/app.exe":    {Data: []byte(appExeBytes)},
		"assets/index.html": {Data: []byte("<html>" + mainUIMarker + "</html>")},
	}
}

func embeddedEnv(t *testing.T) (*env, string) {
	t.Helper()
	s, path := testdb.ShadowStore(t, seed)
	locks := appstate.NewBotLocks()
	bus := eventbus.NewBus()
	f := &fakeEnv{store: s, locks: locks}
	data := t.TempDir()
	f.attach = SiteAttachments{Store: s, Sites: siteEnv{admin.Store{DB: s}}, DataDir: data}
	p := New(Deps{Store: s, Locks: locks, Bus: bus, Env: f, Embedded: webui.NewFiles(embeddedWeb()).Serve})
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	e := &env{t: t, store: s, fake: f, locks: locks, bus: bus, portal: p, srv: srv, root: t.TempDir(), path: path, data: data}
	_, tok := e.shareBot("shell", core.ProfileRestricted)
	return e, tok
}

type fetched struct {
	code   int
	header http.Header
	body   string
}

func fetch(t *testing.T, srv *httptest.Server, method, path string, hdr map[string]string) fetched {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return fetched{code: res.StatusCode, header: res.Header, body: string(body)}
}

func requireRustHeaders(t *testing.T, path string, got fetched, cache string) {
	t.Helper()
	want := map[string]string{
		"Cache-Control":                cache,
		"Referrer-Policy":              "no-referrer",
		"X-Content-Type-Options":       "nosniff",
		"X-Frame-Options":              "DENY",
		"Content-Security-Policy":      rustShareCSP,
		"Cross-Origin-Opener-Policy":   "same-origin",
		"Cross-Origin-Resource-Policy": "same-origin",
	}
	for k, v := range want {
		if g := got.header.Get(k); g != v {
			t.Errorf("GET %s (%d): %s = %q, want %q (Rust security_headers)", path, got.code, k, g, v)
		}
	}
	if g := got.header.Get("Access-Control-Allow-Origin"); g != "" {
		t.Errorf("GET %s: Access-Control-Allow-Origin = %q, want none", path, g)
	}
}

func TestTheSharePageIsTheShareShellWithRustHeadersAndRevalidatesToNoStore(t *testing.T) {
	e, tok := embeddedEnv(t)
	path := "/s/" + tok
	got := fetch(t, e.srv, http.MethodGet, path, nil)
	if got.code != http.StatusOK || !strings.Contains(got.body, shareShellMarker) {
		t.Fatalf("the share page must be share.html: %d %q", got.code, got.body)
	}
	if strings.Contains(got.body, mainUIMarker) {
		t.Fatal("the share page must never carry the main UI")
	}
	requireRustHeaders(t, path, got, rustNoStore)
	etag := got.header.Get("ETag")
	if etag == "" {
		t.Fatal("the share page must carry an ETag to revalidate")
	}
	again := fetch(t, e.srv, http.MethodGet, path, map[string]string{"If-None-Match": etag})
	if again.code != http.StatusNotModified {
		t.Fatalf("a matching ETag must answer 304, got %d", again.code)
	}
	requireRustHeaders(t, path, again, rustNoStore)
}

func TestAssetHeadersFollowRustForEveryStatus(t *testing.T) {
	e, _ := embeddedEnv(t)
	ok := fetch(t, e.srv, http.MethodGet, "/assets/app.js", nil)
	if ok.code != http.StatusOK || ok.body != "export const app = 1;\n" {
		t.Fatalf("a share asset must be served: %d %q", ok.code, ok.body)
	}
	requireRustHeaders(t, "/assets/app.js", ok, rustImmutableCache)
	missing := fetch(t, e.srv, http.MethodGet, "/assets/missing.js", nil)
	if missing.code != http.StatusNotFound {
		t.Fatalf("a missing asset must be 404, got %d", missing.code)
	}
	requireRustHeaders(t, "/assets/missing.js", missing, rustNoStore)
	etag := ok.header.Get("ETag")
	if etag == "" {
		t.Fatal("an asset must carry an ETag")
	}
	nm := fetch(t, e.srv, http.MethodGet, "/assets/app.js", map[string]string{"If-None-Match": etag})
	if nm.code != http.StatusNotModified {
		t.Fatalf("a matching ETag must answer 304, got %d", nm.code)
	}
	requireRustHeaders(t, "/assets/app.js", nm, rustNoStore)
}

func TestOddAssetPathsAreA404WithNoMainUIAndQueryAndHeadStillServe(t *testing.T) {
	e, _ := embeddedEnv(t)
	for _, path := range []string{
		"/assets/%5cindex.html",
		"/assets/..%5cindex.html",
		"/assets%5capp.js",
		"/assets\\index.html",
		"/assets/..\\index.html",
		"/assets/%252e%252e/index.html",
		"/assets/%252e/app.js",
		"/ASSETS/app.js",
		"/Assets/app.js",
		"/assets/APP.JS",
		"/assets/app.js/",
	} {
		status, body := rawGet(t, e.srv, path)
		if status != http.StatusNotFound || strings.Contains(body, mainUIMarker) {
			t.Errorf("GET %s: %d %q, want 404 without the main UI", path, status, body)
		}
	}
	if got := fetch(t, e.srv, http.MethodGet, "/assets/app.js?v=abc", nil); got.code != http.StatusOK || got.body != "export const app = 1;\n" {
		t.Errorf("a query string must not change the asset: %d %q", got.code, got.body)
	}
	if got := fetch(t, e.srv, http.MethodHead, "/assets/app.js", nil); got.code != http.StatusOK {
		t.Errorf("HEAD must answer like GET: %d", got.code)
	}
}

func TestARealExeUnderAssetsIsStillNotFound(t *testing.T) {
	e, _ := embeddedEnv(t)
	got := fetch(t, e.srv, http.MethodGet, "/assets/app.exe", nil)
	if got.code != http.StatusNotFound || strings.Contains(got.body, appExeBytes) {
		t.Fatalf("a real app.exe in the embed must still be 404: %d %q", got.code, got.body)
	}
}
