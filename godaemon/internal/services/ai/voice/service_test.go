package voice

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	testID   = "00112233-4455-4677-8899-aabbccddeeff"
	nextID   = "00112233-4455-4677-8899-aabbccddee00"
	botID    = "bot-1"
	botName  = "Voice Fixture"
	projName = "Test Project"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) PortMode() ports.Mode                              { return ports.ModeLive }
func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

func openStore(t *testing.T) (SQLStore, *sql.DB) {
	t.Helper()
	store, path := testdb.ShadowStore(t, "")
	rw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	rw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = rw.Close() })
	return SQLStore{DB: store}, rw
}

func newService(t *testing.T, port ports.APIHTTPPort) (*Service, *sql.DB) {
	store, rw := openStore(t)
	return &Service{
		Runtime:  NewRuntime(),
		Store:    store,
		HTTP:     port,
		Validate: ValidateFormat,
		Endpoint: func(context.Context) (string, string, error) {
			return "http://127.0.0.1:9/v1/audio/transcriptions", "sk-test-voice", nil
		},
	}, rw
}

func transcribe(s *Service, id string, audio []byte) Result {
	a, keywords, early := s.Admit(context.Background(), botID, botName, projName, id, audio)
	if early != nil {
		return *early
	}
	return s.Run(context.Background(), a, audio, keywords, 0)
}

func rows(t *testing.T, rw *sql.DB) int {
	var n int
	if err := rw.QueryRow("SELECT count(*) FROM voice_transcription_requests").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func reason(r Result) string {
	var e Error
	if errors.As(r.Err, &e) {
		return e.Code
	}
	if r.Err != nil {
		return r.Err.Error()
	}
	return ""
}

func TestRejectsInvalidAudioBeforeAdmission(t *testing.T) {
	var calls atomic.Int32
	s, rw := newService(t, roundTrip(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return reply(200, `{"text":"x"}`), nil
	}))
	audio := fixture(t, "short.ogg")
	for _, c := range []struct {
		audio  []byte
		status int
		reason string
	}{
		{nil, http.StatusBadRequest, "empty_audio"},
		{[]byte("not-audio"), http.StatusUnsupportedMediaType, "unsupported_audio_format"},
		{audio[:len(audio)-1], http.StatusBadRequest, "invalid_audio"},
		{fixture(t, "too-long.ogg"), http.StatusUnprocessableEntity, "audio_too_long"},
		{make([]byte, MaxAudioBytes+1), http.StatusRequestEntityTooLarge, "audio_too_large"},
	} {
		r := transcribe(s, testID, c.audio)
		var e Error
		if !errors.As(r.Err, &e) || e.Status != c.status || e.Code != c.reason {
			t.Fatalf("%s: %v", c.reason, r.Err)
		}
		if _, err := s.Runtime.Acquire(nextID, Fingerprint{}); err != nil {
			t.Fatal("a rejected upload must release the slot")
		}
		s.Runtime.active = nil
	}
	if _, err := ParseID([]byte("not-a-uuid")); err != ErrInvalidRequestID {
		t.Fatal(err)
	}
	if rows(t, rw) != 0 || calls.Load() != 0 {
		t.Fatal("nothing may be admitted", rows(t, rw), calls.Load())
	}
}

func TestIsClaimedOnceEvenWhenTheCallerDrops(t *testing.T) {
	audio := fixture(t, "short.ogg")
	entered, resume := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	var mu sync.Mutex
	fields := map[string][]string{}
	s, rw := newService(t, roundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer sk-test-voice" {
			t.Error(r.Header)
		}
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			t.Error(err)
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			if p.FormName() == "file" && (p.FileName() != "audio.ogg" || p.Header.Get("Content-Type") != "audio/ogg") {
				t.Error(p.Header)
			}
			mu.Lock()
			fields[p.FormName()] = append(fields[p.FormName()], string(b))
			mu.Unlock()
		}
		close(entered)
		<-resume
		return reply(200, `{"text":" 語音測試 "}`), nil
	}))
	done := make(chan Result, 1)
	go func() { done <- transcribe(s, testID, audio) }()
	select {
	case <-entered:
	case <-time.After(4 * time.Second):
		t.Fatal("upstream never called")
	}
	for _, c := range []struct {
		id     string
		audio  []byte
		reason string
	}{
		{testID, audio, "transcription_in_progress"},
		{nextID, audio, "voice_busy"},
		{testID, []byte("changed"), "request_id_conflict"},
	} {
		if got := reason(transcribe(s, c.id, c.audio)); got != c.reason {
			t.Fatal(c.reason, got)
		}
	}
	close(resume)
	first := <-done
	if first.Err != nil || first.Transcript != (Transcript{RequestID: testID, Text: "語音測試", Model: Model}) {
		t.Fatal(first)
	}
	if again := transcribe(s, testID, audio); again.Err != nil || again.Transcript != first.Transcript {
		t.Fatal("cached replay", again)
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	mu.Lock()
	want := map[string][]string{
		"model":       {Model},
		"prompt":      {Prompt},
		"file":        {string(audio)},
		"languages[]": {"zh-tw", "en"},
		"keywords[]":  {"Voice Fixture", "Test Project", "herdr", "AG Man", "SQLite", "m4p"},
	}
	for k, v := range want {
		if strings.Join(fields[k], "\x00") != strings.Join(v, "\x00") {
			t.Errorf("%s = %q", k, fields[k])
		}
	}
	mu.Unlock()
	s.Runtime.mu.Lock()
	s.Runtime.results = map[string]cached{}
	s.Runtime.mu.Unlock()
	if got := reason(transcribe(s, testID, audio)); got != "transcription_expired" {
		t.Fatal(got)
	}
	if got := reason(transcribe(s, testID, []byte("OggS-other"))); got != "request_id_conflict" {
		t.Fatal("a stored row with another fingerprint", got)
	}
	if calls.Load() != 1 || rows(t, rw) != 1 {
		t.Fatal(calls.Load(), rows(t, rw))
	}
}

func TestExplicitUpstreamErrorsAreNotRetried(t *testing.T) {
	audio := fixture(t, "short.ogg")
	var calls atomic.Int32
	s, _ := newService(t, roundTrip(func(*http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return reply(http.StatusTooManyRequests, ""), nil
		}
		return reply(http.StatusBadGateway, ""), nil
	}))
	for _, c := range []struct {
		id     string
		status int
		reason string
	}{
		{testID, http.StatusTooManyRequests, "transcription_rate_limited"},
		{nextID, http.StatusBadGateway, "transcription_upstream_error"},
	} {
		first := transcribe(s, c.id, audio)
		var e Error
		if !errors.As(first.Err, &e) || e.Status != c.status || e.Code != c.reason {
			t.Fatal(c.reason, first.Err)
		}
		if again := transcribe(s, c.id, audio); again.Err != first.Err {
			t.Fatal("replay", again.Err)
		}
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
	s.Runtime.mu.Lock()
	s.Runtime.results = map[string]cached{}
	s.Runtime.mu.Unlock()
	if got := reason(transcribe(s, testID, audio)); got != "transcription_unconfirmed" {
		t.Fatal(got)
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}

func TestUpstreamClassifiesReplies(t *testing.T) {
	ogg := FormatOgg
	for _, c := range []struct {
		resp *http.Response
		err  error
		text string
		want error
	}{
		{reply(200, `{"text":"  好  "}`), nil, "好", nil},
		{reply(201, `{"text":"x"}`), nil, "x", nil},
		{reply(200, `{"txt":"x"}`), nil, "", ErrUpstream},
		{reply(200, `not json`), nil, "", ErrUpstream},
		{reply(200, `{"text":"`+strings.Repeat("a", MaxTranscriptBytes)+`"}`), nil, "", ErrUpstream},
		{reply(300, `{"text":"x"}`), nil, "", ErrUpstream},
		{reply(500, ``), nil, "", ErrUpstream},
		{nil, errors.New("reset"), "", ErrUnconfirmed},
	} {
		u, err := NewUpstreamRequest("http://127.0.0.1:9/x", "k", []byte("a"), ogg, nil, LanguageZhTW)
		if err != nil {
			t.Fatal(err)
		}
		got, err := u.Send(context.Background(), roundTrip(func(*http.Request) (*http.Response, error) { return c.resp, c.err }))
		if err != c.want || got != c.text {
			t.Fatal(got, err, c.want)
		}
	}
	over := `{"text":"` + strings.Repeat("a", MaxTranscriptBytes-10) + `"}`
	u0, _ := NewUpstreamRequest("http://127.0.0.1:9/x", "k", []byte("a"), ogg, nil, LanguageZhTW)
	if _, err := u0.Send(context.Background(), roundTrip(func(*http.Request) (*http.Response, error) { return reply(200, over), nil })); err != ErrUpstream || len(over) != MaxTranscriptBytes+1 {
		t.Fatal("one byte over the limit", len(over), err)
	}
	exact := `{"text":"` + strings.Repeat("a", MaxTranscriptBytes-11) + `"}`
	u, _ := NewUpstreamRequest("http://127.0.0.1:9/x", "k", []byte("a"), ogg, nil, LanguageZhTW)
	if got, err := u.Send(context.Background(), roundTrip(func(*http.Request) (*http.Response, error) { return reply(200, exact), nil })); err != nil || len(got) != MaxTranscriptBytes-11 {
		t.Fatal("exactly the limit", len(exact), err)
	}
}

func TestNamesTheHTTPTimeout(t *testing.T) {
	u, err := NewUpstreamRequest("http://127.0.0.1:9/x", "sk-test-voice", []byte("a"), FormatOgg, nil, LanguageZhTW)
	if err != nil || u.Timeout != UpstreamTimeout {
		t.Fatal(err, u.Timeout)
	}
	u.Timeout = 100 * time.Millisecond
	_, err = u.Send(context.Background(), roundTrip(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}))
	if err != ErrTimeout {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = u.Send(ctx, roundTrip(func(r *http.Request) (*http.Response, error) { return nil, r.Context().Err() }))
	if err != ErrUnconfirmed {
		t.Fatal("cancellation is not a timeout", err)
	}
}

func TestShutdownStopsBeforeAdmissionAndBeforeUpstream(t *testing.T) {
	audio := fixture(t, "short.ogg")
	var calls atomic.Int32
	s, rw := newService(t, roundTrip(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return reply(200, `{"text":"x"}`), nil
	}))
	stop := make(chan struct{})
	close(stop)
	s.Shutdown = stop
	if got := reason(transcribe(s, testID, audio)); got != "voice_disabled" {
		t.Fatal(got)
	}
	if rows(t, rw) != 0 || calls.Load() != 0 {
		t.Fatal("shutdown must stop before the insert")
	}
	s.Endpoint = func(context.Context) (string, string, error) { return "", "", ErrKey }
	s.Shutdown = nil
	if got := reason(transcribe(s, testID, audio)); got != "voice_key_unavailable" {
		t.Fatal(got)
	}
}

func TestStorageFailuresAreNamed(t *testing.T) {
	audio := fixture(t, "short.ogg")
	var calls atomic.Int32
	s, rw := newService(t, roundTrip(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return reply(200, `{"text":"x"}`), nil
	}))
	if _, err := rw.Exec("INSERT INTO voice_transcription_requests (request_id, fingerprint, completed) VALUES (?, ?, 0)", testID, []byte("x")); err != nil {
		t.Fatal(err)
	}
	a, err := s.Runtime.Acquire(testID, ComputeFingerprint(botID, audio))
	if err != nil {
		t.Fatal(err)
	}
	if got := reason(s.Run(context.Background(), a, audio, nil, 0)); got != "request_id_conflict" {
		t.Fatal("insert conflict reports the stored admission", got)
	}
	fp := ComputeFingerprint(botID, audio)
	if _, err := rw.Exec("UPDATE voice_transcription_requests SET fingerprint=? WHERE request_id=?", fp[:], testID); err != nil {
		t.Fatal(err)
	}
	a, _ = s.Runtime.Acquire(testID, fp)
	if got := reason(s.Run(context.Background(), a, audio, nil, 0)); got != "transcription_unconfirmed" {
		t.Fatal(got)
	}
	if _, err := rw.Exec("CREATE TRIGGER refuse_voice_insert BEFORE INSERT ON voice_transcription_requests BEGIN SELECT RAISE(ABORT, 'disk full'); END"); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	if got := reason(transcribe(s, nextID, audio)); got != "voice_storage_unavailable" {
		t.Fatal(got)
	}
	if calls.Load() != 0 {
		t.Fatalf("a refused insert reached the paid API %d time(s)", calls.Load())
	}
}

type hookStore struct {
	Store
	insert   func()
	lookup   func(found bool, err error) (bool, error)
	insertOK *bool
}

func (h hookStore) Insert(ctx context.Context, id string, fp Fingerprint) (bool, error) {
	if h.insertOK != nil {
		return *h.insertOK, nil
	}
	ok, err := h.Store.Insert(ctx, id, fp)
	if h.insert != nil {
		h.insert()
	}
	return ok, err
}

func (h hookStore) Lookup(ctx context.Context, id string) ([]byte, bool, bool, error) {
	fp, done, found, err := h.Store.Lookup(ctx, id)
	if h.lookup != nil {
		found, err = h.lookup(found, err)
	}
	return fp, done, found, err
}

func TestShutdownAfterTheInsertLeavesItUnconfirmed(t *testing.T) {
	audio := fixture(t, "short.ogg")
	var calls atomic.Int32
	s, rw := newService(t, roundTrip(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return reply(200, `{"text":"x"}`), nil
	}))
	stop := make(chan struct{})
	s.Shutdown = stop
	s.Store = hookStore{Store: s.Store, insert: func() { close(stop) }}
	if got := reason(transcribe(s, testID, audio)); got != "transcription_unconfirmed" {
		t.Fatal(got)
	}
	if calls.Load() != 0 || rows(t, rw) != 1 {
		t.Fatal(calls.Load(), rows(t, rw))
	}
	if _, ok := s.Runtime.Replay(testID, ComputeFingerprint(botID, audio)); ok {
		t.Fatal("an unsent request is not cached")
	}
}

func TestInsertConflictPrefersTheLiveCachedResult(t *testing.T) {
	audio := fixture(t, "short.ogg")
	s, _ := newService(t, roundTrip(func(*http.Request) (*http.Response, error) { return reply(200, `{"text":"好"}`), nil }))
	first := transcribe(s, testID, audio)
	if first.Err != nil {
		t.Fatal(first.Err)
	}
	a, err := s.Runtime.Acquire(testID, ComputeFingerprint(botID, audio))
	if err != nil {
		t.Fatal(err)
	}
	if r := s.Run(context.Background(), a, audio, nil, 0); r.Err != nil || r.Transcript != first.Transcript {
		t.Fatal("a racing duplicate gets the cached transcript", r)
	}
}

func TestInsertConflictWithoutAStoredRowIsAStorageError(t *testing.T) {
	audio := fixture(t, "short.ogg")
	s, _ := newService(t, roundTrip(func(*http.Request) (*http.Response, error) { return reply(200, `{"text":"x"}`), nil }))
	no := false
	s.Store = hookStore{Store: s.Store, insertOK: &no}
	if got := reason(transcribe(s, testID, audio)); got != "voice_storage_unavailable" {
		t.Fatal(got)
	}
}

func TestAdmitReplaysTheCacheBeforeReadingTheDatabase(t *testing.T) {
	audio := fixture(t, "short.ogg")
	s, _ := newService(t, roundTrip(func(*http.Request) (*http.Response, error) { return reply(200, `{"text":"好"}`), nil }))
	first := transcribe(s, testID, audio)
	broken := errors.New("db down")
	s.Store = hookStore{Store: s.Store, lookup: func(bool, error) (bool, error) { return false, broken }}
	if r := transcribe(s, testID, audio); r.Err != nil || r.Transcript != first.Transcript {
		t.Fatal("cached result must win over a failing lookup", r)
	}
	if got := reason(transcribe(s, nextID, audio)); got != "voice_storage_unavailable" {
		t.Fatal(got)
	}
}
