package muse

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	rustMuse         = "../../../crates/am-base/src/muse.rs"
	rustMuseIdentity = "../../../crates/am-base/src/muse_identity.rs"
	rustMuseHook     = "../../../crates/am-base/src/muse_hook.rs"
)

func readRepoFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func between(t *testing.T, src, open, end string) string {
	t.Helper()
	_, rest, ok := strings.Cut(src, open)
	if !ok {
		t.Fatalf("%q is gone from the Rust source", open)
	}
	body, _, ok := strings.Cut(rest, end)
	if !ok {
		t.Fatalf("%q after %q is gone from the Rust source", end, open)
	}
	return body
}

var rustLiteral = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

func literals(t *testing.T, body string) []string {
	t.Helper()
	out := []string{}
	for _, m := range rustLiteral.FindAllStringSubmatch(body, -1) {
		var s string
		if err := json.Unmarshal([]byte(`"`+m[1]+`"`), &s); err != nil {
			t.Fatalf("Rust literal %s: %v", m[0], err)
		}
		out = append(out, s)
	}
	return out
}

func strs(list ...any) []string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, v.(string))
	}
	return out
}

func TestConstantsMatchTheRustSource(t *testing.T) {
	model, identity, hook := readRepoFile(t, rustMuse), readRepoFile(t, rustMuseIdentity), readRepoFile(t, rustMuseHook)
	for _, c := range []struct {
		src, open, end string
		want           []string
	}{
		{model, "const CONFIG_HOME_VAR: &str = ", ";", strs(ConfigHomeVar)},
		{model, "const EFFORT_ORDER: [&str; 6] = ", ";", EffortOrder[:]},
		{model, "const FALLBACK_EFFORTS: [&str; 5] = ", ";", FallbackEfforts[:]},
		{model, "const DEFAULT_EFFORT: &str = ", ";", strs(DefaultEffort)},
		{model, "const CONTRIBUTOR_SUFFIX: &str = ", ";", strs(ContributorSuffix)},
		{model, "fn catalog_script() -> String {", ".to_string()", strs(CatalogScript())},
		{identity, "const KIND: &str = ", ";", strs(Kind)},
		{identity, "const DATA_VAR: &str = ", ";", strs(DataVar)},
		{identity, "const FOREIGN_ENV: [&str; 2] = ", ";", ForeignEnv[:]},
		{identity, "const NO_AUTO_UPDATE_VAR: &str = ", ";", strs(NoAutoUpdateVar)},
		{identity, "const LOGIN_COMMAND: &str = ", ";", strs(LoginCommand)},
		{identity, "const LOGOUT_COMMAND: &str = ", ";", strs(LogoutCommand)},
		{identity, "const LOGIN_STATUS_ARGS: &[&str] = ", ";", LoginStatusArgs[:]},
		{identity, "const CHANNEL_URL: &str = ", ";", strs(ChannelURL)},
		{identity, "const INSTALL_COMMAND: &str = ", ";", strs(InstallCommand)},
		{identity, "const INSTALL_LOCK: &str = ", ";", strs(InstallLock)},
		{identity, "const VERSION_ENV_PREFIX: &str = ", ";", strs(VersionEnvPrefix)},
		{identity, "const DEVICE_URL_PREFIX: &str = ", ";", strs(deviceURLPrefix)},
		{identity, "fn launch_args() -> Vec<String> {", ".map(", LaunchArgs()},
		{hook, "const LOCAL_ONLY_EVENTS: [&str; 1] = ", ";", LocalOnlyEvents[:]},
		{hook, "const POST_LLM_KEEP: [&str; 6] = ", ";", postLLMKeep[:]},
		{hook, "const CARRIED_USER_TEXT: &str = ", ";", strs(CarriedUserText)},
	} {
		if got := literals(t, between(t, c.src, c.open, c.end)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s\nrust %q\ngo   %q", c.open, got, c.want)
		}
	}
	for _, c := range []struct{ src, open, want string }{
		{identity, "const CONFIG_VAR: &str = ", "crate::muse::CONFIG_HOME_VAR"},
		{identity, "const ACCOUNT_KEYS: [&str; 2] = ", "[CONFIG_VAR, DATA_VAR]"},
		{identity, "const INSTALL_TIMEOUT: Duration = ", "Duration::from_secs(900)"},
		{hook, "const HOOK_TIMEOUT_SECS: u64 = ", "5"},
		{hook, "const SESSION_LOG_TAIL: u64 = ", "2 * 1024 * 1024"},
	} {
		if got := between(t, c.src, c.open, ";"); got != c.want {
			t.Errorf("%s%s, want %s", c.open, got, c.want)
		}
	}
	if AccountKeys != [...]string{ConfigHomeVar, DataVar} || InstallTimeout.Seconds() != 900 || hookTimeoutSecs != 5 || sessionLogTail != 2*1024*1024 {
		t.Error("a Go constant drifted from the Rust value")
	}
}

func TestEventsMatchTheRustTable(t *testing.T) {
	body := between(t, readRepoFile(t, rustMuseHook), "const EVENTS: [(&str, bool); 7] = [", "];")
	got := []HookEvent{}
	for _, m := range regexp.MustCompile(`\("(\w+)", (true|false)\)`).FindAllStringSubmatch(body, -1) {
		got = append(got, HookEvent{Name: m[1], Async: m[2] == "true"})
	}
	if !reflect.DeepEqual(got, Events[:]) {
		t.Fatalf("rust %v\ngo   %v", got, Events)
	}
}

func TestShadowFnMatchesRustAndTheHerdrShim(t *testing.T) {
	if want := between(t, readRepoFile(t, rustMuseIdentity), `const SHADOW_FN_SH: &str = r#"`, `"#;`); ShadowFnSH != want {
		t.Errorf("ShadowFnSH differs from the Rust source:\n%s", ShadowFnSH)
	}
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
	case "hook_args":
		v, err := HookArgs(s(0), s(1) == "local")
		if err != nil {
			t.Fatal(err)
		}
		return v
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
	if err := json.Unmarshal([]byte(readRepoFile(t, "testdata/cases.json")), &cases); err != nil {
		t.Fatal(err)
	}
	golden := strings.Split(strings.TrimSuffix(readRepoFile(t, "testdata/rust_golden.txt"), "\n"), "\n")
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
