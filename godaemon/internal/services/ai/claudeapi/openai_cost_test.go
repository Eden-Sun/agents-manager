package claudeapi

import (
	"context"
	"math"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func TestOpenAIUsageIsPricedOrLeftUnpricedButNeverWrapped(t *testing.T) {
	n, huge := ptr[int64], ptr(int64(math.MaxInt64))
	for name, row := range map[string]struct {
		model string
		u     Usage
		want  int64
		ok    bool
	}{
		"each kind at its own rate, rounded up": {"gpt-6-luna", Usage{InputTokens: n(100), OutputTokens: n(20), CacheCreationInputTokens: n(8), CacheReadInputTokens: n(40)}, 22, true},
		"missing counts are zero":               {"gpt-6-luna", Usage{OutputTokens: n(20)}, 10, true},
		"a cheap call is not free":              {"gpt-6-luna", Usage{InputTokens: n(1), OutputTokens: n(1)}, 1, true},
		"surrounding spaces in the model":       {" gpt-6-luna ", Usage{OutputTokens: n(20)}, 10, true},
		"negative input":                        {"gpt-6-luna", Usage{InputTokens: n(-1), OutputTokens: n(20)}, 0, false},
		"negative output":                       {"gpt-6-luna", Usage{InputTokens: n(100), OutputTokens: n(-1)}, 0, false},
		"negative cache write":                  {"gpt-6-luna", Usage{InputTokens: n(100), CacheCreationInputTokens: n(-1)}, 0, false},
		"negative cache read":                   {"gpt-6-luna", Usage{InputTokens: n(100), CacheReadInputTokens: n(-1)}, 0, false},
		"input counts that do not add up":       {"gpt-6-luna", Usage{InputTokens: huge, CacheCreationInputTokens: huge, CacheReadInputTokens: huge}, 0, false},
		"a price beyond what a ledger holds":    {"gpt-6.2-sol", Usage{OutputTokens: huge}, 0, false},
		"a price only an unsigned count holds":  {"gpt-6.2-sol", Usage{OutputTokens: n(1_000_000_000_000_000_000)}, 0, false},
		"no price table":                        {"gpt-x", Usage{OutputTokens: n(20)}, 0, false},
	} {
		if got, ok := CostMicroUSD(row.model, row.u); got != row.want || ok != row.ok {
			t.Errorf("%s: got %d, %v; want %d, %v", name, got, ok, row.want, row.ok)
		}
	}
}

func TestAnUnpricedOpenAICallIsNotWrittenToTheSpendLog(t *testing.T) {
	dir := t.TempDir()
	log := &SpendLog{Files: localfs.New(), Clock: newAPIClock(), Path: SpendPath(dir)}
	for _, u := range []*Usage{usage(-1, 20), usage(0, 20), nil, usage(0, math.MaxInt64)} {
		log.record(t.Context(), "message_translate", "gpt-6.2-sol", u)
	}
	log.record(t.Context(), "changelog_review", "claude-sonnet-5-5", usage(1_000_000, 0))
	since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
	for provider, want := range map[string]int64{ProviderOpenAI: 200, ProviderAnthropic: 2_000_000} {
		got := ReadProviderSpendSince(t.Context(), localfs.New(), dir, since, provider)
		if len(got) != 1 || got[0].MicroUSD != want {
			t.Errorf("%s: booked %v, want one entry of %d", provider, got, want)
		}
	}
}

func TestGeminiUnpricedCallIsBookedUncertainButOpenAIIsNotWritten(t *testing.T) {
	dir := t.TempDir()
	clock := newAPIClock()
	log := &SpendLog{Files: localfs.New(), Clock: clock, Path: SpendPath(dir)}
	n := ptr[int64]
	usage := &Usage{InputTokens: n(1000), OutputTokens: n(50)}
	log.record(context.Background(), "voice_input", "gemini-9-ultra", usage)
	log.record(context.Background(), "message_translate", "gpt-9-unknown", usage)
	since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
	gemini := ReadProviderSpendSince(context.Background(), localfs.New(), dir, since, ProviderGemini)
	if len(gemini) != 1 || !gemini[0].Uncertain {
		t.Fatalf("gemini entries = %v, want one uncertain entry", gemini)
	}
	openaiEntries := ReadProviderSpendSince(context.Background(), localfs.New(), dir, since, ProviderOpenAI)
	if len(openaiEntries) != 0 {
		t.Fatalf("unpriced openai call must not be written: %v", openaiEntries)
	}
}
func TestTranscriptionDurationIsPricedBySeconds(t *testing.T) {
	sec := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		seconds float64
		want    int64
	}{
		{0, 0},
		{12.5, 938},
		{60, 4500},
	} {
		got, ok := CostMicroUSD(TranscriptionModel, Usage{AudioSeconds: sec(tc.seconds)})
		if !ok || got != tc.want {
			t.Errorf("seconds=%v: got (%d,%v), want (%d,true)", tc.seconds, got, ok, tc.want)
		}
	}
	for _, u := range []Usage{{}, {AudioSeconds: sec(-1)}, {AudioSeconds: sec(2e9)}} {
		if _, ok := CostMicroUSD(TranscriptionModel, u); ok {
			t.Errorf("usage %+v must be unpriced", u)
		}
	}
}

func TestRecordProviderBooksTranscriptionAndUncertain(t *testing.T) {
	dir := t.TempDir()
	log := &SpendLog{Files: localfs.New(), Clock: newAPIClock(), Path: SpendPath(dir)}
	sec := 12.5
	log.RecordProvider(context.Background(), "voice_input", ProviderOpenAI, TranscriptionModel, &Usage{AudioSeconds: &sec})
	log.RecordProvider(context.Background(), "voice_input", ProviderOpenAI, TranscriptionModel, &Usage{})
	log.RecordUncertain(context.Background(), "voice_input", ProviderOpenAI, TranscriptionModel)
	since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
	got := ReadProviderSpendSince(context.Background(), localfs.New(), dir, since, ProviderOpenAI)
	if len(got) != 3 {
		t.Fatalf("openai entries = %v, want 3", got)
	}
	if got[0].Uncertain || got[0].MicroUSD != 938 {
		t.Fatalf("first entry = %+v, want 938 microusd priced", got[0])
	}
	if !got[1].Uncertain || !got[2].Uncertain {
		t.Fatalf("unpriced/uncertain entries = %v, want both uncertain", got[1:])
	}
}
