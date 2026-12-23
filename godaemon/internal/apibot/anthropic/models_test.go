package anthropic

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

var _ runaux.ClaudeModelsAPI = ModelsClient{}

func modelsClient(handle func(*http.Request) (*http.Response, error)) (ModelsClient, *portstest.FakeAPIHTTP) {
	fake := &portstest.FakeAPIHTTP{Handle: handle}
	return ModelsClient{HTTP: fake}, fake
}

func TestModelsPageSendsOfficialGetWithKeyAndVersion(t *testing.T) {
	c, fake := modelsClient(reply(200, map[string]string{"content-type": "application/json"}, textBody(`{"data":[{"id":"claude-x"}],"has_more":false}`)))
	raw, err := c.ModelsPage(context.Background(), fixtureKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := fake.Seen()
	if len(seen) != 1 {
		t.Fatalf("want one request, got %d", len(seen))
	}
	if seen[0].Method != http.MethodGet {
		t.Fatalf("method %s", seen[0].Method)
	}
	if seen[0].URL != "https://api.anthropic.com/v1/models?limit=1000" {
		t.Fatalf("url %s", seen[0].URL)
	}
	if got := seen[0].Header.Get("x-api-key"); got != fixtureKey {
		t.Fatalf("x-api-key not sent")
	}
	if got := seen[0].Header.Get("anthropic-version"); got != "2023-06-01" {
		t.Fatalf("anthropic-version %q", got)
	}
	m, ok := raw.(map[string]any)
	if !ok || m["has_more"] != false {
		t.Fatalf("decoded page %#v", raw)
	}
}

func TestModelsPageAddsEscapedAfterCursor(t *testing.T) {
	after := "claude-a b&c"
	c, fake := modelsClient(reply(200, nil, textBody(`{"data":[],"has_more":false}`)))
	if _, err := c.ModelsPage(context.Background(), fixtureKey, &after); err != nil {
		t.Fatal(err)
	}
	want := "https://api.anthropic.com/v1/models?limit=1000&after_id=" + url.QueryEscape(after)
	if got := fake.Seen()[0].URL; got != want {
		t.Fatalf("url %s, want %s", got, want)
	}
}

func TestModelsPageHasThirtySecondDeadline(t *testing.T) {
	var remaining time.Duration
	c, _ := modelsClient(func(req *http.Request) (*http.Response, error) {
		d, ok := req.Context().Deadline()
		if !ok {
			t.Fatal("no deadline on models request")
		}
		remaining = time.Until(d)
		return reply(200, nil, textBody(`{"data":[]}`))(req)
	})
	if _, err := c.ModelsPage(context.Background(), fixtureKey, nil); err != nil {
		t.Fatal(err)
	}
	if remaining <= 29*time.Second || remaining > 30*time.Second {
		t.Fatalf("deadline remaining %s, want about 30s", remaining)
	}
}

func TestModelsPageNonSuccessNamesStatusOnly(t *testing.T) {
	c, _ := modelsClient(reply(401, nil, textBody(`{"error":"bad key `+fixtureKey+`"}`)))
	_, err := c.ModelsPage(context.Background(), fixtureKey, nil)
	if err == nil || err.Error() != "models API 回 HTTP 401" {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), fixtureKey) {
		t.Fatal("error leaks key")
	}
}

func TestModelsPageRedirectIsNotFollowed(t *testing.T) {
	c, fake := modelsClient(func(req *http.Request) (*http.Response, error) {
		h := http.Header{}
		h.Set("Location", "https://evil.example/v1/models")
		return &http.Response{StatusCode: 302, Header: h, Body: textBody("")}, nil
	})
	if _, err := c.ModelsPage(context.Background(), fixtureKey, nil); err == nil || err.Error() != "models API 回 HTTP 302" {
		t.Fatalf("err %v", err)
	}
	if n := len(fake.Seen()); n != 1 {
		t.Fatalf("redirect followed: %d requests", n)
	}
}

func TestModelsPageNonJSONBody(t *testing.T) {
	c, _ := modelsClient(reply(200, nil, textBody("<html>")))
	if _, err := c.ModelsPage(context.Background(), fixtureKey, nil); err == nil || err.Error() != "models 回應不是 JSON" {
		t.Fatalf("err %v", err)
	}
}

func TestModelsPageNilBodyIsNotJSON(t *testing.T) {
	c, _ := modelsClient(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}}, nil
	})
	if _, err := c.ModelsPage(context.Background(), fixtureKey, nil); err == nil || err.Error() != "models 回應不是 JSON" {
		t.Fatalf("err %v", err)
	}
}

func TestModelsPageTransportErrorDropsURL(t *testing.T) {
	c, _ := modelsClient(func(*http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Get", URL: "https://api.anthropic.com/v1/models?limit=1000&key=" + fixtureKey, Err: errors.New("dial failed")}
	})
	_, err := c.ModelsPage(context.Background(), fixtureKey, nil)
	if err == nil || err.Error() != "models 請求失敗：dial failed" {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), "api.anthropic.com") || strings.Contains(err.Error(), fixtureKey) {
		t.Fatal("error leaks url or key")
	}
}

func TestModelsPageCanceledContextFails(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, _ := modelsClient(reply(200, nil, io.NopCloser(strings.NewReader(`{"data":[]}`))))
	if _, err := c.ModelsPage(ctx, fixtureKey, nil); err == nil {
		t.Fatal("canceled context must fail")
	}
}

type endlessBody struct{ produced *int }

func (e endlessBody) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	*e.produced += len(p)
	return len(p), nil
}

func (endlessBody) Close() error { return nil }

func TestModelsPageStopsReadingAnEndlessBody(t *testing.T) {
	produced := 0
	c, _ := modelsClient(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: endlessBody{&produced}}, nil
	})
	if _, err := c.ModelsPage(context.Background(), fixtureKey, nil); err == nil || err.Error() != "models 回應不是 JSON" {
		t.Fatalf("err %v", err)
	}
	if produced > 2*modelsMaxBody {
		t.Fatalf("read %d bytes of an endless body", produced)
	}
}
