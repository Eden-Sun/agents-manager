package setup

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func same(t *testing.T, name, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	at := 0
	for at < len(got) && at < len(want) && got[at] == want[at] {
		at++
	}
	lo, hi := max(0, at-40), min(len(want), at+40)
	t.Errorf("%s: first difference at byte %d (got len %d, want len %d)\n got: %q\nwant: %q", name, at, len(got), len(want), got[lo:min(len(got), hi)], want[lo:hi])
}

func pinText(t *testing.T, name, got, wantHash string) {
	t.Helper()
	if h := fmt.Sprintf("%x", sha256.Sum256([]byte(got))); h != wantHash {
		t.Errorf("%s: sha256 %s (len %d), want %s", name, h, len(got), wantHash)
	}
}

func TestInjectedTextsPinnedByteForByte(t *testing.T) {
	t.Parallel()
	pinText(t, "child_agent_rules", ChildAgentRules(), "e8fd60c9b022311785fb26db5ad2fed0ac637081c0556504a670fbaf0783a7de")
	pinText(t, "herdrSkillDesc", herdrSkillDesc, "32d7e38a55f5e6c3791f75428a5cc5d869be1067af4bffde1b67081821f2350e")
	pinText(t, "herdrSkillRulesFormat", herdrSkillRulesFormat, "b12314e0f057a17cb013c50cb6b6880ab4c3b04ec036e03b19629e7d9bfbae57")
	pinText(t, "agent_name_note", AgentNameNote("N"), "67d32bd00ad59794f154aaceb57b25d1a42fd336e4c354368e70975c56e80ab2")
	pinText(t, "child_agent_name_note", ChildAgentNameNote(), "314c1577a186ac01cc95fda3c12bc4abf3a5f12ff39758f503f558d01ab25e18")
	pinText(t, "codex_trailer", CodexCommitAttribution(ptr("M")), "a335f149c8340b83ce240cb37d48ed8bd8588341515b6eabb8fa6cd3c58a4932")
	pinText(t, "codex_trailer_default", CodexCommitAttribution(nil), "57cb5d65df5b36ab51e1f809ecdf420670c89cd7e43cdd8edab7915c93e2ca4c")
	pinText(t, "grok_reference_at_startup", PersonaArgs(testBot("grok"), "n", nil, ptr("/p"))[1], "912be43481bd2bd58c4e1d7a2542c0cfc815c6739c127dc131783cfcb01c2d73")
}

func TestRemoteHookTemplateGoldenHashPinned(t *testing.T) {
	t.Parallel()
	const want = "33134d1d754ee8a2b07d8f75570b1fdafc6fecee3a8e0da8171980630d0ee522"
	if h := fmt.Sprintf("%x", sha256.Sum256([]byte(remoteHookTemplate))); h != want {
		t.Fatalf("remoteHookTemplate sha256 = %s, want %s", h, want)
	}
}

func TestAuxiliaryTextsPinned(t *testing.T) {
	t.Parallel()
	pinText(t, "kill_guard_msg", killGuardUnavailableMsg, "6ef25004f5bde8d27e0e91536b5e3df88f813e1f729fabf75b65a1affe973b91")
	pinText(t, "time_zone_section", timeZoneSectionFormat, "446d8caeaaa60f3e3233106a84c9776c160ac0fd63786c8614b15240df52472b")
	pinText(t, "source_header", sourceDocument("P", "H", "body"), "4e643d77b314554e432e9d9d8ef03c286f08bb6a890d8cc805edcaf8dcb4f219")
	pinText(t, "unreadable_action", unreadableAction, "958d857e36b89c4a5cec4a9fdf7ccae0b11d5de19047b29578446d9f44fca184")
	wantEnv := [][2]string{
		{"CLAUDE_CODE_RETRY_WATCHDOG", "1"},
		{"CLAUDE_CODE_RETRY_WATCHDOG_MAX_WAIT_MS", "600000"},
		{"CLAUDE_CODE_RETRY_WATCHDOG_MAX_USAGE_LIMIT_WAIT_MS", "60000"},
		{"CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG", "1"},
		{"CLAUDE_CODE_SHOW_HIDDEN_CHARACTERS", "0"},
		{"CLAUDE_CODE_DIM_BEHIND_DIALOGS", "0"},
	}
	if len(claudePaneEnv) != len(wantEnv) {
		t.Fatalf("claudePaneEnv = %v", claudePaneEnv)
	}
	for i, kv := range wantEnv {
		if claudePaneEnv[i] != kv {
			t.Errorf("env[%d] = %v, want %v", i, claudePaneEnv[i], kv)
		}
	}
}

func TestRemoteScriptsPinned(t *testing.T) {
	t.Parallel()
	pinText(t, "remote_grok_dispatcher", RemoteGrokDispatchSH("R", "i"), "064b1ead63f33377fe558dbac9677f39730eaaa799d55795eb892d5821eab3db")
	pinText(t, "local_grok_dispatcher", LocalGrokDispatchSH("/x", "/d", ""), "eed818e4e1b3ff8c0d786726028fad443ba056d8c5ef37a24feca738f69b59a4")
	pinText(t, "grok_read_script", remoteGrokReadScript("/h", "f"), "2ac5425c3cfa32ed2c2fffa8361b3345821d4a244f90020c1afe2dbc1eae20c9")
	pinText(t, "grok_expect_script(hash)", remoteGrokExpectScript("f", ptr("abc")), "a6a7e0780ab1eb43ca3cefa4b82f9acda5cc5232ddb1b573493f9bdffdf9f5e4")
	pinText(t, "grok_expect_script(no hash)", remoteGrokExpectScript("f", nil), "f13377dda87d61fad59763869cc364324e4c099b864f8f081255d9cab6366a93")
	pinText(t, "skill_script", remoteSkillScript("/d", "doc\n"), "6428290ce9590b0ba2651f346f2e2f45e6914fdf39ba87e84220a22da2005a4f")
	pinText(t, "profile_read_script", remoteProfileReadScript("/p"), "c98175b2454f52087a8baf1d74c0b728b74626f478764e72139cab6856e8cef3")
	profileWrite := remoteProfileWriteScript("/p", "c")
	tmpToken := profileWrite[strings.Index(profileWrite, "\nT=")+3:]
	tmpToken = tmpToken[:strings.IndexByte(tmpToken, '\n')]
	pinText(t, "profile_write_script", strings.ReplaceAll(profileWrite, tmpToken, "{tmp}"), "1bd3d6a14ae061f0bca67391654f1edd1cf8e6a8b8b6318c8916403f3065d4b5")
	pinText(t, "instructions_script", remoteInstructionsScript("/f", "text\n", 0o600), "e1eb21138d0a8f6ea37cbe1b940c5fc11ad1b602738739e39fbc0750f70115fc")
	h := newHarness(t, "")
	h.exec.handler = replies(func(string) (string, error) { return "AM_MD_OK\n", nil })
	host, _ := h.hosts.Lookup(t.Context(), "box")
	h.readRemoteMD(t.Context(), host, "/m")
	pinText(t, "agent_md_read_script", h.exec.calls[0], "65db5efd3410db4a28f1562c21da2d56b94df7fa2d8fc62fcb1f51b6ff2f4ecd")
}

func TestInstallScriptsPinned(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "")
	host, _ := h.hosts.Lookup(t.Context(), "box")
	h.exec.handler = replies(func(string) (string, error) { return "AM_INSTALLED\n", nil })
	bot := testBot("claude")
	if _, err := h.installRemoteHook(t.Context(), host, bot, "Asia/Taipei", false, ""); err != nil {
		t.Fatal(err)
	}
	pinText(t, "remote_hook_install_script", h.exec.calls[0], "53effa4c2409a467a8c730b343fd982707a6f6be8df5e4874bdabe4c33e3d703")
	h.exec.calls = nil
	h.exec.handler = replies(func(s string) (string, error) {
		if strings.Contains(s, "AM_GROK_INSTALLED") {
			return "AM_GROK_INSTALLED\n", nil
		}
		return "AM_GROK_MISSING\n", nil
	})
	if _, err := h.installRemoteGrokHook(t.Context(), host, nil); err != nil {
		t.Fatal(err)
	}
	pinText(t, "remote_grok_install_script", h.exec.calls[1], "e4cbf4615273f6e43dd0d327bc2fea033597571991e70b74b6892cd8da73b160")
}

func TestInjectedClaudeNumericEnvCarriesNoUnitSuffix(t *testing.T) {
	t.Parallel()
	for _, kv := range claudePaneEnv {
		if kv[1] == "" {
			t.Errorf("%s is empty", kv[0])
		}
		for _, c := range kv[1] {
			if c < '0' || c > '9' {
				t.Errorf("%s=%q: claude 2.1.339 reads `64k` as 64000 and ignores `60s`; inject plain digits only", kv[0], kv[1])
				break
			}
		}
	}
}
