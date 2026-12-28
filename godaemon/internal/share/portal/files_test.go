//go:build unix

package portal

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func (e *env) outboxOf(botID string) string {
	e.t.Helper()
	dir := filepath.Join(e.data, "outbox", botID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	return dir
}

func (e *env) listFiles(token string) (int, map[string]any, string) {
	e.t.Helper()
	r, body := e.get("/s/" + token + "/api/files")
	var out map[string]any
	_ = json.Unmarshal([]byte(body), &out)
	return r.StatusCode, out, body
}

func blockIO(t *testing.T, botID string) (entered chan struct{}, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	RacePoint = func(point, bot string) {
		if point == "share_io_after_authority_released" && bot == botID {
			once.Do(func() { close(entered); <-release })
		}
	}
	t.Cleanup(func() { RacePoint = nil })
	return entered, release
}

func asyncStatus(e *env, path string) chan int {
	ch := make(chan int, 1)
	go func() {
		r, err := client().Get(e.srv.URL + path)
		if err != nil {
			ch <- -1
			return
		}
		_ = r.Body.Close()
		ch <- r.StatusCode
	}()
	return ch
}

func TestShareFilesListOnlyTheTopLevelOfTheOutboxWithVersionsAndNoCountdown(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("pub", core.ProfileRestricted)
	if s, out, _ := e.listFiles(token); s != 200 || len(out["files"].([]any)) != 0 {
		t.Fatalf("a missing outbox is an empty list: %d %v", s, out)
	}
	dir := e.outboxOf(id)
	for name, body := range map[string]string{
		"report.pdf":     "%PDF-1.4",
		".am-share-keep": "",
		"key.pem":        "x",
		"renamed.txt":    "-----BEGIN OPENSSH PRIVATE KEY-----",
		"sub/nested.txt": "nested",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeFile(filepath.Join(dir, name), body); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "report.pdf"), filepath.Join(dir, "link.pdf")); err != nil {
		t.Fatal(err)
	}
	s, out, body := e.listFiles(token)
	files := out["files"].([]any)
	if s != 200 || len(files) != 1 {
		t.Fatalf("%d %s", s, body)
	}
	f := files[0].(map[string]any)
	if f["name"] != "report.pdf" || f["size"] != float64(8) || f["version"] == "" || !strings.HasSuffix(f["modified_at"].(string), "Z") {
		t.Fatal(f)
	}
	if at, ok := f["landed_at"].(string); !ok || !strings.HasSuffix(at, "Z") {
		t.Fatalf("landed_at missing or not RFC 3339: %v", f["landed_at"])
	}
	if _, ok := f["remaining_secs"]; ok {
		t.Fatal("分享頁不給倒數", f)
	}
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "landed_at,modified_at,name,size,version" {
		t.Fatal(keys)
	}
}

func TestShareFilesDistinguishesAMissingOutboxFromAnUntrustedOne(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("pub", core.ProfileRestricted)
	dir := e.outboxOf(id)
	if err := writeFile(filepath.Join(dir, "report.txt"), "report"); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(e.root, "outside-outbox")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(outside, "report.txt"), "outside"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, filepath.Join(e.root, "saved-outbox")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	s, _, body := e.listFiles(token)
	if s != 503 || strings.TrimSpace(body) != `{"error":"unavailable"}` || strings.Contains(body, e.data) {
		t.Fatalf("%d %s", s, body)
	}
}

func TestShareListingsDoNotHoldTheBotLockDuringIO(t *testing.T) {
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
	if s, _, body := e.listFiles(token); s != 200 || !free {
		t.Fatalf("列表掃描時 bot 鎖要是自由的: %d %v %s", s, free, body)
	}
}

func TestShareFileListingsRunOneAtATimePerShare(t *testing.T) {
	e := newEnv(t)
	a, ta := e.shareBot("list-gate-a", core.ProfileRestricted)
	_, tb := e.shareBot("list-gate-b", core.ProfileRestricted)
	entered, release := blockIO(t, a)
	first := asyncStatus(e, "/s/"+ta+"/api/files")
	<-entered
	second := asyncStatus(e, "/s/"+ta+"/api/files")
	select {
	case s := <-second:
		t.Fatalf("同一個分享的第二趟清單要排在第一趟後面: %d", s)
	case <-time.After(300 * time.Millisecond):
	}
	if s, _, _ := e.listFiles(tb); s != 200 {
		t.Fatal("別的分享不受影響", s)
	}
	close(release)
	if s := <-first; s != 200 {
		t.Fatal(s)
	}
	if s := <-second; s != 200 {
		t.Fatal(s)
	}
}

func TestAQueuedShareListingRechecksTheTokenAfterItsTurn(t *testing.T) {
	e := newEnv(t)
	a, ta := e.shareBot("list-gate-revoke", core.ProfileRestricted)
	entered, release := blockIO(t, a)
	first := asyncStatus(e, "/s/"+ta+"/api/files")
	<-entered
	second := asyncStatus(e, "/s/"+ta+"/api/files")
	waitPermit(t, "the second listing should be queued", func() bool { return e.portal.lists.admission.Active(a) == 2 })
	if _, err := core.DisableShare(bg, e.store, a); err != nil {
		t.Fatal(err)
	}
	close(release)
	if s := <-first; s != 200 {
		t.Fatal("第一趟在撤銷之前驗過 token", s)
	}
	if s := <-second; s != 404 {
		t.Fatal("排隊的那趟輪到時 token 已撤銷", s)
	}
}

func TestShareFileListingWaitersAreCappedAndRejectedAtOnce(t *testing.T) {
	e := newEnv(t)
	a, ta := e.shareBot("list-cap-a", core.ProfileRestricted)
	_, tb := e.shareBot("list-cap-b", core.ProfileRestricted)
	entered, release := blockIO(t, a)
	first := asyncStatus(e, "/s/"+ta+"/api/files")
	<-entered
	burst := make([]chan int, 6)
	for i := range burst {
		burst[i] = asyncStatus(e, "/s/"+ta+"/api/files")
	}
	want := 6 - (ListRequestsPerShare - 1)
	codes := []int{}
	deadline := time.Now().Add(permitWait)
	for len(codes) < want && time.Now().Before(deadline) {
		for i, ch := range burst {
			if ch == nil {
				continue
			}
			select {
			case s := <-ch:
				codes = append(codes, s)
				burst[i] = nil
			default:
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(codes) != want {
		t.Fatalf("排隊有上限：超過的要立刻 429: %v", codes)
	}
	time.Sleep(100 * time.Millisecond)
	for _, ch := range burst {
		if len(ch) != 0 {
			t.Fatal("排進去的不能在第一趟放行之前就結束")
		}
	}
	if s, _, _ := e.listFiles(tb); s != 200 {
		t.Fatal("別的分享不受影響", s)
	}
	close(release)
	if s := <-first; s != 200 {
		t.Fatal(s)
	}
	for _, ch := range burst {
		if ch != nil {
			codes = append(codes, <-ch)
		}
	}
	sort.Ints(codes)
	if len(codes) != 6 || codes[0] != 200 || codes[2] != 200 || codes[3] != 429 || codes[5] != 429 {
		t.Fatalf("排到的照常回 200，超過的 429: %v", codes)
	}
	if e.portal.lists.held(a) || e.portal.lists.admission.Keys() != 0 {
		t.Fatal("全部結束之後不留 key")
	}
}

func TestAListingQueueTimeoutIsA429AndLeavesNoKey(t *testing.T) {
	e := newEnv(t)
	e.portal.lists.wait = 50 * time.Millisecond
	a, ta := e.shareBot("list-timeout", core.ProfileRestricted)
	entered, release := blockIO(t, a)
	first := asyncStatus(e, "/s/"+ta+"/api/files")
	<-entered
	r, out := e.getJSON("/s/" + ta + "/api/files")
	if r != http.StatusTooManyRequests || out["what"] != "list_per_share" {
		t.Fatal(r, out)
	}
	close(release)
	if s := <-first; s != 200 {
		t.Fatal(s)
	}
	waitPermit(t, "the lock entry should be removed", func() bool { return !e.portal.lists.held(a) })
}

func (e *env) getJSON(path string) (int, map[string]any) {
	e.t.Helper()
	r, body := e.get(path)
	var out map[string]any
	_ = json.Unmarshal([]byte(body), &out)
	return r.StatusCode, out
}
