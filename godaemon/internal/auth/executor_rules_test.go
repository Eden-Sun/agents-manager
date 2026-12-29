package auth

import (
	"net/http"
	"testing"
)

func TestExecutorRulesAreOpenToTheUserAgmAndFleetOperatorsButDeleteIsNot(t *testing.T) {
	rv, as := scheduleResolver(t)
	open := [][2]string{
		{http.MethodGet, "/api/executor-rules"}, {http.MethodHead, "/api/executor-rules"}, {http.MethodPut, "/api/executor-rules"},
		{http.MethodGet, "/api/executor-rules/preview?project_id=pa"}, {http.MethodGet, "/api/executor-rules/shadow"},
		{http.MethodPut, "/api/executor-rules/shadow/1"}, {http.MethodPost, "/api/executor-rules/order/propose"},
	}
	for _, c := range open {
		for _, id := range []string{"agm", "responder", "operator"} {
			if rec := call(rv, c[0], c[1], as(id)); rec.Code != http.StatusOK {
				t.Errorf("%s %s %s = %d %s, want allowed", id, c[0], c[1], rec.Code, rec.Body)
			}
		}
		for _, id := range []string{"bot-a", "sched-owner", "kid", "agm-kid", "trusted-agm"} {
			if rec := call(rv, c[0], c[1], as(id)); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s %s = %d %s, want forbidden", id, c[0], c[1], rec.Code, rec.Body)
			}
		}
		if rec := call(rv, c[0], c[1], userHeaders()); rec.Code != http.StatusOK {
			t.Errorf("user %s %s = %d", c[0], c[1], rec.Code)
		}
	}
	for _, id := range []string{"agm", "responder", "operator", "bot-a"} {
		if rec := call(rv, http.MethodDelete, "/api/executor-rules", as(id)); rec.Code != http.StatusForbidden {
			t.Errorf("%s DELETE = %d %s, want forbidden", id, rec.Code, rec.Body)
		}
	}
}
