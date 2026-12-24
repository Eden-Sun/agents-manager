package preview

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeFiles struct {
	files map[string]string
}

func (f fakeFiles) OpenFile(_ context.Context, _, rel string) (io.ReadCloser, string, bool) {
	for _, part := range strings.Split(rel, "/") {
		if part == ".." || part == "." || part == "" {
			return nil, "", false
		}
	}
	body, ok := f.files[rel]
	if !ok {
		return nil, "", false
	}
	mime := "application/octet-stream"
	if strings.HasSuffix(rel, ".css") {
		mime = "text/css"
	}
	return io.NopCloser(strings.NewReader(body)), mime, true
}

func fileProxy(t *testing.T, now *time.Time) *Proxy {
	t.Helper()
	p, _ := newTestProxy(t)
	p.now = func() time.Time { return *now }
	p.SetFileSource(fakeFiles{files: map[string]string{
		"sub/page.html": "<html><script>fetch('https://cdn.example/x.js')</script></html>",
		"sub/app.css":   "body{margin:0}",
		"note.txt":      "hello",
	}})
	return p
}

func redeemFile(t *testing.T, p *Proxy, botID, rel string) string {
	t.Helper()
	tok, ok := p.IssueFileTicket(botID, rel)
	if !ok {
		t.Fatal("IssueFileTicket refused")
	}
	resp := send(p, enterReq(tok))
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("file ticket redeem: status %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, FilePrefix) {
		t.Fatalf("file ticket redirect: %q", loc)
	}
	rest := strings.TrimPrefix(loc, FilePrefix)
	sid, _, _ := strings.Cut(rest, "/")
	return sid
}

func getPath(p *Proxy, path string) *http.Response {
	req := httptest.NewRequest(http.MethodGet, "http://proxy"+path, nil)
	return send(p, req)
}

func TestFileTicketRedeemServesPageAndAssets(t *testing.T) {
	now := time.Now()
	p := fileProxy(t, &now)
	sid := redeemFile(t, p, "b1", "sub/page.html")

	resp := getPath(p, FilePrefix+sid+"/sub/page.html")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page: status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("page content-type: %q", ct)
	}
	if resp.Header.Get("Content-Security-Policy") != "" {
		t.Fatal("page must run its scripts: unexpected CSP")
	}
	if resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("missing Referrer-Policy: no-referrer")
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("missing Cache-Control: no-store")
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing nosniff")
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Fatal("file session must not set the preview cookie")
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("file response must not grant CORS")
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "cdn.example") {
		t.Fatalf("page body lost its script: %q", body)
	}

	resp = getPath(p, FilePrefix+sid+"/sub/app.css")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("css: status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/css" {
		t.Fatalf("css content-type: %q", ct)
	}
}

func TestFileTicketIsSingleUse(t *testing.T) {
	now := time.Now()
	p := fileProxy(t, &now)
	tok, ok := p.IssueFileTicket("b1", "note.txt")
	if !ok {
		t.Fatal("IssueFileTicket refused")
	}
	if resp := send(p, enterReq(tok)); resp.StatusCode != http.StatusFound {
		t.Fatalf("first redeem: status %d", resp.StatusCode)
	}
	if resp := send(p, enterReq(tok)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("second redeem must fail: status %d", resp.StatusCode)
	}
}

func TestFileSessionUnknownExpiredOrEscapedAnswersPlainPage(t *testing.T) {
	now := time.Now()
	p := fileProxy(t, &now)
	sid := redeemFile(t, p, "b1", "sub/page.html")

	for _, path := range []string{
		FilePrefix + "nope/sub/page.html",
		FilePrefix + sid + "/../secret.html",
		FilePrefix + sid + "/missing.html",
		FilePrefix + sid + "/",
	} {
		resp := getPath(p, path)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		b, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(b), "AG Man") {
			t.Fatalf("%s: plain page should say to reopen from AG Man: %q", path, b)
		}
	}

	now = now.Add(20 * time.Minute)
	if resp := getPath(p, FilePrefix+sid+"/note.txt"); resp.StatusCode != http.StatusOK {
		t.Fatalf("touch within idle window: status %d", resp.StatusCode)
	}
	now = now.Add(20 * time.Minute)
	if resp := getPath(p, FilePrefix+sid+"/note.txt"); resp.StatusCode != http.StatusOK {
		t.Fatalf("idle refreshed by touch: status %d", resp.StatusCode)
	}
	now = now.Add(31 * time.Minute)
	if resp := getPath(p, FilePrefix+sid+"/note.txt"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("idle session must expire: status %d", resp.StatusCode)
	}
}

func TestFilePageURLBaseRules(t *testing.T) {
	r := newRig(t)
	r.svc.d.Proxy.SetFileSource(fakeFiles{files: map[string]string{"page.html": "<html></html>"}})

	out, err := r.svc.FilePage(r.ctx, "b1", "page.html", uiHeaders("http://127.0.0.1:7788"), "")
	if err != nil {
		t.Fatal(err)
	}
	if url, _ := out["url"].(string); !strings.HasPrefix(url, "http://127.0.0.1:7800/__agm_preview/enter?t=") {
		t.Fatal(url)
	}

	_, err = r.svc.FilePage(r.ctx, "b1", "page.html", uiHeaders("https://agm.example.ts.net"), "")
	if reason(t, err) != "preview_public_url_required" {
		t.Fatal(err)
	}

	base := "https://agm.example.ts.net:9443/"
	r.settings.mu.Lock()
	r.settings.cfg.PublicBaseURL = &base
	r.settings.mu.Unlock()
	out, err = r.svc.FilePage(r.ctx, "b1", "page.html", uiHeaders("https://agm.example.ts.net"), "")
	if err != nil {
		t.Fatal(err)
	}
	if url, _ := out["url"].(string); !strings.HasPrefix(url, "https://agm.example.ts.net:9443/__agm_preview/enter?t=") {
		t.Fatal(url)
	}

	if _, err := r.svc.FilePage(r.ctx, "b1", "missing.html", uiHeaders("http://127.0.0.1:7788"), ""); err == nil {
		t.Fatal("missing file must be refused")
	}
}

func TestFileSessionsBoundedEvictOldest(t *testing.T) {
	now := time.Now()
	p := fileProxy(t, &now)
	first := redeemFile(t, p, "b1", "note.txt")
	for i := 0; i < maxSessions+2; i++ {
		now = now.Add(time.Second)
		redeemFile(t, p, "b1", "note.txt")
	}
	if resp := getPath(p, FilePrefix+first+"/note.txt"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("oldest session must be evicted: status %d", resp.StatusCode)
	}
}
