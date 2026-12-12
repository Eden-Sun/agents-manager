package voice

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

func TestUpstream429CreditExhaustedIsNotARateLimit(t *testing.T) {
	creditwatch.Clear(creditwatch.ProviderOpenAI)
	defer creditwatch.Clear(creditwatch.ProviderOpenAI)
	req := UpstreamRequest{URL: Endpoint, Key: "k", Body: []byte("x"), ContentType: "multipart/form-data", Timeout: 5 * time.Second}
	body := `{"error":{"code":"credit_balance_exhausted","type":"insufficient_quota","message":"You have no credits remaining."}}`
	port := roundTrip(func(r *http.Request) (*http.Response, error) { return reply(429, body), nil })
	if _, err := req.Send(context.Background(), port); err != ErrNoCredits {
		t.Fatalf("err = %v, want ErrNoCredits", err)
	}
	if creditwatch.Since(creditwatch.ProviderOpenAI) == nil {
		t.Fatal("exhaustion must be recorded")
	}
	rateBody := `{"error":{"code":"rate_limit_exceeded","type":"requests","message":"slow down"}}`
	port = roundTrip(func(r *http.Request) (*http.Response, error) { return reply(429, rateBody), nil })
	if _, err := req.Send(context.Background(), port); err != ErrRateLimited {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	okPort := roundTrip(func(r *http.Request) (*http.Response, error) { return reply(200, `{"text":"好了"}`), nil })
	text, err := req.Send(context.Background(), okPort)
	if err != nil || text != "好了" {
		t.Fatalf("text=%q err=%v", text, err)
	}
	if creditwatch.Since(creditwatch.ProviderOpenAI) != nil {
		t.Fatal("a successful paid request must clear the exhaustion")
	}
}
