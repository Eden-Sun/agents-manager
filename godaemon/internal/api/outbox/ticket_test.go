package outbox_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutboxTicketInlinePdf(t *testing.T) {
	f := setup(t)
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
		t.Fatalf("ticket code=%d body=%s forwarded=%d", w.Code, w.Body.String(), len(f.forwarded.Seen()))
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
	f := setup(t)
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

func TestOutboxTicketAttachmentEveryType(t *testing.T) {
	f := setup(t)
	d := f.outbox("b1")
	files := map[string]string{
		"budget.xlsx": "PK\x03\x04 xlsx",
		"page.html":   "<script>alert(1)</script>",
		"pic.png":     "\x89PNG\r\n",
		"clip.mp4":    "mp4",
		"voice.wav":   "RIFF",
		"bundle.zip":  "PK\x03\x04 zip",
		"notes.docx":  "PK\x03\x04 docx",
	}
	wantMime := map[string]string{
		"budget.xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"page.html":   "application/octet-stream",
		"pic.png":     "image/png",
		"clip.mp4":    "video/mp4",
		"voice.wav":   "audio/wav",
		"bundle.zip":  "application/zip",
		"notes.docx":  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name := range files {
		for _, inline := range []bool{false, true} {
			req := httptest.NewRequest(http.MethodPost, "/api/bots/b1/outbox/ticket", strings.NewReader(fmt.Sprintf(`{"name":%q,"inline":%t}`, name, inline)))
			req.Header.Set("X-AM-Token", token)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			f.handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("%s ticket code=%d body=%s", name, w.Code, w.Body.String())
			}
			var out struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, out.URL, nil))
			cd := rec.Header().Get("Content-Disposition")
			wantInline := inline && (name == "pic.png" || name == "clip.mp4" || name == "voice.wav")
			if rec.Code != http.StatusOK || strings.HasPrefix(cd, "inline") != wantInline || strings.HasPrefix(cd, "attachment") == wantInline {
				t.Fatalf("%s inline=%t get code=%d cd=%q", name, inline, rec.Code, cd)
			}
			if rec.Header().Get("Content-Type") != wantMime[name] {
				t.Fatalf("%s ct=%q want %q", name, rec.Header().Get("Content-Type"), wantMime[name])
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" || (rec.Header().Get("Content-Security-Policy") != "") != wantInline {
				t.Fatalf("%s headers=%v", name, rec.Header())
			}
		}
	}
}
