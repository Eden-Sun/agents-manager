package judge

import (
	"fmt"
	"strings"
	"testing"
)

func f64(v float64) *float64 { return &v }

func cfgOf(enabled bool, projects ...string) Config {
	return Config{Enabled: enabled, Projects: projects, MaxPerHour: 60}
}

func TestTheBadgeNamesJevTheProbabilityAndThatItOnlySuggests(t *testing.T) {
	if got := Badge(f64(0.874)); got != "🤖 Jev 建議（TypeSafe 型別判斷，機率 87%，只是建議，不會自動動作）" {
		t.Fatal(got)
	}
	if got := Badge(nil); got != "🤖 Jev 建議（TypeSafe 型別判斷，只是建議，不會自動動作）" {
		t.Fatal(got)
	}
	if got := Pct(1.7); got != "100%" {
		t.Fatal(got)
	}
	if got := Pct(-0.2); got != "0%" {
		t.Fatal(got)
	}
}

func TestMarkAddsTheSourceFieldsAndKeepsTheRest(t *testing.T) {
	p := Mark(map[string]any{"action": "x", "probability": 0.93}, f64(0.93))
	if p["suggested_by"] != "jev" || p["source_label"] != "Jev 建議" || p["suggestion_only"] != true || p["probability_pct"] != int64(93) {
		t.Fatalf("%v", p)
	}
	if p["action"] != "x" {
		t.Fatalf("%v", p)
	}
	if _, ok := Mark(map[string]any{}, nil)["probability_pct"]; ok {
		t.Fatal("probability_pct without a probability")
	}
}

func TestBothSwitchesMustBeOnAndTheFuseHolds(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		pid  string
		lbl  string
		n    int64
		want Skip
	}{
		{"default is off", Config{MaxPerHour: 60}, "P1", "agents-manager", 0, SkipDisabled},
		{"on but not listed", cfgOf(true), "P1", "agents-manager", 0, SkipProjectNotListed},
		{"listed but off", cfgOf(false, "P1"), "P1", "agents-manager", 0, SkipDisabled},
		{"on, another project", cfgOf(true, "other"), "P1", "agents-manager", 0, SkipProjectNotListed},
		{"listed by id", cfgOf(true, "P1"), "P1", "x", 0, SkipNone},
		{"listed by label, under the cap", cfgOf(true, "agents-manager"), "P1", "agents-manager", 59, SkipNone},
		{"at the cap", cfgOf(true, "agents-manager"), "P1", "agents-manager", 60, SkipFuse},
	}
	for _, c := range cases {
		if got := Gate(c.cfg, c.pid, c.lbl, c.n); got != c.want {
			t.Errorf("%s: Gate = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWildcardProjectsIncludeUnlistedProjectsButStillRequireEnabled(t *testing.T) {
	if got := Gate(cfgOf(true, "*"), "P2", "new project", 0); got != SkipNone {
		t.Fatal(got)
	}
	if got := Gate(cfgOf(false, "*"), "P2", "new project", 0); got != SkipDisabled {
		t.Fatal(got)
	}
}

func TestSecretsAreMaskedAndLayoutIsKept(t *testing.T) {
	eq := func(in, want string) {
		t.Helper()
		if got := Mask(in); got != want {
			t.Fatalf("Mask(%q)\n got %q\nwant %q", in, got, want)
		}
	}
	eq("  export GITHUB_TOKEN=ghp_abcdefghijklmnopqrstuvwxyz0123456789", "  export GITHUB_TOKEN="+Redacted)
	eq("key sk-ant-REDACTED done", "key "+Redacted+" done")
	eq("Authorization: Bearer abc.def.ghi", "Authorization: Bearer "+Redacted)
	eq("db_password: hunter2 # x", "db_password: "+Redacted+" # x")
	eq("DB_PASSWORD=hunter2", "DB_PASSWORD="+Redacted)
	eq("mail someone@example.com now", "mail "+Redacted+" now")
	eq("  gpt-5.6-luna xhigh · /Users/me/project/agents-manager", "  gpt-5.6-luna xhigh · ~/project/agents-manager")
	eq("  gpt-6-luna max · /home/user/project/agents-manager", "  gpt-6-luna max · ~/project/agents-manager")
	eq("cd:/home/user", "cd:~")
	eq("see https://example.com/home/feed", "see https://example.com/home/feed")
	eq("token 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "token "+Redacted)
	eq("a\n-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaA\n-----END OPENSSH PRIVATE KEY-----\nz", "a\n"+Redacted+"\nz")
	banner := "■ You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), or try again at 3:22 AM."
	eq(banner, banner)
	code := `    low.contains("you hit your weekly limit") || low.contains("you've hit your weekly limit")`
	eq(code, code)
	eq("@mention and a_long_snake_case_identifier_that_is_not_a_secret_0123", "@mention and a_long_snake_case_identifier_that_is_not_a_secret_0123")
}

func TestJSONShapedBearerAndBareJWTsAreMasked(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abcdefghijklmnopqrstuvwxyz012345"
	line := fmt.Sprintf(`{"Authorization": "Bearer %s"}`, jwt)
	out := Mask(line)
	if strings.Contains(out, "eyJzdWIiOiIxIn0") {
		t.Fatalf("JSON 形式的 Bearer 後面那條也要遮掉：%s", out)
	}
	if strings.Contains(out, jwt) {
		t.Fatal(out)
	}
	if !strings.Contains(out, "Bearer") {
		t.Fatal(out)
	}
	if got := Mask("token=" + jwt); got != "token="+Redacted {
		t.Fatal(got)
	}
	if got := Mask(jwt); got != Redacted {
		t.Fatal(got)
	}
	if got := Mask("  header: " + jwt + " ok"); got != "  header: "+Redacted+" ok" {
		t.Fatal(got)
	}
	if got := Mask("Authorization: Bearer " + jwt); got != "Authorization: Bearer "+Redacted {
		t.Fatal(got)
	}
	out = Mask(`{"authorization": "abcdefghijklmnopqrstuvwxyz0123456789"}`)
	if strings.Contains(out, "abcdefghijklmnopqrstuvwxyz0123456789") {
		t.Fatal(out)
	}
	if !strings.Contains(Mask(`cookie: "sess_abcdefghijklmnopqrstuvwxyz01234567"`), Redacted) {
		t.Fatal("cookie")
	}
	if got := Mask("Authorization: Token ghp_abcdefghijklmnopqrstuvwxyz0123"); got != "Authorization: Token "+Redacted {
		t.Fatal(got)
	}
}

func TestBareSchemesQueryStringsUserinfoAndJWEAreMaskedToo(t *testing.T) {
	eq := func(in, want string) {
		t.Helper()
		if got := Mask(in); got != want {
			t.Fatalf("Mask(%q)\n got %q\nwant %q", in, got, want)
		}
	}
	eq("Basic dXNlcjpwYXNzd29yZA==", "Basic "+Redacted)
	eq("Token ghp_abcdefghijklmnopqrstuvwxyz0123", "Token "+Redacted)
	eq("Digest username=admin", "Digest "+Redacted)
	eq("https://h.example.invalid/api?token=abcdef123456&page=2", "https://h.example.invalid/api?token="+Redacted+"&page=2")
	eq("curl 'https://x.invalid/v1?api_key=k-abc123&q=1'", "curl 'https://x.invalid/v1?api_key="+Redacted+"&q=1'")
	eq("https://x.invalid/p?key=abc&sig=def", "https://x.invalid/p?key="+Redacted+"&sig="+Redacted)
	eq("https://x.invalid/p?page=2&sort=name", "https://x.invalid/p?page=2&sort=name")
	eq("http://u:p@localhost:8080/path", Redacted)
	eq("mail someone@example.com now", "mail "+Redacted+" now")

	jwe := "eyJhbGciOiJSU0EtT0FFUCJ9.abcdefgh.ijklmnop.qrstuvwxyz012345.tag12345"
	eq(jwe, Redacted)
	eq("eyAiYWxnIjoiSFMyNTYifQ.eyJzdWIiOiIxIn0.sig12345", Redacted)

	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abcdefghijklmnopqrstuvwxyz012345"
	out := Mask(fmt.Sprintf(`{"Authorization": "Bearer %s"}`, jwt))
	if !strings.HasSuffix(out, `"}`) {
		t.Fatalf("版面要留著：%s", out)
	}
	if strings.Contains(out, jwt) {
		t.Fatal(out)
	}
}

func TestDottedWordsThatAreNotJWTsSurvive(t *testing.T) {
	for _, s := range []string{
		"gpt-5.6-luna",
		"v1.22.333-rc.1",
		"daemon/src/judge.rs:346",
		"web/src/api/index.ts",
		"eyJhbGci.short.x",
		"api.github.com",
		"0.93",
	} {
		if got := Mask(s); got != s {
			t.Errorf("%s 不是 JWT，不該被遮掉: got %q", s, got)
		}
	}
}

func TestOnlyTheTailOfTheScreenLeavesTheMachine(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	got := Tail(b.String())
	if !strings.HasPrefix(got, "line 140") {
		t.Fatal(got[:20])
	}
	if !strings.HasSuffix(got, "line 199") {
		t.Fatal(got)
	}
	var wide strings.Builder
	for i := 0; i < 60; i++ {
		wide.WriteString(strings.Repeat("x", 500) + "\n")
	}
	if n := len([]rune(Tail(wide.String()))); n != tailChars {
		t.Fatalf("chars = %d, want %d", n, tailChars)
	}
}

func TestTheRequestCarriesNoBotOrProjectIdentity(t *testing.T) {
	body := RequestBody("jev-1.14.0", "grok", "You hit your weekly limit.", "screen", true)
	state := body["state"].(map[string]any)
	keys := make([]string, 0, len(state))
	for k := range state {
		keys = append(keys, k)
	}
	if len(keys) != 4 {
		t.Fatalf("state keys = %v", keys)
	}
	for _, want := range []string{"agent", "composer_idle", "needle", "screen"} {
		if _, ok := state[want]; !ok {
			t.Fatalf("state misses %s: %v", want, keys)
		}
	}
	if body["model"] != "jev-1.14.0" {
		t.Fatal(body["model"])
	}
}

func TestMaskHidesAValueSpacedFromItsName(t *testing.T) {
	for _, line := range []string{
		"API_KEY = hunter2", "api_key =hunter2", "password : hunter2", "TOKEN = hunter2", "db_password := 'hunter2'",
		`"client_secret" : "hunter2",`, `password ="hunter2"`, "Authorization : Bearer hunter2", "secret => hunter2",
	} {
		got := Mask(line)
		if strings.Contains(got, "hunter2") || !strings.Contains(got, Redacted) {
			t.Fatalf("%q -> %q", line, got)
		}
	}
	for _, line := range []string{"the password was changed", "count = 3", "ratio : 4"} {
		if got := Mask(line); got != line {
			t.Fatalf("%q -> %q", line, got)
		}
	}
}
