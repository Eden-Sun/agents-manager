package voice

import (
	"context"
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

type openaiSpendCapture struct {
	providers []string
	seconds   []*float64
	uncertain []string
	records   int
}

func (c *openaiSpendCapture) Record(context.Context, string, string, *claudeapi.Usage) {
	c.records++
}

func (c *openaiSpendCapture) RecordProvider(_ context.Context, useCase, provider, model string, usage *claudeapi.Usage) {
	c.providers = append(c.providers, useCase+"|"+provider+"|"+model)
	if usage == nil {
		c.seconds = append(c.seconds, nil)
		return
	}
	c.seconds = append(c.seconds, usage.AudioSeconds)
}

func (c *openaiSpendCapture) RecordUncertain(_ context.Context, useCase, provider, model string) {
	c.uncertain = append(c.uncertain, useCase+"|"+provider+"|"+model)
}

func openAISpendService(t *testing.T, st Settings, openaiFn, geminiFn func(*http.Request) (*http.Response, error)) (*Service, *openaiSpendCapture) {
	t.Helper()
	c := &fallbackCounter{}
	s, _ := fallbackService(t, st, nil, routingPort(c, openaiFn, geminiFn))
	cap := &openaiSpendCapture{}
	s.Spend = cap
	return s, cap
}

func TestOpenAIVoiceDurationRecordedOnce(t *testing.T) {
	s, cap := openAISpendService(t, Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false},
		func(*http.Request) (*http.Response, error) {
			return reply(200, `{"text":"你好","usage":{"seconds":12.5,"type":"duration"}}`), nil
		}, nil)
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "你好" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if len(cap.providers) != 1 || cap.providers[0] != "voice_input|openai|gpt-transcribe" {
		t.Fatalf("providers=%v", cap.providers)
	}
	if cap.seconds[0] == nil || *cap.seconds[0] != 12.5 {
		t.Fatalf("seconds=%v", cap.seconds)
	}
	if len(cap.uncertain) != 0 || cap.records != 0 {
		t.Fatalf("uncertain=%v records=%d, want none", cap.uncertain, cap.records)
	}
}

func TestOpenAIVoiceMissingUsageIsUncertain(t *testing.T) {
	for _, body := range []string{
		`{"text":"你好"}`,
		`{"text":"你好","usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12,"type":"tokens"}}`,
	} {
		s, cap := openAISpendService(t, Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false},
			func(*http.Request) (*http.Response, error) { return reply(200, body), nil }, nil)
		r := transcribe(s, testID, fixture(t, "short.ogg"))
		if r.Err != nil {
			t.Fatalf("body=%s err=%v", body, r.Err)
		}
		if len(cap.providers) != 0 || len(cap.uncertain) != 1 || cap.uncertain[0] != "voice_input|openai|gpt-transcribe" {
			t.Fatalf("body=%s providers=%v uncertain=%v", body, cap.providers, cap.uncertain)
		}
	}
}

func TestOpenAIVoiceUnparsableSuccessIsUncertain(t *testing.T) {
	s, cap := openAISpendService(t, Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false},
		func(*http.Request) (*http.Response, error) { return reply(200, `not json`), nil }, nil)
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err == nil {
		t.Fatalf("result=%+v, want error", r.Transcript)
	}
	if len(cap.uncertain) != 1 || len(cap.providers) != 0 {
		t.Fatalf("providers=%v uncertain=%v, want one uncertain", cap.providers, cap.uncertain)
	}
}

func TestOpenAIVoiceHTTPErrorRecordsNothing(t *testing.T) {
	s, cap := openAISpendService(t, Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false},
		func(*http.Request) (*http.Response, error) {
			return reply(400, `{"error":{"message":"bad audio"}}`), nil
		}, nil)
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err == nil {
		t.Fatalf("result=%+v, want error", r.Transcript)
	}
	if len(cap.providers) != 0 || len(cap.uncertain) != 0 {
		t.Fatalf("providers=%v uncertain=%v, want nothing recorded", cap.providers, cap.uncertain)
	}
}

func transcribeDur(s *Service, id string, audio []byte, durationMs int64) Result {
	a, keywords, early := s.Admit(context.Background(), botID, botName, projName, id, audio)
	if early != nil {
		return *early
	}
	return s.Run(context.Background(), a, audio, keywords, durationMs)
}

const tokensUsageBody = `{"text":"你好","usage":{"type":"tokens","input_tokens":120,"input_token_details":{"audio_tokens":100,"text_tokens":20},"output_tokens":5,"total_tokens":125}}`

func TestOpenAIVoiceTokensUsageUsesClientDuration(t *testing.T) {
	s, cap := openAISpendService(t, Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false},
		func(*http.Request) (*http.Response, error) { return reply(200, tokensUsageBody), nil }, nil)
	r := transcribeDur(s, testID, fixture(t, "short.ogg"), 12500)
	if r.Err != nil || r.Transcript.Text != "你好" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if len(cap.providers) != 1 || cap.seconds[0] == nil || *cap.seconds[0] != 12.5 {
		t.Fatalf("providers=%v seconds=%v, want one priced record at 12.5s", cap.providers, cap.seconds)
	}
	if len(cap.uncertain) != 0 {
		t.Fatalf("uncertain=%v, want none", cap.uncertain)
	}
}

func TestOpenAIVoiceTokensUsageWithoutUsableDurationIsUncertain(t *testing.T) {
	for _, ms := range []int64{0, -5, 120_000} {
		s, cap := openAISpendService(t, Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false},
			func(*http.Request) (*http.Response, error) { return reply(200, tokensUsageBody), nil }, nil)
		r := transcribeDur(s, testID, fixture(t, "short.ogg"), ms)
		if r.Err != nil {
			t.Fatalf("ms=%d err=%v", ms, r.Err)
		}
		if len(cap.providers) != 0 || len(cap.uncertain) != 1 {
			t.Fatalf("ms=%d providers=%v uncertain=%v, want one uncertain", ms, cap.providers, cap.uncertain)
		}
	}
}

func TestOpenAIVoiceSecondsWinsOverClientDuration(t *testing.T) {
	s, cap := openAISpendService(t, Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false},
		func(*http.Request) (*http.Response, error) {
			return reply(200, `{"text":"你好","usage":{"seconds":3,"type":"duration"}}`), nil
		}, nil)
	r := transcribeDur(s, testID, fixture(t, "short.ogg"), 12500)
	if r.Err != nil {
		t.Fatalf("err=%v", r.Err)
	}
	if len(cap.providers) != 1 || cap.seconds[0] == nil || *cap.seconds[0] != 3 {
		t.Fatalf("providers=%v seconds=%v, want server seconds (3)", cap.providers, cap.seconds)
	}
}

func TestOpenAIVoiceRetryCountsEachBilledAttemptOnce(t *testing.T) {
	c := &fallbackCounter{}
	s, _ := fallbackService(t, Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false}, nil,
		routingPort(c, func(*http.Request) (*http.Response, error) {
			return reply(200, `{"text":"你好","usage":{"seconds":12.5,"type":"duration"}}`), nil
		}, nil))
	cap := &openaiSpendCapture{}
	s.Spend = cap
	audio := fixture(t, "short.ogg")
	if r := transcribe(s, testID, audio); r.Err != nil {
		t.Fatalf("first err=%v", r.Err)
	}
	if r := transcribe(s, testID, audio); r.Err != nil {
		t.Fatalf("same-id retry err=%v", r.Err)
	}
	if c.openai.Load() != 1 || len(cap.providers) != 1 {
		t.Fatalf("same-id retry: upstream=%d records=%d, want 1/1", c.openai.Load(), len(cap.providers))
	}
	otherID := "123e4567-e89b-12d3-a456-426614174001"
	if r := transcribe(s, otherID, audio); r.Err != nil {
		t.Fatalf("new-id retry err=%v", r.Err)
	}
	if c.openai.Load() != 2 || len(cap.providers) != 2 {
		t.Fatalf("new-id retry: upstream=%d records=%d, want 2/2 (each billed attempt once)", c.openai.Load(), len(cap.providers))
	}
}

func TestOpenAIVoiceRecordedOnceWhenItIsTheBackup(t *testing.T) {
	s, cap := openAISpendService(t, Settings{Enabled: true, Provider: ProviderGemini, Backup: true},
		func(*http.Request) (*http.Response, error) {
			return reply(200, `{"text":"備援","usage":{"seconds":3,"type":"duration"}}`), nil
		},
		func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil })
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "備援" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if len(cap.providers) != 1 || len(cap.uncertain) != 0 {
		t.Fatalf("providers=%v uncertain=%v, want exactly one priced record", cap.providers, cap.uncertain)
	}
}

func TestClientDurationAcceptsRecorderStoppingAtTheLimit(t *testing.T) {
	for ms, want := range map[int64]float64{59_900: 59.9, 60_000: 60, 60_240: 60, 65_000: 60} {
		if got := clientDurationSeconds(ms); got == nil || *got != want {
			t.Fatalf("%d ms: got %v, want %v", ms, got, want)
		}
	}
	if got := clientDurationSeconds(65_001); got != nil {
		t.Fatalf("over the slack must be rejected, got %v", *got)
	}
}

func TestTimedOutOrUnconfirmedPrimaryRecordsUncertainAndBackupRecordsOnce(t *testing.T) {
	s1, cap1 := openAISpendService(t, Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true},
		func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded },
		func(*http.Request) (*http.Response, error) {
			return reply(200, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"備援文字"}]}}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":5}}`), nil
		})
	r1 := transcribe(s1, testID, fixture(t, "short.ogg"))
	if r1.Err != nil || r1.Transcript.Text != "備援文字" {
		t.Fatalf("openai timeout fallback: result=%+v err=%v", r1.Transcript, r1.Err)
	}
	if len(cap1.uncertain) != 1 || cap1.uncertain[0] != "voice_input|openai|gpt-transcribe" || cap1.records != 1 {
		t.Fatalf("openai timeout fallback: uncertain=%v records=%d, want [voice_input|openai|gpt-transcribe] and 1", cap1.uncertain, cap1.records)
	}

	s2, cap2 := openAISpendService(t, Settings{Enabled: true, Provider: ProviderGemini, Backup: true},
		func(*http.Request) (*http.Response, error) {
			return reply(200, `{"text":"備援","usage":{"seconds":4,"type":"duration"}}`), nil
		},
		func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })
	r2 := transcribe(s2, testID, fixture(t, "short.ogg"))
	if r2.Err != nil || r2.Transcript.Text != "備援" {
		t.Fatalf("gemini timeout fallback: result=%+v err=%v", r2.Transcript, r2.Err)
	}
	if len(cap2.uncertain) != 1 || cap2.uncertain[0] != "voice_input|gemini|"+GeminiVoiceModel || len(cap2.providers) != 1 {
		t.Fatalf("gemini timeout fallback: uncertain=%v providers=%v, want [voice_input|gemini|%s] and 1", cap2.uncertain, cap2.providers, GeminiVoiceModel)
	}
}
