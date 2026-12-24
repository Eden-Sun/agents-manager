package schedules

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

type p15Settings struct {
	plan claudeapi.Plan
	ok   bool
}

func (s p15Settings) Use(context.Context, string) (claudeapi.Plan, bool) { return s.plan, s.ok }

type p15Keys struct{ missing bool }

func (k p15Keys) ReadKey(context.Context, string) (string, error) {
	if k.missing {
		return "", errors.New("fake missing key")
	}
	return "fake-key", nil
}

type p15Model struct {
	calls int
	out   claudeapi.Outcome
	err   *claudeapi.Error
}

func (m *p15Model) Send(_ context.Context, r claudeapi.Request) (claudeapi.Outcome, *claudeapi.Usage, *claudeapi.Error) {
	m.calls++
	return m.out, nil, m.err
}

func TestOutcomeClassificationUsesRulesOrOneFakeModelCall(t *testing.T) {
	enabled := claudeapi.Plan{Enabled: true, MasterEnabled: true, Model: "claude-fake", Effort: "low", KeyFile: "fake", Endpoint: "https://api.anthropic.com/v1/messages", TimeoutMS: 1000}
	for _, tc := range []struct {
		name     string
		settings p15Settings
		missing  bool
		reply    string
		out      claudeapi.Outcome
		err      *claudeapi.Error
		want     string
		calls    int
	}{
		{name: "missing use", settings: p15Settings{}, reply: "已完成", want: "success"},
		{name: "master disabled", settings: p15Settings{claudeapi.Plan{Enabled: true}, true}, reply: "已完成", want: "success"},
		{name: "use disabled", settings: p15Settings{claudeapi.Plan{MasterEnabled: true}, true}, reply: "已完成", want: "success"},
		{name: "key unreadable", settings: p15Settings{enabled, true}, missing: true, reply: "已完成", want: "success"},
		{name: "successful classification", settings: p15Settings{enabled, true}, reply: "已完成", out: claudeapi.Outcome{Text: `{"outcome":"failed"}`, StopReason: "end_turn"}, want: "failed", calls: 1},
		{name: "provider failure", settings: p15Settings{enabled, true}, reply: "已完成", err: &claudeapi.Error{Kind: claudeapi.KindServer}, want: "unknown", calls: 1},
		{name: "non end turn", settings: p15Settings{enabled, true}, reply: "已完成", out: claudeapi.Outcome{Text: `{"outcome":"success"}`, StopReason: "max_tokens"}, want: "unknown", calls: 1},
		{name: "invalid json", settings: p15Settings{enabled, true}, reply: "已完成", out: claudeapi.Outcome{Text: `{`, StopReason: "end_turn"}, want: "unknown", calls: 1},
		{name: "invalid outcome", settings: p15Settings{enabled, true}, reply: "已完成", out: claudeapi.Outcome{Text: `{"outcome":"invented"}`, StopReason: "end_turn"}, want: "unknown", calls: 1},
		{name: "too long", settings: p15Settings{enabled, true}, reply: strings.Repeat("字", 8001), want: "unknown"},
		{name: "exact limit", settings: p15Settings{enabled, true}, reply: strings.Repeat("字", 8000), out: claudeapi.Outcome{Text: `{"outcome":"success"}`, StopReason: "end_turn"}, want: "success", calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &p15Model{out: tc.out, err: tc.err}
			api := &claudeapi.API{Settings: tc.settings, Keys: p15Keys{tc.missing}, Claude: model, Clock: portstest.NewFakeClock(1_700_000_000_000), Ledger: &claudeapi.Ledger{}}
			got := schedcore.Classify(context.Background(), APIModel{API: api}, tc.reply)
			if got != tc.want || model.calls != tc.calls {
				t.Fatalf("classification=%q calls=%d; want=%q calls=%d", got, model.calls, tc.want, tc.calls)
			}
		})
	}
}
