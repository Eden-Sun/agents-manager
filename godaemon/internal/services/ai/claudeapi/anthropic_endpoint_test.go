package claudeapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestAnthropicKeyIsNeverSentToAnEndpointThatIsNotHTTPSWithoutCredentials(t *testing.T) {
	for _, endpoint := range []string{
		"http://api.anthropic.com/v1/messages",
		"http://gateway.example.test/v1/messages",
		"http://127.0.0.1:9/v1/messages",
		"https://user:pw@gateway.example.test/v1/messages",
		"ftp://gateway.example.test/v1/messages",
		"gateway.example.test/v1/messages",
		"",
	} {
		fake := fakeReply(200, nil, okBody)
		r := request()
		r.Endpoint = endpoint
		if _, _, err := clientWith(fake).Send(context.Background(), r); err == nil || err.Kind != KindBadConfig {
			t.Fatalf("%q: error = %+v, want bad_config", endpoint, err)
		}
		if n := len(fake.Seen()); n != 0 {
			t.Fatalf("%q: %d request(s) left the daemon with the key", endpoint, n)
		}
		stream := &portstest.FakeAPIHTTP{Handle: fake.Handle}
		r.Stream = true
		if _, _, err := (StreamingClient{HTTP: stream}).Send(context.Background(), r); err == nil || err.Kind != KindBadConfig {
			t.Fatalf("stream %q: error = %+v, want bad_config", endpoint, err)
		}
		if n := len(stream.Seen()); n != 0 {
			t.Fatalf("stream %q: %d request(s) left the daemon with the key", endpoint, n)
		}
	}
}

func TestTheLiveTransportDoesNotFollowARedirectWithTheKey(t *testing.T) {
	var leaked int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked++
	}))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/messages", http.StatusFound)
	}))
	defer first.Close()
	header := http.Header{}
	header.Set("X-Api-Key", "k")
	res, err := post(context.Background(), core.NewLiveHTTP(), first.URL+"/v1/messages", []byte("{}"), header)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusFound || leaked != 0 {
		t.Fatalf("status %d, key reached the redirect target %d time(s)", res.StatusCode, leaked)
	}
}
