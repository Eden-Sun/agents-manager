package axumjson_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
)

func TestJsonRejectsABodyOverTheAxumBufferLimit(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(strings.Repeat(" ", 2<<20)+" "))
	r.Header.Set("Content-Type", "application/json")
	rej, err := axumjson.Read(r, new(basicIn))
	if err != nil || rej.Status != http.StatusRequestEntityTooLarge || rej.Message != "Failed to buffer the request body: length limit exceeded" {
		t.Fatalf("rejection=%+v err=%v", rej, err)
	}
}

type interruptedJSONBody struct {
	calls  int
	closed bool
	err    error
}

func (b *interruptedJSONBody) Read(p []byte) (int, error) {
	b.calls++
	if b.calls == 1 {
		return copy(p, `{"name":`), b.err
	}
	return 0, io.EOF
}

func (b *interruptedJSONBody) Close() error {
	b.closed = true
	return nil
}

func TestAnInterruptedJsonReadRestoresThePrefixForUpstream(t *testing.T) {
	wire := &interruptedJSONBody{err: errors.New("client disconnected")}
	r := httptest.NewRequest(http.MethodPost, "/api/test", wire)
	r.Header.Set("Content-Type", "application/json")
	rej, err := axumjson.Read(r, new(basicIn))
	if !errors.Is(err, wire.err) || rej.Status != 0 || wire.calls != 1 {
		t.Fatalf("rejection=%+v error=%v reads=%d", rej, err, wire.calls)
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil || string(raw) != `{"name":` || wire.calls != 2 {
		t.Fatalf("replayed body=%q error=%v reads=%d", raw, err, wire.calls)
	}
	if err := r.Body.Close(); err != nil || !wire.closed {
		t.Fatalf("original body closed=%v err=%v", wire.closed, err)
	}
}
