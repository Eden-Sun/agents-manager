package axumbody

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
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

func wantBufferFailure(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusBadRequest || out["error"] != "bad_request" || out["message"] != unreadableMessage {
		t.Fatalf("code %d body %s", w.Code, w.Body.String())
	}
}

func TestAnUnreadableBodyIsRefusedLikeAxumInLiveInsteadOfForwarded(t *testing.T) {
	unhandled := depstest.Live(t, deps.Deps{})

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
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("requests that reached no Go handler: %v", seen)
	}
}

func TestReadAnswersAnUnreadableBodyItselfAndReportsFailure(t *testing.T) {
	unhandled := depstest.Live(t, deps.Deps{})
	w := httptest.NewRecorder()
	if Read(w, brokenRequest(), &struct{}{}) {
		t.Fatal("Read accepted an unreadable body")
	}
	wantBufferFailure(t, w)
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("requests that reached no Go handler: %v", seen)
	}
}
