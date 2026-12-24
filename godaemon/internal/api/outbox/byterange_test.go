package outbox_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutboxFileAndTicketServeByteRanges(t *testing.T) {
	f := setup(t)
	d := f.outbox("b1")
	if err := os.WriteFile(filepath.Join(d, "clip.mp4"), []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/bots/b1/outbox/ticket", strings.NewReader(`{"name":"clip.mp4","inline":true}`))
	req.Header.Set("X-AM-Token", token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.URL == "" {
		t.Fatalf("ticket code=%d body=%s", w.Code, w.Body.String())
	}
	get := func(target string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		r.Header.Set("X-AM-Token", token)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, r)
		return rec
	}
	for _, target := range []string{out.URL, "/api/bots/b1/outbox/file?path=clip.mp4&inline=1"} {
		full := get(target, nil)
		modified := full.Header().Get("Last-Modified")
		if full.Code != http.StatusOK || full.Body.String() != "0123456789" || full.Header().Get("Accept-Ranges") != "bytes" || modified == "" {
			t.Fatalf("%s full code=%d body=%q headers=%v", target, full.Code, full.Body.String(), full.Header())
		}
		part := get(target, map[string]string{"Range": "bytes=2-5"})
		if part.Code != http.StatusPartialContent || part.Body.String() != "2345" || part.Header().Get("Content-Range") != "bytes 2-5/10" || part.Header().Get("Content-Length") != "4" {
			t.Fatalf("%s part code=%d body=%q headers=%v", target, part.Code, part.Body.String(), part.Header())
		}
		if part.Header().Get("Content-Security-Policy") != "sandbox; default-src 'none'" || part.Header().Get("Content-Type") != "video/mp4" || !strings.HasPrefix(part.Header().Get("Content-Disposition"), "inline") {
			t.Fatalf("%s part headers=%v", target, part.Header())
		}
		if tail := get(target, map[string]string{"Range": "bytes=-3"}); tail.Code != http.StatusPartialContent || tail.Body.String() != "789" {
			t.Fatalf("%s suffix code=%d body=%q", target, tail.Code, tail.Body.String())
		}
		if same := get(target, map[string]string{"Range": "bytes=2-5", "If-Range": modified}); same.Code != http.StatusPartialContent || same.Body.String() != "2345" {
			t.Fatalf("%s if-range match code=%d body=%q", target, same.Code, same.Body.String())
		}
		for _, stale := range []string{"Mon, 02 Jan 2006 15:04:05 GMT", `"etag"`} {
			if other := get(target, map[string]string{"Range": "bytes=2-5", "If-Range": stale}); other.Code != http.StatusOK || other.Body.String() != "0123456789" {
				t.Fatalf("%s if-range %s code=%d body=%q", target, stale, other.Code, other.Body.String())
			}
		}
		for _, ignored := range []string{"bytes=0-1,4-5", "bytes=5-2", "bytes=x-y", "items=0-1"} {
			if whole := get(target, map[string]string{"Range": ignored}); whole.Code != http.StatusOK || whole.Body.String() != "0123456789" || whole.Header().Get("Content-Range") != "" {
				t.Fatalf("%s %s code=%d body=%q", target, ignored, whole.Code, whole.Body.String())
			}
		}
		past := get(target, map[string]string{"Range": "bytes=10-"})
		if past.Code != http.StatusRequestedRangeNotSatisfiable || past.Body.Len() != 0 || past.Header().Get("Content-Range") != "bytes */10" {
			t.Fatalf("%s past code=%d body=%q headers=%v", target, past.Code, past.Body.String(), past.Header())
		}
	}
}

func TestDownloadRouteKeepsOctetStreamForPageTypes(t *testing.T) {
	f := setup(t)
	d := f.outbox("b1")
	for _, name := range []string{"app.js", "style.css", "logo.svg", "page.html"} {
		if err := os.WriteFile(filepath.Join(d, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/bots/b1/outbox/file?path="+name+"&inline=1", nil)
		req.Header.Set("X-AM-Token", token)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: code=%d body=%s", name, w.Code, w.Body.String())
		}
		if ct := w.Header().Get("Content-Type"); ct != "application/octet-stream" {
			t.Fatalf("%s: download content-type %q, want application/octet-stream", name, ct)
		}
	}
}
