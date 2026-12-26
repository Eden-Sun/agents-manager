package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

type fakeLiveConn struct {
	mu       sync.Mutex
	writes   []string
	reads    []string
	idx      int
	lastRead func()
}

func (f *fakeLiveConn) WriteText(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, text)
	return nil
}

func (f *fakeLiveConn) ReadText(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.idx >= len(f.reads) {
		return "", io.EOF
	}
	text := f.reads[f.idx]
	f.idx++
	if f.idx == len(f.reads) && f.lastRead != nil {
		f.lastRead()
	}
	return text, nil
}

func (f *fakeLiveConn) Close() error { return nil }

func (f *fakeLiveConn) written() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...)
}

type liveSpend struct {
	mu   sync.Mutex
	rows []liveSpendRow
}

type liveSpendRow struct {
	useCase string
	model   string
	in, out int64
}

func (s *liveSpend) Record(_ context.Context, useCase, model string, usage *claudeapi.Usage) {
	row := liveSpendRow{useCase: useCase, model: model}
	if usage != nil {
		if usage.InputTokens != nil {
			row.in = *usage.InputTokens
		}
		if usage.OutputTokens != nil {
			row.out = *usage.OutputTokens
		}
	}
	s.mu.Lock()
	s.rows = append(s.rows, row)
	s.mu.Unlock()
}

func (s *liveSpend) RecordProvider(context.Context, string, string, string, *claudeapi.Usage) {}
func (s *liveSpend) RecordUncertain(context.Context, string, string, string)                  {}

func liveChunks(parts ...[]byte) chan []byte {
	ch := make(chan []byte, len(parts))
	for _, p := range parts {
		ch <- p
	}
	close(ch)
	return ch
}

func liveService(conn LiveConn, spend *liveSpend) *Service {
	return &Service{
		LiveEndpoint: func(context.Context) (string, string, error) { return "wss://fake-live", "k-live", nil },
		LiveDial: func(_ context.Context, url, key string) (LiveConn, error) {
			if url != "wss://fake-live" || key != "k-live" {
				return nil, errors.New("bad url")
			}
			return conn, nil
		},
		Spend: spend,
	}
}

func TestStreamLiveCollectsTranscriptAndRecordsSpend(t *testing.T) {
	conn := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"modelTurn":{"parts":[{"text":"幫我看 "}]}}}`,
		`{"serverContent":{"modelTurn":{"parts":[{"text":"內部推理","thought":true},{"text":"herdr 的 pane"}]},"turnComplete":true},"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":7,"thoughtsTokenCount":3}}`,
	}}
	spend := &liveSpend{}
	svc := liveService(conn, spend)
	text, err := svc.StreamLive(context.Background(), "audio/webm", []string{"herdr"}, liveChunks([]byte("chunk-one"), []byte("chunk-two")))
	if err != nil {
		t.Fatalf("StreamLive: %v", err)
	}
	if text != "幫我看 herdr 的 pane" {
		t.Fatalf("text = %q", text)
	}
	writes := conn.written()
	if len(writes) != 4 {
		t.Fatalf("writes = %v", writes)
	}
	if !strings.Contains(writes[0], `"model":"models/gemini-transcribe-live-1"`) || !strings.Contains(writes[0], `"inputAudioTranscription":{}`) || !strings.Contains(writes[0], Prompt) || !strings.Contains(writes[0], "herdr") {
		t.Fatalf("setup = %s", writes[0])
	}
	wantFirst := base64.StdEncoding.EncodeToString([]byte("chunk-one"))
	if !strings.Contains(writes[1], `"mimeType":"audio/webm"`) || !strings.Contains(writes[1], wantFirst) {
		t.Fatalf("audio write = %s", writes[1])
	}
	if writes[3] != liveAudioStreamEndMessage {
		t.Fatalf("last write = %s", writes[3])
	}
	if len(spend.rows) != 1 || spend.rows[0] != (liveSpendRow{useCase: "voice_input", model: GeminiLiveVoiceModel, in: 100, out: 10}) {
		t.Fatalf("spend = %+v", spend.rows)
	}
}

func TestStreamLiveFallsBackToOutputTranscription(t *testing.T) {
	conn := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"outputTranscription":{"text":"原生音訊轉錄"},"turnComplete":true}}`,
	}}
	svc := liveService(conn, &liveSpend{})
	text, err := svc.StreamLive(context.Background(), "", nil, liveChunks([]byte("x")))
	if err != nil || text != "原生音訊轉錄" {
		t.Fatalf("text=%q err=%v", text, err)
	}
	if !strings.Contains(conn.written()[1], `"mimeType":"audio/webm"`) {
		t.Fatalf("default mime missing: %v", conn.written())
	}
}

func TestStreamLiveUnavailableCases(t *testing.T) {
	cases := []struct {
		name string
		svc  *Service
	}{
		{"no endpoint", &Service{}},
		{"dial error", liveService(nil, &liveSpend{})},
	}
	cases[1].svc.LiveDial = func(context.Context, string, string) (LiveConn, error) { return nil, errors.New("dial refused") }
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.svc.StreamLive(context.Background(), "audio/webm", nil, liveChunks([]byte("x")))
			if !errors.Is(err, ErrLiveUnavailable) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	conn := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"error":{"code":400,"message":"bad mime"}}`,
	}}
	if _, err := liveService(conn, &liveSpend{}).StreamLive(context.Background(), "audio/webm", nil, liveChunks([]byte("x"))); !errors.Is(err, ErrLiveUnavailable) {
		t.Fatalf("server error err = %v", err)
	}
	empty := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"turnComplete":true}}`,
	}}
	if _, err := liveService(empty, &liveSpend{}).StreamLive(context.Background(), "audio/webm", nil, liveChunks([]byte("x"))); !errors.Is(err, ErrLiveUnavailable) {
		t.Fatalf("empty err = %v", err)
	}
}

type blockingLiveConn struct {
	inner *fakeLiveConn
}

func (b *blockingLiveConn) WriteText(ctx context.Context, text string) error {
	return b.inner.WriteText(ctx, text)
}

func (b *blockingLiveConn) ReadText(ctx context.Context) (string, error) {
	b.inner.mu.Lock()
	if b.inner.idx < len(b.inner.reads) {
		text := b.inner.reads[b.inner.idx]
		b.inner.idx++
		b.inner.mu.Unlock()
		return text, nil
	}
	b.inner.mu.Unlock()
	<-ctx.Done()
	return "", ctx.Err()
}

func (b *blockingLiveConn) Close() error { return nil }

func audioDataOf(t *testing.T, write string) ([]byte, string) {
	t.Helper()
	var frame struct {
		RealtimeInput struct {
			Audio struct {
				MimeType string `json:"mimeType"`
				Data     string `json:"data"`
			} `json:"audio"`
		} `json:"realtimeInput"`
	}
	if err := json.Unmarshal([]byte(write), &frame); err != nil {
		t.Fatalf("audio frame %q: %v", write, err)
	}
	raw, err := base64.StdEncoding.DecodeString(frame.RealtimeInput.Audio.Data)
	if err != nil {
		t.Fatalf("audio data: %v", err)
	}
	return raw, frame.RealtimeInput.Audio.MimeType
}

func TestStreamLivePcmSendsRealtimeAudioAndTrailingSilence(t *testing.T) {
	conn := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"inputTranscription":{"text":"你好世界"},"turnComplete":true}}`,
	}}
	svc := liveService(conn, &liveSpend{})
	text, err := svc.StreamLive(context.Background(), "audio/pcm;rate=16000", nil, liveChunks([]byte("pcm-one")))
	if err != nil {
		t.Fatalf("StreamLive: %v", err)
	}
	if text != "你好世界" {
		t.Fatalf("text = %q", text)
	}
	writes := conn.written()
	if len(writes) != 5 {
		t.Fatalf("writes = %v", writes)
	}
	if !strings.Contains(writes[0], `"inputAudioTranscription":{}`) {
		t.Fatalf("setup missing inputAudioTranscription: %s", writes[0])
	}
	raw, mime := audioDataOf(t, writes[1])
	if string(raw) != "pcm-one" || mime != "audio/pcm;rate=16000" {
		t.Fatalf("first audio = %q mime=%q", raw, mime)
	}
	totalSilence := 0
	for _, w := range writes[2:4] {
		raw, mime = audioDataOf(t, w)
		if mime != "audio/pcm;rate=16000" {
			t.Fatalf("silence mime = %q", mime)
		}
		for _, b := range raw {
			if b != 0 {
				t.Fatalf("silence must be zero bytes")
			}
		}
		totalSilence += len(raw)
	}
	if totalSilence != 19200 {
		t.Fatalf("silence bytes = %d, want 19200", totalSilence)
	}
	if writes[4] != liveAudioStreamEndMessage {
		t.Fatalf("last write = %s", writes[4])
	}
}

func TestStreamLiveAppendsInputTranscriptionSegments(t *testing.T) {
	conn := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"interimInputTranscription":{"text":"第"}}}`,
		`{"serverContent":{"inputTranscription":{"text":"第一段。"}}}`,
		`{"serverContent":{"interimInputTranscription":{"text":"第一段。第二"}}}`,
		`{"serverContent":{"inputTranscription":{"text":"第二段。"},"turnComplete":true}}`,
	}}
	chunks := make(chan []byte, 1)
	chunks <- []byte("x")
	conn.lastRead = func() { close(chunks) }
	svc := liveService(conn, &liveSpend{})
	text, err := svc.StreamLive(context.Background(), "audio/pcm;rate=16000", nil, chunks)
	if err != nil || text != "第一段。第二段。" {
		t.Fatalf("text=%q err=%v", text, err)
	}
}

func TestStreamLiveReturnsInterimWhenStreamCloses(t *testing.T) {
	conn := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"interimInputTranscription":{"text":"只有中間結果"}}}`,
	}}
	svc := liveService(conn, &liveSpend{})
	text, err := svc.StreamLive(context.Background(), "audio/pcm;rate=16000", nil, liveChunks([]byte("x")))
	if err != nil || text != "只有中間結果" {
		t.Fatalf("text=%q err=%v", text, err)
	}
}

func TestStreamLiveDrainsAfterAudioStreamEndWithoutTurnComplete(t *testing.T) {
	inner := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"interimInputTranscription":{"text":"收尾草稿"}}}`,
	}}
	conn := &blockingLiveConn{inner: inner}
	svc := liveService(conn, &liveSpend{})
	text, err := svc.StreamLive(context.Background(), "audio/pcm;rate=16000", nil, liveChunks([]byte("x")))
	if err != nil || text != "收尾草稿" {
		t.Fatalf("text=%q err=%v", text, err)
	}
	if got := inner.written(); len(got) == 0 || got[len(got)-1] != liveAudioStreamEndMessage {
		t.Fatalf("audioStreamEnd must be sent before drain, writes = %v", got)
	}
}

func TestStreamLiveReturnsFinalInputTranscriptionAfterStreamEnd(t *testing.T) {
	inner := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"inputTranscription":{"text":"最終定稿"}}}`,
	}}
	conn := &blockingLiveConn{inner: inner}
	svc := liveService(conn, &liveSpend{})
	text, err := svc.StreamLive(context.Background(), "audio/pcm;rate=16000", nil, liveChunks([]byte("x")))
	if err != nil || text != "最終定稿" {
		t.Fatalf("text=%q err=%v", text, err)
	}
}

type panickingLiveConn struct{ fakeLiveConn }

func (p *panickingLiveConn) ReadText(context.Context) (string, error) { panic("read boom") }

func TestStreamLiveReaderPanicEndsTheStreamInsteadOfCrashing(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		_, err := liveService(&panickingLiveConn{}, &liveSpend{}).StreamLive(context.Background(), "audio/webm", nil, liveChunks([]byte("x")))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrLiveUnavailable) {
			t.Fatalf("err = %v, want ErrLiveUnavailable", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StreamLive still waiting after its reader panicked")
	}
}

func TestLiveKeyHeaderAndSafeFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.Header.Get("X-Goog-Api-Key") != "private" {
			t.Error("wrong live credentials")
		}
		http.Error(w, "?key=private", http.StatusUnauthorized)
	}))
	defer srv.Close()
	svc := &Service{LiveEndpoint: func(context.Context) (string, string, error) {
		return "ws" + strings.TrimPrefix(srv.URL, "http"), "private", nil
	}}
	_, err := svc.StreamLive(context.Background(), "", nil, liveChunks())
	if !errors.Is(err, ErrLiveUnavailable) || err.Error() != "voice live unavailable: dial: http 401" {
		t.Fatal(err)
	}
}

func TestLiveFailureCausesAreSafe(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{context.DeadlineExceeded, "dial: timeout"},
		{context.Canceled, "dial: canceled"},
		{errors.New("private"), "dial: network"},
		{ErrKey, "endpoint: key"},
	} {
		svc := liveService(nil, &liveSpend{})
		failure := errors.Join(errors.New("wss://private/?key=private"), tc.cause)
		if tc.cause == ErrKey {
			svc.LiveEndpoint = func(context.Context) (string, string, error) { return "", "", failure }
		} else {
			svc.LiveDial = func(context.Context, string, string) (LiveConn, error) { return nil, failure }
		}
		_, err := svc.StreamLive(context.Background(), "", nil, liveChunks())
		if !errors.Is(err, ErrLiveUnavailable) || err.Error() != "voice live unavailable: "+tc.want {
			t.Errorf("%s: %v", tc.want, err)
		}
	}
}
