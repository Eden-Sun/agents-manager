package pickrules

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

func orderReply(text string) claudeapi.Reply {
	return claudeapi.Reply{StopReason: "end_turn", Text: text}
}

func TestProposeTheExampleSentence(t *testing.T) {
	model := &fakeModel{reply: orderReply(`{"order":["near_reset","state"],"not_understood":[]}`)}
	got, problem := CompileOrder(context.Background(), model, "快重置的先用，再挑閒置的")
	if problem != "" || !slices.Equal(got.Order, []string{config.PickRuleNearReset, config.PickRuleState}) || len(got.NotUnderstood) != 0 {
		t.Fatalf("%q %+v", problem, got)
	}
	system := *model.got.System
	for _, name := range config.PickRuleNames {
		if !strings.Contains(system, "- "+name+": ") {
			t.Fatal("system prompt misses", name)
		}
	}
	if !strings.Contains(model.got.Prompt, `"快重置的先用，再挑閒置的"`) || model.got.UseCase != UseCase {
		t.Fatalf("%q %q", model.got.Prompt, model.got.UseCase)
	}
	if !slices.Equal(schemaNames(t, model.got.Format), config.PickRuleNames) {
		t.Fatal("schema enum is not the six names")
	}
}

func schemaNames(t *testing.T, format any) []string {
	t.Helper()
	props := format.(map[string]any)["properties"].(map[string]any)
	items := props["order"].(map[string]any)["items"].(map[string]any)
	var out []string
	for _, v := range items["enum"].([]any) {
		out = append(out, v.(string))
	}
	return out
}

func TestProposeDropsUnknownAndRepeatedNames(t *testing.T) {
	model := &fakeModel{reply: orderReply(`{"order":["queue","bogus","queue","use"],"not_understood":["  "]}`)}
	got, problem := CompileOrder(context.Background(), model, "x")
	if problem != "" || !slices.Equal(got.Order, []string{config.PickRuleQueue, config.PickRuleUse}) || len(got.NotUnderstood) != 0 {
		t.Fatalf("%q %+v", problem, got)
	}
}

func TestProposeNothingLeftIsNotMapped(t *testing.T) {
	model := &fakeModel{reply: orderReply(`{"order":["bogus"],"not_understood":["看心情"]}`)}
	got, problem := CompileOrder(context.Background(), model, "x")
	if problem != ErrNotMapped || len(got.Order) != 0 || !slices.Equal(got.NotUnderstood, []string{"看心情"}) {
		t.Fatalf("%q %+v", problem, got)
	}
}

func TestProposeBadReplyIsBadReply(t *testing.T) {
	for name, reply := range map[string]claudeapi.Reply{
		"not json":      orderReply(`not json`),
		"unknown field": orderReply(`{"order":["use"],"not_understood":[],"extra":1}`),
		"wrong type":    orderReply(`{"order":"use","not_understood":[]}`),
		"not end_turn":  {StopReason: "max_tokens", Text: `{"order":["use"],"not_understood":[]}`},
	} {
		_, problem := CompileOrder(context.Background(), &fakeModel{reply: reply}, "x")
		if problem != ErrBadReply {
			t.Fatal(name, problem)
		}
	}
}

func TestProposePassesAPIErrorsOn(t *testing.T) {
	for kind, want := range map[claudeapi.Kind]string{claudeapi.KindDisabled: "disabled", claudeapi.KindBudget: "budget"} {
		_, problem := CompileOrder(context.Background(), &fakeModel{err: &claudeapi.Error{Kind: kind}}, "x")
		if problem != want {
			t.Fatal(kind, problem)
		}
	}
}
