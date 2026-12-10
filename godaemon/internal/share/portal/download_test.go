//go:build unix

package portal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func (e *env) download(token, name, query string) (*http.Response, []byte) {
	e.t.Helper()
	u := e.srv.URL + "/s/" + token + "/api/files/" + name
	if query != "" {
		u += "?" + query
	}
	r, err := client().Get(u)
	if err != nil {
		e.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r, b
}

func TestDownloadsComeOnlyFromTheBotsOutboxAsAttachments(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("pub", core.ProfileRestricted)
	dir := e.outboxOf(id)
	for name, body := range map[string]string{
		"report.html": "<script>alert(1)</script>",
		"server.pem":  "-----BEGIN PRIVATE KEY-----",
		"x.txt":       "-----BEGIN RSA PRIVATE KEY-----\n",
	} {
		if err := writeFile(filepath.Join(dir, name), body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeFile(filepath.Join(e.data, "ui-token"), "test-token"); err != nil {
		t.Fatal(err)
	}
	r, body := e.download(token, "report.html", "")
	if r.StatusCode != 200 || string(body) != "<script>alert(1)</script>" {
		t.Fatal(r.StatusCode, string(body))
	}
	if !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") || r.Header.Get("Content-Type") != "application/octet-stream" ||
		r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("Content-Length") != "25" {
		t.Fatal(r.Header)
	}
	if r, _ := e.download(token, "missing.txt", ""); r.StatusCode != 404 {
		t.Fatal("真正不存在的檔案仍是 not_found", r.StatusCode)
	}
	for _, bad := range []string{"server.pem", "x.txt", "..%2Fui-token", "%2E%2E%2F%2E%2E%2Fui-token", ".hidden", "a%5Cb"} {
		if r, _ := e.download(token, bad, ""); r.StatusCode != 404 {
			t.Fatal(bad, r.StatusCode)
		}
	}
}

func TestShareDownloadsAreCappedPerShareAndGlobally(t *testing.T) {
	e := newEnv(t)
	bigShare := func(name string) string {
		id, token := e.shareBot(name, core.ProfileRestricted)
		f, err := os.Create(filepath.Join(e.outboxOf(id), "big.bin"))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(40 * 1024 * 1024); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		return token
	}
	open := func(token string) *http.Response {
		r, err := client().Get(e.srv.URL + "/s/" + token + "/api/files/big.bin")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Body.Close() })
		return r
	}
	openOK := func(token string) *http.Response {
		deadline := time.Now().Add(permitWait)
		for {
			r := open(token)
			if r.StatusCode == 200 {
				return r
			}
			_ = r.Body.Close()
			if time.Now().After(deadline) {
				t.Fatal("slot never came back", r.StatusCode)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	ta, tb := bigShare("dl-a"), bigShare("dl-b")
	a1, a2 := open(ta), open(ta)
	if a1.StatusCode != 200 || a2.StatusCode != 200 {
		t.Fatal(a1.StatusCode, a2.StatusCode)
	}
	a3 := open(ta)
	var out map[string]any
	_ = json.NewDecoder(a3.Body).Decode(&out)
	if a3.StatusCode != 429 || out["what"] != "download" {
		t.Fatal(a3.StatusCode, out)
	}
	b1 := open(tb)
	if b1.StatusCode != 200 {
		t.Fatal(b1.StatusCode)
	}
	if n, err := io.Copy(io.Discard, a1.Body); err != nil || n != 40*1024*1024 {
		t.Fatal(n, err)
	}
	a4 := openOK(ta)
	_ = a2.Body.Close()
	a5 := openOK(ta)
	for _, r := range []*http.Response{a4, a5, b1} {
		_ = r.Body.Close()
	}
	waitPermit(t, "dropped downloads return their slots", func() bool { return e.portal.downloads.InUse() == 0 })
	for _, name := range []string{"dl-c0", "dl-c1", "dl-c2", "dl-c3"} {
		tok := bigShare(name)
		openOK(tok)
		openOK(tok)
	}
	over := open(bigShare("dl-over"))
	out = nil
	_ = json.NewDecoder(over.Body).Decode(&out)
	if over.StatusCode != 429 || out["what"] != "download" {
		t.Fatal("全站 8 個下載名額用完", over.StatusCode, out)
	}
}

func TestInlineOnlyServesImagesInlineAndSandboxed(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("pub", core.ProfileRestricted)
	dir := e.outboxOf(id)
	for name, body := range map[string]string{
		"早安圖卡.svg":    "<svg xmlns='http://www.w3.org/2000/svg'><script>alert(1)</script></svg>",
		"photo.PNG":   "\x89PNG\r\n",
		"report.html": "<script>alert(1)</script>",
		"notes.txt":   "hi",
		"doc.pdf":     "%PDF-1.4",
	} {
		if err := writeFile(filepath.Join(dir, name), body); err != nil {
			t.Fatal(err)
		}
	}
	svg := "%E6%97%A9%E5%AE%89%E5%9C%96%E5%8D%A1.svg"
	r, _ := e.download(token, svg, "inline=1")
	csp := r.Header.Get("Content-Security-Policy")
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "image/svg+xml" || !strings.HasPrefix(r.Header.Get("Content-Disposition"), "inline; ") ||
		r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(csp, "sandbox;") || strings.Contains(csp, "allow-scripts") || !strings.Contains(csp, "default-src 'none'") {
		t.Fatal(r.StatusCode, r.Header)
	}
	if r, _ := e.download(token, "photo.PNG", "inline=1"); r.Header.Get("Content-Type") != "image/png" || !strings.HasPrefix(r.Header.Get("Content-Disposition"), "inline") {
		t.Fatal(r.Header)
	}
	r, _ = e.download(token, svg, "")
	if r.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") ||
		!strings.HasPrefix(r.Header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatal(r.Header)
	}
	for _, c := range [][2]string{{"report.html", "1"}, {"notes.txt", "1"}, {"doc.pdf", "1"}, {"photo.PNG", "true"}} {
		r, _ := e.download(token, c[0], "inline="+c[1])
		if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") || !strings.HasPrefix(r.Header.Get("Content-Security-Policy"), "default-src 'self'") {
			t.Fatal(c, r.StatusCode, r.Header)
		}
		if c[0] == "report.html" && r.Header.Get("Content-Type") != "application/octet-stream" {
			t.Fatal(r.Header)
		}
	}
	if r, _ := e.download(token, "missing.svg", "inline=1"); r.StatusCode != 404 {
		t.Fatal(r.StatusCode)
	}
}

func TestShareDownloadsDoNotHoldTheBotLockDuringIO(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("lock-free-io", core.ProfileRestricted)
	if err := writeFile(filepath.Join(e.outboxOf(id), "a.txt"), "hello"); err != nil {
		t.Fatal(err)
	}
	free := false
	RacePoint = func(point, bot string) {
		if point == "share_io_after_authority_released" && bot == id {
			if g, ok := e.locks.TryLockBot(id); ok {
				free = true
				g.Unlock()
			}
		}
	}
	t.Cleanup(func() { RacePoint = nil })
	if r, body := e.download(token, "a.txt", ""); r.StatusCode != 200 || string(body) != "hello" || !free {
		t.Fatal("下載進行 I/O 時 bot 鎖要是自由的", r.StatusCode, string(body), free)
	}
}

func TestAnUntrustedOutboxIsUnavailableForDownloads(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("pub", core.ProfileRestricted)
	dir := e.outboxOf(id)
	outside := filepath.Join(e.root, "outside-outbox")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(outside, "report.txt"), "outside"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	r, body := e.download(token, "report.txt", "")
	if r.StatusCode != 503 || strings.TrimSpace(string(body)) != `{"error":"unavailable"}` {
		t.Fatal(r.StatusCode, string(body))
	}
}

type pipeBody struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	closed atomic.Int32
}

func newPipeBody() *pipeBody {
	r, w := io.Pipe()
	return &pipeBody{r: r, w: w}
}

func (p *pipeBody) close() error {
	p.closed.Add(1)
	return p.r.CloseWithError(errors.New("closed"))
}

func TestAStalledDownloadIsClosedByTheIdleWatchdog(t *testing.T) {
	p := &Portal{streamIdle: 50 * time.Millisecond}
	b := newPipeBody()
	go func() { _, _ = b.w.Write([]byte("abc")) }()
	dl := newDownload("a.bin", 10, nil, b.r, true, b.close)
	var out bytes.Buffer
	done := make(chan bool, 1)
	go func() { done <- p.sendExact(context.Background(), &out, dl) }()
	select {
	case ok := <-done:
		if ok || out.String() != "abc" || b.closed.Load() == 0 {
			t.Fatal(ok, out.String(), b.closed.Load())
		}
	case <-time.After(permitWait):
		t.Fatal("the watchdog must interrupt a blocked Read")
	}
}

func TestADisconnectedClientClosesTheDownload(t *testing.T) {
	p := &Portal{streamIdle: time.Hour}
	b := newPipeBody()
	dl := newDownload("a.bin", 10, nil, b.r, true, b.close)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- p.sendExact(ctx, io.Discard, dl) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case ok := <-done:
		if ok || b.closed.Load() == 0 {
			t.Fatal(ok, b.closed.Load())
		}
	case <-time.After(permitWait):
		t.Fatal("client hang-up must close the source")
	}
}

func TestATruncatedSourceIsNeverPaddedAndALongerOneIsCutAtLen(t *testing.T) {
	p := &Portal{streamIdle: time.Hour}
	var out bytes.Buffer
	short := newDownload("a.bin", 10, []byte("ab"), strings.NewReader("cde"), true, func() error { return nil })
	if p.sendExact(context.Background(), &out, short) || out.String() != "abcde" {
		t.Fatalf("短少的位元組不補零: %q", out.String())
	}
	out.Reset()
	long := newDownload("a.bin", 4, []byte("ab"), strings.NewReader("cdefgh"), false, func() error { return nil })
	if !p.sendExact(context.Background(), &out, long) || out.String() != "abcd" {
		t.Fatalf("%q", out.String())
	}
}

func TestATruncatedDownloadAbortsTheConnection(t *testing.T) {
	e := newEnv(t)
	id, _ := e.shareBot("cut", core.ProfileRestricted)
	path := filepath.Join(e.outboxOf(id), "a.bin")
	if err := os.WriteFile(path, bytes.Repeat([]byte{7}, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	dl, res := e.fake.attach.OpenShareFile(bg, id, "a.bin")
	if res != FileOpened || dl.Len != 4096 {
		t.Fatal(res)
	}
	defer dl.Close()
	if err := os.Truncate(path, 100); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if e.portal.sendExact(bg, &out, dl) || out.Len() != 100 {
		t.Fatal("檔案在送出途中被截短：中斷，不補零", out.Len())
	}
}
