//go:build unix

package portal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type shTransport struct {
	home       string
	mu         sync.Mutex
	mangle     func(out []byte) []byte
	chunk      int
	chunkDelay time.Duration
	stallAfter int
	closes     atomic.Int64
}

func (s *shTransport) cmd(script string, stdin []byte) *exec.Cmd {
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "HOME="+s.home, "TMPDIR="+s.home)
	if stdin == nil {
		stdin = []byte{}
	}
	cmd.Stdin = bytes.NewReader(stdin)
	return cmd
}

func (s *shTransport) Exec(_ context.Context, _ ports.HostFence, script string, stdin []byte, _ time.Duration) ([]byte, error) {
	out, _ := s.cmd(script, stdin).Output()
	return out, nil
}

type shStream struct {
	t      *shTransport
	cmd    *exec.Cmd
	pipe   io.ReadCloser
	sent   int
	closed chan struct{}
	once   sync.Once
}

func (r *shStream) Read(p []byte) (int, error) {
	r.t.mu.Lock()
	chunk, delay, stall := r.t.chunk, r.t.chunkDelay, r.t.stallAfter
	r.t.mu.Unlock()
	if stall > 0 && r.sent >= stall {
		<-r.closed
		return 0, errors.New("stream closed")
	}
	if stall > 0 && len(p) > stall-r.sent {
		p = p[:stall-r.sent]
	}
	if chunk > 0 && len(p) > chunk {
		p = p[:chunk]
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.closed:
			return 0, errors.New("stream closed")
		}
	}
	n, err := r.pipe.Read(p)
	r.sent += n
	return n, err
}

func (r *shStream) Close() error {
	r.once.Do(func() {
		r.t.closes.Add(1)
		close(r.closed)
		if r.cmd != nil {
			_ = r.cmd.Process.Kill()
			go func() { _ = r.cmd.Wait() }()
		}
		_ = r.pipe.Close()
	})
	return nil
}

func (s *shTransport) Stream(_ context.Context, _ ports.HostFence, script string, stdin []byte) (io.ReadCloser, error) {
	s.mu.Lock()
	mangle := s.mangle
	s.mu.Unlock()
	if mangle != nil {
		out, _ := s.cmd(script, stdin).Output()
		return &shStream{t: s, pipe: io.NopCloser(bytes.NewReader(mangle(out))), closed: make(chan struct{})}, nil
	}
	cmd := s.cmd(script, stdin)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &shStream{t: s, cmd: cmd, pipe: pipe, closed: make(chan struct{})}, nil
}

type genAuth struct {
	mu   sync.RWMutex
	gen  atomic.Uint64
	home string
}

func (a *genAuth) RunIfCurrent(ctx context.Context, f ports.HostFence, fn func(context.Context) error) (bool, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if f.Generation != a.gen.Load() {
		return false, nil
	}
	return true, fn(ctx)
}

func (a *genAuth) IsCurrent(_ context.Context, f ports.HostFence) (bool, error) {
	return f.Generation == a.gen.Load(), nil
}

func (a *genAuth) Home(context.Context, ports.HostFence) (string, error) { return a.home, nil }

func (a *genAuth) retire() {
	a.mu.Lock()
	a.gen.Add(1)
	a.mu.Unlock()
}

type hostInfo struct{ connected atomic.Bool }

func (i *hostInfo) Connected(string) bool    { return i.connected.Load() }
func (i *hostInfo) RemotePath(string) string { return "" }
func (i *hostInfo) Instance() (string, bool) { return "", false }

type remoteSites struct {
	admin.Store
	host string
	auth *genAuth
	tr   *shTransport
	info *hostInfo
}

func (r *remoteSites) HostConn(_ context.Context, host string) (*admin.FencedConn, bool) {
	if host != r.host {
		return nil, false
	}
	return &admin.FencedConn{Fence: ports.HostFence{HostID: host, Generation: r.auth.gen.Load()}, Auth: r.auth, IO: r.tr, Info: r.info}, true
}
func (*remoteSites) LocalOutbox(string) (string, bool) { return "", false }
func (*remoteSites) Instance() (string, bool)          { return "", false }
func (*remoteSites) RemoteWired() error                { return nil }

type remote struct {
	*env
	bot, token, host string
	home, ws, outbox string
	sites            *remoteSites
}

func setupRemote(t *testing.T, tag string) *remote {
	t.Helper()
	e := newEnv(t)
	home := t.TempDir()
	host := "rs3-" + tag + "-" + strings.ToLower(db.NewULID())
	sites := &remoteSites{Store: admin.Store{DB: e.store}, host: host, auth: &genAuth{home: home}, tr: &shTransport{home: home}, info: &hostInfo{}}
	sites.auth.gen.Store(1)
	sites.info.connected.Store(true)
	e.fake.attach.Sites = sites
	e.exec("UPDATE projects SET host = ? WHERE id = 'p1'", host)
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,'p1',?,'claude','tok','t')", id, tag)
	ws := filepath.Join(home, "shared-bots", tag)
	if err := os.MkdirAll(filepath.Join(ws, "inbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	ob, ok := admin.RemoteOutboxDir(home, "", false, id)
	if !ok {
		t.Fatal("remote outbox dir")
	}
	if err := os.MkdirAll(ob, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := core.InsertShareBot(bg, e.store, id, core.ProfileRestricted, ws); err != nil {
		t.Fatal(err)
	}
	tok, err := core.EnableShare(bg, e.store, id)
	if err != nil || tok == nil {
		t.Fatal(err)
	}
	return &remote{env: e, bot: id, token: *tok, host: host, home: home, ws: ws, outbox: ob, sites: sites}
}

func (r *remote) inbox() string { return filepath.Join(r.ws, "inbox") }

func (r *remote) put(name string, data string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.outbox, name), []byte(data), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *remote) site() *admin.RemoteSite {
	r.t.Helper()
	s, err := admin.Resolve(bg, r.sites, r.bot)
	if err != nil || s.Remote == nil {
		r.t.Fatal("expected a remote site", err)
	}
	return s.Remote
}

func (r *remote) up(name, data string) (*http.Response, map[string]any) {
	return r.upload(r.token, name, "", []byte(data))
}

func TestAnUploadLandsInTheRemoteInbox(t *testing.T) {
	r := setupRemote(t, "up-ok")
	resp, body := r.up("note.txt", "hello remote")
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode, body)
	}
	id := body["id"].(string)
	if !StoredNameOK(id) || body["name"] != "note.txt" || body["size"] != float64(12) {
		t.Fatal(body)
	}
	got, err := os.ReadFile(filepath.Join(r.inbox(), id))
	if err != nil || string(got) != "hello remote" {
		t.Fatal("檔案真的在遠端 inbox", err, string(got))
	}
	if st, _ := os.Stat(filepath.Join(r.inbox(), id)); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
}

func seedInbox(t *testing.T, dir string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := writeFile(filepath.Join(dir, fmt.Sprintf("seed-%d", i)), "x"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAFullRemoteInboxIs507AndWritesNothing(t *testing.T) {
	r := setupRemote(t, "up-full")
	seedInbox(t, r.inbox(), InboxMaxFiles)
	resp, body := r.up("late.txt", "hello")
	if resp.StatusCode != 507 || body["error"] != "inbox_full" {
		t.Fatal(resp.StatusCode, body)
	}
	if n := inboxCount(t, r.inbox()); n != InboxMaxFiles {
		t.Fatal("沒有多出檔案", n)
	}
}

func TestTheRemoteInboxQuotaLineMatchesTheLocalOne(t *testing.T) {
	r := setupRemote(t, "up-line")
	seedInbox(t, r.inbox(), InboxMaxFiles-1)
	if resp, _ := r.up("last.txt", "hello"); resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	if resp, _ := r.up("over.txt", "hello"); resp.StatusCode != 507 {
		t.Fatal(resp.StatusCode)
	}
}

func TestADanglingSymlinkNameIsNotWrittenThrough(t *testing.T) {
	r := setupRemote(t, "up-link")
	outside := filepath.Join(r.home, "outside-target.txt")
	name := "01ARZ3NDEKTSV4RRFFQ69G5FAV-evil.txt"
	if err := os.Symlink(outside, filepath.Join(r.inbox(), name)); err != nil {
		t.Fatal(err)
	}
	if got := r.fake.attach.WriteInbox(bg, r.bot, name, []byte("payload")); got == InboxWritten {
		t.Fatal(got)
	}
	if _, err := os.Lstat(outside); err == nil {
		t.Fatal("沒有寫穿符號連結")
	}
}

func TestThePerMinuteUploadLimitIsTheSameAsLocal(t *testing.T) {
	r := setupRemote(t, "up-rate")
	for i := 0; i < UploadsPerMin; i++ {
		if resp, body := r.up(fmt.Sprintf("f%d.txt", i), "x"); resp.StatusCode != 200 {
			t.Fatalf("第 %d 個: %d %v", i, resp.StatusCode, body)
		}
	}
	if resp, _ := r.up("one-too-many.txt", "x"); resp.StatusCode != 429 {
		t.Fatal(resp.StatusCode)
	}
}

func TestADisconnectedHostIsAPlain503Everywhere(t *testing.T) {
	r := setupRemote(t, "down")
	r.put("a.txt", "hello")
	r.sites.info.connected.Store(false)
	u := r.srv.URL + "/s/" + r.token + "/api/upload?name=note.txt"
	resp, err := client().Post(u, "", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 503 || strings.Contains(string(raw), r.host) {
		t.Fatal("不洩漏主機名", resp.StatusCode, string(raw))
	}
	if s, _, _ := r.listFiles(r.token); s != 503 {
		t.Fatal("列表不是空清單", s)
	}
	if resp, _ := r.download(r.token, "a.txt", ""); resp.StatusCode != 503 {
		t.Fatal(resp.StatusCode)
	}
	att := db.NewULID() + "-a.txt"
	if resp, out := r.post("/s/"+r.token+"/api/messages", map[string]any{"text": "hi", "client_request_id": "c1", "attachments": []string{att}}); resp.StatusCode != 503 {
		t.Fatal("附件檢查連不上＝503，不送出", resp.StatusCode, out)
	}
	if n := r.count("SELECT COUNT(*) FROM messages"); n != 0 {
		t.Fatal("沒有一則進到對話", n)
	}
}

func TestAnAttachmentThatIsNotInTheRemoteInboxIsA400(t *testing.T) {
	r := setupRemote(t, "att")
	att := db.NewULID() + "-missing.txt"
	resp, out := r.post("/s/"+r.token+"/api/messages", map[string]any{"text": "hi", "client_request_id": "c1", "attachments": []string{att}})
	if resp.StatusCode != 400 || out["reason"] != "unknown_attachment" {
		t.Fatal(resp.StatusCode, out)
	}
}

func TestListingARemoteOutboxThatDoesNotExistYetIsEmptyNotAnError(t *testing.T) {
	r := setupRemote(t, "ls-none")
	if err := os.RemoveAll(r.outbox); err != nil {
		t.Fatal(err)
	}
	s, out, body := r.listFiles(r.token)
	if s != 200 || len(out["files"].([]any)) != 0 {
		t.Fatal(s, body)
	}
}

func TestAnUntrustedRemoteOutboxIs503NotAnEmptyList(t *testing.T) {
	r := setupRemote(t, "ls-link")
	elsewhere := filepath.Join(r.home, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(elsewhere, "secret.txt"), "nope"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(r.outbox); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, r.outbox); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := r.listFiles(r.token); s != 503 {
		t.Fatal(s)
	}
	if resp, _ := r.download(r.token, "secret.txt", ""); resp.StatusCode != 503 {
		t.Fatal("下載也不跟連結", resp.StatusCode)
	}
}

func TestRemoteFilesOlderThanAnHourAreListedAndNeverDeleted(t *testing.T) {
	r := setupRemote(t, "ls-old")
	r.put("old-report.txt", "still here")
	old := filepath.Join(r.outbox, "old-report.txt")
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		s, out, body := r.listFiles(r.token)
		if s != 200 {
			t.Fatal(s, body)
		}
		f := out["files"].([]any)[0].(map[string]any)
		if _, ok := f["modified_at"].(string); f["name"] != "old-report.txt" || f["size"] != float64(10) || !ok {
			t.Fatal(body)
		}
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("列表沒有刪任何檔")
	}
}

func TestTheRemoteListingHidesWhatTheLocalOneHides(t *testing.T) {
	r := setupRemote(t, "ls-hide")
	r.put("ok.txt", "hello")
	r.put("server.pem", "-----BEGIN PRIVATE KEY-----")
	r.put(".hidden", "x")
	r.put("renamed.txt", "SQLite format 3\x00 and more")
	if err := os.MkdirAll(filepath.Join(r.outbox, "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, out, body := r.listFiles(r.token)
	files := out["files"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["name"] != "ok.txt" {
		t.Fatal(body)
	}
}

func sparse(t *testing.T, path string, size int64) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
}

func TestARemoteDownloadStreamsTheWholeFileWithAContentLength(t *testing.T) {
	r := setupRemote(t, "dl-big")
	sparse(t, filepath.Join(r.outbox, "big.bin"), outbox.MaxBytes)
	resp, err := client().Get(r.srv.URL + "/s/" + r.token + "/api/files/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Length") != fmt.Sprint(outbox.MaxBytes) || resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") || err != nil || n != outbox.MaxBytes {
		t.Fatal(resp.StatusCode, resp.Header, n, err)
	}
}

func TestARemoteFileOverTheCapIs413AndABlacklistedHeadIs404(t *testing.T) {
	r := setupRemote(t, "dl-rules")
	sparse(t, filepath.Join(r.outbox, "huge.bin"), outbox.MaxBytes+1)
	if resp, _ := r.download(r.token, "huge.bin", ""); resp.StatusCode != 413 {
		t.Fatal(resp.StatusCode)
	}
	r.put("looks-fine.txt", "SQLite format 3\x00 pretend db")
	r.put("server.pem", "x")
	for _, name := range []string{"looks-fine.txt", "server.pem", "missing.txt", "..%2Fsecret", ".hidden"} {
		if resp, _ := r.download(r.token, name, ""); resp.StatusCode != 404 {
			t.Fatal(name, resp.StatusCode)
		}
	}
}

func TestRemoteInlineImagesFollowTheLocalRules(t *testing.T) {
	r := setupRemote(t, "dl-inline")
	r.put("pic.png", "\x89PNG\r\n\x1a\nrest")
	r.put("note.txt", "hello")
	resp, body := r.download(r.token, "pic.png", "inline=1")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "inline") ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") || string(body) != "\x89PNG\r\n\x1a\nrest" {
		t.Fatal(resp.StatusCode, resp.Header)
	}
	if resp, _ := r.download(r.token, "note.txt", "inline=1"); !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatal("不是白名單圖片就照樣是附件", resp.Header)
	}
}

func TestATruncatedRemoteFileAbortsTheConnection(t *testing.T) {
	r := setupRemote(t, "dl-cut")
	r.put("a.bin", strings.Repeat("\x07", 4096))
	r.sites.tr.mangle = func(out []byte) []byte {
		if bytes.HasPrefix(out, []byte("AM_RFS1\nFILE ")) {
			return out[:len(out)-100]
		}
		return out
	}
	resp, err := client().Get(r.srv.URL + "/s/" + r.token + "/api/files/a.bin")
	if err != nil {
		return
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Length") != "4096" || err == nil || n > 3996 {
		t.Fatal("少了的位元組不補零：連線被中斷", resp.StatusCode, n, err)
	}
	waitPermit(t, "slots return after the abort", func() bool { return len(admin.HostSlot(r.host)) == 0 && r.portal.downloads.InUse() == 0 })
}

func TestAClientThatHangsUpGivesTheDownloadSlotsBack(t *testing.T) {
	r := setupRemote(t, "dl-hangup")
	r.put("slow.bin", strings.Repeat("\x01", 1024*1024))
	r.sites.tr.mu.Lock()
	r.sites.tr.chunk, r.sites.tr.chunkDelay = 16*1024, 40*time.Millisecond
	r.sites.tr.mu.Unlock()
	slot := admin.HostSlot(r.host)
	resp, err := client().Get(r.srv.URL + "/s/" + r.token + "/api/files/slow.bin")
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	if len(slot) == 0 {
		t.Fatal("下載進行中占著主機名額")
	}
	_ = resp.Body.Close()
	waitPermit(t, "斷線後主機名額回收", func() bool {
		return len(slot) == 0 && len(admin.HostDownloadSlot(r.host)) == 0 && r.portal.downloads.InUse() == 0
	})
	if r.sites.tr.closes.Load() == 0 {
		t.Fatal("client 斷線要 Close() 遠端串流")
	}
	r.sites.tr.mu.Lock()
	r.sites.tr.chunk, r.sites.tr.chunkDelay = 0, 0
	r.sites.tr.mu.Unlock()
	for i := 0; i < 4; i++ {
		if _, body := r.download(r.token, "slow.bin", ""); len(body) != 1024*1024 {
			t.Fatal(len(body))
		}
	}
}

func TestAStalledRemoteStreamIsClosedByTheIdleWatchdogAndReturnsItsSlots(t *testing.T) {
	r := setupRemote(t, "dl-stall")
	r.put("stall.bin", strings.Repeat("\x02", 256*1024))
	r.portal.streamIdle = 100 * time.Millisecond
	r.sites.tr.mu.Lock()
	r.sites.tr.stallAfter = 4096
	r.sites.tr.mu.Unlock()
	resp, err := client().Get(r.srv.URL + "/s/" + r.token + "/api/files/stall.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if err == nil || n >= 256*1024 {
		t.Fatal("卡住的串流要被 watchdog 中斷，不補零", n, err)
	}
	waitPermit(t, "watchdog 關掉串流後名額回收", func() bool {
		return len(admin.HostSlot(r.host)) == 0 && len(admin.HostDownloadSlot(r.host)) == 0 && r.portal.downloads.InUse() == 0
	})
	if r.sites.tr.closes.Load() == 0 {
		t.Fatal("watchdog 要呼叫 Close()")
	}
	done := make(chan struct{})
	go func() { r.sites.auth.retire(); close(done) }()
	select {
	case <-done:
	case <-time.After(permitWait):
		t.Fatal("卡住的 Read 不能擋住 retire 拿寫鎖")
	}
}

func holdAll(t *testing.T, s admin.Semaphore) func() {
	t.Helper()
	var held []*admin.Permit
	for {
		p, ok := s.TryAcquire()
		if !ok {
			break
		}
		held = append(held, p)
	}
	return func() {
		for _, p := range held {
			p.Release()
		}
	}
}

func TestExhaustedHostSlotPoolsAreA429ForDownloads(t *testing.T) {
	r := setupRemote(t, "dl-slots")
	r.put("a.txt", "hello")
	for what, sem := range map[string]admin.Semaphore{"host": admin.HostSlot(r.host), "download": admin.HostDownloadSlot(r.host)} {
		release := holdAll(t, sem)
		resp, _ := r.download(r.token, "a.txt", "")
		if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
			t.Fatal(what, resp.StatusCode)
		}
		release()
		if resp, _ := r.download(r.token, "a.txt", ""); resp.StatusCode != 200 {
			t.Fatal(what, resp.StatusCode)
		}
	}
}

func TestARepointBetweenResolveAndWriteRefusesTheStaleUpload(t *testing.T) {
	r := setupRemote(t, "repoint-up")
	var once sync.Once
	RacePoint = func(point, bot string) {
		if point == "share_upload_after_site_resolve" && bot == r.bot {
			once.Do(r.sites.auth.retire)
		}
	}
	t.Cleanup(func() { RacePoint = nil })
	if resp, _ := r.up("stale.txt", "stale"); resp.StatusCode != 503 {
		t.Fatal("舊主機的上傳不能回成功", resp.StatusCode)
	}
	if n := inboxCount(t, r.inbox()); n != 0 {
		t.Fatal("舊主機的 inbox 沒有寫進任何東西", n)
	}
	resp, body := r.up("fresh.txt", "fresh")
	if resp.StatusCode != 200 {
		t.Fatal("新請求重新解析才寫得進去", resp.StatusCode, body)
	}
	if got, _ := os.ReadFile(filepath.Join(r.inbox(), body["id"].(string))); string(got) != "fresh" {
		t.Fatal(string(got))
	}
}

func TestAStaleSiteCannotListStreamOrWriteAfterTheRepoint(t *testing.T) {
	r := setupRemote(t, "repoint-read")
	r.put("a.txt", "hello")
	stale := r.site()
	if l, err := stale.OutboxList(bg, 0); err != nil || len(l) != 1 {
		t.Fatal("解析完的當下讀得到", err, l)
	}
	r.sites.auth.retire()
	if _, err := stale.OutboxList(bg, 0); err == nil {
		t.Fatal("舊解析的列表不能發布")
	}
	if f, err := stale.OutboxStream(bg, "a.txt", 1<<20); err == nil {
		_ = f.Close()
		t.Fatal("舊解析不能開串流")
	}
	if _, err := stale.OutboxRead(bg, "a.txt", 1<<20); err == nil {
		t.Fatal("舊解析不能讀全文")
	}
	name := db.NewULID() + "-stale.txt"
	if err := stale.InboxWrite(bg, name, []byte("stale"), 1<<20, 300); err == nil || inboxCount(t, r.inbox()) != 0 {
		t.Fatal("重連前的解析不能寫", err)
	}
	fresh := r.site()
	if l, err := fresh.OutboxList(bg, 0); err != nil || len(l) != 1 {
		t.Fatal(err, l)
	}
	if err := fresh.InboxWrite(bg, db.NewULID()+"-fresh.txt", []byte("fresh"), 1<<20, 300); err != nil {
		t.Fatal("重新解析才寫得進去", err)
	}
}
