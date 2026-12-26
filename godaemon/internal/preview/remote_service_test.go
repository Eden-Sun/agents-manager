package preview

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const remoteHost = "m4p"

func (r *rig) remoteBot(enabled bool) string {
	r.t.Helper()
	if enabled {
		r.svc.EnableRemoteAttach()
	}
	pid := "rp-" + r.projectID
	r.exec("INSERT INTO projects (id, path, label, host, created_at) VALUES (?,?,?,'m4p',?)", pid, remoteBase, "remote-proj", "2026-01-01T00:00:00.000Z")
	return r.botIn(pid, "remo")
}

func TestARemoteBotAutoAttachesADevServerUnderItsCwdAndListsTheRest(t *testing.T) {
	r := newRig(t)
	bot := r.remoteBot(true)
	r.fake.vite(101, 5173, "/Users/me/proj/web")
	r.fake.vite(303, 5174, "/Users/me/other")
	listed := r.get(bot)
	if listed["remote"] != true || listed["spawn_supported"] != false || listed["host"] != remoteHost {
		t.Fatal(listed)
	}
	others := listed["others"].([]any)
	if others[0].(map[string]any)["relation"] != "same_dir" || others[0].(map[string]any)["port"] != float64(5173) || others[1].(map[string]any)["relation"] != "other" {
		t.Fatal(others)
	}
	body := r.start(bot, StartReq{})
	if body["status"] != "running" || body["source"] != "attached" || body["port"] != float64(5173) || body["host"] != remoteHost || len(r.fake.spawns()) != 0 {
		t.Fatal(body)
	}
}

func TestARemoteBotNeverSpawns(t *testing.T) {
	r := newRig(t)
	bot := r.remoteBot(true)
	if reason(t, r.startErr(bot, req("spawn", 0, ""))) != "remote_spawn_unsupported" || reason(t, r.startErr(bot, StartReq{})) != "remote_spawn_unsupported" {
		t.Fatal()
	}
	r.fake.vite(303, 5174, "/Users/me/other")
	attach := req("attach", 5174, "")
	attach.PID = pid32(303)
	if r.start(bot, attach)["status"] != "running" || len(r.fake.spawns()) != 0 || r.row(bot).PaneID != nil {
		t.Fatal()
	}
}

func TestARemotePortThatChangesOwnerTurnsOffAndStoppingKillsNothing(t *testing.T) {
	r := newRig(t)
	bot := r.remoteBot(true)
	r.fake.vite(101, 5173, "/Users/me/proj/web")
	r.start(bot, StartReq{})
	r.fake.viteExits(5173)
	r.fake.vite(999, 5173, "/Users/me/other")
	if r.get(bot)["status"] != "off" {
		t.Fatal("port 換主不默默跟過去")
	}
	r.fake.viteExits(5173)
	r.fake.vite(101, 5173, "/Users/me/proj/web")
	r.start(bot, StartReq{})
	if r.stop(bot)["status"] != "off" || len(r.fake.closedPanes()) != 0 || !r.fake.isListening(5173) {
		t.Fatal()
	}
}

func TestARemotePreviewTurnsOffWhenSSHConfirmsNobodyListens(t *testing.T) {
	r := newRig(t)
	bot := r.remoteBot(true)
	r.fake.vite(101, 5173, "/Users/me/proj/web")
	r.start(bot, StartReq{})
	r.fake.unlisten(5173)
	if r.get(bot)["status"] != "off" {
		t.Fatal()
	}
}

func TestAnUnreachableRemoteHostKeepsThePreviewUntilTheGraceRunsOut(t *testing.T) {
	r := newRig(t)
	bot := r.remoteBot(true)
	r.fake.vite(101, 5173, "/Users/me/proj/web")
	r.start(bot, StartReq{})
	down := func(v bool) { r.fake.portUnknown.Store(v); r.fake.scanFails.Store(v) }
	down(true)
	if r.get(bot)["status"] != "running" {
		t.Fatal("問不到＝沒變")
	}
	r.svc.backdateUnreachable(bot, RemoteUnreachableGrace/2)
	if r.get(bot)["status"] != "running" {
		t.Fatal("還在寬限內")
	}
	down(false)
	if r.get(bot)["status"] != "running" {
		t.Fatal("問到一次就重新計時")
	}
	down(true)
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	r.svc.backdateUnreachable(bot, RemoteUnreachableGrace/2)
	if r.get(bot)["status"] != "running" {
		t.Fatal("前一段已經被問到的那次清掉")
	}
	r.svc.backdateUnreachable(bot, RemoteUnreachableGrace)
	off := r.get(bot)
	if off["status"] != "off" || !strings.Contains(off["error"].(string), "m4p") {
		t.Fatal(off)
	}
	if len(r.fake.closedPanes()) != 0 || !r.fake.isListening(5173) {
		t.Fatal("只斷開，不碰遠端行程")
	}
	if _, err := r.svc.Start(r.ctx, bot, StartReq{}); err == nil {
		t.Fatal("還問不到時不會接上")
	}
}

func TestARemoteBotIsRefusedWhileTheProxyIsNotReady(t *testing.T) {
	r := newRig(t)
	bot := r.remoteBot(false)
	r.fake.vite(101, 5173, "/Users/me/proj/web")
	if r.svc.RemoteAttachEnabled() || reason(t, r.startErr(bot, StartReq{})) != "remote_host" {
		t.Fatal()
	}
	sameJSON(t, r.get(bot)["others"], []any{})
	if r.row(bot) != nil {
		t.Fatal()
	}
}

func uiHeaders(origin string) http.Header {
	h := http.Header{}
	h.Set("Origin", origin)
	return h
}

func (r *rig) ticket(bot string, h http.Header) map[string]any {
	r.t.Helper()
	tk, err := r.svc.Ticket(r.ctx, bot, h, "")
	if err != nil {
		r.t.Fatal(err)
	}
	return js(r.t, tk)
}

func (r *rig) attachRemote(port uint16) string {
	r.t.Helper()
	bot := r.remoteBot(true)
	r.fake.vite(4100, port, remoteBase)
	r.start(bot, StartReq{})
	return bot
}

func (r *rig) send(req *http.Request) *http.Response {
	w := httptest.NewRecorder()
	r.svc.d.Proxy.Handler().ServeHTTP(w, req)
	return w.Result()
}

func (r *rig) enter(url string) *http.Response {
	return r.send(httptest.NewRequest(http.MethodGet, url[strings.Index(url, EnterPath):], nil))
}

func (r *rig) cookieFor(bot string) string {
	r.t.Helper()
	resp := r.enter(r.ticket(bot, uiHeaders("http://127.0.0.1:7788"))["url"].(string))
	if resp.StatusCode != http.StatusFound {
		r.t.Fatal(resp.StatusCode)
	}
	return strings.SplitN(resp.Header.Get("Set-Cookie"), ";", 2)[0]
}

func TestARemoteBotAutoAttachesToItsSameDirServerThroughAnSSHForward(t *testing.T) {
	r := newRig(t)
	bot := r.attachRemote(5173)
	body := js(t, r.row(bot).Body())
	if body["status"] != "running" || body["source"] != "attached" || body["port"] != float64(5173) {
		t.Fatal(body)
	}
	if len(r.tunnel.opened) != 1 || r.tunnel.opened[0] != [2]any{remoteHost, uint16(5173)} {
		t.Fatal(r.tunnel.opened)
	}
	if tu, ok := r.svc.d.Proxy.Tunnel(bot); !ok || tu.RemotePort != 5173 {
		t.Fatal(tu)
	}
}

func TestARemoteBotNeverSpawnsADevServer(t *testing.T) {
	r := newRig(t)
	bot := r.remoteBot(true)
	if reason(t, r.startErr(bot, req("spawn", 0, ""))) != "remote_spawn_unsupported" || reason(t, r.startErr(bot, StartReq{})) != "remote_spawn_unsupported" {
		t.Fatal()
	}
	if len(r.tunnel.opened) != 0 || r.row(bot) != nil {
		t.Fatal()
	}
}

func TestAnExplicitAttachOnARemoteBotForwardsTheChosenPort(t *testing.T) {
	r := newRig(t)
	bot := r.remoteBot(true)
	r.fake.vite(4200, 3000, "/Users/me/other")
	if r.start(bot, req("attach", 3000, ""))["dir"] != "/Users/me/other" || len(r.tunnel.opened) != 1 || r.tunnel.opened[0] != [2]any{remoteHost, uint16(3000)} {
		t.Fatal(r.tunnel.opened)
	}
}

func TestATicketIssuedThroughTheAPIIsSingleUseAndExpires(t *testing.T) {
	r := newRig(t)
	bot := r.attachRemote(5173)
	tk := r.ticket(bot, uiHeaders("http://127.0.0.1:7788"))
	url := tk["url"].(string)
	if !strings.HasPrefix(url, "http://127.0.0.1:7800/__agm_preview/enter?t=") || tk["expires_in"] != float64(60) || tk["single_preview"] != true {
		t.Fatal(tk)
	}
	first := r.enter(url)
	if first.StatusCode != http.StatusFound || first.Header.Get("Location") != "/" {
		t.Fatal(first.StatusCode)
	}
	if c := first.Header.Get("Set-Cookie"); !strings.HasPrefix(c, "agm_preview=") || !strings.Contains(c, "HttpOnly") || !strings.Contains(c, "SameSite=Lax") || strings.Contains(c, "Secure") {
		t.Fatal(c)
	}
	if r.enter(url).StatusCode != http.StatusUnauthorized {
		t.Fatal("票只能兌一次")
	}
}

func TestAnHTTPSUINeedsAPublicBaseURLAndThenGetsASecureCrossSiteCookie(t *testing.T) {
	r := newRig(t)
	bot := r.attachRemote(5173)
	https := uiHeaders("https://agm.example.ts.net")
	_, err := r.svc.Ticket(r.ctx, bot, https, "")
	if reason(t, err) != "preview_public_url_required" {
		t.Fatal(err)
	}
	base := "https://agm.example.ts.net:9443/"
	r.settings.mu.Lock()
	r.settings.cfg.PublicBaseURL = &base
	r.settings.mu.Unlock()
	url := r.ticket(bot, https)["url"].(string)
	if !strings.HasPrefix(url, "https://agm.example.ts.net:9443/__agm_preview/enter?t=") {
		t.Fatal(url)
	}
	if c := r.enter(url).Header.Get("Set-Cookie"); !strings.Contains(c, "Secure") || !strings.Contains(c, "SameSite=None") {
		t.Fatal(c)
	}
}

func TestTicketsNeedARunningRemotePreview(t *testing.T) {
	r := newRig(t)
	bot := r.remoteBot(true)
	_, err := r.svc.Ticket(r.ctx, bot, uiHeaders("http://127.0.0.1:7788"), "")
	if reason(t, err) != "preview_not_running" {
		t.Fatal(err)
	}
	local := r.runningBot("alfa")
	r.fake.vite(5, 5241, r.webDir())
	r.start(local, StartReq{})
	if _, err := r.svc.Ticket(r.ctx, local, uiHeaders("http://127.0.0.1:7788"), ""); reason(t, err) != "preview_not_running" {
		t.Fatal("本機預覽不簽票")
	}
}

func TestARemotePortTakenByAnotherProcessTurnsThePreviewOffAndClosesTheForward(t *testing.T) {
	r := newRig(t)
	bot := r.attachRemote(5173)
	cookie := r.cookieFor(bot)
	r.fake.viteExits(5173)
	r.fake.vite(9999, 5173, "/Users/me/unrelated")
	if r.get(bot)["status"] != "off" {
		t.Fatal()
	}
	if _, closed := r.tunnel.counts(); closed != 1 {
		t.Fatal(closed)
	}
	if _, ok := r.svc.d.Proxy.Tunnel(bot); ok {
		t.Fatal()
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", cookie)
	if r.send(req).StatusCode != http.StatusUnauthorized {
		t.Fatal("斷開後舊 cookie 失效")
	}
}

func TestAnSSHReconnectReopensTheForwardAndKeepsTheCookieButAFailedReopenTurnsItOff(t *testing.T) {
	r := newRig(t)
	r.tunnel.setUpstream(echoUpstream(t))
	bot := r.attachRemote(5173)
	cookie := r.cookieFor(bot)
	r.tunnel.down.Store(true)
	if r.get(bot)["status"] != "running" {
		t.Fatal("斷線＝問不到，不動")
	}
	if opened, _ := r.tunnel.counts(); opened != 1 {
		t.Fatal(opened)
	}
	r.tunnel.down.Store(false)
	r.tunnel.gen.Store(2)
	if r.get(bot)["status"] != "running" {
		t.Fatal()
	}
	if opened, _ := r.tunnel.counts(); opened != 2 {
		t.Fatal("換代重開一條", opened)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", cookie)
	resp := r.send(req)
	var seen map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&seen)
	if resp.StatusCode != http.StatusOK || seen["host"] != "127.0.0.1:5173" {
		t.Fatal("重開後舊 cookie 繼續有效", resp.StatusCode)
	}
	r.tunnel.gen.Store(3)
	r.tunnel.openFails.Store(true)
	if r.get(bot)["status"] != "off" {
		t.Fatal("重開失敗才轉 off")
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", cookie)
	if r.send(req).StatusCode != http.StatusUnauthorized {
		t.Fatal()
	}
}

func TestStoppingOnlyDisconnectsAndNeverKillsTheRemoteServer(t *testing.T) {
	r := newRig(t)
	bot := r.attachRemote(5173)
	r.stop(bot)
	if len(r.tunnel.closed) != 1 || r.tunnel.closed[0] != [3]any{remoteHost, uint16(0), uint16(5173)} {
		t.Fatal(r.tunnel.closed)
	}
	if len(r.fake.closedPanes()) != 0 || !r.fake.isListening(5173) || !r.svc.StopForBot(r.ctx, bot) {
		t.Fatal()
	}
}

func TestPreviewCfgPortAndBaseFollowRust(t *testing.T) {
	zero := uint16(0)
	p := uint16(7900)
	if (PreviewCfg{}).Port() != 7800 || (PreviewCfg{ProxyPort: &zero}).Port() != 7800 || (PreviewCfg{ProxyPort: &p}).Port() != 7900 {
		t.Fatal()
	}
	for raw, want := range map[string]string{
		"https://agm.example.ts.net:9443/": "https://agm.example.ts.net:9443",
		" http://box:7800 ":                "http://box:7800",
		"https://a/b":                      "",
		"https://u@a":                      "",
		"ftp://a":                          "",
		"https://":                         "",
		"https://a b":                      "",
	} {
		v := raw
		got, ok := PreviewCfg{PublicBaseURL: &v}.Base()
		if (want == "") == ok || got != want {
			t.Errorf("%q → %q %v", raw, got, ok)
		}
	}
}

type stalledScan struct {
	Env
	entered, release chan struct{}
}

func (e stalledScan) ScanServers(context.Context, []string) ([]ViteProc, bool) {
	close(e.entered)
	<-e.release
	return nil, false
}

func TestStalledRemoteScanDoesNotBlockLocalCleanup(t *testing.T) {
	r := newRig(t)
	remote := r.remoteBot(true)
	local := r.runningBot("local")
	r.settings.lan.Store(true)
	body := r.start(local, StartReq{})
	r.fake.paneListensOn(body["pane_id"].(string), "192.0.2.33", uint16(body["port"].(float64)))
	r.get(local)
	e := stalledScan{r.fake, make(chan struct{}), make(chan struct{})}
	r.svc.d.Envs = gatedPreviewEnvs{e}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = r.svc.Start(r.ctx, remote, StartReq{}) }()
	release := sync.OnceFunc(func() { close(e.release) })
	defer func() { release(); <-done }()
	select {
	case <-e.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("scan never started")
	}
	r.settings.lan.Store(false)
	cleaned := make(chan bool, 1)
	go func() {
		r.svc.RestrictLocalPreviews(r.ctx)
		r.fake.unlisten(uint16(body["port"].(float64)))
		cleaned <- r.svc.StopForBot(r.ctx, local)
	}()
	select {
	case ok := <-cleaned:
		if !ok || len(r.fake.closedPanes()) != 1 {
			t.Fatal("local cleanup failed", ok, r.fake.closedPanes(), r.row(local))
		}
	case <-time.After(time.Second):
		t.Error("remote scan blocked local cleanup")
		release()
		<-cleaned
	}
}
