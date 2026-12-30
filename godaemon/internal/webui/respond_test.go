package webui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func bigJS() []byte { return []byte(strings.Repeat("export const value = 'abc';\n", 40)) }

func serveOne(t *testing.T, files fstest.MapFS, name string, hdr map[string]string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/"+name, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	ok := NewFiles(files).Serve(rec, req, name)
	return rec, ok
}

func hashOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAnAssetIsGzippedForAClientThatAcceptsIt(t *testing.T) {
	js := bigJS()
	files := fstest.MapFS{"assets/app-abc.js": {Data: js}}
	rec, ok := serveOne(t, files, "assets/app-abc.js", map[string]string{"Accept-Encoding": "gzip, deflate"})
	if !ok || rec.Code != http.StatusOK {
		t.Fatalf("ok=%v status=%d", ok, rec.Code)
	}
	h := rec.Header()
	if h.Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", h.Get("Content-Encoding"))
	}
	if want := `"` + hashOf(js) + `-gzip"`; h.Get("ETag") != want {
		t.Fatalf("ETag = %q, want %s", h.Get("ETag"), want)
	}
	if h.Get("Cache-Control") != immutable {
		t.Fatalf("Cache-Control = %q, want immutable for assets/", h.Get("Cache-Control"))
	}
	if h.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("Vary = %q", h.Get("Vary"))
	}
	if h.Get("Content-Type") != "text/javascript" {
		t.Fatalf("Content-Type = %q", h.Get("Content-Type"))
	}
	if got := gunzip(t, rec.Body.Bytes()); !bytes.Equal(got, js) {
		t.Fatal("the gzip body does not decode to the original file")
	}
}

func TestAClientThatRefusesGzipGetsTheOriginalBytes(t *testing.T) {
	js := bigJS()
	files := fstest.MapFS{"assets/app.js": {Data: js}}
	for _, ae := range []string{"", "identity", "gzip;q=0", "br, gzip;q=0"} {
		rec, _ := serveOne(t, files, "assets/app.js", map[string]string{"Accept-Encoding": ae})
		if rec.Header().Get("Content-Encoding") != "" {
			t.Errorf("Accept-Encoding %q: got Content-Encoding %q", ae, rec.Header().Get("Content-Encoding"))
		}
		if want := `"` + hashOf(js) + `"`; rec.Header().Get("ETag") != want {
			t.Errorf("Accept-Encoding %q: ETag %q, want %s", ae, rec.Header().Get("ETag"), want)
		}
		if !bytes.Equal(rec.Body.Bytes(), js) {
			t.Errorf("Accept-Encoding %q: body is not the original", ae)
		}
	}
}

func TestSmallAndBinaryFilesAreServedAsTheyAre(t *testing.T) {
	small := []byte("export const x = 1;\n")
	png := bytes.Repeat([]byte{7}, 4096)
	files := fstest.MapFS{"assets/tiny.js": {Data: small}, "assets/pic.png": {Data: png}}
	rec, _ := serveOne(t, files, "assets/tiny.js", map[string]string{"Accept-Encoding": "gzip"})
	if rec.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec.Body.Bytes(), small) {
		t.Fatalf("a file under 512 bytes must not be gzipped: %q", rec.Header().Get("Content-Encoding"))
	}
	rec, _ = serveOne(t, files, "assets/pic.png", map[string]string{"Accept-Encoding": "gzip"})
	if rec.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec.Body.Bytes(), png) {
		t.Fatalf("a binary image must not be gzipped: %q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
}

func TestTheShellRevalidatesAndAMatchingETagGetsA304(t *testing.T) {
	html := []byte(strings.Repeat("<!doctype html><html></html>", 40))
	files := fstest.MapFS{"index.html": {Data: html}}
	first, _ := serveOne(t, files, "index.html", nil)
	if first.Header().Get("Cache-Control") != revalidate {
		t.Fatalf("index.html Cache-Control = %q, want no-cache", first.Header().Get("Cache-Control"))
	}
	etag := first.Header().Get("ETag")
	if want := `"` + hashOf(html) + `"`; etag != want {
		t.Fatalf("ETag = %q, want %s", etag, want)
	}
	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		rec, _ := serveOne(t, files, "index.html", map[string]string{"If-None-Match": inm})
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Errorf("If-None-Match %q: %d with %d body bytes, want an empty 304", inm, rec.Code, rec.Body.Len())
		}
		if rec.Header().Get("ETag") != etag {
			t.Errorf("If-None-Match %q: 304 lost the ETag", inm)
		}
	}
	changed, _ := serveOne(t, files, "index.html", map[string]string{"If-None-Match": `"0000"`})
	if changed.Code != http.StatusOK || !bytes.Equal(changed.Body.Bytes(), html) {
		t.Fatalf("a stale ETag must get the file again: %d", changed.Code)
	}
}

func TestAGzippedVariantHasItsOwnETagForRevalidation(t *testing.T) {
	js := bigJS()
	files := fstest.MapFS{"assets/app.js": {Data: js}}
	gz, _ := serveOne(t, files, "assets/app.js", map[string]string{"Accept-Encoding": "gzip"})
	etag := gz.Header().Get("ETag")
	again, _ := serveOne(t, files, "assets/app.js", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": etag})
	if again.Code != http.StatusNotModified {
		t.Fatalf("gzip revalidation = %d, want 304", again.Code)
	}
	plain, _ := serveOne(t, files, "assets/app.js", map[string]string{"If-None-Match": etag})
	if plain.Code != http.StatusOK {
		t.Fatalf("the gzip ETag must not match an uncompressed answer: %d", plain.Code)
	}
}

func TestOnlyFilesInTheEmbeddedTreeAreServed(t *testing.T) {
	files := fstest.MapFS{"index.html": {Data: []byte("main")}, "assets/app.js": {Data: []byte("x")}}
	for _, name := range []string{"missing.js", "../index.html", "assets/../index.html", "/index.html", ""} {
		rec := httptest.NewRecorder()
		if NewFiles(files).Serve(rec, httptest.NewRequest(http.MethodGet, "/", nil), name) {
			t.Errorf("Serve(%q) reported a file; want false", name)
		}
	}
}

func TestThePDFWorkerIsServedAsAScript(t *testing.T) {
	files := fstest.MapFS{"assets/w.mjs": {Data: []byte("x")}, "pdfjs/wasm/w.wasm": {Data: []byte("x")}}
	for name, want := range map[string]string{"assets/w.mjs": "text/javascript", "pdfjs/wasm/w.wasm": "application/wasm"} {
		rec, _ := serveOne(t, files, name, nil)
		if got := rec.Header().Get("Content-Type"); got != want {
			t.Errorf("%s served as %q, want %q: browsers refuse a module worker of another type", name, got, want)
		}
	}
}
