package preview

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAnEmptyOrWhitespaceStartBodyIsTheDefaultRequest(t *testing.T) {
	for _, b := range []string{"", "  \n\t"} {
		req, err := ParseStartReq([]byte(b))
		if err != nil || req.Mode != nil || req.Port != nil || req.Dir != nil || req.PID != nil {
			t.Fatalf("%q: %+v %v", b, req, err)
		}
	}
}

func TestAStartBodyThatIsNotJSONIsRefusedAsBad(t *testing.T) {
	if _, err := ParseStartReq([]byte("{")); err == nil {
		t.Fatal("want error")
	}
}

func TestAStartBodyCarriesModePortDirAndPID(t *testing.T) {
	req, err := ParseStartReq([]byte(`{"mode":"attach","port":5180,"dir":"/w","pid":7,"extra":1}`))
	if err != nil || *req.Mode != "attach" || *req.Port != 5180 || *req.Dir != "/w" || *req.PID != 7 {
		t.Fatalf("%+v %v", req, err)
	}
}

func TestLcErrorsRenderLikeTheRustIntoResponse(t *testing.T) {
	cases := []struct {
		e    *ports.LcError
		code int
		key  string
		want any
	}{
		{&ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, 404, "what", "bot"},
		{&ports.LcError{Kind: ports.LcBad, Message: "m"}, 400, "message", "m"},
		{&ports.LcError{Kind: ports.LcUpstream, Message: "u"}, 502, "error", "upstream"},
		{ports.NewLcConflict("not_top_level", nil), 409, "error", "conflict"},
	}
	for _, c := range cases {
		code, body := LcResponse(c.e)
		if code != c.code || body[c.key] != c.want {
			t.Fatalf("%v: %d %v", c.e.Kind, code, body)
		}
	}
}

func TestRetryAfterDefaultsToTenAndNeverDropsBelowOne(t *testing.T) {
	if retryAfter(nil) != 10 || retryAfter(map[string]any{"retry_after_secs": int64(0)}) != 1 || retryAfter(map[string]any{"retry_after_secs": float64(30)}) != 30 {
		t.Fatal("retry_after_secs mapping")
	}
}

func TestWriteErrRendersEveryErrorLikeRust(t *testing.T) {
	cases := []struct {
		err   error
		code  int
		body  string
		retry string
	}{
		{&ports.LcError{Kind: ports.LcConflict}, 409, `{}`, ""},
		{errors.New("disk on fire"), 502, `{"error":"upstream","message":"disk on fire"}`, ""},
		{&ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"retry_after_secs": int64(3)}}, 503, `{"retry_after_secs":3}`, "3"},
		{&ports.LcError{Kind: ports.LcUnavailable}, 503, `{}`, "10"},
		{&ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, 404, `{"error":"not_found","what":"bot"}`, ""},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		writeErr(w, c.err)
		if w.Code != c.code || strings.TrimSpace(w.Body.String()) != c.body || w.Header().Get("Retry-After") != c.retry {
			t.Fatalf("%v: %d %q retry=%q", c.err, w.Code, w.Body, w.Header().Get("Retry-After"))
		}
	}
}
