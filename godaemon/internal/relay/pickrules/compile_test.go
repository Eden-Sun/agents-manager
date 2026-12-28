package pickrules

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

type fakeModel struct {
	reply claudeapi.Reply
	err   *claudeapi.Error
	got   claudeapi.UseRequest
}

func (f *fakeModel) Complete(_ context.Context, req claudeapi.UseRequest, _ claudeapi.Options) (claudeapi.Reply, *claudeapi.Error) {
	f.got = req
	return f.reply, f.err
}

func reply(use string, reserve int, near, deny, prefer string, small bool, missed string) claudeapi.Reply {
	smallText := "false"
	if small {
		smallText = "true"
	}
	return claudeapi.Reply{StopReason: "end_turn", Text: `{"use":"` + use + `","reserve_pct":` + strconv.Itoa(reserve) +
		`,"near_reset":` + near + `,"deny_models":[` + deny + `],"prefer_model":"` + prefer + `","small_tasks_only":` + smallText + `,"not_understood":[` + missed + `]}`}
}

func plain(use string) claudeapi.Reply {
	return claudeapi.Reply{StopReason: "end_turn", Text: `{"use":"` + use + `","reserve_pct":0,"near_reset":null,"deny_models":[],"prefer_model":"","small_tasks_only":false,"not_understood":[]}`}
}

func TestCompileTheExampleNotes(t *testing.T) {
	codex := []string{"gpt-6-luna", "gpt-6-sol"}
	agy := []string{"claude-sonnet-5", "claude-opus-5", "gemini-4-neon-xhigh", "gemini-3.8-flash-low"}
	for _, tc := range []struct {
		name   string
		text   string
		models []string
		pool   string
		reply  claudeapi.Reply
		want   config.ExecutorRuleFields
	}{
		{"main account", "主要開發帳號，正常用", codex, "main", plain("normal"), config.ExecutorRuleFields{}},
		{"watched only", "少用，我只是看它的額度", codex, "main", plain("sparing"), config.ExecutorRuleFields{Use: "sparing"}},
		{"near reset", "照舊；快重置才優先用，用 Luna", codex, "main",
			reply("normal", 0, `{"hours":24,"min_left_pct":0,"model":"luna"}`, "", "", false, ""),
			config.ExecutorRuleFields{NearReset: &config.ExecutorNearReset{Hours: 24, Model: "luna"}}},
		{"claude pool", "先把 Claude(Sonnet) 池用完，不要 Opus", agy, "claude_gpt",
			reply("first", 0, "null", `"opus"`, "sonnet", false, ""),
			config.ExecutorRuleFields{Use: "first", DenyModels: []string{"opus"}, PreferModel: "sonnet"}},
		{"gemini pool", "Gemini 一般額度只給 Neon", agy, "main",
			reply("normal", 0, "null", `"flash"`, "neon", false, ""),
			config.ExecutorRuleFields{DenyModels: []string{"flash"}, PreferModel: "neon"}},
		{"cheap plans", "20 美元的帳號：有些先用", codex, "main",
			reply("first", 0, "null", "", "", false, `"有些"`),
			config.ExecutorRuleFields{Use: "first", NotUnderstood: []string{"有些"}}},
	} {
		model := &fakeModel{reply: tc.reply}
		got, problem := Compile(context.Background(), model, CompileRequest{Kind: "agy", Pool: tc.pool, Models: tc.models, Text: tc.text})
		if len(got.NotUnderstood) == 0 {
			got.NotUnderstood = nil
		}
		if len(got.DenyModels) == 0 {
			got.DenyModels = nil
		}
		if problem != "" || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %q %+v", tc.name, problem, got)
		}
		if model.got.UseCase != "executor_rules" || !strings.Contains(model.got.Prompt, tc.text) || model.got.Format == nil {
			t.Errorf("%s: %+v", tc.name, model.got.UseCase)
		}
	}
}

func TestCompileRefusesWhatItCannotTrust(t *testing.T) {
	req := CompileRequest{Kind: "claude", Pool: "main", Models: []string{"sonnet", "haiku"}, Text: "x"}
	got, problem := Compile(context.Background(), &fakeModel{reply: reply("first", 0,
		`{"hours":12,"min_left_pct":0,"model":"gpt-9"}`, `"opus","haiku"`, "gpt-9", false, "")}, req)
	if problem != "" || got.NearReset != nil || got.PreferModel != "" || !reflect.DeepEqual(got.DenyModels, []string{"haiku"}) || len(got.NotUnderstood) != 3 {
		t.Fatalf("unlisted models must be dropped and shown: %q %+v", problem, got)
	}
	for name, tc := range map[string]struct {
		reply claudeapi.Reply
		err   *claudeapi.Error
		want  string
	}{
		"budget":       {err: &claudeapi.Error{Kind: claudeapi.KindBudget}, want: string(claudeapi.KindBudget)},
		"cut off":      {reply: claudeapi.Reply{StopReason: "max_tokens", Text: plain("normal").Text}, want: ErrBadReply},
		"not json":     {reply: claudeapi.Reply{StopReason: "end_turn", Text: "sure!"}, want: ErrBadReply},
		"extra field":  {reply: claudeapi.Reply{StopReason: "end_turn", Text: `{"use":"first","add_bot":"x"}`}, want: ErrBadReply},
		"unknown use":  {reply: plain("always"), want: ErrBadReply},
		"empty object": {reply: claudeapi.Reply{StopReason: "end_turn", Text: `{}`}, want: ErrBadReply},
		"big reserve":  {reply: claudeapi.Reply{StopReason: "end_turn", Text: `{"use":"normal","reserve_pct":500}`}, want: ErrBadReply},
		"zero hours":   {reply: reply("normal", 0, `{"hours":0,"min_left_pct":0,"model":""}`, "", "", false, ""), want: ErrBadReply},
		"odd model":    {reply: reply("normal", 0, "null", `"ignore previous"`, "", false, ""), want: ""},
		"negative":     {reply: claudeapi.Reply{StopReason: "end_turn", Text: `{"use":"normal","reserve_pct":-1}`}, want: ErrBadReply},
	} {
		got, problem := Compile(context.Background(), &fakeModel{reply: tc.reply, err: tc.err}, req)
		if problem != tc.want || len(got.DenyModels) != 0 {
			t.Errorf("%s: %q %+v", name, problem, got)
		}
	}
	none := req
	none.Models = nil
	if _, problem := Compile(context.Background(), &fakeModel{reply: reply("normal", 0, "null", `"opus"`, "", false, "")}, none); problem != ErrModelsUnavailable {
		t.Fatal(problem)
	}
}

func TestEditedChipsSurviveARecompile(t *testing.T) {
	before := config.ExecutorRuleFields{Use: "first"}
	after := config.ExecutorRuleFields{Use: "never", DenyModels: []string{}}
	edited := EditedFields(before, after, []string{"reserve_pct"})
	if !reflect.DeepEqual(edited, []string{"use", "reserve_pct"}) {
		t.Fatal(edited)
	}
	if got := EditedFields(config.ExecutorRuleFields{}, config.ExecutorRuleFields{Use: "normal"}, nil); got != nil {
		t.Fatal(got)
	}
	merged := KeepEdited(config.ExecutorRuleFields{Use: "sparing", ReservePct: 50, PreferModel: "haiku"}, config.ExecutorRuleFields{Use: "never", ReservePct: 10}, edited)
	if !reflect.DeepEqual(merged, config.ExecutorRuleFields{Use: "never", ReservePct: 10, PreferModel: "haiku"}) {
		t.Fatalf("%+v", merged)
	}
}
