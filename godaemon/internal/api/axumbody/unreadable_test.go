package axumbody

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func (brokenBody) Close() error { return nil }

func brokenRequest() *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/anything", nil)
	r.Body = brokenBody{}
	r.Header.Set("Content-Type", "application/json")
	return r
}

func configure(t *testing.T, live bool) *int {
	t.Helper()
	forwarded := 0
	deps.Configure(deps.Deps{Live: live, Upstream: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		forwarded++
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	return &forwarded
}

func wantBufferFailure(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusBadRequest || out["error"] != "bad_request" || out["message"] != unreadableMessage {
		t.Fatalf("code %d body %s", w.Code, w.Body.String())
	}
}

func TestAnUnreadableBodyIsRefusedLikeAxumInLiveInsteadOfForwarded(t *testing.T) {
	forwarded := configure(t, true)

	r := brokenRequest()
	err := Decode(r, &struct{}{})
	if !errors.Is(err, axumjson.ErrBodyUnread) {
		t.Fatalf("Decode = %v", err)
	}
	w := httptest.NewRecorder()
	if !Refuse(w, r, err) {
		t.Fatal("Refuse did not answer")
	}
	wantBufferFailure(t, w)

	w = httptest.NewRecorder()
	if Read(w, brokenRequest(), &struct{}{}) {
		t.Fatal("Read accepted an unreadable body")
	}
	wantBufferFailure(t, w)

	w = httptest.NewRecorder()
	Unreadable(w, brokenRequest())
	wantBufferFailure(t, w)
	if *forwarded != 0 {
		t.Fatalf("forwarded %d requests", *forwarded)
	}
}

func TestAnUnreadableBodyStillGoesUpstreamOutsideLive(t *testing.T) {
	forwarded := configure(t, false)
	w := httptest.NewRecorder()
	if Read(w, brokenRequest(), &struct{}{}) || w.Code != http.StatusTeapot || *forwarded != 1 {
		t.Fatalf("code %d forwarded %d", w.Code, *forwarded)
	}
}
