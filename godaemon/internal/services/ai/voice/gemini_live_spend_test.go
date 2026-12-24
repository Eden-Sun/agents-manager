package voice

import (
	"context"
	"errors"
	"testing"
)

func TestALiveSessionThatEndsWithoutTextStillRecordsWhatItUsed(t *testing.T) {
	conn := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":7,"thoughtsTokenCount":3}}`,
	}}
	spend := &liveSpend{}
	_, err := liveService(conn, spend).StreamLive(context.Background(), "audio/webm", nil, liveChunks([]byte("chunk")))
	if !errors.Is(err, ErrLiveUnavailable) {
		t.Fatalf("no text is still unavailable: %v", err)
	}
	if len(spend.rows) != 1 || spend.rows[0] != (liveSpendRow{useCase: "voice_input", model: GeminiLiveVoiceModel, in: 100, out: 10}) {
		t.Fatalf("spend = %+v", spend.rows)
	}
}
