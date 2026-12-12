package claudeapi

import (
	"io"
	"testing"
)

func TestAnthropicCreditBalanceTooLowIsNoCreditsNotGenericRejection(t *testing.T) {
	body := `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`
	if _, _, err := clientWith(fakeReply(400, nil, body)).Send(t.Context(), request()); err == nil || err.Kind != KindNoCredits || err.Status != 400 {
		t.Fatalf("complete: %+v", err)
	}
	stream := StreamingClient{HTTP: wired(400, nil, 0, io.EOF, body)}
	if _, _, err := stream.Send(t.Context(), streamRequest()); err == nil || err.Kind != KindNoCredits || err.Status != 400 {
		t.Fatalf("streaming: %+v", err)
	}
	plain := `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long"}}`
	if _, _, err := clientWith(fakeReply(400, nil, plain)).Send(t.Context(), request()); err == nil || err.Kind != KindRejected {
		t.Fatalf("plain 400: %+v", err)
	}
	streamPlain := StreamingClient{HTTP: wired(400, nil, 0, io.EOF, plain)}
	if _, _, err := streamPlain.Send(t.Context(), streamRequest()); err == nil || err.Kind != KindRejected {
		t.Fatalf("plain streaming 400: %+v", err)
	}
}

func TestOpenAIStreamCreditEventsAreNoCreditsNotRejected(t *testing.T) {
	errorEvent := "event: error\ndata: {\"type\":\"error\",\"sequence_number\":2,\"error\":{\"message\":\"You have no credits remaining.\",\"type\":\"insufficient_quota\",\"param\":null,\"code\":\"credit_balance_exhausted\"}}\n\n"
	failedEvent := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_1\",\"status\":\"failed\",\"error\":{\"type\":\"insufficient_quota\",\"param\":null,\"code\":\"credit_balance_exhausted\",\"message\":\"You have no credits remaining.\"}}}\n\n"
	for name, wire := range map[string]string{"error event": openAIStart + errorEvent, "response.failed": openAIStart + failedEvent} {
		_, _, err := OpenAIClient{HTTP: wired(200, nil, 0, io.EOF, wire)}.Send(t.Context(), openAIRequest())
		if err == nil || err.Kind != KindNoCredits || err.Status != 429 {
			t.Errorf("%s: %+v, want kind=no_credits status=429", name, err)
		}
	}
}
