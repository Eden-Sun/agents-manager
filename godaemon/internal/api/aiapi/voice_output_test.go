package aiapi

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const voiceOutputPath = "/api/voice-output/settings"

func TestVoiceOutputIsOffUntilTurnedOn(t *testing.T) {
	g := newPutRig(t, "")
	got := g.call(http.MethodGet, voiceOutputPath, "", map[string]string{"X-AM-Token": uiSecret})
	if got.code != http.StatusOK || got.body["enabled"] != false || got.body["voice"] != "coral" || got.body["model"] != "gpt-4o-mini-tts" || got.body["speed"] != 1.0 || got.body["available"] != false {
		t.Fatalf("%d %s", got.code, got.raw)
	}
	put := g.mustPut(voiceOutputPath, `{"enabled":true,"voice":"nova","speed":1.25}`)
	want := config.VoiceOutputCfg{Enabled: true, Voice: "nova", Model: "gpt-4o-mini-tts", Speed: 1.25}
	if saved := g.saved().OpenAIAPI.VoiceOutput; saved != want {
		t.Fatalf("saved %+v", saved)
	}
	if !strings.Contains(g.read(g.configPath()), "[openai_api.voice_output]") {
		t.Fatal("voice_output is not in config.toml")
	}
	if shown := g.call(http.MethodGet, voiceOutputPath, "", map[string]string{"X-AM-Token": uiSecret}); shown.raw != put.raw {
		t.Fatalf("PUT %s\nGET %s", put.raw, shown.raw)
	}
}

func TestVoiceOutputRefusesOddValues(t *testing.T) {
	g := newPutRig(t, "")
	before := g.read(g.configPath())
	for body, reason := range map[string]string{
		`{"voice":"robot"}`: "invalid_voice",
		`{"model":"tts-9"}`: "invalid_model",
		`{"speed":0.1}`:     "invalid_speed",
		`{"speed":4.5}`:     "invalid_speed",
	} {
		got := g.put(voiceOutputPath, body)
		if want := map[string]any{"error": "bad_request", "reason": reason}; got.code != http.StatusBadRequest || !reflect.DeepEqual(got.body, want) {
			t.Errorf("%s = %d %s", body, got.code, got.raw)
		}
	}
	asBot := map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": botSecret}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if got := g.call(method, voiceOutputPath, `{"enabled":true}`, asBot); got.code != http.StatusForbidden {
			t.Errorf("%s as a bot = %d %s", method, got.code, got.raw)
		}
	}
	if g.read(g.configPath()) != before {
		t.Fatal("config.toml changed")
	}
}
