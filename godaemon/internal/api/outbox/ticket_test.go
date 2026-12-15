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

func TestOutboxTicketInlinePdf(t *testing.T) {
	f := setup(t, "outbox")
	d := f.outbox("b1")
	if err := os.WriteFile(filepath.Join(d, "report.pdf"), []byte("%PDF-1.4 fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/bots/b1/outbox/ticket", strings.NewReader(`{"name":"report.pdf","inline":true}`))
	req.Header.Set("X-AM-Token", token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ticket code=%d body=%s forwarded=%d", w.Code, w.Body.String(), *f.forwarded)
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.URL, "/api/outbox-ticket/") || !strings.HasSuffix(out.URL, "/report.pdf") {
		t.Fatalf("ticket url=%q", out.URL)
	}
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest(http.MethodGet, out.URL, nil)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/pdf" || !strings.Contains(rec.Header().Get("Content-Disposition"), "inline") {
			t.Fatalf("get %d ct=%q cd=%q body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Content-Disposition"), rec.Body.String())
		}
	}
	bad := strings.Replace(out.URL, "/report.pdf", "/other.pdf", 1)
	r := httptest.NewRequest(http.MethodGet, bad, nil)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("mismatch code=%d body=%s", rec.Code, rec.Body.String())
	}
	r = httptest.NewRequest(http.MethodGet, "/api/outbox-ticket/nope/report.pdf", nil)
	rec = httptest.NewRecorder()
	f.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("invalid code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestOutboxTicketMissingAndBadBody(t *testing.T) {
	f := setup(t, "outbox")
	f.outbox("b1")
	for _, body := range []string{`{"name":"missing.pdf","inline":true}`, `{}`, `{"name":1}`} {
		req := httptest.NewRequest(http.MethodPost, "/api/bots/b1/outbox/ticket", strings.NewReader(body))
		req.Header.Set("X-AM-Token", token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, req)
		if w.Code < 400 {
			t.Fatalf("body=%s code=%d resp=%s", body, w.Code, w.Body.String())
		}
	}
}
