package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const builtIndex = "<!doctype html>agm"

func builtWeb() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte(builtIndex)},
		"sw.js":                {Data: []byte("self.addEventListener('install', () => {});\n")},
		"manifest.webmanifest": {Data: []byte(`{"name":"agm"}`)},
		"assets/app.js":        {Data: []byte(strings.Repeat("export const value = 'abc';\n", 40))},
		"assets/small.js":      {Data: []byte("export const x = 1;\n")},
		"assets/app.css":       {Data: []byte(strings.Repeat("body{color:red}\n", 40))},
		"assets/pixel.png":     {Data: bytes.Repeat([]byte{0x89}, 600)},
	}
}

func send(h http.Handler, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func countingUpstream(hits *int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits++
		upstream.ServeHTTP(w, r)
	})
}

func gunzipBody(t *testing.T, b []byte) string {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestRootAndIndexHTMLAreTheSameShellRevalidatedByETag(t *testing.T) {
	h := New(builtWeb(), upstream, always)
	root := send(h, http.MethodGet, "/", nil)
	page := send(h, http.MethodGet, "/index.html", nil)
	for name, rec := range map[string]*httptest.ResponseRecorder{"/": root, "/index.html": page} {
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d, want 200", name, rec.Code)
		}
		if rec.Body.String() != builtIndex {
			t.Fatalf("%s body = %q", name, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("%s Cache-Control = %q, want no-cache", name, got)
		}
		if rec.Header().Get("ETag") == "" {
			t.Fatalf("%s has no ETag", name)
		}
	}
	if root.Header().Get("ETag") != page.Header().Get("ETag") {
		t.Fatalf("/ and /index.html ETags differ: %q vs %q", root.Header().Get("ETag"), page.Header().Get("ETag"))
	}
}

func TestAssetsAreImmutableForAYear(t *testing.T) {
	rec := send(New(builtWeb(), upstream, always), http.MethodGet, "/assets/app.js", nil)
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q", got)
	}
}

func TestAMatchingETagGetsA304WithoutABody(t *testing.T) {
	h := New(builtWeb(), upstream, always)
	etag := send(h, http.MethodGet, "/", nil).Header().Get("ETag")
	for _, inm := range []string{etag, "W/" + etag, "*", "\"other\", " + etag} {
		rec := send(h, http.MethodGet, "/", map[string]string{"If-None-Match": inm})
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("If-None-Match %q = %d with %d body bytes, want an empty 304", inm, rec.Code, rec.Body.Len())
		}
	}
	rec := send(h, http.MethodGet, "/", map[string]string{"If-None-Match": "\"other\""})
	if rec.Code != http.StatusOK || rec.Body.String() != builtIndex {
		t.Fatalf("a different ETag = %d %q, want 200 with the shell", rec.Code, rec.Body.String())
	}
}

func TestServiceWorkerIsNeverLongCached(t *testing.T) {
	rec := send(New(builtWeb(), upstream, always), http.MethodGet, "/sw.js", nil)
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("sw.js Cache-Control = %q, want no-cache", got)
	}
}

func TestTextAssetsAreGzippedOnlyWhenTheClientAcceptsIt(t *testing.T) {
	h := New(builtWeb(), upstream, always)
	plain := send(h, http.MethodGet, "/assets/app.js", nil)
	gz := send(h, http.MethodGet, "/assets/app.js", map[string]string{"Accept-Encoding": "gzip"})
	if gz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", gz.Header().Get("Content-Encoding"))
	}
	if gz.Header().Get("ETag") == plain.Header().Get("ETag") || !strings.HasSuffix(gz.Header().Get("ETag"), "-gzip\"") {
		t.Fatalf("gzip ETag %q must differ from the plain %q", gz.Header().Get("ETag"), plain.Header().Get("ETag"))
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{"plain": plain, "gzip": gz} {
		if rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("%s Vary = %q", name, rec.Header().Get("Vary"))
		}
	}
	if got := gunzipBody(t, gz.Body.Bytes()); got != strings.Repeat("export const value = 'abc';\n", 40) {
		t.Fatalf("gunzipped body differs")
	}
	if plain.Header().Get("Content-Encoding") != "" || plain.Body.String() != strings.Repeat("export const value = 'abc';\n", 40) {
		t.Fatalf("a client without gzip must get the original bytes")
	}
	for _, ae := range []string{"gzip;q=0", "gzip; q=0.0", "identity, gzip;q=0"} {
		rec := send(h, http.MethodGet, "/assets/app.js", map[string]string{"Accept-Encoding": ae})
		if rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("ETag") != plain.Header().Get("ETag") {
			t.Fatalf("Accept-Encoding %q was compressed", ae)
		}
	}
}

func TestSmallAndBinaryFilesAreNeverGzipped(t *testing.T) {
	h := New(builtWeb(), upstream, always)
	for _, p := range []string{"/assets/small.js", "/assets/pixel.png"} {
		rec := send(h, http.MethodGet, p, map[string]string{"Accept-Encoding": "gzip"})
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s was gzipped", p)
		}
	}
}

func TestHeadCarriesTheGetHeadersAndNoBody(t *testing.T) {
	h := New(builtWeb(), upstream, always)
	for _, p := range []string{"/", "/assets/app.js", "/sw.js"} {
		for _, hdr := range []map[string]string{nil, {"Accept-Encoding": "gzip"}} {
			get := send(h, http.MethodGet, p, hdr)
			head := send(h, http.MethodHead, p, hdr)
			if head.Code != get.Code || head.Body.Len() != 0 {
				t.Fatalf("HEAD %s = %d with %d body bytes, GET = %d", p, head.Code, head.Body.Len(), get.Code)
			}
			for _, k := range []string{"ETag", "Cache-Control", "Content-Type", "Content-Length", "Content-Encoding", "Vary"} {
				if head.Header().Get(k) != get.Header().Get(k) {
					t.Fatalf("HEAD %s %s = %q, GET = %q", p, k, head.Header().Get(k), get.Header().Get(k))
				}
			}
		}
	}
}

func TestContentTypesMatchRustMimeGuess(t *testing.T) {
	want := map[string]string{
		".css":         "text/css",
		".html":        "text/html",
		".ico":         "image/x-icon",
		".js":          "text/javascript",
		".json":        "application/json",
		".map":         "text/plain",
		".png":         "image/png",
		".svg":         "image/svg+xml",
		".webmanifest": "application/manifest+json",
		".webp":        "image/webp",
		".woff":        "application/font-woff",
		".woff2":       "font/woff2",
	}
	web := fstest.MapFS{}
	for ext := range want {
		web["assets/f"+ext] = &fstest.MapFile{Data: []byte("x")}
	}
	web["index.html"] = &fstest.MapFile{Data: []byte(builtIndex)}
	h := New(web, upstream, always)
	for ext, mime := range want {
		rec := send(h, http.MethodGet, "/assets/f"+ext, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != mime {
			t.Fatalf("%s = %d %q, want %q", ext, rec.Code, rec.Header().Get("Content-Type"), mime)
		}
	}
}

func TestUnbuiltRoutesAndDirectoriesStillGoUpstreamOnce(t *testing.T) {
	for _, p := range []string{"/nope.js", "/assets", "/assets/", "/assets/missing.js", "/settings", "/api/zzz"} {
		var hits int
		rec := send(New(builtWeb(), countingUpstream(&hits), always), http.MethodGet, p, nil)
		if rec.Code != http.StatusTeapot || hits != 1 {
			t.Fatalf("%s = %d with %d upstream hits, want upstream once", p, rec.Code, hits)
		}
	}
}
