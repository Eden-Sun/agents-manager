package anthropic

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

func oneShot() OneShotRequest {
	return OneShotRequest{Endpoint: OfficialEndpoint, Key: fixtureKey, Timeout: 2 * time.Second, MaxResponseBytes: 64 * 1024, Body: []byte(`{"model":"m","messages":[]}`)}
}

func TestOneShotRejectsBadRequestsBeforeSending(t *testing.T) {
	for name, edit := range map[string]func(*OneShotRequest){
		"沒 key":  func(r *OneShotRequest) { r.Key = "  " },
		"逾時 0":   func(r *OneShotRequest) { r.Timeout = 0 },
		"上限 0":   func(r *OneShotRequest) { r.MaxResponseBytes = 0 },
		"上限過大":   func(r *OneShotRequest) { r.MaxResponseBytes = core.MaxResponseCap + 1 },
		"沒 body": func(r *OneShotRequest) { r.Body = nil },
		"非官方主機":  func(r *OneShotRequest) { r.Endpoint = "https://example.invalid/v1/messages" },
	} {
		c, fake, _ := client(reply(200, nil, textBody(message("m", "x"))))
		r := oneShot()
		edit(&r)
		_, usage, err := c.OneShotWithUsage(context.Background(), r)
		if apiError(t, err).Code != core.CodeInvalidRequest || usage != nil || len(fake.Seen()) != 0 {
			t.Fatal(name, err)
		}
	}
	for name, edit := range map[string]func(*OneShotRequest){
		"上限 1": func(r *OneShotRequest) { r.MaxResponseBytes = 1 },
		"上限剛好": func(r *OneShotRequest) { r.MaxResponseBytes = core.MaxResponseCap },
	} {
		c, fake, _ := client(reply(200, nil, textBody(message("m", "x"))))
		r := oneShot()
		edit(&r)
		_, _, _ = c.OneShotWithUsage(context.Background(), r)
		if len(fake.Seen()) != 1 {
			t.Fatal(name, "邊界值仍要送出")
		}
	}
}

func TestOneShotUsageComesOnlyFromAFailedResponseBody(t *testing.T) {
	big := strings.Repeat("x", errorBodyCap*2)
	c, _, _ := client(reply(200, map[string]string{"content-type": "application/json"}, textBody(message("m", big))))
	got, usage, err := c.OneShotWithUsage(context.Background(), oneShot())
	if err != nil || usage != nil || len(got.Content) != 1 {
		t.Fatal("成功的回應不截斷、不記失敗用量", err, usage)
	}
	for status, body := range map[int]string{
		500: `{"type":"error","usage":{"input_tokens":12,"output_tokens":3}}`,
		429: `{"usage":{"input_tokens":5}}`,
		199: `{"usage":{"input_tokens":7}}`,
	} {
		c, _, _ := client(reply(status, nil, textBody(body)))
		_, usage, err := c.OneShotWithUsage(context.Background(), oneShot())
		u, _ := usage.(map[string]any)
		if err == nil || u["input_tokens"] == nil {
			t.Fatal(status, usage)
		}
	}
	for name, body := range map[string]string{"不是 JSON": "oops", "沒有 usage": `{"error":{}}`, "usage 不是物件": `{"usage":3}`} {
		c, _, _ := client(reply(http.StatusBadGateway, nil, textBody(body)))
		_, usage, err := c.OneShotWithUsage(context.Background(), oneShot())
		if err == nil || usage != nil {
			t.Fatal(name, usage)
		}
	}
}
