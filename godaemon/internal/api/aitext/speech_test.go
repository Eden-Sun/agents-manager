package aitext

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/speech"
)

type speechUpstream struct{ calls int }

func (*speechUpstream) PortMode() ports.Mode { return ports.ModeLive }
func (u *speechUpstream) RoundTrip(*http.Request) (*http.Response, error) {
	u.calls++
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ID3mp3"))}, nil
}

type speechKeys struct{}

func (speechKeys) ReadKey(context.Context, string) (string, error) { return "sk-test", nil }

func speak(rt *Runtime, user bool, id string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/messages/"+id+"/speech", nil)
	req.SetPathValue("id", id)
	w := httptest.NewRecorder()
	postSpeech(rt, user, w, req)
	return w
}

func TestSpeechRouteReturnsAudioAndMarksCacheHits(t *testing.T) {
	up := &speechUpstream{}
	rt := &Runtime{Speech: &speech.Service{
		Settings: func(context.Context) speech.Settings {
			return speech.Settings{Enabled: true, Model: "tts-1", Voice: "coral", Speed: 1}
		},
		Keys: speechKeys{}, HTTP: up, Files: localfs.New(), DataDir: t.TempDir(), Now: time.Now,
		Message: func(context.Context, string) (string, string, bool, error) {
			return "assistant", "完成了。", true, nil
		},
	}}
	first := speak(rt, true, "m1")
	if first.Code != http.StatusOK || first.Body.String() != "ID3mp3" || first.Header().Get("Content-Type") != "audio/mpeg" ||
		first.Header().Get("X-Speech-Cache") != "miss" || first.Header().Get("X-Speech-Truncated") != "false" {
		t.Fatalf("%d %v %s", first.Code, first.Header(), first.Body)
	}
	if again := speak(rt, true, "m1"); again.Code != http.StatusOK || again.Header().Get("X-Speech-Cache") != "hit" || up.calls != 1 {
		t.Fatalf("%d %v calls=%d", again.Code, again.Header(), up.calls)
	}
	if bot := speak(rt, false, "m1"); bot.Code != http.StatusForbidden || !strings.Contains(bot.Body.String(), `"reason":"user_only"`) {
		t.Fatalf("%d %s", bot.Code, bot.Body)
	}
}

func TestSpeechRouteWithoutServiceIsDisabled(t *testing.T) {
	if w := speak(&Runtime{}, true, "m1"); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"reason":"speech_disabled"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
