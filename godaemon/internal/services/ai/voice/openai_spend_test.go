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
