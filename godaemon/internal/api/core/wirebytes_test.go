package core

import (
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func wantBytes(t *testing.T, name string, got interface {
	Result() *http.Response
}, status int, body string) {
	t.Helper()
	res := got.Result()
	raw := make([]byte, 0, 256)
	buf := make([]byte, 256)
	for {
		n, err := res.Body.Read(buf)
		raw = append(raw, buf[:n]...)
		if err != nil {
			break
		}
	}
	if res.StatusCode != status || string(raw) != body {
		t.Fatalf("%s: got %d % x\nwant %d % x", name, res.StatusCode, raw, status, []byte(body))
	}
}

func TestAnEmptyUpstreamMessageStaysEmptyLikeRust(t *testing.T) {
	const want = `{"error":"upstream","message":""}`
	empty := &ports.LcError{Kind: ports.LcUpstream}

	e, _ := routedEnv(t)
	e.userBot("b1", "alfa")
	e.cfg.err = empty
	wantBytes(t, "PATCH bot", send(http.MethodPatch, "/api/bots/b1", `{"autostart":false}`, userHeaders()), http.StatusBadGateway, want)

	e, _ = routedEnv(t)
	e.userBot("b1", "alfa")
	e.del.guardErr = empty
	wantBytes(t, "DELETE bot", send(http.MethodDelete, "/api/bots/b1", "", userHeaders()), http.StatusBadGateway, want)
	wantBytes(t, "DELETE project", send(http.MethodDelete, "/api/projects/p1", "", userHeaders()), http.StatusBadGateway, want)

	routedEnv(t)
	cur := *runtime.Load()
	cur.Stop = &fakes{err: empty}
	runtime.Store(&cur)
	wantBytes(t, "POST stop (#2502)", send(http.MethodPost, "/api/bots/b1/stop", "", userHeaders()), http.StatusBadGateway, want)
}

func TestLineAndParagraphSeparatorsAreWrittenRawLikeSerdeJSON(t *testing.T) {
	e, _ := routedEnv(t)
	e.userBot("b1", "alfa")
	e.lifecycle()
	wantBytes(t, "POST start (#2501)", send(http.MethodPost, "/api/bots/b1/start?resume=q%E2%80%A8z", "", userHeaders()), http.StatusBadRequest,
		"{\"error\":\"bad_request\",\"message\":\"unknown resume mode `q z` (only `native`, `fresh`, or `fork`)\"}")

	cur := *runtime.Load()
	f := &fakes{withdrawn: start.WithdrawnPrompt{Text: "a b c"}}
	cur.Withdraw = f
	runtime.Store(&cur)
	wantBytes(t, "POST withdraw (#2502 success)", send(http.MethodPost, "/api/turns/t1/withdraw", "", userHeaders()), http.StatusOK,
		"{\"attachments\":[],\"text\":\"a b c\"}")
	f.err = bad("x y")
	wantBytes(t, "POST withdraw (#2502 error)", send(http.MethodPost, "/api/turns/t1/withdraw", "", userHeaders()), http.StatusBadRequest,
		"{\"error\":\"bad_request\",\"message\":\"x y\"}")
}

func TestAbortFieldsFollowRustsSortedJSONOrder(t *testing.T) {
	routedEnv(t)
	cur := *runtime.Load()
	f := &fakes{}
	cur.Stop = f
	runtime.Store(&cur)
	f.abort = stop.AbortResult{Aborted: []ports.TurnID{"t1"}, KeysSent: true}
	wantBytes(t, "abort key_error null", send(http.MethodPost, "/api/bots/b1/abort", "", userHeaders()), http.StatusOK,
		`{"aborted":["t1"],"key_error":null,"keys_sent":true}`)
	msg := "pane gone\u2028x"
	f.abort = stop.AbortResult{KeyError: &msg}
	wantBytes(t, "abort key_error set", send(http.MethodPost, "/api/bots/b1/abort", "", userHeaders()), http.StatusOK,
		"{\"aborted\":[],\"key_error\":\"pane gone\u2028x\",\"keys_sent\":false}")
}
