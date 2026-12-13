package voice

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type m16Store struct {
	mu   sync.Mutex
	rows map[string]Fingerprint
}

func (s *m16Store) Subject(context.Context, string) (string, string, bool, error) {
	return "fixture", "project", true, nil
}
func (s *m16Store) Lookup(_ context.Context, id string) ([]byte, bool, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fp, ok := s.rows[id]
	if !ok {
		return nil, false, false, nil
	}
	return fp[:], false, true, nil
}
func (s *m16Store) Insert(_ context.Context, id string, fp Fingerprint) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.rows[id]; ok {
		return false, nil
	}
	s.rows[id] = fp
	return true, nil
}
func (s *m16Store) Complete(context.Context, string, Fingerprint) (int64, error) { return 1, nil }

func TestProviderFailuresReleaseTheRealTranscriptionSlot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		want    string
	}{
		{"failure", errors.New("fake provider failure"), "transcription_unconfirmed"},
		{"timeout", context.DeadlineExceeded, "transcription_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			now := time.Now()
			runtime := NewRuntime()
			runtime.Now = func() time.Time { return now }
			done := make(chan struct{})
			defer close(done)
			s := &Service{Runtime: runtime, Store: &m16Store{rows: map[string]Fingerprint{}}, Shutdown: done, Settings: func(context.Context) Settings { return Settings{Enabled: true} }, Validate: func([]byte) (AudioFormat, error) { return FormatOgg, nil }, Endpoint: func(context.Context) (string, string, error) { return "http://fake.invalid/voice", "fake-key", nil }, Spawn: func(ctx context.Context, run func(context.Context)) { go run(ctx) }, HTTP: roundTrip(func(*http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					return nil, tc.failure
				}
				return reply(200, `{"text":"ok"}`), nil
			})}
			upload := func(id string) Upload {
				return func(context.Context) (string, []byte, int64, error) { return id, []byte("fake audio"), 0, nil }
			}
			if got := reason(s.Transcribe(context.Background(), true, "fake", upload(testID))); got != tc.want {
				t.Fatalf("first=%q", got)
			}
			next := s.Transcribe(context.Background(), true, "fake", upload(nextID))
			if next.Err != nil || next.Transcript.Text != "ok" || calls.Load() != 2 {
				t.Fatalf("next=%+v calls=%d", next, calls.Load())
			}
		})
	}
}

func TestCanceledCallerReleasesTheRealSlotAfterTheProviderFinishes(t *testing.T) {
	entered, resume, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	now := time.Now()
	runtime := NewRuntime()
	runtime.Now = func() time.Time { return now }
	done := make(chan struct{})
	defer close(done)
	s := &Service{Runtime: runtime, Store: &m16Store{rows: map[string]Fingerprint{}}, Shutdown: done, Settings: func(context.Context) Settings { return Settings{Enabled: true} }, Validate: func([]byte) (AudioFormat, error) { return FormatOgg, nil }, Endpoint: func(context.Context) (string, string, error) { return "http://fake.invalid/voice", "fake-key", nil }, Spawn: func(ctx context.Context, run func(context.Context)) {
		go func() {
			run(ctx)
			if calls.Load() == 1 {
				close(finished)
			}
		}()
	}, HTTP: roundTrip(func(*http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-resume
		}
		return reply(200, `{"text":"ok"}`), nil
	})}
	upload := func(id string) Upload {
		return func(context.Context) (string, []byte, int64, error) { return id, []byte("fake audio"), 0, nil }
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan Result, 1)
	go func() { result <- s.Transcribe(ctx, true, "fake", upload(testID)) }()
	<-entered
	cancel()
	if got := reason(<-result); got != "transcription_unconfirmed" {
		t.Fatal(got)
	}
	if got := reason(s.Transcribe(context.Background(), true, "fake", upload(nextID))); got != "voice_busy" {
		t.Fatal(got)
	}
	close(resume)
	<-finished
	next := s.Transcribe(context.Background(), true, "fake", upload(nextID))
	if next.Err != nil || next.Transcript.Text != "ok" || calls.Load() != 2 {
		t.Fatalf("next=%+v calls=%d", next, calls.Load())
	}
}
