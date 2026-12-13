package httpx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestWriteErrAnswers(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		retry  string
		body   string
	}{
		{"plain error is upstream", errors.New("boom"), http.StatusBadGateway, "", `{"error":"upstream","message":"boom"}`},
		{"refused body", &axumjson.Refused{Rejection: axumjson.Rejection{Status: http.StatusBadRequest, Message: "bad json"}}, http.StatusBadRequest, "", `{"error":"bad_request","message":"bad json"}`},
		{"not found", &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}, http.StatusNotFound, "", `{"error":"not_found","what":"bot"}`},
		{"bad", &ports.LcError{Kind: ports.LcBad, Message: "x"}, http.StatusBadRequest, "", `{"error":"bad_request","message":"x"}`},
		{"unavailable default retry", &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "unavailable"}}, http.StatusServiceUnavailable, "10", `{"error":"unavailable"}`},
		{"unavailable int64 retry floored", &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"retry_after_secs": int64(0)}}, http.StatusServiceUnavailable, "1", `{"retry_after_secs":0}`},
		{"unavailable int retry ignored", &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"retry_after_secs": 5}}, http.StatusServiceUnavailable, "10", `{"retry_after_secs":5}`},
		{"conflict keeps body", &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{"error": "conflict"}}, http.StatusConflict, "", `{"error":"conflict"}`},
		{"nil body is null", &ports.LcError{Kind: ports.LcForbidden}, http.StatusForbidden, "", `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			WriteErr(rec, tc.err, "test")
			if rec.Code != tc.status || rec.Header().Get("Retry-After") != tc.retry || rec.Body.String() != tc.body {
				t.Fatalf("got %d retry=%q %q", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
			}
		})
	}
}
