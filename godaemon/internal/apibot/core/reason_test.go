package core

import (
	"strings"
	"testing"
)

func strp(s string) *string { return &s }

func TestHTTPFailureReasonNamesTheStatusAndOnlyTheScrubbedFields(t *testing.T) {
	reason := FormatHTTPFailureReason(400, strp("invalid_request_error"), strp("prompt is too long"), strp("req_test_400_xyz"))
	want := `api_http_400:{"message":"prompt is too long","request_id":"req_test_400_xyz","type":"invalid_request_error"}`
	if reason != want {
		t.Fatalf("reason = %s, want %s", reason, want)
	}
	expl := FailureExplanation(reason)
	for _, part := range []string{"invalid_request_error", "prompt is too long", "req_test_400_xyz"} {
		if !strings.Contains(expl, part) {
			t.Fatalf("explanation misses %q: %s", part, expl)
		}
	}
}

func TestHTTPFailureReasonWithoutDetailIsStatusOnlyAndExplainedAsSuch(t *testing.T) {
	reason := FormatHTTPFailureReason(502, nil, nil, nil)
	if reason != "api_http_502" {
		t.Fatalf("reason = %s", reason)
	}
	if got := FailureExplanation(reason); got != "Anthropic API 回了錯誤狀態碼（HTTP 502）。" {
		t.Fatalf("explanation = %s", got)
	}
}

func TestStreamAbortReasonIsDistinctFromHTTPStatusAndExplained(t *testing.T) {
	reason := FormatStreamAbortReason(strp("overloaded_error"), strp("Overloaded"))
	if !strings.HasPrefix(reason, "api_stream_aborted:") || strings.HasPrefix(reason, "api_http_") {
		t.Fatalf("reason = %s", reason)
	}
	expl := FailureExplanation(reason)
	for _, part := range []string{"串流中途", "overloaded_error", "Overloaded", "計費"} {
		if !strings.Contains(expl, part) {
			t.Fatalf("explanation misses %q: %s", part, expl)
		}
	}
	if !strings.Contains(FailureExplanation("api_stream_aborted"), "串流中途") {
		t.Fatal("bare stream abort reason must still be explained")
	}
}

func TestInvalidResponseDetailIsExplainedToTheUser(t *testing.T) {
	cases := map[string]string{
		"api_invalid_response:untrusted_usage: cache_creation 細項總和 (50+40) 與 cache_creation_input_tokens (100) 不符": "API 回應的用量欄位無法驗證：cache_creation 細項總和 (50+40) 與 cache_creation_input_tokens (100) 不符，已停止。",
		"api_invalid_response:content: too many tool calls: 35":                                                    "API 回應的內容無法驗證：too many tool calls: 35，已停止。",
		"api_invalid_response:something_unexpected":                                                                "API 回應無法驗證：something_unexpected，已停止。",
		"api_invalid_response": "收到無法驗證的回應（用量或內容不合規則），已停止。",
	}
	for reason, want := range cases {
		if got := FailureExplanation(reason); got != want {
			t.Fatalf("%s:\n got %s\nwant %s", reason, got, want)
		}
	}
}

func TestTurnTimeoutNamesTheLimitAndWhereToChangeIt(t *testing.T) {
	text := FailureExplanation("turn_timeout:1800")
	if !strings.Contains(text, "1800") || !strings.Contains(text, "claude-api") {
		t.Fatal(text)
	}
}

func TestAPIErrorReasonMapsEachCodeToItsStableReason(t *testing.T) {
	cases := []struct {
		err  APIError
		want string
	}{
		{APIError{Code: CodeRateLimited}, "api_rate_limited"},
		{APIError{Code: CodeTimeout}, "api_timeout"},
		{APIError{Code: CodeTransportUnknown}, "api_transport_unknown"},
		{APIError{Code: CodeTooLarge}, "api_invalid_response"},
		{APIError{Code: CodeInvalidResponse}, "api_invalid_response"},
		{APIError{Code: CodeInvalidResponseDetail, Detail: "content: x"}, "api_invalid_response:content: x"},
		{APIError{Code: CodeInvalidRequest}, "api_invalid_request"},
		{APIError{Code: CodeCancelled}, "api_invalid_request"},
		{APIError{Code: CodeHTTP, Status: 429, Kind: strp("rate_limit_error")}, `api_http_429:{"message":null,"request_id":null,"type":"rate_limit_error"}`},
		{APIError{Code: CodeHTTP, Status: 500}, "api_http_500"},
		{APIError{Code: CodeStreamAborted}, "api_stream_aborted"},
	}
	for _, c := range cases {
		if got := APIErrorReason(c.err); got != c.want {
			t.Fatalf("code %d: got %s want %s", c.err.Code, got, c.want)
		}
	}
}

func TestEveryStableReasonHasAnExplanationOtherThanUnknown(t *testing.T) {
	for reason := range explanations {
		if FailureExplanation(reason) == "原因未知。" {
			t.Fatalf("%s falls through to the unknown explanation", reason)
		}
	}
}
