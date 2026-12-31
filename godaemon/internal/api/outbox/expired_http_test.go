package outbox_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (f fx) expiredDir(botDir string) string {
	d := filepath.Join(f.dir, "outbox-expired", botDir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f fx) postJSON(target, body string, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f fx) decode(w *httptest.ResponseRecorder) map[string]any {
	f.t.Helper()
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		f.t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return v
}

func TestExpiredListAndRestoreLocalOverHTTP(t *testing.T) {
	f := setup(t)
	expired := f.expiredDir("b1")
	write := func(name, body string) string {
		p := filepath.Join(expired, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("report.pdf", "pdf-body")
	write("sub/deep.txt", "deep")
	before := time.Now().Unix()

	w := f.do(http.MethodGet, "/api/bots/b1/outbox/expired")
	if w.Code != http.StatusOK {
		t.Fatalf("list code=%d body=%s", w.Code, w.Body.String())
	}
	body := f.decode(w)
	if body["keep_days"] != float64(7) {
		t.Fatalf("keep_days = %v, want 7", body["keep_days"])
	}
	files, _ := body["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("files = %s, want 2 entries", w.Body.String())
	}
	for _, item := range files {
		m := item.(map[string]any)
		exp, _ := m["expired_at"].(float64)
		del, _ := m["delete_at"].(float64)
		if exp < float64(before-2) || del-exp != 7*86400 {
			t.Fatalf("bad times %v -> %v (%s)", exp, del, w.Body.String())
		}
	}

	w = f.postJSON("/api/bots/b1/outbox/expired/restore", `{"name":"sub/deep.txt"}`, map[string]string{"X-AM-Token": token})
	if w.Code != http.StatusOK {
		t.Fatalf("restore code=%d body=%s", w.Code, w.Body.String())
	}
	if got := f.decode(w)["restored_name"]; got != "sub/deep.txt" {
		t.Fatalf("restored_name = %v", got)
	}
	restored := filepath.Join(f.outbox("b1"), "sub", "deep.txt")
	fi, err := os.Stat(restored)
	if err != nil {
		t.Fatal(err)
	}
	if fi.ModTime().Unix() < before {
		t.Fatalf("restored mtime %d before %d", fi.ModTime().Unix(), before)
	}
	if _, err := os.Stat(filepath.Join(expired, "sub", "deep.txt")); !os.IsNotExist(err) {
		t.Fatalf("expired source still there (err=%v)", err)
	}

	w = f.do(http.MethodGet, "/api/bots/b1/outbox/expired")
	body = f.decode(w)
	if files, _ := body["files"].([]any); len(files) != 1 {
		t.Fatalf("after restore files = %s, want 1", w.Body.String())
	}
}

func TestExpiredRestoreCollisionAndRefusalsOverHTTP(t *testing.T) {
	f := setup(t)
	expired := f.expiredDir("b1")
	live := f.outbox("b1")
	writeFile := func(p, body string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(filepath.Join(live, "report.pdf"), "live-one")
	writeFile(filepath.Join(expired, "report.pdf"), "expired-copy")
	writeFile(filepath.Join(expired, "key.pem"), "k")
	writeFile(filepath.Join(expired, "dbcopy.txt"), "SQLite format 3\x00x")

	w := f.postJSON("/api/bots/b1/outbox/expired/restore", `{"name":"report.pdf"}`, map[string]string{"X-AM-Token": token})
	if w.Code != http.StatusOK || f.decode(w)["restored_name"] != "report (2).pdf" {
		t.Fatalf("collision restore: %d %s", w.Code, w.Body.String())
	}
	for p, want := range map[string]string{
		filepath.Join(live, "report.pdf"):     "live-one",
		filepath.Join(live, "report (2).pdf"): "expired-copy",
	} {
		b, err := os.ReadFile(p)
		if err != nil || string(b) != want {
			t.Fatalf("%s = %q err=%v, want %q", p, b, err, want)
		}
	}

	for _, c := range []struct {
		body string
		code int
	}{
		{`{"name":"key.pem"}`, http.StatusBadRequest},
		{`{"name":"dbcopy.txt"}`, http.StatusBadRequest},
		{`{"name":"../b1/report.pdf"}`, http.StatusBadRequest},
		{`{"name":"missing.txt"}`, http.StatusNotFound},
		{`{}`, http.StatusBadRequest},
	} {
		w := f.postJSON("/api/bots/b1/outbox/expired/restore", c.body, map[string]string{"X-AM-Token": token})
		if w.Code != c.code {
			t.Fatalf("%s: code=%d body=%s, want %d", c.body, w.Code, w.Body.String(), c.code)
		}
	}

	w = f.postJSON("/api/bots/nope/outbox/expired/restore", `{"name":"report.pdf"}`, map[string]string{"X-AM-Token": token})
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown bot restore: %d %s", w.Code, w.Body.String())
	}
}

func TestExpiredRoutesRemoteUnreachableAndBotForbidden(t *testing.T) {
	f := setup(t)
	w := f.do(http.MethodGet, "/api/bots/br/outbox/expired")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reason":"outbox_remote_unreachable"`) || !strings.Contains(w.Body.String(), `"host":"m4p"`) || !strings.Contains(w.Body.String(), `"keep_days":7`) {
		t.Fatalf("remote expired list: %d %s", w.Code, w.Body.String())
	}
	w = f.postJSON("/api/bots/br/outbox/expired/restore", `{"name":"report.pdf"}`, map[string]string{"X-AM-Token": token})
	if w.Code != http.StatusConflict {
		t.Fatalf("remote expired restore: %d %s, want 409", w.Code, w.Body.String())
	}

	asBot := map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": "tok1"}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/bots/b1/outbox/expired", nil)
	for k, v := range asBot {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"user_only"`) {
		t.Fatalf("bot principal list: %d %s, want 403 user_only", rec.Code, rec.Body.String())
	}
	rec = f.postJSON("/api/bots/b1/outbox/expired/restore", `{"name":"report.pdf"}`, asBot)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"user_only"`) {
		t.Fatalf("bot principal restore: %d %s, want 403 user_only", rec.Code, rec.Body.String())
	}
}
