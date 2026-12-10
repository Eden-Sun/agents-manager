package voice

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	testID = "00112233-4455-4677-8899-aabbccddeeff"
	nextID = "00112233-4455-4677-8899-aabbccddee00"
)

var bg = context.Background()

type keys struct{}

func (keys) ReadKey(context.Context, string) (string, error) { return "sk-test-voice", nil }

type rig struct {
	*Service
	t      *testing.T
	http   *portstest.FakeAPIHTTP
	audio  []byte
	closed bool
	tasks  sync.WaitGroup
}

func newRig(t *testing.T) *rig {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	r := &rig{t: t, http: &portstest.FakeAPIHTTP{}, audio: fixture(t, "short.ogg")}
	tooLong := fixture(t, "too-long.webm")
	r.Service = &Service{
		Store: store, HTTP: r.http, Keys: keys{},
		Settings: func(context.Context) Settings { return Settings{Enabled: true, KeyFile: "key"} },
		Validate: func(audio []byte) (Format, AudioError) {
			format, _, err := Container(audio)
			if err == AudioOK && bytes.Equal(audio, tooLong) {
				err = AudioTooLong
			}
			return format, err
		},
		Spawn: func(run func(context.Context)) {
			r.tasks.Add(1)
			go func() {
				defer r.tasks.Done()
				run(bg)
			}()
		},
		Closed: func() bool { return r.closed },
	}
	for _, q := range []string{
		"INSERT INTO projects (id, path, label, host, created_at) VALUES ('P1','/srv/p1','Test Project','local','t')",
		"INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('B1','P1','Voice Fixture','claude','tok','t')",
	} {
		if err := store.Write(bg, func(c db.CoreConn) error {
			_, err := c.ExecContext(bg, q)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(r.tasks.Wait)
	return r
}

func payload(id string, audio []byte) *http.Request {
	body := []byte("--voice-test\r\nContent-Disposition: form-data; name=\"request_id\"\r\n\r\n" + id + "\r\n--voice-test\r\nContent-Disposition: form-data; name=\"audio\"; filename=\"recording\"\r\nContent-Type: application/octet-stream\r\n\r\n")
	body = append(append(body, audio...), "\r\n--voice-test--\r\n"...)
	req, _ := http.NewRequest(http.MethodPost, "/api/bots/B1/voice/transcriptions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=voice-test")
	return req
}

func (r *rig) send(ctx context.Context, user bool, id string, audio []byte) (Transcript, *Error) {
	return r.Transcribe(ctx, user, "B1", func(context.Context) (string, []byte, *Error) { return ReadUpload(payload(id, audio)) })
}

func (r *rig) user(id string, audio []byte) (Transcript, *Error) { return r.send(bg, true, id, audio) }

func (r *rig) rows() (n int) {
	_ = r.Store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(bg, "SELECT count(*) FROM voice_transcription_requests")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	})
	return n
}

func (r *rig) forget() {
	r.mu.Lock()
	r.results = nil
	r.mu.Unlock()
}

func reply(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func TestVoiceTranscriptionUserOnlyAndRejectsInvalidAudioBeforeAdmission(t *testing.T) {
	r := newRig(t)
	if _, err := r.send(bg, false, testID, r.audio); err != ErrUserOnly || err.Status != 403 || string(err.Body()) != `{"error":"user_only","reason":"user_only"}` {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id     string
		audio  []byte
		status int
		reason string
	}{
		{testID, nil, 400, "empty_audio"},
		{testID, []byte("not-audio"), 415, "unsupported_audio_format"},
		{testID, r.audio[:len(r.audio)-1], 400, "invalid_audio"},
		{testID, fixture(t, "too-long.webm"), 422, "audio_too_long"},
		{testID, make([]byte, MaxAudioBytes+1), 413, "audio_too_large"},
		{"not-a-uuid", r.audio, 400, "invalid_request_id"},
	} {
		if _, err := r.user(c.id, c.audio); err == nil || err.Status != c.status || err.Reason != c.reason {
			t.Fatal(c.reason, err)
		}
	}
	if r.rows() != 0 || len(r.http.Seen()) != 0 {
		t.Fatal("驗證不過的不占位、不打上游")
	}
	r.Validate = nil
	if _, err := r.user(testID, r.audio); err == nil || err.Status != 422 || err.Reason != "audio_duration_unverified" || r.rows() != 0 {
		t.Fatal("沒接上時長驗證就不放行", err)
	}
	if _, err := r.Transcribe(bg, true, "missing", nil); err != ErrBotNotFound {
		t.Fatal(err)
	}
	r.Settings = func(context.Context) Settings { return Settings{} }
	if _, err := r.user(testID, r.audio); err != ErrDisabled {
		t.Fatal(err)
	}
}

func TestVoiceTranscriptionIsClaimedOnceEvenWhenTheCallerDrops(t *testing.T) {
	r := newRig(t)
	entered, resume := make(chan struct{}, 1), make(chan struct{})
	r.http.Handle = func(*http.Request) (*http.Response, error) {
		entered <- struct{}{}
		<-resume
		return reply(200, `{"text":" 語音測試\n"}`)
	}
	ctx, cancel := context.WithCancel(bg)
	first := make(chan *Error, 1)
	go func() {
		_, err := r.send(ctx, true, testID, r.audio)
		first <- err
	}()
	select {
	case <-entered:
	case <-time.After(4 * time.Second):
		t.Fatal("上游沒被叫到")
	}
	cancel()
	if err := <-first; err != ErrUnconfirmed {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id     string
		audio  []byte
		reason string
	}{{testID, r.audio, "transcription_in_progress"}, {nextID, r.audio, "voice_busy"}, {testID, []byte("changed"), "request_id_conflict"}} {
		if _, err := r.user(c.id, c.audio); err == nil || err.Status != 409 || err.Reason != c.reason {
			t.Fatal(c.reason, err)
		}
	}
	close(resume)
	deadline := time.Now().Add(4 * time.Second)
	var got Transcript
	for {
		var err *Error
		if got, err = r.user(testID, r.audio); err == nil {
			break
		}
		if err.Status != 409 || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	if got != (Transcript{RequestID: testID, Text: "語音測試"}) {
		t.Fatal(got)
	}
	seen := r.http.Seen()
	if len(seen) != 1 || seen[0].URL != Endpoint || seen[0].Method != "POST" || seen[0].Header.Get("Authorization") != "Bearer sk-test-voice" {
		t.Fatal(seen)
	}
	_, params, err := mime.ParseMediaType(seen[0].Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string][]string{}
	form := multipart.NewReader(bytes.NewReader(seen[0].Body), params["boundary"])
	for {
		part, err := form.NextRawPart()
		if err != nil {
			break
		}
		value, _ := io.ReadAll(part)
		if part.FormName() == "file" && (part.FileName() != "audio.ogg" || part.Header.Get("Content-Type") != "audio/ogg") {
			t.Fatal(part.Header)
		}
		fields[part.FormName()] = append(fields[part.FormName()], string(value))
	}
	for name, want := range map[string][]string{"model": {Model}, "prompt": {Prompt}, "file": {string(r.audio)}, "languages[]": {"zh-tw", "en"}, "keywords[]": {"Voice Fixture", "Test Project", "herdr", "AG Man", "SQLite", "m4p"}} {
		if strings.Join(fields[name], "\x00") != strings.Join(want, "\x00") {
			t.Fatal(name, fields[name])
		}
	}
	r.forget()
	if _, err := r.user(testID, r.audio); err != ErrExpired || err.Status != 410 || len(r.http.Seen()) != 1 {
		t.Fatal(err)
	}
}

func TestVoiceTranscriptionExplicitUpstreamErrorsAreNotRetried(t *testing.T) {
	r := newRig(t)
	calls := 0
	r.http.Handle = func(*http.Request) (*http.Response, error) {
		if calls++; calls == 1 {
			return reply(429, "")
		}
		return reply(502, "")
	}
	for _, c := range []struct {
		id     string
		status int
		reason string
	}{{testID, 429, "transcription_rate_limited"}, {nextID, 502, "transcription_upstream_error"}} {
		_, first := r.user(c.id, r.audio)
		if first == nil || first.Status != c.status || first.Reason != c.reason {
			t.Fatal(first)
		}
		if _, again := r.user(c.id, r.audio); again != first {
			t.Fatal(again)
		}
	}
	if calls != 2 {
		t.Fatal(calls)
	}
	r.forget()
	if _, err := r.user(testID, r.audio); err != ErrUnconfirmed || calls != 2 {
		t.Fatal(err, calls)
	}
}

func TestVoiceTranscriptionNamesTheHTTPTimeout(t *testing.T) {
	r := newRig(t)
	r.Timeout = 100 * time.Millisecond
	r.http.Handle = func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	if _, err := r.user(testID, r.audio); err != ErrTimeout || err.Status != 504 {
		t.Fatal(err)
	}
	r.http.Handle = func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset") }
	if _, err := r.user(nextID, r.audio); err != ErrUnconfirmed {
		t.Fatal(err)
	}
}

func TestBadUpstreamRepliesAndShutdownAreNamed(t *testing.T) {
	r := newRig(t)
	bodies := []string{`{"nope":1}`, strings.Repeat("x", maxTranscriptBytes+1), `{"text":"ok","extra":true}`}
	r.http.Handle = func(*http.Request) (*http.Response, error) {
		body := bodies[0]
		bodies = bodies[1:]
		return reply(200, body)
	}
	ids := []string{testID, nextID, "00112233-4455-4677-8899-aabbccddee11"}
	for _, id := range ids[:2] {
		if _, err := r.user(id, r.audio); err != ErrUpstream {
			t.Fatal(err)
		}
	}
	if got, err := r.user(ids[2], r.audio); err != nil || got.Text != "ok" {
		t.Fatal(got, err)
	}
	r.closed = true
	if _, err := r.user("00112233-4455-4677-8899-aabbccddee22", r.audio); err != ErrDisabled || r.rows() != 3 {
		t.Fatal("關機中不占位", err)
	}
}

func TestUploadParsingAndKeywords(t *testing.T) {
	if id, ok := ParseID([]byte("00112233-4455-4677-A899-AABBCCDDEEFF")); !ok || id != "00112233-4455-4677-a899-aabbccddeeff" {
		t.Fatal(id)
	}
	for _, bad := range []string{"00112233-4455-3677-8899-aabbccddeeff", "00112233-4455-4677-7899-aabbccddeeff", "00112233x4455-4677-8899-aabbccddeeff", "0011223g-4455-4677-8899-aabbccddeeff", testID + "0"} {
		if _, ok := ParseID([]byte(bad)); ok {
			t.Fatal(bad)
		}
	}
	extra := payload(testID, []byte("a"))
	raw, _ := io.ReadAll(extra.Body)
	extra.Body = io.NopCloser(bytes.NewReader(bytes.Replace(raw, []byte(`name="request_id"`), []byte(`name="other"`), 1)))
	if _, _, err := ReadUpload(extra); err != ErrInvalidUpload {
		t.Fatal(err)
	}
	nameless := payload(testID, []byte("a"))
	raw, _ = io.ReadAll(nameless.Body)
	nameless.Body = io.NopCloser(bytes.NewReader(bytes.Replace(raw, []byte(`; filename="recording"`), nil, 1)))
	if _, _, err := ReadUpload(nameless); err != ErrInvalidUpload {
		t.Fatal(err)
	}
	plain, _ := http.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	plain.Header.Set("Content-Type", "application/json")
	if _, _, err := ReadUpload(plain); err != ErrInvalidUpload {
		t.Fatal(err)
	}
	got := Keywords(" Alpha ", "alpha")
	if strings.Join(got, "|") != "Alpha|herdr|AG Man|SQLite|m4p" {
		t.Fatal(got)
	}
	for _, bad := range []string{"", strings.Repeat("長", 49), "a\tb", "a/b", "<x>", `a\b`, "my sk-key", "API_KEY", "Bearer x", "Password1", "HERDR"} {
		if len(Keywords(bad, "")) != 4 {
			t.Fatal(bad, Keywords(bad, ""))
		}
	}
}

func TestSQLAndConstantsMatchRust(t *testing.T) {
	raw, err := os.ReadFile("../../../../../daemon/src/voice_transcription.rs")
	if err != nil {
		t.Fatal(err)
	}
	audio, err := os.ReadFile("../../../../../daemon/src/voice_audio.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := strings.Join(strings.Fields(string(raw)+string(audio)), " ")
	for _, want := range []string{
		`"` + insertRequestSQL + `"`, `"` + completeRequestSQL + `"`, `"` + storedRequestSQL + `"`,
		`const ENDPOINT: &str = "` + Endpoint + `";`, `const MODEL: &str = "` + Model + `";`, `const PROMPT: &str = "` + Prompt + `";`,
		"const UPSTREAM_TIMEOUT: Duration = Duration::from_secs(45);", "const RESULT_TTL: Duration = Duration::from_secs(120);", "const MAX_TRANSCRIPT_BYTES: usize = 64 * 1024;",
		"MAX_MULTIPART_BYTES: usize = MAX_AUDIO_BYTES + 16 * 1024;", "pub const MAX_AUDIO_BYTES: usize = 4 * 1024 * 1024;",
	} {
		if !strings.Contains(rust, want) {
			t.Errorf("與 Rust 不一致：%s", want)
		}
	}
	for _, e := range []*Error{ErrInvalidUpload, ErrInvalidRequestID, ErrAudioTooLarge, ErrUserOnly, ErrDisabled, ErrBusy, ErrInProgress, ErrIDConflict, ErrUnconfirmed, ErrExpired, ErrStorage, ErrKey, ErrTimeout, ErrUpstream, ErrRateLimited, ErrBotNotFound, errEmptyAudio, errInvalidAudio, errUnsupportedAudio, errAudioTooLong, errAudioUnverified} {
		if !strings.Contains(rust, `"`+e.Reason+`"`) {
			t.Errorf("Rust 沒有錯誤碼 %s", e.Reason)
		}
	}
}

type noKeys struct{}

func (noKeys) ReadKey(context.Context, string) (string, error) { return "", errors.New("missing") }

func TestMissingKeyAndDeletedSubjectsAreNamed(t *testing.T) {
	r := newRig(t)
	r.Keys = noKeys{}
	if _, err := r.user(testID, r.audio); err != ErrKey || r.rows() != 0 || len(r.http.Seen()) != 0 {
		t.Fatal(err)
	}
	r.Keys = keys{}
	exec := func(q string) {
		if err := r.Store.Write(bg, func(c db.CoreConn) error {
			_, err := c.ExecContext(bg, q)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE projects SET deleted_at='t' WHERE id='P1'")
	if _, err := r.user(testID, r.audio); err != ErrBotNotFound {
		t.Fatal("專案已刪除", err)
	}
	exec("UPDATE projects SET deleted_at=NULL WHERE id='P1'")
	exec("UPDATE bots SET deleted_at='t' WHERE id='B1'")
	if _, err := r.user(testID, r.audio); err != ErrBotNotFound {
		t.Fatal("bot 已刪除", err)
	}
}
