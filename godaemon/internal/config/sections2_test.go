package config

import (
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestAgyContextWindowDefaultsTo1MAndClampsToTheMax(t *testing.T) {
	none := mustParse(t, "")
	if none.Agy.ContextWindowTokens != 1_048_576 || !none.Agy.SendNowSteer {
		t.Fatal("插隊送出預設開", none.Agy)
	}
	if mustParse(t, "[agy]\nsend_now_steer = false\n").Agy.SendNowSteer {
		t.Fatal("off")
	}
	for text, want := range map[string]uint64{
		"[agy]\ncontext_window_tokens = 1000000\n": 1_000_000,
		"[agy]\ncontext_window_tokens = 1048576\n": 1_048_576,
		"[agy]\ncontext_window_tokens = 5000000\n": AgyContextWindowMax,
		"[agy]\ncontext_window_tokens = 0\n":       AgyContextWindowMin,
	} {
		if got := mustParse(t, text).Agy.ContextWindowTokens; got != want {
			t.Errorf("%q: %d want %d", text, got, want)
		}
	}
	if AgyContextWindowMax != 2_000_000 {
		t.Fatal("max")
	}
}

func TestCodexHistoryIsOffUnlessTheConfigTurnsItOn(t *testing.T) {
	if mustParse(t, "").CodexHistory.Enabled || (CodexHistoryCfg{}).Enabled {
		t.Fatal("default")
	}
	if !mustParse(t, "[codex_history]\nenabled = true\n").CodexHistory.Enabled {
		t.Fatal("明寫開著要留得住")
	}
	if mustParse(t, "[codex_history]\nenabled = false\n").CodexHistory.Enabled {
		t.Fatal("off")
	}
}

func TestOpenAIAPIIsOffByDefaultHasItsOwnKeyFileAndSharesTheLimitValidation(t *testing.T) {
	none := mustParse(t, "")
	if none.OpenAIAPI.Enabled || none.OpenAIAPI.KeyFile == none.ClaudeAPI.KeyFile {
		t.Fatal("openai 用自己的 key 檔", none.OpenAIAPI)
	}
	if v, err := none.OpenAIAPI.APIBot.Validated(none.OpenAIAPI.Enabled); v != nil || err != nil {
		t.Fatal(v, err)
	}
	on := mustParse(t, "[openai_api]\nenabled=true\nkey_file='/k/openai'\n[openai_api.api_bot]\nmax_turn_cost_microusd=250000\ntotal_cap_usd=5.0\ntotal_cap_since='2026-11-18T00:00:00Z'\n")
	if !on.OpenAIAPI.Enabled || *on.OpenAIAPI.APIBot.TotalCapUSD != 5.0 || on.OpenAIAPI.KeyFile != "/k/openai" {
		t.Fatal(on.OpenAIAPI)
	}
	if v, err := on.OpenAIAPI.APIBot.Validated(true); err != nil || v.MaxTurnCostMicrousd != 250_000 {
		t.Fatal(v, err)
	}
	if v, err := DefaultOpenAIAPIBotCfg().Validated(true); err != nil || v.MaxTurnCostMicrousd != math.MaxInt64 {
		t.Fatal("開了就有限制", v, err)
	}
	zero := DefaultOpenAIAPIBotCfg()
	zero.MaxTurnCostMicrousd = u64p(0)
	if _, err := zero.Validated(true); err == nil {
		t.Fatal("0 不是不限")
	}
	bad := on.OpenAIAPI.APIBot
	bad.MaxAPICallsPerTurn = 999
	if _, err := bad.Validated(true); err == nil {
		t.Fatal("999")
	}
	got, err := unknownKeys([]byte("[openai_api.api_bot]\ncompact_at_input_tokens=1\nauto_lower_effort_turn_cost_microusd=5\n"))
	if err != nil || !reflect.DeepEqual(got, map[string]bool{"openai_api.api_bot.compact_at_input_tokens": true, "openai_api.api_bot.auto_lower_effort_turn_cost_microusd": true}) {
		t.Fatal("claude-only keys are not openai fields", got, err)
	}
}

func TestOpenAIAPINestedFieldsAndDefaults(t *testing.T) {
	d := DefaultConfig().OpenAIAPI
	want := OpenAICfg{KeyFile: "~/.config/agents-manager/openai-api-key", ConsoleBalanceEnabled: true, ConsoleBalanceIntervalMinutes: 30,
		ConsoleStateFile: "~/.config/agents-manager/openai-console-state.json", APIBot: DefaultOpenAIAPIBotCfg(), VoiceInput: VoiceInputCfg{Enabled: true},
		VoiceOutput: VoiceOutputCfg{Voice: "coral", Model: "gpt-4o-mini-tts", Speed: 1}}
	if !reflect.DeepEqual(d, want) {
		t.Fatal(d)
	}
	c := mustParse(t, "[openai_api]\nconsole_org_id = 'org-1'\nbalance_anchor_usd = 3\nconsole_balance_enabled = false\n[openai_api.voice_input]\nenabled = false\n[openai_api.api_bot]\nturn_timeout_secs = 99\n").OpenAIAPI
	if *c.ConsoleOrgID != "org-1" || *c.BalanceAnchorUSD != 3 || c.ConsoleBalanceEnabled || c.VoiceInput.Enabled || c.APIBot.TurnTimeoutSecs != 99 || c.APIBot.MaxAPICallsPerTurn != 20 {
		t.Fatal(c)
	}
}

func TestOpenAIVoiceOutputKeepsDefaultsForMissingKeys(t *testing.T) {
	c := mustParse(t, "[openai_api.voice_output]\nenabled = true\nspeed = 1.5\n").OpenAIAPI.VoiceOutput
	if c != (VoiceOutputCfg{Enabled: true, Voice: "coral", Model: "gpt-4o-mini-tts", Speed: 1.5}) {
		t.Fatal(c)
	}
	odd := VoiceOutputCfg{Enabled: true, Voice: "robot", Model: "tts-9", Speed: 9}.Normalized()
	if odd != (VoiceOutputCfg{Enabled: true, Voice: "coral", Model: "gpt-4o-mini-tts", Speed: 1}) {
		t.Fatal(odd)
	}
}

func TestGoldenIsOffByDefaultAndRedactsContent(t *testing.T) {
	if g := mustParse(t, "").Golden; g.RecordDir != nil || !g.RedactContent || g.Trace {
		t.Fatal(g)
	}
	g := mustParse(t, "[golden]\nrecord_dir = '/r'\nredact_content = false\ntrace = true\n").Golden
	if *g.RecordDir != "/r" || g.RedactContent || !g.Trace {
		t.Fatal(g)
	}
}

func TestHostBaselineAnAbsentTableIsOffEverywhere(t *testing.T) {
	text := "[[hosts]]\nname = 'mac_builder'\nssh = 'mac_builder'\n"
	cfg := mustParse(t, text)
	if u, _ := unknownKeys([]byte(text)); len(u) != 0 || len(cfg.HostBaseline.Sync) != 0 {
		t.Fatal(u, cfg.HostBaseline)
	}
	if cfg.HostBaselineMode("mac_builder") != HostBaselineOff || cfg.HostBaselineMode("local") != HostBaselineOff {
		t.Fatal("off")
	}
	text += "\n[host_baseline.sync]\nmac_builder = 'ask'\n"
	cfg = mustParse(t, text)
	if u, _ := unknownKeys([]byte(text)); len(u) != 0 {
		t.Fatal(u)
	}
	if cfg.HostBaselineMode("mac_builder") != HostBaselineAsk || cfg.HostBaselineMode("local") != HostBaselineOff {
		t.Fatal("a host that is not listed is off")
	}
}

func TestHostBaselineUnknownKeysAutoAndBadValuesLoadWithOneWarningEach(t *testing.T) {
	forgetHostBaselineWarnings(t)
	text := "[[hosts]]\nname = 'mac_builder'\nssh = 'mac_builder'\n\n[[hosts]]\nname = 'box2'\nssh = 'b'\n\n[host_baseline.sync]\nlocal = 'auto'\nmac_builder = 'yes'\ngone-host = 'ask'\nbox2 = 'off'\n"
	cfg := mustParse(t, text)
	if u, _ := unknownKeys([]byte(text)); len(u) != 0 {
		t.Fatal(u)
	}
	for host, want := range map[string]HostBaselineSyncMode{"local": HostBaselineAuto, "mac_builder": HostBaselineOff, "gone-host": HostBaselineOff, "box2": HostBaselineOff} {
		if got := cfg.HostBaselineMode(host); got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
	if got := cfg.HostBaselineOrphanSyncKeys(); !reflect.DeepEqual(got, []string{"gone-host"}) {
		t.Fatal(got)
	}
	ws := cfg.HostBaselineWarnings()
	want := []string{
		"[host_baseline.sync] `gone-host` 不是 local 或 [[hosts]] 的主機名：忽略（當 off）",
		"[host_baseline.sync] `local` = \"auto\"：階段 3a 只開放手動確認，當 \"ask\"",
		"[host_baseline.sync] `mac_builder` 的值不是 off／ask／auto：當 off",
	}
	if !reflect.DeepEqual(ws, want) {
		t.Fatal(ws)
	}
	if WarnHostBaselineOnce(cfg) != 3 || WarnHostBaselineOnce(cfg) != 0 {
		t.Fatal("the same warning is logged once per process")
	}
	more := cfg
	more.Hosts = append(append([]HostCfg{}, cfg.Hosts...), HostCfg{Name: "gone-host"})
	if len(more.HostBaselineOrphanSyncKeys()) != 0 || more.HostBaselineMode("gone-host") != HostBaselineAsk {
		t.Fatal("a key whose host came back is no longer an orphan")
	}
	if _, err := Parse([]byte("[host_baseline.sync]\nlocal = 1\n")); err == nil || !strings.Contains(err.Error(), "invalid type: integer `1`, expected a string") {
		t.Fatal("a non-string value fails like serde", err)
	}
}

func TestBatchTwoDefaultsMatchRust(t *testing.T) {
	d := DefaultOpenAICfg()
	if d.KeyFile != "~/.config/agents-manager/openai-api-key" || d.ConsoleStateFile != "~/.config/agents-manager/openai-console-state.json" {
		t.Error("openai default files drifted")
	}
	if d.ConsoleBalanceIntervalMinutes != 30 || !d.ConsoleBalanceEnabled || d.Enabled || !d.VoiceInput.Enabled {
		t.Error("openai defaults drifted")
	}
	if d.APIBot.MaxTurnCostMicrousd != nil {
		t.Error("openai api_bot shared cost cap defaults to unset")
	}
	if AgyContextWindowDefault != 1_048_576 || AgyContextWindowMin != 1 || AgyContextWindowMax != 2_000_000 {
		t.Error("agy context window bounds drifted")
	}
	if cfg := DefaultAgyCfg(); cfg.ContextWindowTokens != AgyContextWindowDefault || !cfg.SendNowSteer {
		t.Error("agy defaults drifted")
	}
	for file, msgs := range map[string][]string{
		"section_agy.go":           {"[agy] context_window_tokens 超出 1..=2000000，改用邊界值"},
		"section_host_baseline.go": {"不是 local 或 [[hosts]] 的主機名：忽略（當 off）", "階段 3a 只開放手動確認，當", "的值不是 off／ask／auto：當 off"},
	} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, msg := range msgs {
			if !strings.Contains(string(raw), msg) {
				t.Errorf("%s no longer has %q", file, msg)
			}
		}
	}
	raw, err := os.ReadFile("section_codex_history.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "type CodexHistoryCfg struct") || !strings.Contains(string(raw), "Enabled bool") {
		t.Error("codex_history drifted")
	}
	if g := DefaultGoldenCfg(); !g.RedactContent {
		t.Error("golden redact_content defaults on")
	}
	if hb := (HostBaselineCfg{}); hb.Sync != nil {
		t.Error("host_baseline sync defaults to unset")
	}
}
