package voice

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type lagCtx struct {
	context.Context
	deadline time.Time
}

func (c lagCtx) Deadline() (time.Time, bool) { return c.deadline, true }

func (c lagCtx) Err() error { return nil }

type testFormat struct{}

func (testFormat) Filename() string { return "audio.wav" }

func (testFormat) Mime() string { return "audio/wav" }

type timeoutPort struct{}

func (timeoutPort) PortMode() ports.Mode { return ports.ModeLive }

func (timeoutPort) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("read tcp: unreachable")
}

func TestAnUpstreamCutShortAtItsDeadlineIsATimeout(t *testing.T) {
	up, err := NewUpstreamRequest("https://upstream.test/v1", "k", []byte("audio"), testFormat{}, nil, LanguageZhTW)
	if err != nil {
		t.Fatal(err)
	}
	ctx := lagCtx{Context: context.Background(), deadline: time.Now().Add(-time.Millisecond)}
	if _, err := up.Send(ctx, timeoutPort{}); err != ErrTimeout {
		t.Fatalf("err = %v, want ErrTimeout for a request cut short by its deadline", err)
	}
}
