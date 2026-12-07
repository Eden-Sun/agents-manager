package quota

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAnIdentitySharesTheDefaultAccountUnlessItSetsThatKindsHome(t *testing.T) {
	cc0 := envOf()
	cc1 := envOf("CLAUDE_CONFIG_DIR", "$HOME/.claude-ccompany")
	cc2 := envOf("CLAUDE_CONFIG_DIR", "$HOME/.claude-cc2", "CODEX_HOME", "$HOME/.codex-cc2")
	check(t, IdentitySharesDefault("codex", cc0), "codex 預設帳號")
	check(t, IdentitySharesDefault("codex", cc1), "cc1 沒有 CODEX_HOME：對 codex 就是預設帳號")
	check(t, !IdentitySharesDefault("codex", cc2), "cc2 有自己的 CODEX_HOME 才分開")
	check(t, IdentitySharesDefault("claude", cc0), "claude 預設帳號")
	check(t, !IdentitySharesDefault("claude", cc1), "對 claude，cc1 有自己的 config dir")
	check(t, IdentitySharesDefault("grok", cc2), "沒有 GROK_HOME 的身份對 grok 是預設帳號")
}

func TestHostsArePolledAtTheSameTime(t *testing.T) {
	var arrived sync.WaitGroup
	arrived.Add(2)
	var done atomic.Int64
	finished := make(chan struct{})
	go func() {
		ForEachHost([]string{"local", "mac_builder"}, func(string) {
			arrived.Done()
			arrived.Wait()
			done.Add(1)
		})
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("一台一台跑會卡在 barrier")
	}
	equal(t, done.Load(), int64(2), "全部跑完才回來")
}

func TestKeysAreHostScoped(t *testing.T) {
	equal(t, QuotaKey("local", "claude"), "claude", "本機 key 不加前綴")
	equal(t, QuotaKey("local", "claude:cc1"), "claude:cc1", "本機分身 key 不加前綴")
	equal(t, QuotaKey("mac_builder", "claude:cc1"), "mac_builder/claude:cc1", "遠端 key 加主機前綴")
	hosts := []string{"local", "mac_builder"}
	h, b := HostOfKey("claude", hosts)
	equal(t, []string{h, b}, []string{"local", "claude"}, "無前綴")
	h, b = HostOfKey("mac_builder/claude:cc1", hosts)
	equal(t, []string{h, b}, []string{"mac_builder", "claude:cc1"}, "有前綴")
	h, b = HostOfKey("gone/claude", hosts)
	equal(t, []string{h, b}, []string{"local", "gone/claude"}, "未知主機前綴視為本機")
}

func TestCodexBotsOnCc1ShareTheBareKeyAndCc2KeepsItsOwn(t *testing.T) {
	ids := newFakeIdentities()
	ids.detect(LocalHost,
		IdentityCfg{Name: "cc0", Kind: "claude", Env: envOf()},
		IdentityCfg{Name: "cc1", Kind: "claude", Env: envOf("CLAUDE_CONFIG_DIR", "$HOME/.claude-ccompany")},
		IdentityCfg{Name: "cc2", Kind: "claude", Env: envOf("CLAUDE_CONFIG_DIR", "$HOME/.claude-cc2", "CODEX_HOME", "$HOME/.codex-cc2")},
		IdentityCfg{Name: "cx2", Kind: "codex", Env: envOf("CODEX_HOME", "$HOME/.codex-cx2")},
	)
	base := func(kind, identity string) string {
		return QuotaBaseForHost(ids, LocalHost, kind, sp(identity))
	}
	equal(t, base("codex", "cc1"), "codex", "cc1 的 codex bot 寫裸 codex")
	equal(t, base("codex", "cc0"), "codex", "cc0 的 codex bot 寫裸 codex")
	equal(t, base("codex", "cc2"), "codex", "cc2 的 kind 是 claude，對 codex 視為共用")
	equal(t, base("codex", "cx2"), "codex:cx2", "codex 自己的身份才分開")
	equal(t, base("claude", "cc1"), "claude:cc1", "claude 的 cc1 有自己的 config dir")
	equal(t, base("codex", "nobody"), "codex:nobody", "查不到的身份寧可分開")
}

func TestTheLimitKeyIsNotGuessedBeforeTheIdentitiesAreKnown(t *testing.T) {
	ids := newFakeIdentities()
	_, err := ResolveQuotaBase(ids, LocalHost, "claude", sp("cc0"))
	check(t, err != nil, "偵測之前：cc0 是不是預設帳號還不知道")
	got, err := ResolveQuotaBase(ids, LocalHost, "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, got, "claude", "沒有身份就是裸 kind")
	ids.addConfig(IdentityCfg{Name: "hand", Kind: "claude", Env: envOf("CLAUDE_CONFIG_DIR", "/x")})
	got, err = ResolveQuotaBase(ids, LocalHost, "claude", sp("hand"))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, got, "claude:hand", "手寫的身份不必等偵測")
	ids.detect(LocalHost, IdentityCfg{Name: "cc0", Kind: "claude", Env: envOf()})
	got, err = ResolveQuotaBase(ids, LocalHost, "claude", sp("cc0"))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, got, "claude", "偵測完：cc0 就是預設帳號")
	got, err = ResolveQuotaBase(ids, LocalHost, "claude", sp("nobody"))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, got, "claude:nobody", "偵測完還查不到：照舊分開")
}
