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
