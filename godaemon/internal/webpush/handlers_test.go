package webpush

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type testSub struct {
	sub  Subscription
	uaSK *ecdh.PrivateKey
	auth []byte
}

func freshTestSub(t *testing.T, endpoint string) testSub {
	t.Helper()
	sk, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, auth); err != nil {
		t.Fatal(err)
	}
	return testSub{
		sub: Subscription{
			Endpoint:  endpoint,
			P256dh:    b64URL.EncodeToString(sk.PublicKey().Bytes()),
			Auth:      b64URL.EncodeToString(auth),
			CreatedAt: "t",
		},
		uaSK: sk,
		auth: auth,
	}
}

func newTestService(t *testing.T, opts ...func(*Deps)) (*Service, *portstest.FakePushHTTPClient, *portstest.FakeClock, string) {
	t.Helper()
	dir := t.TempDir()
	httpClient := portstest.NewFakePushHTTPClient(nil)
	clock := portstest.NewFakeClock(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC).UnixMilli())
	zero := time.Duration(0)
	d := Deps{
		DataDir:   dir,
		FS:        localfs.New(),
		HTTP:      httpClient,
		Clock:     clock,
		ReadDelay: &zero,
	}
	for _, fn := range opts {
		fn(&d)
	}
	s, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	return s, httpClient, clock, dir
}

func decryptPushReq(t *testing.T, ts testSub, req ports.PushHTTPRequest) map[string]any {
	t.Helper()
	pt, err := Decrypt(ts.uaSK, ts.auth, req.Body)
	if err != nil {
		t.Fatalf("decrypt push body: %v", err)
	}
	v, err := serdejson.DecodeAny(string(pt))
	if err != nil {
		t.Fatalf("decode decrypted JSON: %v", err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("decrypted payload not object: %T", v)
	}
	return m
}

func TestSubscriptionCRUDDedupAndPermissions(t *testing.T) {
	ctx := context.Background()
	s, _, _, dir := newTestService(t)
	user := auth.Principal{Kind: auth.User}
	bot := auth.Principal{Kind: auth.Bot, BotID: "b1"}
	ts := freshTestSub(t, "https://push.example/a")
	input := SubInput{
		Endpoint: ts.sub.Endpoint,
		Keys:     SubKeys{P256dh: ts.sub.P256dh, Auth: ts.sub.Auth},
	}

	r, err := s.Subscribe(ctx, user, input)
	if err != nil || r["created"] != true || r["count"] != 1 {
		t.Fatalf("first subscribe: r=%+v err=%v", r, err)
	}
	r, err = s.Subscribe(ctx, user, input)
	if err != nil || r["created"] != false || r["count"] != 1 {
		t.Fatalf("dedup subscribe: r=%+v err=%v", r, err)
	}
	listed, err := s.ListSubscriptions(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	rawList, _ := serdejson.MarshalString(listed)
	if strings.Contains(rawList, "p256dh") || strings.Contains(rawList, "auth") {
		t.Fatalf("list must not leak keys: %s", rawList)
	}
	st, err := os.Stat(subsPath(dir))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("subs file mode=%o err=%v", st.Mode().Perm(), err)
	}

	badEP := input
	badEP.Endpoint = "http://insecure/x"
	var lcErr *ports.LcError
	if _, err := s.Subscribe(ctx, user, badEP); !errors.As(err, &lcErr) || lcErr.Kind != ports.LcBadValue {
		t.Fatalf("http endpoint must be rejected, got %v", err)
	}
	badKey := input
	badKey.Keys.P256dh = "AAAA"
	if _, err := s.Subscribe(ctx, user, badKey); !errors.As(err, &lcErr) || lcErr.Kind != ports.LcBadValue {
		t.Fatalf("bad p256dh must be rejected, got %v", err)
	}
	badAuth := input
	badAuth.Keys.Auth = "AAAA"
	if _, err := s.Subscribe(ctx, user, badAuth); !errors.As(err, &lcErr) || lcErr.Kind != ports.LcBadValue {
		t.Fatalf("bad auth must be rejected, got %v", err)
	}

	unsub, err := s.Unsubscribe(ctx, user, ts.sub.Endpoint)
	if err != nil || unsub["removed"] != 1 {
		t.Fatalf("unsubscribe: %+v err=%v", unsub, err)
	}
	listed, _ = s.ListSubscriptions(ctx, user)
	if len(listed["subscriptions"].([]map[string]any)) != 0 {
		t.Fatalf("expected 0 subscriptions, got %+v", listed)
	}

	for name, fn := range map[string]func() error{
		"vapid":       func() error { _, err := s.GetVAPIDKey(ctx, bot); return err },
		"list":        func() error { _, err := s.ListSubscriptions(ctx, bot); return err },
		"subscribe":   func() error { _, err := s.Subscribe(ctx, bot, input); return err },
		"unsubscribe": func() error { _, err := s.Unsubscribe(ctx, bot, "x"); return err },
		"test_push":   func() error { _, err := s.TestPush(ctx, bot); return err },
	} {
		err := fn()
		if !errors.As(err, &lcErr) || lcErr.Kind != ports.LcForbidden {
			t.Fatalf("%s: expected LcForbidden for bot, got %v", name, err)
		}
	}

	vk, err := s.GetVAPIDKey(ctx, user)
	if err != nil || len(vk["public_key"].(string)) < 86 {
		t.Fatalf("GetVAPIDKey: %+v err=%v", vk, err)
	}
	st, err = os.Stat(vapidPath(dir))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("vapid.json mode=%o err=%v", st.Mode().Perm(), err)
	}
}

func TestGoneSubscriptionsArePrunedAndFailuresKept(t *testing.T) {
	ctx := context.Background()
	s, httpClient, _, dir := newTestService(t)
	subs := []Subscription{
		freshTestSub(t, "https://push.example/ok").sub,
		freshTestSub(t, "https://push.example/gone").sub,
		freshTestSub(t, "https://push.example/flaky").sub,
	}
	if err := saveSubs(ctx, localfs.New(), dir, subs); err != nil {
		t.Fatal(err)
	}
	var seen atomic.Int32
	httpClient.SetHandler(func(_ context.Context, req ports.PushHTTPRequest) (ports.PushHTTPResponse, error) {
		seen.Add(1)
		switch {
		case strings.HasSuffix(req.Endpoint, "/gone"):
			return ports.PushHTTPResponse{StatusCode: 410, Status: "410 Gone"}, nil
		case strings.HasSuffix(req.Endpoint, "/flaky"):
			return ports.PushHTTPResponse{StatusCode: 503, Status: "503 Service Unavailable"}, nil
		default:
			return ports.PushHTTPResponse{StatusCode: 201, Status: "201 Created"}, nil
		}
	})

	sent, removed, failed := s.Broadcast(ctx, "", map[string]any{"title": "t"})
	if sent != 1 || removed != 1 || failed != 1 || seen.Load() != 3 {
		t.Fatalf("got (%d,%d,%d) seen=%d", sent, removed, failed, seen.Load())
	}
	left := loadSubs(ctx, localfs.New(), dir)
	eps := make([]string, len(left))
	for i, sub := range left {
		eps[i] = sub.Endpoint
	}
	if !slices.Equal(eps, []string{"https://push.example/ok", "https://push.example/flaky"}) {
		t.Fatalf("left=%v", eps)
	}
}

func TestSettingsRoundtripUserOnlyAndPermissions(t *testing.T) {
	ctx := context.Background()
	s, _, _, dir := newTestService(t)
	user := auth.Principal{Kind: auth.User}
	bot := auth.Principal{Kind: auth.Bot, BotID: "b1"}

	got, err := s.GetSettings(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range settingKeys {
		if got[k] != true {
			t.Fatalf("default setting %s=%v, want true", k, got[k])
		}
	}

	f := false
	tr := true
	updated, err := s.PutSettings(ctx, user, SettingsInput{
		MainBots:                  &f,
		Auth:                      &f,
		JevFilter:                 &f,
		SuppressWhenDesktopActive: &f,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated["main_bots"] != false || updated["auth"] != false || updated["jev_filter"] != false || updated["suppress_when_desktop_active"] != false || updated["quota"] != true {
		t.Fatalf("updated=%+v", updated)
	}
	st, err := os.Stat(settingsPath(dir))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("settings file mode=%o err=%v", st.Mode().Perm(), err)
	}
	if s.SettingEnabled(ctx, "auth") || s.SettingEnabled(ctx, "jev_filter") || !s.SettingEnabled(ctx, "quota") {
		t.Fatal("SettingEnabled mismatch after PutSettings")
	}

	var lcErr *ports.LcError
	if _, err := s.GetSettings(ctx, bot); !errors.As(err, &lcErr) || lcErr.Kind != ports.LcForbidden {
		t.Fatalf("bot GetSettings: %v", err)
	}
	if _, err := s.PutSettings(ctx, bot, SettingsInput{Auth: &tr}); !errors.As(err, &lcErr) || lcErr.Kind != ports.LcForbidden {
		t.Fatalf("bot PutSettings: %v", err)
	}
	if _, err := s.PostPresence(ctx, bot, PresenceInput{ClientID: "c", Visible: true}); !errors.As(err, &lcErr) || lcErr.Kind != ports.LcForbidden {
		t.Fatalf("bot PostPresence: %v", err)
	}
	if _, err := s.PostPresence(ctx, user, PresenceInput{ClientID: ""}); !errors.As(err, &lcErr) || lcErr.Kind != ports.LcBadValue {
		t.Fatalf("empty client_id: %v", err)
	}

	var zero auth.Principal
	for name, call := range map[string]func() (map[string]any, error){
		"GetVAPIDKey":       func() (map[string]any, error) { return s.GetVAPIDKey(ctx, zero) },
		"ListSubscriptions": func() (map[string]any, error) { return s.ListSubscriptions(ctx, zero) },
		"Subscribe":         func() (map[string]any, error) { return s.Subscribe(ctx, zero, SubInput{}) },
		"Unsubscribe":       func() (map[string]any, error) { return s.Unsubscribe(ctx, zero, "https://push.example/x") },
		"TestPush":          func() (map[string]any, error) { return s.TestPush(ctx, zero) },
		"GetSettings":       func() (map[string]any, error) { return s.GetSettings(ctx, zero) },
		"PutSettings":       func() (map[string]any, error) { return s.PutSettings(ctx, zero, SettingsInput{}) },
		"PostPresence":      func() (map[string]any, error) { return s.PostPresence(ctx, zero, PresenceInput{ClientID: "c"}) },
	} {
		var zeroErr *ports.LcError
		if _, err := call(); !errors.As(err, &zeroErr) || zeroErr.Kind != ports.LcForbidden || zeroErr.HTTPStatus() != http.StatusForbidden {
			t.Fatalf("zero Principal %s: err=%v", name, err)
		}
	}
}

func TestClosePushesSkipAppleEndpoints(t *testing.T) {
	ctx := context.Background()
	s, httpClient, _, dir := newTestService(t)
	apple := freshTestSub(t, "https://web.push.apple.com/abc")
	fcm := freshTestSub(t, "https://fcm.googleapis.com/x")
	if err := saveSubs(ctx, localfs.New(), dir, []Subscription{apple.sub, fcm.sub}); err != nil {
		t.Fatal(err)
	}

	sent, removed, failed := s.Broadcast(ctx, "", map[string]any{"tag": "bot:b1:done", "close": true})
	if sent != 1 || removed != 0 || failed != 0 {
		t.Fatalf("close broadcast=(%d,%d,%d)", sent, removed, failed)
	}
	reqs := httpClient.Requests()
	if len(reqs) != 1 || reqs[0].Endpoint != fcm.sub.Endpoint {
		t.Fatalf("expected only FCM on close, got %+v", reqs)
	}

	httpClient.Reset()
	sent, removed, failed = s.Broadcast(ctx, "", map[string]any{"title": "t", "body": "b", "tag": "bot:b1:done"})
	if sent != 2 || removed != 0 || failed != 0 || len(httpClient.Requests()) != 2 {
		t.Fatalf("normal broadcast=(%d,%d,%d) reqs=%d", sent, removed, failed, len(httpClient.Requests()))
	}
}

func TestBroadcastSuppressesNonCloseWhilePhoneInForeground(t *testing.T) {
	ctx := context.Background()
	s, httpClient, clock, dir := newTestService(t)
	sub := freshTestSub(t, "https://push.example/fg")
	if err := saveSubs(ctx, localfs.New(), dir, []Subscription{sub.sub}); err != nil {
		t.Fatal(err)
	}

	s.RecordPresence("m-fg", Presence{Visible: true, IdleSecs: 120, Mobile: true, Received: clock.MonoNow()})
	if sent, rem, fail := s.Broadcast(ctx, "", map[string]any{"title": "排程完成", "body": "ok", "tag": "sched:1"}); sent != 0 || rem != 0 || fail != 0 {
		t.Fatalf("phone fg must suppress non-close, got (%d,%d,%d)", sent, rem, fail)
	}
	if len(httpClient.Requests()) != 0 {
		t.Fatal("expected 0 requests while phone in foreground")
	}

	if sent, _, _ := s.Broadcast(ctx, "", map[string]any{"tag": "bot:b1:done", "close": true}); sent != 1 {
		t.Fatalf("close push must bypass phone fg, sent=%d", sent)
	}
	testRes, err := s.TestPush(ctx, auth.Principal{Kind: auth.User})
	if err != nil || testRes["sent"] != 1 {
		t.Fatalf("TestPush must bypass phone fg, res=%+v err=%v", testRes, err)
	}

	s.ClearPresence()
	if sent, _, _ := s.Broadcast(ctx, "", map[string]any{"title": "排程完成", "body": "ok", "tag": "sched:2"}); sent != 1 {
		t.Fatalf("after ClearPresence expected sent=1, got %d", sent)
	}
}

func TestHTTPSenderEndToEndHeadersAndStatusMapping(t *testing.T) {
	ctx := context.Background()
	var gotAuth, gotEnc, gotCT, gotTTL, gotUrgency string
	var gotBody []byte
	var status atomic.Int32
	status.Store(http.StatusCreated)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotEnc = r.Header.Get("Content-Encoding")
		gotCT = r.Header.Get("Content-Type")
		gotTTL = r.Header.Get("TTL")
		gotUrgency = r.Header.Get("Urgency")
		gotBody, _ = io.ReadAll(r.Body)
		code := int(status.Load())
		w.WriteHeader(code)
		if code == http.StatusForbidden {
			_, _ = w.Write([]byte(`{"reason":"BadJwtToken"}`))
		}
	}))
	defer srv.Close()

	sender := NewHTTPSender(srv.Client())
	if sender.PortMode() != ports.ModeLive {
		t.Fatalf("PortMode=%q", sender.PortMode())
	}
	s, _, _, dir := newTestService(t, func(d *Deps) { d.HTTP = sender })
	ts := freshTestSub(t, srv.URL+"/push/1")
	if err := saveSubs(ctx, localfs.New(), dir, []Subscription{ts.sub}); err != nil {
		t.Fatal(err)
	}

	res := s.BroadcastDetail(ctx, "https://agm.example.ts.net", map[string]any{"title": "hi"})
	if res.Sent != 1 || res.Failed != 0 || res.Removed != 0 {
		t.Fatalf("res=%+v", res)
	}
	if gotEnc != "aes128gcm" || gotCT != "application/octet-stream" || gotTTL != "86400" || gotUrgency != "high" {
		t.Fatalf("headers enc=%q ct=%q ttl=%q urgency=%q", gotEnc, gotCT, gotTTL, gotUrgency)
	}
	claims, _, err := VerifyVAPIDHeader(gotAuth)
	if err != nil || claims["sub"] != "https://agm.example.ts.net" {
		t.Fatalf("VAPID verify err=%v claims=%+v", err, claims)
	}
	pt, err := Decrypt(ts.uaSK, ts.auth, gotBody)
	if err != nil || string(pt) != `{"title":"hi"}` {
		t.Fatalf("decrypted=%q err=%v", string(pt), err)
	}

	status.Store(http.StatusForbidden)
	res = s.BroadcastDetail(ctx, "", map[string]any{"title": "hi"})
	if res.Failed != 1 || len(res.Reasons) != 1 || !strings.Contains(res.Reasons[0], "BadJwtToken") {
		t.Fatalf("403 res=%+v", res)
	}

	srv.Close()
	res = s.BroadcastDetail(ctx, "", map[string]any{"title": "hi"})
	if res.Failed != 1 || len(res.Reasons) != 1 || res.Reasons[0] == "" {
		t.Fatalf("closed server res=%+v", res)
	}
	if strings.Contains(res.Reasons[0], "/push/1") || strings.Contains(res.Reasons[0], srv.URL) {
		t.Fatalf("transport error must not leak endpoint URL: %q", res.Reasons[0])
	}
	_ = filepath.Clean(dir)
}

func TestConcurrentBroadcastSubscribeAndPresenceNoRace(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := newTestService(t)
	user := auth.Principal{Kind: auth.User}
	ts := freshTestSub(t, "https://push.example/conc")
	input := SubInput{Endpoint: ts.sub.Endpoint, Keys: SubKeys{P256dh: ts.sub.P256dh, Auth: ts.sub.Auth}}
	if _, err := s.Subscribe(ctx, user, input); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			botID := "b1"
			for range 15 {
				switch idx % 3 {
				case 0:
					s.Broadcast(ctx, "", map[string]any{"title": "t"})
				case 1:
					_, _ = s.PostPresence(ctx, user, PresenceInput{ClientID: "c1", BotID: &botID, Visible: true, IdleSecs: 1})
					s.OnBotRead(ctx, botID)
				case 2:
					_, _ = s.Subscribe(ctx, user, input)
					_, _ = s.GetSettings(ctx, user)
				}
			}
		}(i)
	}
	wg.Wait()
}
