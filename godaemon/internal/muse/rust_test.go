package muse

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMuseConstants(t *testing.T) {
	for _, c := range []struct {
		name string
		got  any
		want any
	}{
		{"CONFIG_HOME_VAR", ConfigHomeVar, "XDG_CONFIG_HOME"},
		{"EFFORT_ORDER", EffortOrder[:], []string{"minimal", "low", "medium", "high", "xhigh", "max"}},
		{"FALLBACK_EFFORTS", FallbackEfforts[:], []string{"minimal", "low", "medium", "high", "xhigh"}},
		{"DEFAULT_EFFORT", DefaultEffort, "high"},
		{"CONTRIBUTOR_SUFFIX", ContributorSuffix, "-contributor"},
		{"KIND", Kind, "muse"},
		{"DATA_VAR", DataVar, "XDG_DATA_HOME"},
		{"FOREIGN_ENV", ForeignEnv[:], []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"}},
		{"NO_AUTO_UPDATE_VAR", NoAutoUpdateVar, "MUSE_NO_AUTO_UPDATE"},
		{"LOGIN_COMMAND", LoginCommand, "MUSE_NO_AUTO_UPDATE=1 muse login"},
		{"LOGOUT_COMMAND", LogoutCommand, "MUSE_NO_AUTO_UPDATE=1 muse logout"},
		{"LOGIN_STATUS_ARGS", LoginStatusArgs[:], []string{"usage", "--json"}},
		{"CHANNEL_URL", ChannelURL, "https://api.meta.ai/muse-code/channels/muse-stable"},
		{"INSTALL_COMMAND", InstallCommand, "MUSE_NO_AUTO_UPDATE=0 MUSE_SYNC_UPDATE=1 muse --version"},
		{"INSTALL_LOCK", InstallLock, "$HOME/.agents-manager-muse-install.lock"},
		{"VERSION_ENV_PREFIX", VersionEnvPrefix, "MUSE_NO_AUTO_UPDATE=1"},
		{"DEVICE_URL_PREFIX", deviceURLPrefix, "https://auth.meta.com/oauth/device/"},
		{"LOCAL_ONLY_EVENTS", LocalOnlyEvents[:], []string{"PostLLMCall"}},
		{"POST_LLM_KEEP", postLLMKeep[:], []string{"hook_event_name", "session_id", "turn_id", "prompt_id", "model", "usage"}},
		{"CARRIED_USER_TEXT", CarriedUserText, "agm_user_text"},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s: got %q want %q", c.name, c.got, c.want)
		}
	}
	if AccountKeys != [...]string{ConfigHomeVar, DataVar} || InstallTimeout.Seconds() != 900 || hookTimeoutSecs != 5 || sessionLogTail != 2*1024*1024 {
		t.Error("a muse constant changed")
	}
}

func TestEventsTable(t *testing.T) {
	want := []HookEvent{
		{Name: "SessionStart", Async: false},
		{Name: "UserPromptSubmit", Async: false},
		{Name: "Stop", Async: false},
		{Name: "StopFailure", Async: false},
		{Name: "Notification", Async: false},
		{Name: "Interrupt", Async: true},
		{Name: "SessionEnd", Async: false},
	}
	if !reflect.DeepEqual(want, Events[:]) {
		t.Fatalf("want %v got %v", want, Events)
	}
}

func TestShadowFnMatchesTheHerdrShim(t *testing.T) {
	if !strings.Contains(herdrshim.HerdrShim(), ShadowFnSH) {
		t.Error("the herdr shim embeds a different am_xdg_shadow")
	}
}

func optional[T any](v T, ok bool) any {
	if !ok {
		return nil
	}
	return v
}

func windowRow(w *quota.Window) any {
	if w == nil {
		return nil
	}
	return []any{w.UsedPct, w.ResetsAt, w.ObservedAt}
}

func runCase(t *testing.T, name string, args []*string) any {
	t.Helper()
	s := func(i int) string { return *args[i] }
	orEmpty := func(i int) string {
		if args[i] == nil {
			return ""
		}
		return *args[i]
	}
	env := func(i int) map[string]string {
		out := map[string]string{}
		if err := json.Unmarshal([]byte(s(i)), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	object := func(i int) any {
		v, err := serdejson.DecodeAny(s(i))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	switch name {
	case "catalog_script":
		return CatalogScript()
	case "settings_script":
		return SettingsScript(args[0])
	case "cli_script":
		return CLIScript(s(0), args[1], s(2))
	case "not_logged_in":
		return NotLoggedIn(s(0))
	case "ids_from_text":
		return IDsFromText(s(0))
	case "models":
		return Models(s(0), s(1), s(2))
	case "quota_from_usage":
		q := QuotaFromUsage(s(0))
		if q == nil {
			return nil
		}
		return map[string]any{
			"five_hour": windowRow(q.FiveHour), "seven_day": windowRow(q.SevenDay), "plan": q.Plan, "updated_at": q.UpdatedAt,
			"source": q.Source, "host": q.Host, "account": q.Account, "limit_hit": q.LimitHit != nil, "fable": windowRow(q.Fable),
		}
	case "launch_args":
		return LaunchArgs()
	case "isolate_pane_env":
		v := object(0)
		IsolatePaneEnv(v.(map[string]any))
		return v
	case "pane_unset_line":
		return PaneUnsetLine()
	case "read_login_answer":
		return optional(ReadLoginAnswer(s(0)))
	case "is_auth_failure_line":
		return IsAuthFailureLine(s(0))
	case "parse_login_screen":
		p := ParseLoginScreen(s(0))
		return map[string]any{"url": p.URL, "awaiting_code": p.AwaitingCode, "failure": p.Failure, "device_code": p.DeviceCode}
	case "latest":
		v, err := Latest(s(0))
		if err != nil {
			msg, _, _ := strings.Cut(err.Error(), "失敗：")
			return map[string]any{"err": msg}
		}
		return map[string]any{"ok": v}
	case "shadow_dirs":
		rows := []any{}
		for _, d := range ShadowDirs(env(0), s(1)) {
			rows = append(rows, []any{d.Dir, d.Real})
		}
		return rows
	case "shadow_sh":
		return ShadowSH(ShadowDirs(env(0), s(1)))
	case "hooks_config":
		return HooksConfig(s(0), s(1) == "local")
	case "normalize":
		v := object(0)
		Normalize(v)
		return v
	case "is_background_thread":
		return IsBackgroundThread(orEmpty(0), orEmpty(1))
	case "is_oversized_llm_call":
		return IsOversizedLLMCall(s(0), s(1) == "truncated")
	case "data_dir":
		return optional(DataDir(orEmpty(0), args[1]))
	case "prompt_of_turn":
		return optional(PromptOfTurn(s(0), s(1)))
	}
	t.Fatalf("unknown case %s", name)
	return nil
}

func TestEveryCaseMatchesTheRustGoldenByteForByte(t *testing.T) {
	var cases [][]json.RawMessage
	if err := json.Unmarshal([]byte(readTestFile(t, "testdata/cases.json")), &cases); err != nil {
		t.Fatal(err)
	}
	golden := strings.Split(strings.TrimSuffix(readTestFile(t, "testdata/rust_golden.txt"), "\n"), "\n")
	if len(cases) < 250 || len(golden) != len(cases) {
		t.Fatalf("%d cases, %d golden lines", len(cases), len(golden))
	}
	for i, c := range cases {
		var name string
		var args []*string
		if err := json.Unmarshal(c[0], &name); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(c[1], &args); err != nil {
			t.Fatal(err)
		}
		got, err := serdejson.MarshalString(runCase(t, name, args))
		if err != nil {
			t.Fatalf("%s %s: %v", name, c[1], err)
		}
		if got != golden[i] {
			t.Errorf("case %d %s %s\nrust %s\ngo   %s", i, name, c[1], golden[i], got)
		}
	}
}
