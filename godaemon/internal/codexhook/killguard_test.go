package codexhook

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func decodeMap(t *testing.T, s string) map[string]any {
	t.Helper()
	v, err := serdejson.DecodeAny(s)
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func guardGroups(t *testing.T, s string) []any {
	t.Helper()
	return decodeMap(t, s)["hooks"].(map[string]any)[guardEvent].([]any)
}

func TestGuardTrustHashIdentityIncludesTheBashMatcher(t *testing.T) {
	identity := map[string]any{"event_name": "pre_tool_use", "hooks": []any{map[string]any{"async": false, "command": "x", "timeout": 5, "type": "command"}}, "matcher": "Bash"}
	got, _ := serdejson.MarshalSortedString(identity)
	if got != `{"event_name":"pre_tool_use","hooks":[{"async":false,"command":"x","timeout":5,"type":"command"}],"matcher":"Bash"}` {
		t.Fatal(got)
	}
	if GuardTrustHash("x", PolicyLegacy) == TrustHash("stop", "x") {
		t.Fatal("guard hash must differ from the stop hash")
	}
}

func TestGuardTrustHashMatchesCodex0172CurrentHash(t *testing.T) {
	got := GuardTrustHash("[ -z \"${AM_BOT_ID:-}\" ] || \"$AM_DAEMON_EXE\" hook codex --bot \"$AM_BOT_ID\" --data-dir '/d' || { echo 'x' >&2; exit 2; }", PolicyLegacy)
	if got != "sha256:795ea87b66936f6ee6a63247053e9c62e98b7ef201d9c0095ed48f16853c3163" {
		t.Fatal(got)
	}
}

func TestGuardTrustHashMatchesCodex0173CurrentHash(t *testing.T) {
	if got := GuardTrustHash("exit 7", PolicyBlock); got != "sha256:45691369962bfdeabbc62ae0036ea3f2e8d25a16c0326b319ab27dd7c7ff2ea9" {
		t.Fatal(got)
	}
}

func TestOnlySupportedCodexVersionsGetOnFailureBlock(t *testing.T) {
	for _, c := range []struct {
		version string
		block   bool
	}{{"0.172.9", false}, {"0.173.0", true}, {"0.174.0", true}, {"1.0.0", true}} {
		policy := FailurePolicyFromVersion(c.version)
		if policy == PolicyNone {
			t.Fatal(c.version)
		}
		_, hooks, err := GuardPlanInstall("", "guard", policy)
		if err != nil || hooks == nil {
			t.Fatal(err)
		}
		h := guardGroups(t, *hooks)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)
		v, ok := h["onFailure"]
		if ok != c.block || (ok && v != "block") {
			t.Fatalf("%s: %v %v", c.version, v, ok)
		}
	}
	if FailurePolicyFromVersion("unknown") != PolicyNone {
		t.Fatal("unknown must be none")
	}
}

func TestGuardMergeAppendsAfterUserGroupsAndIsIdempotent(t *testing.T) {
	cmd := GuardLocalCommand("/d")
	existing := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"user"}]}],"Stop":[]}}`
	plan, merged, err := GuardPlanInstall(existing, cmd, PolicyNone)
	if err != nil || merged == nil || plan.target.index != 1 {
		t.Fatal(plan, err)
	}
	groups := guardGroups(t, *merged)
	if groups[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"] != "user" || groups[1].(map[string]any)["matcher"] != "Bash" {
		t.Fatal(*merged)
	}
	again, change, err := GuardPlanInstall(*merged, cmd, PolicyNone)
	if err != nil || again.target != plan.target || change != nil {
		t.Fatal(again, change, err)
	}
	edited := strings.Replace(*merged, "\"timeout\": 5", "\"timeout\": 9", 1)
	if edited == *merged {
		t.Fatal("fixture did not change")
	}
	if _, _, err := GuardPlanInstall(edited, cmd, PolicyNone); err == nil {
		t.Fatal("a group of ours someone changed is reported, not rewritten")
	}
}

func TestGuardStatusCoversEveryState(t *testing.T) {
	cmd := GuardRemoteCommand("/h/.config/agents-manager/kill-guard.sh")
	path := "/c/hooks.json"
	inspect := func(hooks, config string) StopHookStatus {
		st, err := GuardStatusIn(hooks, config, path, cmd, PolicyNone)
		if err != nil {
			t.Fatal(err)
		}
		return st.Trust
	}
	if inspect("", "") != StopNotInstalled {
		t.Fatal("not installed")
	}
	plan, hooks, err := GuardPlanInstall("", cmd, PolicyNone)
	if err != nil {
		t.Fatal(err)
	}
	if inspect(*hooks, "") != StopUntrusted {
		t.Fatal("untrusted")
	}
	key := GuardStateKey(path, plan.target.index)
	if key != "/c/hooks.json:pre_tool_use:0:0" {
		t.Fatal(key)
	}
	stale, _, _ := TrustEdit("", key, "sha256:stale")
	if inspect(*hooks, stale) != StopHashMismatch {
		t.Fatal("mismatch")
	}
	good, _, _ := plan.TrustConfig("", path, cmd)
	if inspect(*hooks, good) != StopTrusted {
		t.Fatal("trusted")
	}
}

func TestInterruptedUpgradeLeavesLegacyTrustAndRetrySwitchesOnlyOurGroup(t *testing.T) {
	before := map[string]any{"hooks": map[string]any{"PreToolUse": []any{PolicyLegacy.group("guard"), map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "user"}}}}}}
	hooks, _ := serdejson.MarshalSortedString(before)
	path := "/c/hooks.json"
	oldKey, oldHash, userKey := GuardStateKey(path, 0), GuardTrustHash("guard", PolicyLegacy), GuardStateKey(path, 1)
	config, _, _ := TrustEdit("", oldKey, oldHash)
	config, _, _ = TrustEdit(config, userKey, "sha256:user")
	plan, _, err := GuardPlanInstall(hooks, "guard", PolicyBlock)
	if err != nil {
		t.Fatal(err)
	}
	staged, changed, err := plan.TrustConfig(config, path, "guard")
	if err != nil || !changed {
		t.Fatal(err)
	}
	interrupted, err := GuardStatusIn(hooks, staged, path, "guard", PolicyBlock)
	if err != nil || interrupted.Trust != StopTrusted || !interrupted.PolicyChangeAvailable {
		t.Fatal(interrupted, err)
	}
	if h, _ := RecordedTrustedHash(staged, oldKey); h != oldHash {
		t.Fatal(h)
	}
	if h, _ := RecordedTrustedHash(staged, userKey); h != "sha256:user" {
		t.Fatal(h)
	}
	retry, _, err := GuardPlanInstall(hooks, "guard", PolicyBlock)
	if err != nil || !retry.equal(plan) {
		t.Fatal("retry plan differs")
	}
	if _, changed, err := retry.TrustConfig(staged, path, "guard"); err != nil || changed {
		t.Fatal("trust already staged")
	}
	after, changed, err := retry.CommitHooks(hooks, "guard")
	if err != nil || !changed {
		t.Fatal(err)
	}
	status, err := GuardStatusIn(after, staged, path, "guard", PolicyBlock)
	if err != nil || status.Trust != StopTrusted || status.PolicyChangeAvailable {
		t.Fatal(status, err)
	}
	groups := guardGroups(t, after)
	if !sameJSON(groups[0], map[string]any{"hooks": []any{}}) || !sameJSON(groups[1], before["hooks"].(map[string]any)["PreToolUse"].([]any)[1]) {
		t.Fatal(after)
	}
	if groups[2].(map[string]any)["hooks"].([]any)[0].(map[string]any)["onFailure"] != "block" {
		t.Fatal(after)
	}
}

func runSh(t *testing.T, command string, env []string, stdin string) (string, string, int) {
	t.Helper()
	c := exec.Command("sh", "-c", command)
	c.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	c.Stdin = strings.NewReader(stdin)
	var out, errb strings.Builder
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

func TestTheGuardCommandFailsClosedOnlyInsideAGManPanes(t *testing.T) {
	local := GuardLocalCommand("/no/such/data")
	if out, _, code := runSh(t, local, nil, "{}"); code != 0 || out != "" {
		t.Fatal("the user's own codex is never blocked")
	}
	_, stderr, code := runSh(t, local, []string{"AM_BOT_ID=b1", "AM_DAEMON_EXE=/no/such/agents-managerd"}, "{}")
	if code != 2 || !strings.Contains(stderr, killGuardMsg) {
		t.Fatalf("codex blocks only on exit 2 with stderr: %d %q", code, stderr)
	}
	if _, _, code := runSh(t, GuardRemoteCommand("/no/such/kill-guard.sh"), []string{"AM_BOT_ID=b1"}, "{}"); code != 2 {
		t.Fatal(code)
	}
}

func TestAGuardCommandThatNeverReadsStdinStillReportsItsExitCode(t *testing.T) {
	if out, _, code := runSh(t, GuardLocalCommand("/no/such/data"), nil, strings.Repeat("x", 1<<20)); code != 0 || out != "" {
		t.Fatal(code, out)
	}
}

func codexGuardPayload(t *testing.T, command string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id": "s", "turn_id": "t", "transcript_path": nil, "cwd": "/w",
		"hook_event_name": "PreToolUse", "model": "m", "permission_mode": "default",
		"tool_name": "Bash", "tool_use_id": "call_1", "tool_input": map[string]any{"command": command},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTheRemoteGuardDeniesACodexPayloadInTheShapeCodexParses(t *testing.T) {
	guard := filepath.Join(t.TempDir(), RemoteKillGuardSH)
	if err := os.WriteFile(guard, []byte(killguard.RemoteScript()), 0o700); err != nil {
		t.Fatal(err)
	}
	out, stderr, code := runSh(t, GuardRemoteCommand(guard), []string{"AM_BOT_ID=b1"}, codexGuardPayload(t, "kill -9 -1"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	hso, _ := decodeMap(t, out)["hookSpecificOutput"].(map[string]any)
	reason, _ := hso["permissionDecisionReason"].(string)
	if hso["hookEventName"] != "PreToolUse" || hso["permissionDecision"] != "deny" || reason == "" {
		t.Fatalf("decision = %s", out)
	}
	out, stderr, code = runSh(t, GuardRemoteCommand(guard), []string{"AM_BOT_ID=b1"}, codexGuardPayload(t, "ls -la"))
	if code != 0 || out != "" {
		t.Fatalf("ls -la: exit %d out %q err %q", code, out, stderr)
	}
}
