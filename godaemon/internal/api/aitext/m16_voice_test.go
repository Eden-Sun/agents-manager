package aitext

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/voice"
)

type voiceUploadStore struct{}

func (voiceUploadStore) Subject(context.Context, string) (string, string, bool, error) {
	return "fixture", "project", true, nil
}
func (voiceUploadStore) Lookup(context.Context, string) ([]byte, bool, bool, error) {
	return nil, false, false, nil
}
func (voiceUploadStore) Insert(context.Context, string, voice.Fingerprint) (bool, error) {
	return false, errors.New("unexpected insert")
}
func (voiceUploadStore) Complete(context.Context, string, voice.Fingerprint) (int64, error) {
	return 0, errors.New("unexpected completion")
}

func TestMalformedVoiceUploadsReleaseTheRealUploadSlot(t *testing.T) {
	const id = "00112233-4455-4677-8899-aabbccddeeff"
	const prefix = "--fixture\r\nContent-Disposition: form-data; name=\"request_id\"\r\n\r\n" + id + "\r\n"
	const audio = "--fixture\r\nContent-Disposition: form-data; name=\"audio\"; filename=\"fake.ogg\"\r\n\r\nOggS\r\n"
	const end = "--fixture--\r\n"
	cases := []struct{ name, contentType, body string }{
		{"wrong media", "text/plain", prefix + audio + end},
		{"missing boundary", "multipart/form-data", prefix + audio + end},
		{"broken boundary", "multipart/form-data; boundary=fixture", prefix + audio},
		{"bad part header", "multipart/form-data; boundary=fixture", "--fixture\r\nnot-a-header\r\n\r\nhello\r\n" + end},
		{"missing id", "multipart/form-data; boundary=fixture", audio + end},
		{"missing audio", "multipart/form-data; boundary=fixture", prefix + end},
		{"duplicate id", "multipart/form-data; boundary=fixture", prefix + prefix + audio + end},
		{"duplicate audio", "multipart/form-data; boundary=fixture", prefix + audio + audio + end},
		{"unknown field", "multipart/form-data; boundary=fixture", prefix + audio + "--fixture\r\nContent-Disposition: form-data; name=\"other\"\r\n\r\nx\r\n" + end},
		{"id as file", "multipart/form-data; boundary=fixture", "--fixture\r\nContent-Disposition: form-data; name=\"request_id\"; filename=\"fake.txt\"\r\n\r\n" + id + "\r\n" + audio + end},
		{"audio without filename", "multipart/form-data; boundary=fixture", prefix + "--fixture\r\nContent-Disposition: form-data; name=\"audio\"\r\n\r\nOggS\r\n" + end},
		{"audio empty filename", "multipart/form-data; boundary=fixture", prefix + "--fixture\r\nContent-Disposition: form-data; name=\"audio\"; filename=\"\"\r\n\r\nOggS\r\n" + end},
	}
	rt := &Runtime{Voice: &voice.Service{Runtime: voice.NewRuntime(), Store: voiceUploadStore{}, Settings: func(context.Context) voice.Settings { return voice.Settings{Enabled: true} }}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for attempt := 0; attempt < 2; attempt++ {
				req := httptest.NewRequest(http.MethodPost, "/api/bots/fake/voice/transcriptions", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", tc.contentType)
				req.SetPathValue("id", "fake")
				w := httptest.NewRecorder()
				postTranscription(rt, true, w, req)
				if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"reason":"invalid_voice_upload"`) {
					t.Fatalf("attempt %d status=%d body=%s", attempt, w.Code, w.Body.String())
				}
			}
		})
	}
}

func TestVoiceUploadDurationMsPart(t *testing.T) {
	const id = "00112233-4455-4677-8899-aabbccddeeff"
	build := func(durationPart string) string {
		return "--fixture\r\nContent-Disposition: form-data; name=\"request_id\"\r\n\r\n" + id + "\r\n" +
			durationPart +
			"--fixture\r\nContent-Disposition: form-data; name=\"audio\"; filename=\"fake.ogg\"\r\n\r\nOggS\r\n--fixture--\r\n"
	}
	for _, tc := range []struct {
		name string
		part string
		want int64
	}{
		{"valid", "--fixture\r\nContent-Disposition: form-data; name=\"duration_ms\"\r\n\r\n12500\r\n", 12500},
		{"absent", "", 0},
		{"not a number", "--fixture\r\nContent-Disposition: form-data; name=\"duration_ms\"\r\n\r\nabc\r\n", 0},
		{"negative kept for caller to reject", "--fixture\r\nContent-Disposition: form-data; name=\"duration_ms\"\r\n\r\n-5\r\n", -5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := multipart.NewReader(strings.NewReader(build(tc.part)), "fixture")
			gotID, _, ms, err := readForm(form)
			if err != nil || gotID != id || ms != tc.want {
				t.Fatalf("id=%q ms=%d err=%v, want ms=%d", gotID, ms, err, tc.want)
			}
		})
	}
}

type m16ReadFailure struct{ err error }

func (r m16ReadFailure) Read([]byte) (int, error) { return 0, r.err }

type m16DeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *m16DeadlineRecorder) SetReadDeadline(deadline time.Time) error {
	w.deadlines = append(w.deadlines, deadline)
	return nil
}

func TestFailedOrDisconnectedUploadsClearTheirDeadlineAndReleaseTheirSlot(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"timeout", context.DeadlineExceeded}, {"disconnect", io.ErrUnexpectedEOF}} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &Runtime{Voice: &voice.Service{Runtime: voice.NewRuntime(), Store: voiceUploadStore{}, Settings: func(context.Context) voice.Settings { return voice.Settings{Enabled: true} }}}
			req := httptest.NewRequest(http.MethodPost, "/api/bots/fake/voice/transcriptions", m16ReadFailure{tc.err})
			req.Header.Set("Content-Type", "multipart/form-data; boundary=fixture")
			req.SetPathValue("id", "fake")
			w := &m16DeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			postTranscription(rt, true, w, req)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"reason":"invalid_voice_upload"`) {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if len(w.deadlines) != 2 || w.deadlines[0].IsZero() || !w.deadlines[1].IsZero() {
				t.Fatalf("deadlines=%v", w.deadlines)
			}
			next := httptest.NewRequest(http.MethodPost, "/api/bots/fake/voice/transcriptions", strings.NewReader(""))
			next.Header.Set("Content-Type", "multipart/form-data; boundary=fixture")
			next.SetPathValue("id", "fake")
			result := httptest.NewRecorder()
			postTranscription(rt, true, result, next)
			if result.Code != http.StatusBadRequest || !strings.Contains(result.Body.String(), `"reason":"invalid_voice_upload"`) {
				t.Fatalf("second status=%d body=%s", result.Code, result.Body.String())
			}
		})
	}
}
