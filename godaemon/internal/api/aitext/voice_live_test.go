package aitext

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/voice"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

const voiceLiveTestID = "00112233-4455-4677-8899-aabbccddeeff"

type fakeLiveConn struct {
	mu    sync.Mutex
	reads []string
	idx   int
}

func (f *fakeLiveConn) WriteText(context.Context, string) error { return nil }

func (f *fakeLiveConn) ReadText(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.idx >= len(f.reads) {
		return "", io.EOF
	}
	text := f.reads[f.idx]
	f.idx++
	return text, nil
}

func (f *fakeLiveConn) Close() error { return nil }

type voiceLiveStore struct{}

func (voiceLiveStore) Insert(context.Context, string, voice.Fingerprint) (bool, error) {
	return true, nil
}
func (voiceLiveStore) Complete(context.Context, string, voice.Fingerprint) (int64, error) {
	return 1, nil
}
func (voiceLiveStore) Lookup(context.Context, string) ([]byte, bool, bool, error) {
	return nil, false, false, nil
}
func (voiceLiveStore) Subject(context.Context, string) (string, string, bool, error) {
	return "fixture", "project", true, nil
}

type voiceLivePort struct{}

func (voiceLivePort) PortMode() ports.Mode { return ports.ModeLive }
func (voiceLivePort) RoundTrip(*http.Request) (*http.Response, error) {
	body := `{"candidates":[{"content":{"parts":[{"text":"批次轉錄結果"}]},"finishReason":"STOP"}]}`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func voiceLiveTestServer(t *testing.T, conn voice.LiveConn, dialErr error) *httptest.Server {
	t.Helper()
	unhandled := depstest.Live(t, deps.Deps{UIToken: auth.Fixed("test-token"), WSTickets: wsticket.New()})
	t.Cleanup(func() {
		if seen := unhandled.Seen(); len(seen) != 0 {
			t.Errorf("voice live requests that reached no Go handler: %v", seen)
		}
	})
	svc := &voice.Service{
		Runtime:  voice.NewRuntime(),
		Store:    voiceLiveStore{},
		HTTP:     voiceLivePort{},
		Validate: func([]byte) (voice.AudioFormat, error) { return voice.FormatOgg, nil },
		Settings: func(context.Context) voice.Settings {
			return voice.Settings{Enabled: true, Provider: voice.ProviderGemini}
		},
		GeminiEndpoint: func(context.Context) (string, string, error) {
			return "https://generativelanguage.googleapis.com/v1beta/models/gemini-4-hydrogen:generateContent", "k", nil
		},
		LiveEndpoint: func(context.Context) (string, string, error) { return "wss://fake-live", "k", nil },
		LiveDial: func(context.Context, string, string) (voice.LiveConn, error) {
			if dialErr != nil {
				return nil, dialErr
			}
			return conn, nil
		},
		Spawn: func(_ context.Context, run func(context.Context)) { go run(context.Background()) },
	}
	if err := Configure(Runtime{Translate: &msgtranslate.Service{}, Voice: svc}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/bots/{id}/voice/live", voiceLive)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func mintVoiceLiveTicket(t *testing.T, botID string) string {
	t.Helper()
	id, err := deps.Current().WSTickets.Mint(wsticket.Binding{Purpose: wsticket.PurposeVoice, BotID: botID}, "user", "", "test-token")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func dialVoiceLive(t *testing.T, srv *httptest.Server, query string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/bots/fake/voice/live?" + query
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func runVoiceLiveSession(t *testing.T, conn *websocket.Conn) string {
	t.Helper()
	ctx := context.Background()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"start","mime":"audio/ogg"}`)); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("OggS-fake-audio")); err != nil {
		t.Fatalf("chunk: %v", err)
	}
	end := `{"type":"end","request_id":"` + voiceLiveTestID + `","duration_ms":1200}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(end)); err != nil {
		t.Fatalf("end: %v", err)
	}
	readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, data, err := conn.Read(readCtx)
	if err != nil {
		t.Fatalf("final read: %v", err)
	}
	return string(data)
}

func TestVoiceLiveStreamsTranscript(t *testing.T) {
	conn := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"modelTurn":{"parts":[{"text":"即時轉錄結果"}]},"turnComplete":true}}`,
	}}
	srv := voiceLiveTestServer(t, conn, nil)
	client := dialVoiceLive(t, srv, "ticket="+mintVoiceLiveTicket(t, "fake"))
	final := runVoiceLiveSession(t, client)
	if !strings.Contains(final, "即時轉錄結果") || !strings.Contains(final, `"model":"gemini-transcribe-live-1"`) {
		t.Fatalf("final = %s", final)
	}
}

func TestVoiceLiveFallsBackToBatchOnLiveFailure(t *testing.T) {
	srv := voiceLiveTestServer(t, nil, errors.New("?key=private"))
	client := dialVoiceLive(t, srv, "ticket="+mintVoiceLiveTicket(t, "fake"))
	final := runVoiceLiveSession(t, client)
	if strings.Contains(final, "private") || !strings.Contains(final, "批次轉錄結果") || !strings.Contains(final, `"live_error":"voice live unavailable: dial: network"`) {
		t.Fatalf("final = %s", final)
	}
}

func TestVoiceLivePcmChunksSkipServerBatchFallback(t *testing.T) {
	srv := voiceLiveTestServer(t, nil, errors.New("?key=private"))
	client := dialVoiceLive(t, srv, "ticket="+mintVoiceLiveTicket(t, "fake"))
	ctx := context.Background()
	if err := client.Write(ctx, websocket.MessageText, []byte(`{"type":"start","mime":"audio/pcm;rate=16000"}`)); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := client.Write(ctx, websocket.MessageBinary, []byte("pcm-bytes")); err != nil {
		t.Fatalf("chunk: %v", err)
	}
	end := `{"type":"end","request_id":"` + voiceLiveTestID + `","duration_ms":1200}`
	if err := client.Write(ctx, websocket.MessageText, []byte(end)); err != nil {
		t.Fatalf("end: %v", err)
	}
	readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, data, err := client.Read(readCtx)
	if err != nil {
		t.Fatalf("final read: %v", err)
	}
	if strings.Contains(string(data), "批次轉錄結果") {
		t.Fatalf("pcm session must not run server batch fallback, final = %s", data)
	}
	if strings.Contains(string(data), "private") || !strings.Contains(string(data), `"error":"live_failed"`) || !strings.Contains(string(data), `"reason":"voice live unavailable: dial: network"`) {
		t.Fatalf("final = %s, want live_failed frame with reason", data)
	}
}

func TestVoiceLiveRejectsBadToken(t *testing.T) {
	srv := voiceLiveTestServer(t, &fakeLiveConn{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/bots/fake/voice/live?token=wrong"
	_, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{})
	if err == nil {
		t.Fatal("dial with bad token succeeded")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp = %v", resp)
	}
}

func TestVoiceLiveRefusesQueryTokenSameAsMissingLogin(t *testing.T) {
	srv := voiceLiveTestServer(t, &fakeLiveConn{}, nil)
	check := func(query string) (int, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/bots/fake/voice/live" + query
		_, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{})
		if err == nil || resp == nil {
			t.Fatalf("query %q unexpectedly succeeded: err=%v resp=%v", query, err, resp)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(body)
	}
	missCode, missBody := check("")
	tokCode, tokBody := check("?token=test-token")
	if tokCode != http.StatusUnauthorized || tokCode != missCode || tokBody != missBody {
		t.Fatalf("?token= got (%d, %q), missing login got (%d, %q)", tokCode, tokBody, missCode, missBody)
	}
}

func dialVoiceLiveFrom(t *testing.T, srv *httptest.Server, origin string) (int, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/bots/fake/voice/live?ticket=" + mintVoiceLiveTicket(t, "fake")
	conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}}})
	if conn != nil {
		_ = conn.CloseNow()
	}
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	return status, err
}

func TestVoiceLiveAppliesTheSharedOriginRule(t *testing.T) {
	srv := voiceLiveTestServer(t, &fakeLiveConn{}, nil)
	for _, origin := range []string{srv.URL, "http://localhost:5173", "http://127.0.0.1:9"} {
		if status, err := dialVoiceLiveFrom(t, srv, origin); err != nil {
			t.Fatalf("loopback origin %q refused: status=%d err=%v", origin, status, err)
		}
	}
	for _, origin := range []string{"http://evil.example", "http://192.168.1.5:7788", "null", "http://localhost:5173/x", "ftp://localhost"} {
		if status, err := dialVoiceLiveFrom(t, srv, origin); err == nil || status != http.StatusUnauthorized {
			t.Fatalf("origin %q: status=%d err=%v", origin, status, err)
		}
	}
}

func TestVoiceLiveAsksTheConfiguredOriginRule(t *testing.T) {
	srv := voiceLiveTestServer(t, &fakeLiveConn{}, nil)
	rt := *current.Load()
	var askedHost string
	var askedOrigins []string
	allow := false
	rt.OriginOK = func(host string, origins []string) bool {
		askedHost, askedOrigins = host, origins
		return allow
	}
	current.Store(&rt)
	if status, err := dialVoiceLiveFrom(t, srv, srv.URL); err == nil || status != http.StatusUnauthorized {
		t.Fatalf("a refused origin opened the socket: status=%d err=%v", status, err)
	}
	if askedHost != strings.TrimPrefix(srv.URL, "http://") || len(askedOrigins) != 1 || askedOrigins[0] != srv.URL {
		t.Fatalf("asked host=%q origins=%v", askedHost, askedOrigins)
	}
	allow = true
	if status, err := dialVoiceLiveFrom(t, srv, "http://192.168.1.5:7788"); err != nil {
		t.Fatalf("an origin the configured rule allows was refused: status=%d err=%v", status, err)
	}
}
