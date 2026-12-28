package config

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func mustParse(t *testing.T, text string) Config {
	t.Helper()
	c, err := Parse([]byte(text))
	if err != nil {
		t.Fatalf("parse %q: %v", text, err)
	}
	return c
}

func u64p(v uint64) *uint64 { return &v }
func strp(v string) *string { return &v }

func TestHostileSupervisorThresholdsAreClampedWhileParsing(t *testing.T) {
	d := DefaultSupervisorCfg()
	if got := mustParse(t, "").Supervisor; got != d {
		t.Fatal("沒寫就是預設", got)
	}
	for _, bad := range []string{"0", "-1", "-999"} {
		if got := mustParse(t, "[supervisor]\nnotify_max_attempts = "+bad+"\n").Supervisor.NotifyMaxAttempts; got != MinNotifyMaxAttempts {
			t.Fatalf("notify_max_attempts = %s: %d", bad, got)
		}
	}
	if got := mustParse(t, "[supervisor]\nnotify_max_attempts = 3\n").Supervisor.NotifyMaxAttempts; got != 3 {
		t.Fatal("合理的值照用", got)
	}
	for _, bad := range []string{"0", "1", "9"} {
		if got := mustParse(t, "[supervisor]\nresponder_max_backoff_secs = "+bad+"\n").Supervisor.ResponderMaxBackoffSecs; got != MinResponderMaxBackoffSecs {
			t.Fatalf("responder_max_backoff_secs = %s: %d", bad, got)
		}
	}
	if got := mustParse(t, "[supervisor]\nresponder_max_backoff_secs = 600\n").Supervisor.ResponderMaxBackoffSecs; got != 600 {
		t.Fatal(got)
	}
	once := mustParse(t, "[supervisor]\nnotify_max_attempts = 0\nresponder_max_backoff_secs = 0\n").Supervisor
	twice := mustParse(t, "[supervisor]\nnotify_max_attempts = 1\nresponder_max_backoff_secs = 10\n").Supervisor
	if once != twice {
		t.Fatal("clamped values reparse to themselves", once, twice)
	}
	if _, err := Parse([]byte("[supervisor]\nnotify_interval_secs = -1\n")); err == nil || !strings.Contains(err.Error(), "invalid value: integer `-1`, expected u64") {
		t.Fatal("u64 rejects negatives like serde", err)
	}
}

func TestAZeroOrTinyIdleThresholdFallsBackToTheDefault(t *testing.T) {
	def := defaultIdleCloseSecs
	if resolveIdleCloseSecs(nil, 0) != def {
		t.Fatal("0 不是停用，也不是 1 秒")
	}
	if resolveIdleCloseSecs(nil, 5) != def {
		t.Fatal("低於下限")
	}
	if resolveIdleCloseSecs(nil, 3600) != 3600 {
		t.Fatal("3600")
	}
	if resolveIdleCloseSecs(strp("7200"), 3600) != 7200 {
		t.Fatal("環境變數覆寫")
	}
	for _, bad := range []string{"0", "-5", "abc", "30", ""} {
		if resolveIdleCloseSecs(strp(bad), 3600) != 3600 {
			t.Fatalf("%q 不採用，回設定檔的值", bad)
		}
		if resolveIdleCloseSecs(strp(bad), 0) != def {
			t.Fatalf("%q＋設定檔 0 → 預設", bad)
		}
	}
	if resolveIdleCloseSecs(strp(" +1200 "), 0) != 1200 {
		t.Fatal("u64::from_str accepts a leading +")
	}
}

func TestPanesSectionDefaultsAndEnvOverride(t *testing.T) {
	c := mustParse(t, "")
	if c.Panes != (PanesCfg{IdleCloseSecsRaw: 21600, ScratchName: "scratch", CloseLogLines: 20}) {
		t.Fatal(c.Panes)
	}
	c = mustParse(t, "[panes]\nidle_close_secs = 0\nscratch_name = 'tmp'\n")
	t.Setenv("AM_PANE_IDLE_CLOSE_SECS", "900")
	if c.Panes.IdleCloseSecs() != 900 || c.Panes.ScratchName != "tmp" || c.Panes.CloseLogLines != 20 {
		t.Fatal(c.Panes)
	}
	t.Setenv("AM_PANE_IDLE_CLOSE_SECS", "5")
	if c.Panes.IdleCloseSecs() != defaultIdleCloseSecs {
		t.Fatal("file 0 and bad env fall back to the default")
	}
}

func TestAShareBaseURLWithAQueryCannotBeUsedAsALinkPrefix(t *testing.T) {
	for _, u := range []string{"https://share.example.com?campaign=summer", "https://share.example.com#dashboard"} {
		if b, ok := (ShareCfg{BaseURL: strp(u)}).Base(); ok {
			t.Fatalf("appending /s/<token> after a query or fragment cannot route to the share page: %s -> %s", u, b)
		}
	}
}

func TestShareAndPreviewSectionsReadAndNormalize(t *testing.T) {
	c := mustParse(t, "")
	if !c.Share.IsDefault() || !c.Preview.IsDefault() || c.Preview.Port() != 7800 {
		t.Fatal(c.Share, c.Preview)
	}
	c = mustParse(t, "[share]\nlisten = '127.0.0.1:7790'\nbase_url = ' https://x.ts.net/ '\nfolders_root = '~/sb'\n\n[preview]\nproxy_port = 0\npublic_base_url = 'https://p.ts.net/'\n")
	if b, ok := c.Share.Base(); !ok || b != "https://x.ts.net" || *c.Share.Listen != "127.0.0.1:7790" || *c.Share.FoldersRoot != "~/sb" {
		t.Fatal(b, c.Share)
	}
	if c.Preview.Port() != 7800 {
		t.Fatal("0 is the default port")
	}
	if b, ok := c.Preview.Base(); !ok || b != "https://p.ts.net" {
		t.Fatal(b)
	}
	for _, bad := range []string{"https://p.ts.net/x", "https://u@p", "ftp://p", "https://", "https://a b", "http://p?q"} {
		if _, ok := (PreviewCfg{PublicBaseURL: strp(bad)}).Base(); ok {
			t.Fatal(bad)
		}
	}
	if b, ok := (ShareCfg{BaseURL: strp("http://h/path")}).Base(); !ok || b != "http://h/path" {
		t.Fatal("share keeps a path prefix", b)
	}
	if mustParse(t, "[preview]\nproxy_port = 9000\n").Preview.Port() != 9000 {
		t.Fatal("port")
	}
	if _, err := Parse([]byte("[preview]\nproxy_port = 70000\n")); err == nil {
		t.Fatal("u16 overflow must not parse")
	}
}

func TestLedgerAutoIngestIsOffByDefault(t *testing.T) {
	if mustParse(t, "").Ledger.AutoIngest || !mustParse(t, "[ledger]\nauto_ingest = true\n").Ledger.AutoIngest {
		t.Fatal("ledger")
	}
}

func TestClaudeAPIIsOffByDefaultAndUsesResolveToTheLatestModels(t *testing.T) {
	none := mustParse(t, "")
	if none.ClaudeAPI.Enabled {
		t.Fatal("enabled")
	}
	d, _ := none.ClaudeAPI.UseState("changelog_review")
	if d.Enabled || d.Model != "claude-opus-5-6" || d.Effort != "low" || d.MaxPerHour != 30 {
		t.Fatal(d)
	}
	if s, _ := none.ClaudeUseState("changelog_translate"); s.Model != "claude-haiku-5-5" {
		t.Fatal(s)
	}
	if _, ok := none.ClaudeAPI.UseState("nope"); ok {
		t.Fatal("nope")
	}
	if s, _ := none.ClaudeAPI.UseState("message_translate"); !s.Enabled {
		t.Fatal(s)
	}
	off := mustParse(t, "[claude_api.uses.message_translate]\nenabled = false\n")
	if s, _ := off.ClaudeAPI.UseState("message_translate"); s.Enabled {
		t.Fatal(s)
	}
	if s, _ := none.ClaudeAPI.UseState("message_translate"); s.Auto == nil || !*s.Auto {
		t.Fatal(s)
	}
	if s, _ := none.ClaudeAPI.UseState("changelog_review"); s.Auto != nil {
		t.Fatal(s)
	}
	if s, _ := none.ClaudeUseState("changelog_translate"); s.Auto != nil {
		t.Fatal(s)
	}
	noAuto := mustParse(t, "[claude_api.uses.message_translate]\nauto = false\n")
	if s, _ := noAuto.ClaudeAPI.UseState("message_translate"); s.Auto == nil || *s.Auto || !s.Enabled {
		t.Fatal("只寫 auto 不影響啟用預設", s)
	}
	on := mustParse(t, "[claude_api]\nenabled = true\n[claude_api.uses.changelog_review]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\n")
	if s, _ := on.ClaudeAPI.UseState("changelog_review"); !s.Enabled || s.Model != "claude-sonnet-5-5" {
		t.Fatal(s)
	}
	h := mustParse(t, "[claude_api.uses.changelog_review]\nenabled = true\nmodel = \"claude-haiku-5-5\"\nmax_per_hour = 5\n")
	if s, _ := h.ClaudeAPI.UseState("changelog_review"); s.Model != "claude-haiku-5-5" || s.Effort != "low" || s.MaxPerHour != 5 {
		t.Fatal(s)
	}
	legacy := mustParse(t, "[changelog_translate]\nenabled = true\nkey_file = \"/k/old\"\n")
	if s, _ := legacy.ClaudeUseState("changelog_translate"); !s.Enabled {
		t.Fatal(s)
	}
	if legacy.ChangelogTranslateKeyFile() != "/k/old" || none.ChangelogTranslateKeyFile() != none.ClaudeAPI.KeyFile {
		t.Fatal("key file")
	}
	if !ClaudeModelIDOK("claude-haiku-5-5") || ClaudeModelIDOK("gpt-4") || ClaudeModelIDOK("claude-x y") {
		t.Fatal("model id")
	}
}

func TestClaudeAPIGroupsResolveUseToGroupAndProjectLegacyConfig(t *testing.T) {
	none := DefaultConfig()
	if a, _ := none.ClaudeGroupState("changelog_analysis"); a.Model != "claude-opus-5-6" || a.Effort != "low" || a.Enabled {
		t.Fatal(a)
	}
	r1, _ := none.ClaudeUseState("changelog_review")
	r2, _ := none.ClaudeUseState("release_triage")
	if !reflect.DeepEqual(r1, r2) {
		t.Fatal(r1, r2)
	}
	if tr, _ := none.ClaudeGroupState("translate"); tr.Model != "claude-haiku-5-5" || tr.Effort != "low" || !tr.Enabled || tr.Auto == nil || !*tr.Auto {
		t.Fatal(tr)
	}
	if _, ok := none.ClaudeGroupState("nope"); ok {
		t.Fatal("nope")
	}
	for _, d := range ClaudeAPIUses {
		g, ok := findGroup(d.Group)
		if !ok || !strings.Contains(","+strings.Join(g.Members, ",")+",", ","+d.ID+",") {
			t.Fatal(d.ID)
		}
	}
	old := mustParse(t, "[claude_api.uses.release_triage]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\neffort = \"high\"\nmax_per_hour = 7\n")
	if g, _ := old.ClaudeGroupState("changelog_analysis"); !g.Enabled || g.Model != "claude-sonnet-5-5" || g.Effort != "high" || g.MaxPerHour != 7 {
		t.Fatal(g)
	}
	if s, _ := old.ClaudeUseState("release_triage"); s.Model != "claude-sonnet-5-5" {
		t.Fatal(s)
	}
	if s, _ := old.ClaudeUseState("changelog_review"); s.Model != "claude-opus-5-6" {
		t.Fatal("沒寫的成員用新預設", s)
	}
	legacy := mustParse(t, "[changelog_translate]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\n[claude_api.uses.message_translate]\nenabled = false\n")
	if lg, _ := legacy.ClaudeGroupState("translate"); !lg.Enabled || lg.Model != "claude-sonnet-5-5" {
		t.Fatal(lg)
	}
	grouped := mustParse(t, "[claude_api.groups.translate]\nenabled = false\nmodel = \"claude-sonnet-5-5\"\n[claude_api.uses.message_translate]\nenabled = true\n")
	for _, u := range []string{"message_translate", "changelog_translate"} {
		if s, _ := grouped.ClaudeUseState(u); s.Enabled || s.Model != "claude-sonnet-5-5" {
			t.Fatal(u, s)
		}
	}
}

func TestOpenAIGroupFallsBackToClaudeForChangelogTranslate(t *testing.T) {
	c := mustParse(t, "[claude_api.groups.translate]\nprovider = 'openai'\neffort = 'none'\nretry_model = ' claude-sonnet-5-5 '\n[changelog_translate]\nmodel = 'gpt-x'\neffort = 'high'\n")
	if s, _ := c.ClaudeUseState("message_translate"); s.Provider != APIProviderOpenAI || s.Model != "gpt-6-luna" || s.Effort != "none" || s.RetryModel != "claude-sonnet-5-5" {
		t.Fatal(s)
	}
	if s, _ := c.ClaudeUseState("changelog_translate"); s.Provider != APIProviderAnthropic || s.Model != "claude-haiku-5-5" || s.Effort != "high" || s.RetryModel != "" {
		t.Fatal(s)
	}
	if s, _ := c.ClaudeGroupState("changelog_analysis"); s.Provider != APIProviderAnthropic {
		t.Fatal(s)
	}
}

func TestGeminiGroupFallsBackToClaudeForChangelogTranslate(t *testing.T) {
	c := mustParse(t, "[claude_api.groups.translate]\nprovider = 'gemini'\nmodel = 'gemini-4-hydrogen'\neffort = 'medium'\nretry_model = 'gemini-3.8-flash'\n")
	if s, _ := c.ClaudeUseState("message_translate"); s.Provider != APIProviderGemini || s.Model != "gemini-4-hydrogen" || s.Effort != "medium" || s.RetryModel != "gemini-3.8-flash" {
		t.Fatal(s)
	}
	if s, _ := c.ClaudeUseState("changelog_translate"); s.Provider != APIProviderAnthropic {
		t.Fatal("changelog translate 必須留在 Claude", s)
	}
	if APIProviderOfModel("gemini-3.8-flash") != APIProviderGemini || APIProviderOfModel("gemini-4-hydrogen") != APIProviderGemini {
		t.Fatal("gemini models must resolve to the gemini provider")
	}
}

func TestLegacyChangelogTimeoutSurvivesOnRead(t *testing.T) {
	c := mustParse(t, "# mine\n[changelog_translate]\nenabled = true\ntimeout_ms = 8000\n")
	if c.ChangelogTranslate.TimeoutMS == nil || *c.ChangelogTranslate.TimeoutMS != 8000 || c.ChangelogTranslate.IsDefault() {
		t.Fatal(c.ChangelogTranslate)
	}
}

func TestChangelogTranslateIsOffUnlessTheConfigTurnsItOn(t *testing.T) {
	none := mustParse(t, "")
	if none.ChangelogTranslate.Enabled || none.ChangelogTranslate.Model != "claude-haiku-5-5" || !none.ChangelogTranslate.IsDefault() {
		t.Fatal(none.ChangelogTranslate)
	}
	on := mustParse(t, "[changelog_translate]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\n").ChangelogTranslate
	if !on.Enabled || !on.Auto || on.MaxPerHour != 0 || on.MaxAttempts != 3 || on.Model != "claude-sonnet-5-5" || on.Effort != "low" || on.MaxTokens != nil {
		t.Fatal(on)
	}
	capped := mustParse(t, "[changelog_translate]\nmax_per_hour = 12\nmax_attempts = 3\nauto = false\n").ChangelogTranslate
	if capped.MaxPerHour != 12 || capped.MaxAttempts != 3 || capped.Auto {
		t.Fatal(capped)
	}
	if mt := mustParse(t, "[changelog_translate]\nmax_tokens = 2000\n").ChangelogTranslate.MaxTokens; mt == nil || *mt != 2000 {
		t.Fatal("preserve deprecated key on read")
	}
}

func TestTranslateDefaultsAreUnlimitedAndTheOtherDefaultsAreUnchanged(t *testing.T) {
	tg, _ := findGroup("translate")
	mt, _ := findUse("message_translate")
	ca, _ := findGroup("changelog_analysis")
	if tg.MaxPerHour != 0 || mt.MaxPerHour != 0 || ca.MaxPerHour != 30 {
		t.Fatal("table")
	}
	c := mustParse(t, "")
	if s, _ := c.ClaudeGroupState("translate"); s.MaxPerHour != 0 {
		t.Fatal(s)
	}
	if s, _ := c.ClaudeUseState("message_translate"); s.MaxPerHour != 0 {
		t.Fatal(s)
	}
}

func TestAnExplicitZeroIsUnlimitedAndAnUnsetLimitUsesTheDefault(t *testing.T) {
	zero := mustParse(t, "[claude_api.groups.changelog_analysis]\nmax_per_hour = 0\n")
	if s, _ := zero.ClaudeGroupState("changelog_analysis"); s.MaxPerHour != 0 {
		t.Fatal(s)
	}
	if s, _ := zero.ClaudeUseState("release_triage"); s.MaxPerHour != 0 {
		t.Fatal(s)
	}
	unset := mustParse(t, "[claude_api.groups.changelog_analysis]\nmodel = \"claude-opus-5-5\"\n")
	if s, _ := unset.ClaudeGroupState("changelog_analysis"); s.MaxPerHour != 30 {
		t.Fatal(s)
	}
	oldZero := mustParse(t, "[claude_api.uses.release_triage]\nmax_per_hour = 0\n")
	if s, _ := oldZero.ClaudeGroupState("changelog_analysis"); s.MaxPerHour != 0 {
		t.Fatal("舊的逐用途 0 也是不限", s)
	}
}

func TestARetryModelMayBeClaudeOrAnApprovedOpenAIModelButOpenAIOnlyForTranslate(t *testing.T) {
	group := func(r string) ClaudeAPIUseCfg { return ClaudeAPIUseCfg{RetryModel: &r} }
	for _, c := range []struct {
		gid, retry string
		bad        bool
	}{
		{"translate", "gpt-6-luna", false}, {"translate", "claude-sonnet-5-5", false}, {"translate", "", false},
		{"translate", "gemini-3.8-flash", false}, {"translate", "gemini-4-hydrogen", false}, {"changelog_analysis", "gemini-3.8-flash", true},
		{"changelog_analysis", "gpt-6-luna", true}, {"translate", "gpt-6.2-astra", true}, {"translate", "gpt-6.2-sol", true},
		{"translate", "gpt-9-unknown", true}, {"translate", "not a model", true},
	} {
		if msg, bad := ClaudeAPIGroupProblem(c.gid, group(c.retry)); bad != c.bad {
			t.Fatalf("%s/%s: %q", c.gid, c.retry, msg)
		}
	}
	if APIProviderOfModel("gpt-6.2-astra") != APIProviderOpenAI {
		t.Fatal("帳本與計價認得 astra 是 OpenAI")
	}
	for _, c := range []struct {
		gid  string
		g    ClaudeAPIUseCfg
		want string
	}{
		{"x", ClaudeAPIUseCfg{Provider: " azure "}, "x: unknown provider `azure`"},
		{"changelog_analysis", ClaudeAPIUseCfg{Provider: "openai"}, "changelog_analysis: provider openai is only available for the translate group"},
		{"changelog_analysis", ClaudeAPIUseCfg{Provider: "gemini"}, "changelog_analysis: provider gemini is only available for the translate group"},
		{"translate", ClaudeAPIUseCfg{Provider: "gemini", Model: "gpt-6-luna"}, "translate: `gpt-6-luna` is not an approved Gemini model"},
		{"translate", ClaudeAPIUseCfg{Provider: "gemini", Effort: "xhigh"}, "translate: `xhigh` is not a Gemini effort"},
		{"changelog_analysis", group("gemini-3.8-flash"), "changelog_analysis: retry_model `gemini-3.8-flash` is a Gemini model; only the translate group may retry on Gemini"},
		{"translate", ClaudeAPIUseCfg{Provider: "openai", Model: "gpt-x"}, "translate: `gpt-x` is not an approved OpenAI model"},
		{"translate", ClaudeAPIUseCfg{Provider: "openai", Effort: "ultra"}, "translate: `ultra` is not an OpenAI effort"},
		{"translate", ClaudeAPIUseCfg{Model: "Claude-X"}, "translate: bad model id `Claude-X`"},
		{"translate", ClaudeAPIUseCfg{Effort: "none"}, "translate: bad effort `none`"},
		{"changelog_analysis", group("gpt-6-luna"), "changelog_analysis: retry_model `gpt-6-luna` is an OpenAI model; only the translate group may retry on OpenAI"},
		{"translate", group("bad one"), "translate: bad retry_model `bad one`"},
	} {
		if msg, _ := ClaudeAPIGroupProblem(c.gid, c.g); msg != c.want {
			t.Errorf("got %q want %q", msg, c.want)
		}
	}
}

func TestAPIBotDefaultValuesAndParsingFillsDefaults(t *testing.T) {
	def := DefaultAPIBotCfg()
	want := APIBotCfg{MaxAPICallsPerTurn: 20, TurnTimeoutSecs: 1800, MaxOutputTokens: 8192, MaxCheckpointBytes: 8_388_608, CommandTimeoutSecs: 60,
		MaxToolOutputBytes: 65536, CompactAtInputTokens: 150_000, ClearToolUsesAtInputTokens: 100_000, ClearToolUsesKeep: 3, ClearToolUsesClearAtLeast: 5000}
	if !reflect.DeepEqual(def, want) || !reflect.DeepEqual(mustParse(t, "").ClaudeAPI.APIBot, def) {
		t.Fatal(def)
	}
	got := mustParse(t, "\n[claude_api]\nenabled = true\n[claude_api.api_bot]\nenabled = true\nmax_turn_cost_microusd = 500000\n").ClaudeAPI.APIBot
	want.Enabled, want.MaxTurnCostMicrousd = true, u64p(500000)
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestFractionalOrNegativeMoneyIsNotAnIntegerBudget(t *testing.T) {
	for _, v := range []string{"0.25", "-1"} {
		if _, err := Parse([]byte("[claude_api.api_bot]\nenabled=true\nmax_turn_cost_microusd=" + v + "\n")); err == nil {
			t.Fatal(v)
		}
	}
}

func TestTotalCapFieldsRoundtripAndDefaults(t *testing.T) {
	c := mustParse(t, "[claude_api.api_bot]\nenabled=true\ntotal_cap_usd=25.5\ntotal_cap_since=\"2026-11-02T00:00:00Z\"\n").ClaudeAPI.APIBot
	if *c.TotalCapUSD != 25.5 || *c.TotalCapSince != "2026-11-02T00:00:00Z" {
		t.Fatal(c)
	}
	d := mustParse(t, "[claude_api.api_bot]\nenabled=true\n").ClaudeAPI.APIBot
	if d.TotalCapUSD != nil || d.TotalCapSince != nil {
		t.Fatal(d)
	}
	if v := mustParse(t, "[claude_api.api_bot]\ntotal_cap_usd=5\n").ClaudeAPI.APIBot.TotalCapUSD; v == nil || *v != 5 {
		t.Fatal("an integer is accepted for an f64 like serde")
	}
}

func TestClaudeAPINestedFieldsAreRead(t *testing.T) {
	c := mustParse(t, "[claude_api]\nadmin_key_file = '/k/admin'\nbalance_anchor_usd = 12.5\nbalance_anchor_at = '2026-11-04T00:00:00Z'\nconsole_balance_enabled = false\nconsole_balance_interval_minutes = 5\nconsole_state_file = '/s'\n\n[claude_api.groups.translate]\nprovider = 'openai'\nretry_model = ''\nauto = false\nmax_per_hour = 9\n").ClaudeAPI
	if *c.AdminKeyFile != "/k/admin" || *c.BalanceAnchorUSD != 12.5 || *c.BalanceAnchorAt != "2026-11-04T00:00:00Z" || c.ConsoleBalanceEnabled ||
		c.ConsoleBalanceIntervalMinutes != 5 || c.ConsoleStateFile != "/s" || c.KeyFile != "~/.config/agents-manager/anthropic-api-key" || c.TimeoutMS != 60000 {
		t.Fatal(c)
	}
	g := c.Groups["translate"]
	if g.Provider != "openai" || g.RetryModel == nil || *g.RetryModel != "" || g.Auto == nil || *g.Auto || *g.MaxPerHour != 9 || g.Enabled != nil {
		t.Fatal(g)
	}
	d := DefaultConfig().ClaudeAPI
	if !d.ConsoleBalanceEnabled || d.ConsoleBalanceIntervalMinutes != 30 || d.ConsoleStateFile != "~/.config/agents-manager/claude-console-state.json" || d.AdminKeyFile != nil {
		t.Fatal(d)
	}
}

func TestUnknownKeysInsideTypedSectionsAreStillReported(t *testing.T) {
	got, err := unknownKeys([]byte("[supervisor]\nfuture = 1\nnotify_interval_secs = 5\n[share]\nnope = 'x'\n[claude_api.uses.message_translate]\nshiny = true\n[panes]\nscratch_name = 's'\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"supervisor.future": true, "share.nope": true, "claude_api.uses.message_translate.shiny": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestSectionDefaultsMatchRust(t *testing.T) {
	s, p, ct, c, b := DefaultSupervisorCfg(), DefaultPanesCfg(), DefaultChangelogTranslateCfg(), defaultClaudeAPICfg(), DefaultAPIBotCfg()
	for fn, tc := range map[string]struct {
		got  any
		want string
	}{
		"default_notify_interval_secs":       {got: s.NotifyIntervalSecs, want: `600`},
		"default_notify_ack_deadline_secs":   {got: s.NotifyAckDeadlineSecs, want: `1800`},
		"default_notify_max_attempts":        {got: s.NotifyMaxAttempts, want: `5`},
		"default_host_disconnected_secs":     {got: s.HostDisconnectedSecs, want: `120`},
		"default_bot_stopped_secs":           {got: s.BotStoppedSecs, want: `300`},
		"default_assignment_stalled_secs":    {got: s.AssignmentStalledSecs, want: `7200`},
		"default_assignment_queue_wait_secs": {got: s.AssignmentQueueWaitSecs, want: `1800`},
		"default_responder_batch_secs":       {got: s.ResponderBatchSecs, want: `15`},
		"default_responder_max_backoff_secs": {got: s.ResponderMaxBackoffSecs, want: `300`},
		"default_idle_close_secs":            {got: p.IdleCloseSecsRaw, want: `21600`},
		"default_scratch_name":               {got: `"` + p.ScratchName + `"`, want: `"scratch"`},
		"default_close_log_lines":            {got: p.CloseLogLines, want: `20`},
		"default_changelog_auto":             {got: ct.Auto, want: `true`},
		"default_changelog_key_file":         {got: `"` + ct.KeyFile + `"`, want: `"~/.config/agents-manager/anthropic-api-key"`},
		"default_changelog_endpoint":         {got: `"` + ct.Endpoint + `"`, want: `"https://api.anthropic.com/v1/messages"`},
		"default_changelog_model":            {got: `"` + ct.Model + `"`, want: `"claude-haiku-5-5"`},
		"default_changelog_lang":             {got: `"` + ct.Lang + `"`, want: `"zh-Hant"`},
		"default_changelog_effort":           {got: `"` + ct.Effort + `"`, want: `"low"`},
		"default_changelog_max_input_chars":  {got: ct.MaxInputChars, want: `6000`},
		"default_changelog_max_in_flight":    {got: ct.MaxInFlight, want: `1`},
		"default_changelog_max_queued":       {got: ct.MaxQueued, want: `1`},
		"default_changelog_max_per_hour":     {got: ct.MaxPerHour, want: `0`},
		"default_changelog_max_attempts":     {got: ct.MaxAttempts, want: `3`},
		"default_claude_api_endpoint":        {got: `"` + c.Endpoint + `"`, want: `"https://api.anthropic.com/v1/messages"`},
		"default_claude_api_timeout_ms":      {got: c.TimeoutMS, want: `60000`},
		"default_console_state_file":         {got: `"` + c.ConsoleStateFile + `"`, want: `"~/.config/agents-manager/claude-console-state.json"`},
	} {
		if got := strings.ReplaceAll(toText(tc.got), "_", ""); got != tc.want {
			t.Errorf("%s: got %s, want %s", fn, got, tc.want)
		}
	}
	if c.KeyFile != ct.KeyFile {
		t.Error("claude_api key file shares the changelog default")
	}
	if c.ConsoleBalanceIntervalMinutes != 30 {
		t.Error("console interval")
	}
	for fn, tc := range map[string]struct {
		got  any
		want string
	}{
		"default_max_api_calls_per_turn":          {got: b.MaxAPICallsPerTurn, want: `20`},
		"default_max_requests_per_hour":           {got: b.MaxRequestsPerHour, want: `0`},
		"default_turn_timeout_secs":               {got: b.TurnTimeoutSecs, want: `1800`},
		"default_max_output_tokens":               {got: b.MaxOutputTokens, want: `8192`},
		"default_max_checkpoint_bytes":            {got: b.MaxCheckpointBytes, want: `8388608`},
		"default_command_timeout_secs":            {got: b.CommandTimeoutSecs, want: `60`},
		"default_max_tool_output_bytes":           {got: b.MaxToolOutputBytes, want: `65536`},
		"default_compact_at_input_tokens":         {got: b.CompactAtInputTokens, want: `150000`},
		"default_clear_tool_uses_at_input_tokens": {got: b.ClearToolUsesAtInputTokens, want: `100000`},
		"default_clear_tool_uses_keep":            {got: b.ClearToolUsesKeep, want: `3`},
		"default_clear_tool_uses_clear_at_least":  {got: b.ClearToolUsesClearAtLeast, want: `5000`},
	} {
		if got := toText(tc.got); got != tc.want {
			t.Errorf("%s: got %s, want %s", fn, got, tc.want)
		}
	}
	if MinNotifyMaxAttempts != 1 || MinResponderMaxBackoffSecs != 10 || MinIdleCloseSecs != 600 || PreviewProxyPort != 7800 {
		t.Error("floor constants drifted")
	}
	if !reflect.DeepEqual(ClaudeAPIModels, []string{"claude-haiku-5-5", "claude-sonnet-5-5", "claude-sonnet-5-6", "claude-opus-5-5", "claude-opus-5-6"}) ||
		!reflect.DeepEqual(ClaudeAPIEfforts, []string{"low", "medium", "high", "xhigh", "max"}) ||
		!reflect.DeepEqual(OpenAIUseModels, []string{"gpt-6-luna"}) ||
		!reflect.DeepEqual(OpenAIUseEfforts, []string{"none", "low", "medium", "high", "xhigh", "max"}) ||
		!reflect.DeepEqual(OpenAIAPIBotModels, []string{"gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-luna"}) ||
		OpenAIUseDefaultEffort != "low" {
		t.Error("model lists drifted")
	}
	if len(ClaudeAPIUses) != 6 || len(ClaudeAPIGroups) != 4 {
		t.Error("use/group tables drifted")
	}
	if u := ClaudeAPIUses[5]; u.ID != "executor_rules" || u.Group != "executor_rules" || u.MaxPerHour != 20 || u.DefaultOn {
		t.Errorf("use %d drifted: %+v", 5, u)
	}
	if u := ClaudeAPIUses[0]; u.ID != "schedule_outcome" || u.Group != "schedule_outcome" || u.Label != "排程結果分類" || u.Model != "claude-haiku-5-5" || u.Effort != "low" || u.MaxPerHour != 120 || u.DefaultOn != true {
		t.Errorf("use %d drifted: %+v", 0, u)
	}
	if u := ClaudeAPIUses[1]; u.ID != "changelog_review" || u.Group != "changelog_analysis" || u.Label != "影響分析 changelog" || u.Model != "claude-opus-5-6" || u.Effort != "low" || u.MaxPerHour != 30 || u.DefaultOn != false {
		t.Errorf("use %d drifted: %+v", 1, u)
	}
	if u := ClaudeAPIUses[2]; u.ID != "release_triage" || u.Group != "changelog_analysis" || u.Label != "上游新版分診" || u.Model != "claude-opus-5-6" || u.Effort != "low" || u.MaxPerHour != 30 || u.DefaultOn != false {
		t.Errorf("use %d drifted: %+v", 2, u)
	}
	if u := ClaudeAPIUses[3]; u.ID != "message_translate" || u.Group != "translate" || u.Label != "對話訊息翻譯" || u.Model != "claude-haiku-5-5" || u.Effort != "low" || u.MaxPerHour != 0 || u.DefaultOn != true {
		t.Errorf("use %d drifted: %+v", 3, u)
	}
	if u := ClaudeAPIUses[4]; u.ID != "changelog_translate" || u.Group != "translate" || u.Label != "更新框翻譯" || u.Model != "claude-haiku-5-5" || u.Effort != "low" || u.MaxPerHour != 0 || u.DefaultOn != false {
		t.Errorf("use %d drifted: %+v", 4, u)
	}
	if g := ClaudeAPIGroups[0]; g.ID != "schedule_outcome" || g.Label != "排程結果分類" || g.Model != "claude-haiku-5-5" || g.Effort != "low" || g.MaxPerHour != 120 || g.DefaultOn != true || g.RetryModel != "" {
		t.Errorf("group %d drifted: %+v", 0, g)
	}
	if g := ClaudeAPIGroups[1]; g.ID != "changelog_analysis" || g.Label != "changelog 影響分析" || g.Model != "claude-opus-5-6" || g.Effort != "low" || g.MaxPerHour != 30 || g.DefaultOn != false || g.RetryModel != "" {
		t.Errorf("group %d drifted: %+v", 1, g)
	}
	if g := ClaudeAPIGroups[2]; g.ID != "translate" || g.Label != "翻譯" || g.Model != "claude-haiku-5-5" || g.Effort != "low" || g.MaxPerHour != 0 || g.DefaultOn != true || g.RetryModel != "claude-sonnet-5-5" {
		t.Errorf("group %d drifted: %+v", 2, g)
	}
	for file, msgs := range map[string][]string{
		"section_claude_api.go": {"unknown provider `%s`", "retry_model `%s` is an OpenAI model; only the translate group may retry on OpenAI", "bad retry_model `%s`", "provider openai is only available for the translate group", "`%s` is not an approved OpenAI model", "`%s` is not an OpenAI effort", "bad model id `%s`", "bad effort `%s`"},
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
}

func toText(v any) string {
	if x, ok := v.(string); ok {
		return x
	}
	return fmt.Sprint(v)
}

func TestNegativeIntoUnsignedIsRejectedInNestedTables(t *testing.T) {
	for text, want := range map[string]string{
		"[claude_api.groups.translate]\nmax_per_hour = -3\n": "invalid value: integer `-3`, expected u32",
		"[claude_api.api_bot]\nmax_checkpoint_bytes = -1\n":  "invalid value: integer `-1`, expected usize",
		"[claude_api.api_bot]\nmax_tool_output_bytes = -2\n": "invalid value: integer `-2`, expected usize",
		"[openai_api.api_bot]\nmax_checkpoint_bytes = -4\n":  "invalid value: integer `-4`, expected usize",
		"[preview]\nproxy_port = -1\n":                       "invalid value: integer `-1`, expected u16",
	} {
		if _, err := Parse([]byte(text)); err == nil || err.Error() != "parse config.toml: "+want {
			t.Errorf("%q: got %v", text, err)
		}
	}
	if _, err := Parse([]byte("[supervisor]\nnotify_max_attempts = -2\n")); err != nil {
		t.Fatal("i64 fields keep negatives for the clamp", err)
	}
}
