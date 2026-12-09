package core

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestSafeLabelPrintsIdentifiersAndLengthsOnly(t *testing.T) {
	cases := map[string]string{
		"response.output_text.delta": `"response.output_text.delta"`,
		"gpt-6-luna":                 `"gpt-6-luna"`,
		"SECRET-UPPER-901":           "<len=16>",
		"has space":                  "<len=9>",
		"":                           "<len=0>",
		strings.Repeat("a", 65):      "<len=65>",
	}
	for in, want := range cases {
		if got := SafeLabel(in); got != want {
			t.Fatalf("SafeLabel(%q) = %s, want %s", in, got, want)
		}
	}
	if got := TypeLabel(""); got != "?" {
		t.Fatalf("TypeLabel(\"\") = %s, want ?", got)
	}
}

func TestEndpointOriginDropsQueryAndCredentials(t *testing.T) {
	if got := EndpointOrigin("https://api.openai.com/v1/responses?key=SECRET-Q-1"); got != "https://api.openai.com" {
		t.Fatalf("origin = %s", got)
	}
	if got := EndpointOrigin("https://user:SECRET-U@host/x"); strings.Contains(got, "SECRET") {
		t.Fatalf("credentials leaked into origin: %s", got)
	}
	if got := EndpointOrigin("::bad::"); got != "<invalid>" {
		t.Fatalf("invalid endpoint = %s", got)
	}
}

func TestCoreTypesNeverPrintSecretsOnAnySurface(t *testing.T) {
	const (
		key      = "sk-test-SENTINEL-CORE-921"
		prompt   = "SECRET-PROMPT-922"
		reply    = "SECRET-REPLY-923"
		query    = "SECRET-QUERY-924"
		system   = "SECRET-SYSTEM-925"
		cursorID = "SECRET-CURSOR-926"
	)
	tr := Transport{Endpoint: "https://api.openai.com/v1/responses?key=" + query, Key: key, Timeout: time.Second, MaxResponseBytes: 1}
	sys := system
	st := State{
		Messages:  []Message{{Role: "user", Content: prompt}},
		Responses: []Response{{Model: "m", StopReason: "end_turn", Content: []any{reply}}},
		System:    &sys,
	}
	msg := Message{Role: "user", Content: prompt}
	resp := Response{Model: "m", StopReason: "end_turn", Content: []any{reply}}
	kind := cursorID
	apiErr := &APIError{Code: CodeHTTP, Status: 400, Kind: &kind}

	var jsonBuf, textBuf bytes.Buffer
	jlog := slog.New(slog.NewJSONHandler(&jsonBuf, nil))
	tlog := slog.New(slog.NewTextHandler(&textBuf, nil))
	for _, l := range []*slog.Logger{jlog, tlog} {
		l.Info("audit", "transport", tr, "state", st, "msg", msg, "resp", resp, "err", apiErr)
	}
	surfaces := map[string]string{
		"fmt":       fmt.Sprintf("%v %+v %#v", tr, tr, tr) + fmt.Sprintf(" %v %#v %v %#v", st, st, msg, resp),
		"slog_json": jsonBuf.String(),
		"slog_text": textBuf.String(),
	}
	for name, text := range surfaces {
		for _, secret := range []string{key, query, prompt, reply, system} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s leaked %q: %s", name, secret, text)
			}
		}
	}
}
