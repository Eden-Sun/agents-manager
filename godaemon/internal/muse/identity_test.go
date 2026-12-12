package muse

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLaunchArgsTurnForeignPersonalContextOff(t *testing.T) {
	a := LaunchArgs()
	if len(a) != 4 {
		t.Fatal(a)
	}
	for _, key := range []string{"context.foreign_personal_rules=false", "context.foreign_personal_skills=false"} {
		if at := slices.Index(a, key); at < 1 || a[at-1] != "-c" {
			t.Errorf("%s is not a -c override in %v", key, a)
		}
	}
}

func TestPaneEnvDropsForeignAccountDirsAndKeepsAMVars(t *testing.T) {
	env := map[string]any{"CLAUDE_CONFIG_DIR": "/h/.claude-cc1", "CODEX_HOME": "/h/.codex", "AM_BOT_ID": "b1", "XDG_CONFIG_HOME": "/h/.muse-m1"}
	IsolatePaneEnv(env)
	if want := map[string]any{"AM_BOT_ID": "b1", "XDG_CONFIG_HOME": "/h/.muse-m1", "MUSE_NO_AUTO_UPDATE": "1"}; !reflect.DeepEqual(env, want) {
		t.Errorf("%v, want %v", env, want)
	}
	if got := PaneUnsetLine(); got != " unset CLAUDE_CONFIG_DIR CODEX_HOME\n" {
		t.Errorf("%q", got)
	}
}

func TestLoginAnswerReadsBothLoggedOutMessagesAndTheUsageJSON(t *testing.T) {
	for _, c := range []struct {
		text            string
		loggedIn, known bool
	}{
		{"muse usage: not logged in: run `muse login` first", false, true},
		{"missing meta credentials: run `muse login` or set META_API_KEY, or save credentials at /h/.config/muse/auth.json", false, true},
		{`{"allowance":{"asOfMs":1,"tier":"Muse Code Everyday Usage","weekly":{"usedPercent":2},"window":{"usedPercent":6}},"hint":null,"schemaVersion":1}`, true, true},
		{`{"allowance":null,"reason":"unavailable"}`, false, false},
		{"curl: (6) Could not resolve host", false, false},
		{"", false, false},
	} {
		if in, known := ReadLoginAnswer(c.text); in != c.loggedIn || known != c.known {
			t.Errorf("%q: %v %v", c.text, in, known)
		}
	}
}

func TestOnlyAWholeLineLoggedOutErrorIsAnAuthFailure(t *testing.T) {
	for text, want := range map[string]bool{
		"not logged in: run `muse login` first":                                                                            true,
		"muse usage: not logged in: run `muse login` first\n":                                                              true,
		"missing meta credentials: run `muse login` or set META_API_KEY, or save credentials at /h/.config/muse/auth.json": true,
		"畫面是「not logged in: run `muse login` first」，我已經請使用者處理":                                                             false,
		"not logged in to the staging cluster":                                                                             false,
		"not logged in: run `muse login` first\n然後我重試了":                                                                    false,
		"": false,
	} {
		if IsAuthFailureLine(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}

func TestLoginScreenTakesTheDeviceURLAndItsCode(t *testing.T) {
	s := ParseLoginScreen("Open this URL:\n  https://auth.meta.com/oauth/device/?code=ABCD-1234\nPress Enter to open it in your browser:")
	if s.URL == nil || *s.URL != "https://auth.meta.com/oauth/device/?code=ABCD-1234" || s.DeviceCode == nil || *s.DeviceCode != "ABCD-1234" || s.AwaitingCode {
		t.Errorf("%+v", s)
	}
	for _, text := range []string{
		"https://evil.example/oauth/device/?code=ABCD-1234",
		"https://auth.meta.com/oauth/device/?code=AB$(id)",
		"https://auth.meta.com/oauth/device/",
	} {
		if got := ParseLoginScreen(text); got != (LoginScreen{}) {
			t.Errorf("%q: %+v", text, got)
		}
	}
}

func TestLatestKeepsOnlyTheNumericCoreOfTheChannelVersion(t *testing.T) {
	for body, want := range map[string]string{
		`{"channel":"muse-stable","version":"1.4.28-R10562.1","urgency":"none","min_version":null}`: "1.4.28",
		`{"version":"2.0.0"}`: "2.0.0",
	} {
		if got, err := Latest(body); err != nil || got != want {
			t.Errorf("%s: %q %v", body, got, err)
		}
	}
	for _, bad := range []string{`{"version":"<!doctype html>"}`, `{"version":"1.4"}`, `{"version":"1.4.x-R1"}`, `{"channel":"muse-stable"}`, "<html>"} {
		if got, err := Latest(bad); err == nil {
			t.Errorf("%s was accepted as %q", bad, got)
		}
	}
}

func TestTheInstallCommandOverridesTheNoAutoUpdateSwitch(t *testing.T) {
	if !strings.Contains(InstallCommand, "MUSE_NO_AUTO_UPDATE=0") || !strings.Contains(InstallCommand, "MUSE_SYNC_UPDATE=1") || !strings.HasSuffix(InstallCommand, "muse --version") {
		t.Error(InstallCommand)
	}
}

func TestShadowDirsSkipUnsetRelativeAndRealDirs(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want []ShadowDir
	}{
		{map[string]string{"XDG_CONFIG_HOME": "$HOME/.muse-m1"}, []ShadowDir{{"/h/.muse-m1", "/h/.config"}}},
		{map[string]string{"XDG_CONFIG_HOME": "~/.muse-m1", "XDG_DATA_HOME": "/d/m1"}, []ShadowDir{{"/h/.muse-m1", "/h/.config"}, {"/d/m1", "/h/.local/share"}}},
		{map[string]string{"XDG_CONFIG_HOME": "/h/.config/"}, []ShadowDir{}},
		{map[string]string{"XDG_CONFIG_HOME": "rel/dir"}, []ShadowDir{}},
		{map[string]string{"HOME": "/x"}, []ShadowDir{}},
	} {
		if got := ShadowDirs(c.env, "/h"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: %v, want %v", c.env, got, c.want)
		}
	}
}
