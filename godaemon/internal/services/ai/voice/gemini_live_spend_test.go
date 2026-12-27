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

func TestALiveSessionThatErrorsAfterUsageStillRecordsWhatItUsed(t *testing.T) {
	connErr := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"usageMetadata":{"promptTokenCount":80,"candidatesTokenCount":6,"thoughtsTokenCount":4}}`,
		`{"error":{"message":"aborted"}}`,
	}}
	spendErr := &liveSpend{}
	_, err := liveService(connErr, spendErr).StreamLive(context.Background(), "audio/webm", nil, liveChunks([]byte("chunk")))
	if !errors.Is(err, ErrLiveUnavailable) {
		t.Fatalf("error after usage is still unavailable: %v", err)
	}
	if len(spendErr.rows) != 1 || spendErr.rows[0] != (liveSpendRow{useCase: "voice_input", model: GeminiLiveVoiceModel, in: 80, out: 10}) {
		t.Fatalf("spend on server error = %+v", spendErr.rows)
	}

	connEOF := &fakeLiveConn{reads: []string{
		`{"setupComplete":{}}`,
		`{"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":2}}`,
	}}
	spendEOF := &liveSpend{}
	_, err = liveService(connEOF, spendEOF).StreamLive(context.Background(), "audio/webm", nil, liveChunks([]byte("chunk")))
	if !errors.Is(err, ErrLiveUnavailable) {
		t.Fatalf("EOF after usage is still unavailable: %v", err)
	}
	if len(spendEOF.rows) != 1 || spendEOF.rows[0] != (liveSpendRow{useCase: "voice_input", model: GeminiLiveVoiceModel, in: 40, out: 2}) {
		t.Fatalf("spend on EOF = %+v", spendEOF.rows)
	}
}
