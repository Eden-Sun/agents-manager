package agy

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	v, err := serdejson.DecodeAny(s)
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func jsonEq(t *testing.T, got, want any) {
	t.Helper()
	if !sameJSON(got, want) {
		a, _ := serdejson.MarshalSortedString(got)
		b, _ := serdejson.MarshalSortedString(want)
		t.Fatalf("got %s want %s", a, b)
	}
}

func mustMerge(t *testing.T, fn func() (string, bool, error)) string {
	t.Helper()
	out, changed, err := fn()
	if err != nil || !changed {
		t.Fatalf("merge = %v %v", changed, err)
	}
	return out
}

func unchanged(t *testing.T, fn func() (string, bool, error)) {
	t.Helper()
	_, changed, err := fn()
	if err != nil || changed {
		t.Fatalf("expected untouched: %v %v", changed, err)
	}
}

func failed(t *testing.T, fn func() (string, bool, error)) {
	t.Helper()
	_, _, err := fn()
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestTrustedWorkspacesAreAppendedOnceAndEverythingElseIsKept(t *testing.T) {
	existing := `{"colorScheme":"dark","trustedWorkspaces":["/a"],"permissions":{"allow":["command(git)"]}}`
	out := mustMerge(t, func() (string, bool, error) { return TrustedWorkspacesMerge(existing, []string{"/a", "/b"}) })
	v := decode(t, out)
	jsonEq(t, v["trustedWorkspaces"], []any{"/a", "/b"})
	jsonEq(t, v["colorScheme"], "dark")
	jsonEq(t, v["permissions"].(map[string]any)["allow"], []any{"command(git)"})
	unchanged(t, func() (string, bool, error) { return TrustedWorkspacesMerge(out, []string{"/b"}) })
	fresh := decode(t, mustMerge(t, func() (string, bool, error) { return TrustedWorkspacesMerge("", []string{"/x"}) }))
	jsonEq(t, fresh["trustedWorkspaces"], []any{"/x"})
}

func TestUnreadableOrWrongShapedSettingsAreNeverOverwritten(t *testing.T) {
	failed(t, func() (string, bool, error) { return TrustedWorkspacesMerge("{not json", []string{"/a"}) })
	failed(t, func() (string, bool, error) { return TrustedWorkspacesMerge("[1,2]", []string{"/a"}) })
	failed(t, func() (string, bool, error) {
		return TrustedWorkspacesMerge(`{"trustedWorkspaces":"/a"}`, []string{"/a"})
	})
	failed(t, func() (string, bool, error) { return StatuslineUnmerge("{not json") })
	failed(t, func() (string, bool, error) { return HooksMerge("[]", "agents-manager", "/d/agy-hook.sh") })
}

func TestOnlyOurOldStatusLineIsTakenOutOfTheUsersSettings(t *testing.T) {
	ours := `{"colorScheme":"dark","statusLine":{"type":"command","command":"'/data/agy-hook.sh' state","stack_with_default":true}}`
	v := decode(t, mustMerge(t, func() (string, bool, error) { return StatuslineUnmerge(ours) }))
	if _, ok := v["statusLine"]; ok {
		t.Fatal(v)
	}
	jsonEq(t, v["colorScheme"], "dark")
	unchanged(t, func() (string, bool, error) {
		return StatuslineUnmerge(`{"statusLine":{"type":"command","command":"/home/me/bar.sh"}}`)
	})
	unchanged(t, func() (string, bool, error) { return StatuslineUnmerge("") })
}

func TestTheStatusLineRidesOnThePerRunSettings(t *testing.T) {
	args := SessionSettingsArgs("/my data/agy-hook.sh")
	if len(args) != 2 || args[0] != "--settings" {
		t.Fatal(args)
	}
	v := decode(t, args[1])
	jsonEq(t, v["statusLine"], map[string]any{"type": "command", "command": "'/my data/agy-hook.sh' state", "stack_with_default": true})
}

func TestOurNamedHookIsFlatForTheThreeEventsAndOtherHooksSurvive(t *testing.T) {
	existing := `{"other-tool":{"enabled":true,"Stop":[{"type":"command","command":"x"}]},"version":1}`
	out := mustMerge(t, func() (string, bool, error) { return HooksMerge(existing, "agents-manager", "/my data/agy-hook.sh") })
	v := decode(t, out)
	jsonEq(t, v["other-tool"], decode(t, existing)["other-tool"])
	jsonEq(t, v["version"], 1)
	ours := v["agents-manager"].(map[string]any)
	jsonEq(t, ours["enabled"], true)
	for _, event := range HookEvents {
		h := ours[event].([]any)[0].(map[string]any)
		jsonEq(t, h["type"], "command")
		jsonEq(t, h["timeout"], 5)
		jsonEq(t, h["command"], "'/my data/agy-hook.sh' "+event)
		if _, ok := h["hooks"]; ok {
			t.Fatalf("%s: flat handler", event)
		}
		if _, ok := h["matcher"]; ok {
			t.Fatalf("%s: flat handler", event)
		}
	}
	if len(ours) != 1+len(HookEvents) {
		t.Fatalf("nothing but enabled + the three events: %v", ours)
	}
	unchanged(t, func() (string, bool, error) { return HooksMerge(out, "agents-manager", "/my data/agy-hook.sh") })
	repointed := mustMerge(t, func() (string, bool, error) { return HooksMerge(out, "agents-manager", "/elsewhere/agy-hook.sh") })
	if !strings.Contains(repointed, "/elsewhere/agy-hook.sh") || strings.Contains(repointed, "/my data/") {
		t.Fatal(repointed)
	}
}

func TestTheLocalHookAlsoSubscribesToAWrappedPreToolUseTheRemoteOneDoesNot(t *testing.T) {
	out := mustMerge(t, func() (string, bool, error) { return HooksMergeGuarded("{}", "agents-manager", "/d/agy-hook.sh") })
	g := decode(t, out)["agents-manager"].(map[string]any)["PreToolUse"].([]any)[0].(map[string]any)
	jsonEq(t, g["matcher"], PreToolUseMatcher)
	h := g["hooks"].([]any)[0].(map[string]any)
	jsonEq(t, h["type"], "command")
	jsonEq(t, h["command"], "'/d/agy-hook.sh' PreToolUse")
	jsonEq(t, h["timeout"], 5)
	if _, ok := g["command"]; ok {
		t.Fatal("不是扁平 handler")
	}
	unchanged(t, func() (string, bool, error) { return HooksMergeGuarded(out, "agents-manager", "/d/agy-hook.sh") })
	old := mustMerge(t, func() (string, bool, error) { return HooksMerge("{}", "agents-manager", "/d/agy-hook.sh") })
	if strings.Contains(old, "PreToolUse") {
		t.Fatal(old)
	}
	if up := mustMerge(t, func() (string, bool, error) { return HooksMergeGuarded(old, "agents-manager", "/d/agy-hook.sh") }); !strings.Contains(up, "PreToolUse") {
		t.Fatal(up)
	}
}

func TestTheRemoteHookSubscribesPreToolUseToTheShKillGuard(t *testing.T) {
	guard := "'/h/.config/agents-manager/kill-guard.sh' agy"
	out := mustMerge(t, func() (string, bool, error) {
		return HooksMergeRemote("{}", "agents-manager", "/h/.config/agents-manager/agy-hook.sh", guard)
	})
	v := decode(t, out)["agents-manager"].(map[string]any)
	g := v["PreToolUse"].([]any)[0].(map[string]any)
	jsonEq(t, g["matcher"], PreToolUseMatcher)
	h := g["hooks"].([]any)[0].(map[string]any)
	if c := h["command"].(string); !strings.HasPrefix(c, guard+" || printf ") {
		t.Fatal(c)
	}
	jsonEq(t, h["timeout"], 5)
	jsonEq(t, v["Stop"].([]any)[0].(map[string]any)["command"], "'/h/.config/agents-manager/agy-hook.sh' Stop")
	unchanged(t, func() (string, bool, error) {
		return HooksMergeRemote(out, "agents-manager", "/h/.config/agents-manager/agy-hook.sh", guard)
	})
}

func TestTheRemotePreToolUseAnswersDenyWhenTheGuardIsMissingAndStaysSilentWhenItAllows(t *testing.T) {
	run := func(guard string) (string, int) {
		out := mustMerge(t, func() (string, bool, error) { return HooksMergeRemote("{}", "agents-manager", "/h/agy-hook.sh", guard) })
		cmd := decode(t, out)["agents-manager"].(map[string]any)["PreToolUse"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"].(string)
		b, err := exec.Command("sh", "-c", cmd).Output()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return string(b), code
	}
	out, code := run("'/no/such/kill-guard.sh' agy")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	deny := decode(t, out)
	jsonEq(t, deny["decision"], "deny")
	jsonEq(t, deny["reason"], KillGuardUnavailableMsg)
	if out, code := run("true"); code != 0 || out != "" {
		t.Fatalf("%q %d", out, code)
	}
}

func TestTheRemoteDispatcherStaysSilentForPreToolUse(t *testing.T) {
	run := func(script, event string, env []string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "dispatch.sh")
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", path, event)
		cmd.Stdin = strings.NewReader("{}")
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		return string(out)
	}
	plain := []string{"PATH=" + os.Getenv("PATH")}
	if out := run(RemoteDispatchScript("root", ""), "PreToolUse", plain); out != "" {
		t.Fatalf("PreToolUse without bot env must print no decision, got %q", out)
	}
	if out := run(RemoteDispatchScript("root", "demo"), "PreToolUse", append(plain, "AM_BOT_ID=b", "AM_HOOK_TOKEN=t")); out != "" {
		t.Fatalf("PreToolUse on instance mismatch must print no decision, got %q", out)
	}
	if out := run(RemoteDispatchScript("root", ""), "Stop", plain); out != "{}\n" {
		t.Fatalf("Stop still answers {}, got %q", out)
	}
}

func TestInstancesGetTheirOwnHookName(t *testing.T) {
	if HookName("") != "agents-manager" || HookName("dev") != "agents-manager-dev" {
		t.Fatal(HookName(""), HookName("dev"))
	}
}

func TestUnavailableDecisionMatchesRust(t *testing.T) {
	want := map[string]any{"decision": "deny", "reason": KillGuardUnavailableMsg}
	if got := decode(t, UnavailableDecision()); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if UnavailableDecision() != `{"decision":"deny","reason":"`+KillGuardUnavailableMsg+`"}` {
		t.Fatal(UnavailableDecision())
	}
}
