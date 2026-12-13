package configcheck

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func ptr[T any](v T) *T { return &v }

func host(name, ssh string) config.HostCfg {
	return config.HostCfg{Name: name, SSH: ssh, SSHPort: 22, HerdrSession: "agents-manager"}
}

func withHosts(h ...config.HostCfg) config.Config {
	c := config.DefaultConfig()
	c.Hosts = h
	return c
}

func mustFail(t *testing.T, what string, cfg config.Config, needle string) {
	t.Helper()
	err := Validate(cfg)
	if err == nil {
		t.Fatalf("%s: expected an error", what)
	}
	if !strings.Contains(err.Error(), needle) {
		t.Fatalf("%s: %v does not contain %q", what, err, needle)
	}
	if !strings.Contains(err.Error(), "config.toml 未變更") || !IsInvalid(err) {
		t.Fatalf("%s: not an Invalid error: %v", what, err)
	}
}

func TestHandEditedHostsAreValidatedLikeTheAPIValidatesThem(t *testing.T) {
	if err := Validate(withHosts(host("mac_builder", "me@10.0.0.2"))); err != nil {
		t.Fatal(err)
	}
	if err := Validate(withHosts(host("mac_builder", " me@10.0.0.2 "))); err != nil {
		t.Fatal(err)
	}
	blank := func(s string) config.HostCfg {
		h := host("mac_builder", "me@10.0.0.2")
		h.HerdrSession = s
		return h
	}
	opts := host("mac_builder", "me@10.0.0.2")
	opts.SSHOpts = []string{"-o", "ProxyCommand=true"}
	for _, c := range []struct {
		what   string
		cfg    config.Config
		needle string
	}{
		{"保留字 local", withHosts(host("local", "me@10.0.0.2")), "reserved"},
		{"名字不合 slug", withHosts(host("MAC_BUILDER", "me@10.0.0.2")), "invalid host name"},
		{"名字帶斜線", withHosts(host("a/b", "me@10.0.0.2")), "invalid host name"},
		{"空的 ssh", withHosts(host("mac_builder", "   ")), "empty ssh target"},
		{"同名兩列", withHosts(host("mac_builder", "a@1"), host("mac_builder", "b@2")), "duplicate"},
		{"空的 herdr_session", withHosts(blank("")), "empty herdr_session"},
		{"herdr_session 只有空白", withHosts(blank("  ")), "empty herdr_session"},
		{"ssh 以 - 開頭", withHosts(host("mac_builder", "-oProxyCommand=true")), "ssh target"},
		{"ssh 帶空白", withHosts(host("mac_builder", "me@host extra")), "ssh target"},
		{"herdr_session 帶斜線", withHosts(blank("../../x")), "herdr_session"},
		{"herdr_session 帶引號", withHosts(blank("a\"b")), "herdr_session"},
		{"ssh_opts 帶 ProxyCommand", withHosts(opts), "ssh_opts"},
	} {
		mustFail(t, c.what, c.cfg, c.needle)
	}
}

func bot(id *string, name string) config.BotCfg {
	return config.BotCfg{ID: id, Name: name, Kind: "claude"}
}

func proj(id *string, label string, bots ...config.BotCfg) config.ProjectCfg {
	return config.ProjectCfg{ID: id, Path: "/tmp", Label: label, Mode: ptr("parent_child"), Host: ptr("local"), Bots: bots}
}

func withProjects(p ...config.ProjectCfg) config.Config {
	c := config.DefaultConfig()
	c.Projects = p
	return c
}

func TestDuplicateIDsAndNamesAreRefusedBeforeTheyMergeIntoOneRow(t *testing.T) {
	if err := Validate(withProjects(proj(ptr("p1"), "a", bot(ptr("b1"), "worker")), proj(ptr("p2"), "b", bot(ptr("b2"), "worker")))); err != nil {
		t.Fatal(err)
	}
	if err := Validate(withProjects(proj(ptr("p1"), "a", bot(nil, "one"), bot(nil, "two")))); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what   string
		cfg    config.Config
		needle string
	}{
		{"兩個專案同 id", withProjects(proj(ptr("p1"), "a"), proj(ptr("p1"), "b")), "duplicate project id"},
		{"同一專案兩顆 bot 同 id", withProjects(proj(ptr("p1"), "a", bot(ptr("b1"), "one"), bot(ptr("b1"), "two"))), "duplicate bot id"},
		{"不同專案各一顆 bot 同 id", withProjects(proj(ptr("p1"), "a", bot(ptr("b1"), "one")), proj(ptr("p2"), "b", bot(ptr("b1"), "two"))), "duplicate bot id"},
		{"同一專案兩顆 bot 同名", withProjects(proj(ptr("p1"), "a", bot(ptr("b1"), "worker"), bot(ptr("b2"), "worker"))), "duplicate bot name"},
	} {
		mustFail(t, c.what, c.cfg, c.needle)
	}
}

func TestRejectsInvalidProjectAndBotIDs(t *testing.T) {
	for _, id := range []string{"../..", "foo/bar", `..\..`, ""} {
		err := Validate(withProjects(proj(ptr(id), "demo", bot(ptr("bot-1"), "worker"))))
		if err == nil || !strings.Contains(err.Error(), "invalid project id") || !strings.Contains(err.Error(), id) {
			t.Fatalf("project id %q: %v", id, err)
		}
		err = Validate(withProjects(proj(ptr("project-1"), "demo", bot(ptr(id), "worker"))))
		if err == nil || !strings.Contains(err.Error(), "invalid bot id") || !strings.Contains(err.Error(), "worker") || !strings.Contains(err.Error(), "demo") {
			t.Fatalf("bot id %q: %v", id, err)
		}
	}
}

func TestProjectionRejectsReservedEnvAndNULArgsFromHandEditedConfig(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Identities = []config.IdentityCfg{{Name: "cc1", Kind: "claude", Env: map[string]string{"AM_RUN_ID": "forged"}}}
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "identity `cc1`: Bad(\"env key `AM_RUN_ID` is reserved") {
		t.Fatalf("identity env: %v", err)
	}
	cfg.Identities[0].Env = nil
	cfg.Identities[0].Args = []string{"--flag\x00injected"}
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), `Bad("args must not contain NUL")`) {
		t.Fatalf("identity args: %v", err)
	}
	cfg.Identities = nil
	b := bot(ptr("b1"), "worker")
	b.Env = map[string]string{"AM_RUN_ID": "forged"}
	cfg.Projects = []config.ProjectCfg{proj(ptr("p1"), "demo", b)}
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "bot `worker`") {
		t.Fatalf("bot env: %v", err)
	}
	cfg.Projects[0].Bots[0].Env = nil
	cfg.Projects[0].Bots[0].Args = []string{"--flag\x00injected"}
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Fatalf("bot args: %v", err)
	}
}

func TestAZeroSSHPortIsRefusedBeforeItCanBeWritten(t *testing.T) {
	h := host("mac_builder", "mac_builder@host")
	h.SSHPort = 0
	h.HerdrSession = "s"
	mustFail(t, "hosts", withHosts(h), "ssh_port")
	cfg := config.DefaultConfig()
	cfg.Build.Remote.SSHPort = ptr(uint16(0))
	mustFail(t, "build.remote", cfg, "ssh_port")
}

func TestAnIdentityNameIsResolvedOnTheBotsOwnHost(t *testing.T) {
	text := func(kind string) string {
		return "[server]\nlisten = '127.0.0.1:7788'\n\n" +
			"[[identities]]\nname = 'work'\nkind = 'claude'\n\n" +
			"[[identities]]\nname = 'work'\nkind = 'codex'\nhost = 'mac_builder'\n\n" +
			"[[projects]]\nid = 'p1'\npath = '/Users/me/wt'\nlabel = 'wt'\nhost = 'mac_builder'\n\n" +
			"[[projects.bots]]\nid = 'b1'\nname = 'worker'\nkind = '" + kind + "'\nidentity = 'work'\n"
	}
	cfg, err := config.Parse([]byte(text("codex")))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(cfg); err != nil {
		t.Fatalf("mac_builder 的 work 是 codex：%v", err)
	}
	cfg, err = config.Parse([]byte(text("claude")))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "is for codex") {
		t.Fatalf("%v", err)
	}
}

func TestHandEditedFileKeepsExplicitBlankSessionAndZeroPort(t *testing.T) {
	cfg, err := config.Parse([]byte("[[hosts]]\nname = 'mac_builder'\nssh = 'me@h'\nherdr_session = ''\n"))
	if err != nil {
		t.Fatal(err)
	}
	mustFail(t, "blank session", cfg, "empty herdr_session")
	cfg, err = config.Parse([]byte("[[hosts]]\nname = 'mac_builder'\nssh = 'me@h'\nssh_port = 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	mustFail(t, "zero port", cfg, "ssh_port must be 1..65535")
	cfg, err = config.Parse([]byte("[[hosts]]\nname = 'mac_builder'\nssh = 'me@h'\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(cfg); err != nil {
		t.Fatalf("defaults fill missing keys: %v", err)
	}
}

func TestProjectAndBotRulesFollowRust(t *testing.T) {
	expert := func(bots ...config.BotCfg) config.Config {
		p := proj(ptr("p1"), "x", bots...)
		p.Mode = ptr("expert")
		return withProjects(p)
	}
	role := func(name, r string) config.BotCfg {
		b := bot(nil, name)
		b.Role = ptr(r)
		return b
	}
	bad := proj(ptr("p1"), "x")
	bad.Mode = ptr("")
	mustFail(t, "空 mode", withProjects(bad), "invalid project mode")
	mustFail(t, "未知角色", withProjects(proj(nil, "x", role("a", "boss"))), "invalid bot role")
	mustFail(t, "specialist 缺 track", withProjects(proj(nil, "x", role("a", "specialist"))), "track_required")
	mustFail(t, "expert 沒有 manager", expert(role("a", "executor")), "exactly one manager")
	mustFail(t, "expert 兩個 manager", expert(role("a", "manager"), role("b", "manager")), "exactly one manager")
	if err := Validate(expert(role("a", "manager"), role("b", "executor"))); err != nil {
		t.Fatal(err)
	}
	noMode := proj(nil, "x")
	noMode.Mode, noMode.Host = nil, nil
	if err := Validate(withProjects(noMode)); err != nil {
		t.Fatalf("缺 mode／host 用預設：%v", err)
	}
	handed := proj(nil, "x")
	handed.HandedOffTo = ptr(" ")
	mustFail(t, "空 handed_off_to", withProjects(handed), "empty handed_off_to")
	mustFail(t, "bot 名字帶 @", withProjects(proj(nil, "x", bot(nil, "a@b"))), "invalid bot name")
	k := bot(nil, "a")
	k.Kind = "gemini"
	mustFail(t, "未知 bot kind", withProjects(proj(nil, "x", k)), "invalid bot kind `gemini` (must be claude, codex, grok, agy, muse, muse-claude, claude-api, openai-api)")
	k.Kind = "openai-api"
	if err := Validate(withProjects(proj(nil, "x", k))); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Identities = []config.IdentityCfg{{Name: "w", Kind: "gemini"}}
	mustFail(t, "未知 identity kind", cfg, "invalid identity kind `gemini` (must be claude, codex, grok, agy or muse)")
	cfg.Identities = []config.IdentityCfg{{Name: "W", Kind: "claude"}}
	mustFail(t, "identity 名字", cfg, "invalid identity name `W`")
	ttl := config.DefaultConfig()
	ttl.Build.LeaseTTLSecs = ptr(uint64(5))
	mustFail(t, "lease ttl", ttl, "[build] lease_ttl_secs must be 10..=86400, got 5")
}

func TestBotIdentityReferencesFollowRust(t *testing.T) {
	ref := func(kind, idn string) config.Config {
		b := bot(nil, "a")
		b.Kind, b.Identity = kind, ptr(idn)
		return withProjects(proj(nil, "x", b))
	}
	if err := Validate(ref("claude", "cc3")); err != nil {
		t.Fatalf("shell 身份不必寫在 config：%v", err)
	}
	if err := Validate(ref("agy", "ag0")); err != nil {
		t.Fatalf("agy 內建預設：%v", err)
	}
	if err := Validate(ref("claude", "")); err != nil {
		t.Fatalf("空字串等於沒指定：%v", err)
	}
	mustFail(t, "未知身份", ref("claude", "ghost"), "bot `a` references unknown identity `ghost`")
	cfg := ref("claude", "work")
	cfg.Identities = []config.IdentityCfg{{Name: "work", Kind: "codex"}}
	mustFail(t, "kind 不符", cfg, "identity `work` is for codex but bot `a` is claude")
}

func TestDaemonURLMustBeABareHTTPOrigin(t *testing.T) {
	for _, ok := range []string{"http://100.80.47.75:7788", "https://agm.example/", "http://[::1]:7788/"} {
		h := host("mac_builder", "me@h")
		h.DaemonURL = ptr(ok)
		if err := Validate(withHosts(h)); err != nil {
			t.Fatalf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"ftp://h/", "http://u:p@h/", "http://h/api", "http://h/?", "http://h/?a=1", "http://h/#", "http:///x", "not a url"} {
		h := host("mac_builder", "me@h")
		h.DaemonURL = ptr(bad)
		mustFail(t, bad, withHosts(h), "invalid host daemon_url")
	}
}
