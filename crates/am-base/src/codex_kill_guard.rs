//! Codex 的廣域 kill 守門（SPEC §4.4c，使用者 2026-11-28）：`hooks.json` 的 `PreToolUse` 多一組 `{"matcher":"Bash",…}`，
//! 本機指向 `agents-managerd hook codex`、遠端指向遠端根目錄的 `kill-guard.sh codex`。
//!
//! codex 對未信任的 hook 不執行，所以這一組跟 Stop hook 在**同一次**使用者確認裡寫入（`codex_hook::install_and_trust_*`），
//! 同樣先寫 `trusted_hash`、後寫 handler。信任鍵是 `<hooks.json>:pre_tool_use:<組>:0`，hash 的身分含 matcher
//! （codex 0.172 `hooks/src/engine/discovery.rs` 的 `hook_hash`）。
//!
//! Codex 0.173 起用 `onFailure: block` 涵蓋 hook 逾時。舊版用決策 JSON 或 exit 2＋stderr 擋下，
//! 指令外層包 `|| { echo <提示> >&2; exit 2; }`。不在 AG Man pane（沒有 `AM_BOT_ID`，例如使用者自己開的 codex）直接放行。

use crate::codex_hook::{recorded_trusted_hash, trust_edit, StopHookStatus};
use crate::hosts::{sh_quote, HostConn};
use anyhow::{anyhow, bail, Result};
use serde_json::{json, Value};
use std::path::Path;

/// codex 的 shell 工具（`exec_command`／`shell`）在 hook 裡的 `tool_name` 一律是 `Bash`（`HookToolName::bash()`）。
pub const MATCHER: &str = "Bash";
const TIMEOUT_SECS: u64 = 5;
const EVENT: &str = "PreToolUse";
const EVENT_KEY: &str = "pre_tool_use";

/// 給 `agm health` 與設定頁的一句話。
pub const NOT_EFFECTIVE: &str = "codex kill 守門未生效";

fn fail_closed(inner: &str) -> String {
    format!(
        "[ -z \"${{AM_BOT_ID:-}}\" ] || {inner} || {{ echo {} >&2; exit 2; }}",
        sh_quote(crate::kill_guard::KILL_GUARD_UNAVAILABLE_MSG)
    )
}

/// 本機 `PreToolUse` 指令：pane 的 `$AM_DAEMON_EXE`（daemon 換版瞬間不存在＝擋下並提示重試）。
pub fn local_command(data_dir: &Path) -> String {
    #[cfg(windows)]
    return crate::codex_hook::windows_hook_command(data_dir, true);
    #[cfg(not(windows))]
    fail_closed(&format!("\"$AM_DAEMON_EXE\" hook codex --bot \"$AM_BOT_ID\" --data-dir {}", sh_quote(&data_dir.to_string_lossy())))
}

/// 遠端 `PreToolUse` 指令：`<遠端根>/kill-guard.sh codex`（`install_remote_hook` 裝的同一支）。
pub fn remote_command(kill_guard_sh: &str) -> String {
    fail_closed(&format!("{} codex", sh_quote(kill_guard_sh)))
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum FailurePolicy {
    Legacy,
    Block,
}

impl FailurePolicy {
    pub fn from_version(version: &str) -> Option<Self> {
        let parts = crate::changelog::parse_version(version)?;
        let [major, minor, patch, ..] = parts.as_slice() else { return None };
        Some(if (*major, *minor, *patch) >= (0, 173, 0) { Self::Block } else { Self::Legacy })
    }

    fn handler(self, command: &str) -> Value {
        let mut handler = json!({"type": "command", "command": command, "timeout": TIMEOUT_SECS});
        if self == Self::Block {
            handler["onFailure"] = json!("block");
        }
        handler
    }

    fn group(self, command: &str) -> Value {
        json!({"matcher": MATCHER, "hooks": [self.handler(command)]})
    }
}

/// `[hooks.state."<key>"].trusted_hash` 雜湊身分含 matcher 與新版的失敗政策。
pub fn trust_hash(command: &str, policy: FailurePolicy) -> String {
    use sha2::{Digest, Sha256};
    let mut handler = policy.handler(command);
    handler["async"] = json!(false);
    let identity = json!({"event_name": EVENT_KEY, "matcher": MATCHER, "hooks": [handler]});
    let digest = Sha256::digest(serde_json::to_vec(&identity).expect("hook identity is serializable"));
    format!("sha256:{digest:x}")
}

pub fn state_key(hooks_path: &str, group_index: usize) -> String {
    format!("{hooks_path}:{EVENT_KEY}:{group_index}:0")
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
struct GuardSlot {
    index: usize,
    policy: FailurePolicy,
}

fn find_guard(groups: &[Value], command: &str) -> Result<Option<GuardSlot>> {
    let mut matched = None;
    for (index, group) in groups.iter().enumerate() {
        let has_command = group.get("hooks").and_then(Value::as_array).is_some_and(|hooks| {
            hooks.iter().any(|handler| handler.get("command").and_then(Value::as_str) == Some(command))
        });
        if has_command {
            let policy = [FailurePolicy::Legacy, FailurePolicy::Block].into_iter().find(|policy| *group == policy.group(command));
            match policy {
                Some(policy) if matched.is_none() => matched = Some(GuardSlot { index, policy }),
                _ => bail!("ambiguous or modified {EVENT} kill-guard handler"),
            }
        }
    }
    Ok(matched)
}

#[derive(Debug, PartialEq, Eq)]
struct InstallPlan {
    previous: Option<GuardSlot>,
    target: GuardSlot,
}

fn plan_install(existing: &str, command: &str, desired: Option<FailurePolicy>) -> Result<(InstallPlan, Option<String>)> {
    let mut doc: Value = if existing.trim().is_empty() {
        json!({})
    } else {
        serde_json::from_str(existing).map_err(|_| anyhow!("invalid JSON in hooks.json"))?
    };
    let root = doc.as_object_mut().ok_or_else(|| anyhow!("hooks.json root must be an object"))?;
    let hooks = root.entry("hooks").or_insert_with(|| json!({})).as_object_mut().ok_or_else(|| anyhow!("hooks must be an object"))?;
    let groups = hooks.entry(EVENT).or_insert_with(|| json!([])).as_array_mut().ok_or_else(|| anyhow!("hooks.{EVENT} must be an array"))?;
    let previous = find_guard(groups, command)?;
    let policy = desired.or(previous.map(|slot| slot.policy)).unwrap_or(FailurePolicy::Legacy);
    if let Some(target) = previous.filter(|slot| slot.policy == policy) {
        return Ok((InstallPlan { previous, target }, None));
    }

    let target = GuardSlot { index: groups.len(), policy };
    if let Some(old) = previous {
        groups[old.index] = json!({"hooks": []});
    }
    groups.push(policy.group(command));
    Ok((InstallPlan { previous, target }, Some(serde_json::to_string_pretty(&doc)?)))
}

impl InstallPlan {
    fn trust_config(&self, config: &str, hooks_path: &str, command: &str) -> Result<Option<String>> {
        trust_edit(config, &state_key(hooks_path, self.target.index), &trust_hash(command, self.target.policy))
    }

    /// 新 hash 寫入空的新位置後，才一次替換 hooks.json。原位置留下空組，避免別人的信任索引位移。
    fn commit_hooks(&self, hooks: &str, command: &str) -> Result<Option<String>> {
        let (current, merged) = plan_install(hooks, command, Some(self.target.policy))?;
        if current != *self {
            bail!("hook positions changed during install");
        }
        Ok(merged)
    }
}

pub struct GuardStatus {
    pub trust: StopHookStatus,
    pub policy_change_available: bool,
}

fn status_in(hooks_text: &str, config_text: &str, hooks_path: &str, command: &str, desired: Option<FailurePolicy>) -> Result<GuardStatus> {
    let (plan, _) = plan_install(hooks_text, command, None)?;
    let Some(slot) = plan.previous else {
        return Ok(GuardStatus { trust: StopHookStatus::NotInstalled, policy_change_available: false });
    };
    let effective_policy = if desired == Some(FailurePolicy::Legacy) { FailurePolicy::Legacy } else { slot.policy };
    let trust = match recorded_trusted_hash(config_text, &state_key(hooks_path, slot.index)) {
        None => StopHookStatus::Untrusted,
        Some(h) if h == trust_hash(command, effective_policy) => StopHookStatus::Trusted,
        Some(_) => StopHookStatus::HashMismatch,
    };
    Ok(GuardStatus { trust, policy_change_available: desired.is_some_and(|policy| policy != slot.policy) })
}

pub fn local_status(codex_home: &Path, data_dir: &Path, desired: Option<FailurePolicy>) -> Result<GuardStatus> {
    let hooks = codex_home.join("hooks.json");
    let hooks_text = std::fs::read_to_string(&hooks).unwrap_or_default();
    let config_text = std::fs::read_to_string(codex_home.join("config.toml")).unwrap_or_default();
    status_in(&hooks_text, &config_text, &hooks.to_string_lossy(), &local_command(data_dir), desired)
}

pub async fn remote_status(conn: &HostConn, codex_home: &str, kill_guard_sh: &str, desired: Option<FailurePolicy>) -> Result<GuardStatus> {
    let home = codex_home.trim_end_matches('/');
    let hooks = format!("{home}/hooks.json");
    let hooks_text = crate::trust::read_remote_text(conn, &hooks).await?;
    let config_text = crate::trust::read_remote_text(conn, &format!("{home}/config.toml")).await?;
    status_in(&hooks_text, &config_text, &hooks, &remote_command(kill_guard_sh), desired)
}

/// 使用者確認後（本機）：先寫信任、後寫 handler，寫前由呼叫端備份 config.toml。
pub fn install_and_trust_local(codex_home: &Path, data_dir: &Path, desired: Option<FailurePolicy>) -> Result<()> {
    let hooks = codex_home.join("hooks.json");
    let config = codex_home.join("config.toml");
    let command = local_command(data_dir);
    let (plan, _) = plan_install(&std::fs::read_to_string(&hooks).unwrap_or_default(), &command, desired)?;
    crate::trust::update_file(&config, |cur| plan.trust_config(cur, &hooks.to_string_lossy(), &command))?;
    crate::trust::update_file(&hooks, |cur| plan.commit_hooks(cur, &command))?;
    verify_install(local_status(codex_home, data_dir, desired)?)
}

/// 遠端版的 [`install_and_trust_local`]；`kill-guard.sh` 也在這裡補寫（信任可能早於這台第一次啟動 bot）。
pub async fn install_and_trust_remote(conn: &HostConn, codex_home: &str, kill_guard_sh: &str, desired: Option<FailurePolicy>) -> Result<()> {
    let out = conn.ssh_exec(&crate::codex_hook::write_remote_dispatcher_script(kill_guard_sh, &crate::kill_guard::remote_kill_guard_sh())).await?;
    if !out.contains("AM_CODEX_DISPATCH_OK") {
        bail!("remote kill-guard.sh installation failed");
    }
    let home = codex_home.trim_end_matches('/');
    let hooks = format!("{home}/hooks.json");
    let config = format!("{home}/config.toml");
    let command = remote_command(kill_guard_sh);
    let (plan, _) = plan_install(&crate::trust::read_remote_text(conn, &hooks).await?, &command, desired)?;
    crate::trust::update_remote_file(conn, &config, |cur| plan.trust_config(cur, &hooks, &command)).await?;
    crate::trust::update_remote_file(conn, &hooks, |cur| plan.commit_hooks(cur, &command)).await?;
    verify_install(remote_status(conn, codex_home, kill_guard_sh, desired).await?)
}

fn verify_install(status: GuardStatus) -> Result<()> {
    if status.trust != StopHookStatus::Trusted || status.policy_change_available {
        bail!("Codex kill guard is not trusted after the write (check config.toml for a conflicting entry)");
    }
    Ok(())
}

/// 最近一次看到的各 (主機, CODEX_HOME) 守門狀態：bot 啟動與設定頁讀取時更新，`agm health` 讀這份（health 不另跑 ssh）。
fn seen() -> &'static std::sync::Mutex<std::collections::BTreeMap<(String, String), String>> {
    static SEEN: std::sync::OnceLock<std::sync::Mutex<std::collections::BTreeMap<(String, String), String>>> = std::sync::OnceLock::new();
    SEEN.get_or_init(Default::default)
}

pub fn status_label(s: StopHookStatus) -> &'static str {
    match s {
        StopHookStatus::NotInstalled => "not_installed",
        StopHookStatus::Untrusted => "untrusted",
        StopHookStatus::HashMismatch => "hash_mismatch",
        StopHookStatus::Trusted => "trusted",
    }
}

pub fn record(host: &str, codex_home: &str, status: &str) {
    seen().lock().unwrap_or_else(|e| e.into_inner()).insert((host.to_string(), codex_home.to_string()), status.to_string());
}

fn note(host: &str, codex_home: &str, label: &str) {
    record(host, codex_home, label);
    if label != "trusted" {
        tracing::warn!(host, codex_home, status = label, "{NOT_EFFECTIVE}: trust the hooks in Settings → Codex hook trust");
    }
}

/// bot 啟動時（本機）讀一次狀態，記給 `agm health`；沒生效只 warn，不擋啟動。
pub fn observe_local(host: &str, codex_home: &str, data_dir: &Path) {
    note(host, codex_home, local_status(Path::new(codex_home), data_dir, None).map(|status| status_label(status.trust)).unwrap_or("unavailable"));
}

/// 遠端版的 [`observe_local`]，`budget` 內讀不完記成 `unavailable`。
pub async fn observe_remote(conn: &HostConn, host: &str, codex_home: &str, remote_root: &str, budget: std::time::Duration) {
    let probe = async {
        let guard = format!("{}/{}/{}", conn.home().await?, remote_root.trim_end_matches('/'), crate::kill_guard::REMOTE_KILL_GUARD_SH);
        remote_status(conn, codex_home, &guard, None).await
    };
    let label = match tokio::time::timeout(budget, probe).await {
        Ok(Ok(s)) => status_label(s.trust),
        _ => "unavailable",
    };
    note(host, codex_home, label);
}

/// `agm health` 的 `codex_kill_guard` 段：沒有生效的帳號逐一列出，附 [`NOT_EFFECTIVE`]。
pub fn health_json() -> serde_json::Value {
    let map = seen().lock().unwrap_or_else(|e| e.into_inner());
    let not_effective: Vec<serde_json::Value> = map
        .iter()
        .filter(|(_, s)| s.as_str() != "trusted")
        .map(|((host, home), s)| serde_json::json!({"host": host, "codex_home": home, "status": s, "message": NOT_EFFECTIVE}))
        .collect();
    serde_json::json!({
        "status": if not_effective.is_empty() { "ok" } else { "not_effective" },
        "checked": map.len(),
        "not_effective": not_effective,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn trust_hash_identity_includes_the_bash_matcher() {
        let identity = serde_json::json!({
            "event_name": "pre_tool_use",
            "hooks": [{"async": false, "command": "x", "timeout": 5, "type": "command"}],
            "matcher": "Bash",
        });
        assert_eq!(serde_json::to_string(&identity).unwrap(), r#"{"event_name":"pre_tool_use","hooks":[{"async":false,"command":"x","timeout":5,"type":"command"}],"matcher":"Bash"}"#);
        assert_ne!(trust_hash("x", FailurePolicy::Legacy), crate::codex_hook::stop_hook_trust_hash("x"));
    }

    /// Real Codex 0.172.0 `hooks/list` `currentHash` for [`local_command`] with data dir `/d` (2026-11-28 live verification).
    #[test]
    fn trust_hash_matches_codex_0_172_current_hash() {
        assert_eq!(
            trust_hash("[ -z \"${AM_BOT_ID:-}\" ] || \"$AM_DAEMON_EXE\" hook codex --bot \"$AM_BOT_ID\" --data-dir '/d' || { echo 'x' >&2; exit 2; }", FailurePolicy::Legacy),
            "sha256:795ea87b66936f6ee6a63247053e9c62e98b7ef201d9c0095ed48f16853c3163"
        );
    }

    /// Real Codex 0.173.0 `hooks/list` currentHash with `onFailure: block` (#2255).
    #[test]
    fn trust_hash_matches_codex_0_173_current_hash() {
        assert_eq!(trust_hash("exit 7", FailurePolicy::Block), "sha256:45691369962bfdeabbc62ae0036ea3f2e8d25a16c0326b319ab27dd7c7ff2ea9");
    }

    #[test]
    fn only_supported_codex_versions_get_on_failure_block() {
        for (version, expected) in [
            ("0.172.9", Value::Null),
            ("0.173.0", json!("block")),
            ("0.174.0", json!("block")),
            ("1.0.0", json!("block")),
        ] {
            let policy = FailurePolicy::from_version(version).unwrap();
            let (_, hooks) = plan_install("", "guard", Some(policy)).unwrap();
            let doc: Value = serde_json::from_str(&hooks.unwrap()).unwrap();
            assert_eq!(doc["hooks"][EVENT][0]["hooks"][0].get("onFailure"), (!expected.is_null()).then_some(&expected));
        }
        assert_eq!(FailurePolicy::from_version("unknown"), None);
    }

    #[test]
    fn merge_appends_after_user_groups_and_is_idempotent() {
        let cmd = local_command(Path::new("/d"));
        let existing = json!({"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"user"}]}],"Stop":[]}}).to_string();
        let (plan, merged) = plan_install(&existing, &cmd, None).unwrap();
        assert_eq!(plan.target.index, 1);
        let merged = merged.unwrap();
        let v: Value = serde_json::from_str(&merged).unwrap();
        assert_eq!(v["hooks"][EVENT][0]["hooks"][0]["command"], "user");
        assert_eq!(v["hooks"][EVENT][1]["matcher"], "Bash");
        let (again, change) = plan_install(&merged, &cmd, None).unwrap();
        assert_eq!(again.target, plan.target);
        assert!(change.is_none());
        let edited = merged.replace("\"timeout\": 5", "\"timeout\": 9");
        assert!(plan_install(&edited, &cmd, None).is_err(), "a group of ours someone changed is reported, not rewritten");
    }

    #[test]
    fn status_covers_every_state() {
        let cmd = remote_command("/h/.config/agents-manager/kill-guard.sh");
        let path = "/c/hooks.json";
        let inspect = |hooks, config| status_in(hooks, config, path, &cmd, None).unwrap().trust;
        assert_eq!(inspect("", ""), StopHookStatus::NotInstalled);
        let (plan, hooks) = plan_install("", &cmd, None).unwrap();
        let hooks = hooks.unwrap();
        assert_eq!(inspect(&hooks, ""), StopHookStatus::Untrusted);
        let key = state_key(path, plan.target.index);
        assert_eq!(key, "/c/hooks.json:pre_tool_use:0:0");
        let stale = trust_edit("", &key, "sha256:stale").unwrap().unwrap();
        assert_eq!(inspect(&hooks, &stale), StopHookStatus::HashMismatch);
        let good = plan.trust_config("", path, &cmd).unwrap().unwrap();
        assert_eq!(inspect(&hooks, &good), StopHookStatus::Trusted);
    }

    #[test]
    fn interrupted_upgrade_leaves_legacy_trust_and_retry_switches_only_our_group() {
        let before = json!({"hooks":{"PreToolUse":[
            FailurePolicy::Legacy.group("guard"),
            {"hooks":[{"type":"command","command":"user"}]}
        ]}});
        let hooks = before.to_string();
        let path = "/c/hooks.json";
        let old_key = state_key(path, 0);
        let old_hash = trust_hash("guard", FailurePolicy::Legacy);
        let user_key = state_key(path, 1);
        let config = trust_edit("", &old_key, &old_hash).unwrap().unwrap();
        let config = trust_edit(&config, &user_key, "sha256:user").unwrap().unwrap();
        let desired = Some(FailurePolicy::Block);
        let (plan, _) = plan_install(&hooks, "guard", desired).unwrap();

        let staged = plan.trust_config(&config, path, "guard").unwrap().unwrap();
        let interrupted = status_in(&hooks, &staged, path, "guard", desired).unwrap();
        assert_eq!(interrupted.trust, StopHookStatus::Trusted);
        assert!(interrupted.policy_change_available);
        assert_eq!(recorded_trusted_hash(&staged, &old_key).as_deref(), Some(old_hash.as_str()));
        assert_eq!(recorded_trusted_hash(&staged, &user_key).as_deref(), Some("sha256:user"));

        let (retry, _) = plan_install(&hooks, "guard", desired).unwrap();
        assert_eq!(retry, plan);
        assert!(retry.trust_config(&staged, path, "guard").unwrap().is_none());
        let after = retry.commit_hooks(&hooks, "guard").unwrap().unwrap();
        let status = status_in(&after, &staged, path, "guard", desired).unwrap();
        assert_eq!(status.trust, StopHookStatus::Trusted);
        assert!(!status.policy_change_available);
        let after: Value = serde_json::from_str(&after).unwrap();
        assert_eq!(after["hooks"][EVENT][0], json!({"hooks": []}));
        assert_eq!(after["hooks"][EVENT][1], before["hooks"][EVENT][1]);
        assert_eq!(after["hooks"][EVENT][2]["hooks"][0]["onFailure"], "block");
    }

    fn run_sh(command: &str, env: &[(&str, &str)], stdin: &str) -> std::process::Output {
        use std::io::Write as _;
        let mut c = std::process::Command::new("sh");
        c.arg("-c").arg(command).env_remove("AM_BOT_ID").env_remove("AM_DAEMON_EXE");
        for (k, v) in env {
            c.env(k, v);
        }
        let mut child = c.stdin(std::process::Stdio::piped()).stdout(std::process::Stdio::piped()).stderr(std::process::Stdio::piped()).spawn().unwrap();
        if let Err(e) = child.stdin.take().unwrap().write_all(stdin.as_bytes()) {
            assert_eq!(e.kind(), std::io::ErrorKind::BrokenPipe, "{e}");
        }
        child.wait_with_output().unwrap()
    }

    #[test]
    fn the_command_fails_closed_only_inside_ag_man_panes() {
        let local = local_command(Path::new("/no/such/data"));
        let outside = run_sh(&local, &[], "{}");
        assert!(outside.status.success() && outside.stdout.is_empty(), "the user's own codex is never blocked");
        let broken = run_sh(&local, &[("AM_BOT_ID", "b1"), ("AM_DAEMON_EXE", "/no/such/agents-managerd")], "{}");
        assert_eq!(broken.status.code(), Some(2), "codex blocks only on exit 2 with stderr");
        assert!(String::from_utf8_lossy(&broken.stderr).contains(crate::kill_guard::KILL_GUARD_UNAVAILABLE_MSG));
        let remote = run_sh(&remote_command("/no/such/kill-guard.sh"), &[("AM_BOT_ID", "b1")], "{}");
        assert_eq!(remote.status.code(), Some(2));
    }

    #[test]
    fn a_command_that_never_reads_stdin_still_reports_its_exit_code() {
        let big = "x".repeat(1 << 20);
        let outside = run_sh(&local_command(Path::new("/no/such/data")), &[], &big);
        assert!(outside.status.success() && outside.stdout.is_empty());
    }

    #[test]
    fn the_remote_guard_denies_a_codex_payload_in_the_shape_codex_parses() {
        let dir = crate::test_dirs::scratch_dir("am-codex-kill-guard-remote");
        let guard = dir.join("kill-guard.sh");
        std::fs::write(&guard, crate::kill_guard::remote_kill_guard_sh()).unwrap();
        {
            use std::os::unix::fs::PermissionsExt as _;
            std::fs::set_permissions(&guard, std::fs::Permissions::from_mode(0o700)).unwrap();
        }
        let payload = codex_payload("kill -9 -1");
        let out = run_sh(&remote_command(&guard.to_string_lossy()), &[("AM_BOT_ID", "b1")], &payload);
        assert!(out.status.success());
        let v: serde_json::Value = serde_json::from_slice(&out.stdout).unwrap();
        assert_eq!(v["hookSpecificOutput"]["hookEventName"], "PreToolUse");
        assert_eq!(v["hookSpecificOutput"]["permissionDecision"], "deny");
        assert!(!v["hookSpecificOutput"]["permissionDecisionReason"].as_str().unwrap().is_empty());
        let allow = payload.replace("kill -9 -1", "ls -la");
        let out = run_sh(&remote_command(&guard.to_string_lossy()), &[("AM_BOT_ID", "b1")], &allow);
        assert!(out.status.success() && out.stdout.is_empty());
    }

    fn codex_payload(command: &str) -> String {
        serde_json::json!({
            "session_id": "s", "turn_id": "t", "transcript_path": null, "cwd": "/w",
            "hook_event_name": "PreToolUse", "model": "m", "permission_mode": "default",
            "tool_name": "Bash", "tool_use_id": "call_1", "tool_input": {"command": command},
        })
        .to_string()
    }

    #[test]
    fn the_local_hook_reads_a_codex_payload_and_denies_in_hook_specific_output() {
        use crate::kill_guard::{guard_logged, Guard};
        let Guard::Deny(out) = guard_logged("codex", "", &codex_payload("kill -9 -1"), &mut |_| {}) else { panic!("kill -9 -1 must be denied") };
        let v: serde_json::Value = serde_json::from_str(&out).unwrap();
        assert_eq!(v["hookSpecificOutput"]["hookEventName"], "PreToolUse");
        assert_eq!(v["hookSpecificOutput"]["permissionDecision"], "deny");
        assert!(v["hookSpecificOutput"]["permissionDecisionReason"].as_str().is_some_and(|r| !r.trim().is_empty()));
        assert_eq!(guard_logged("codex", "", &codex_payload("lsof -ti :3917 | xargs kill"), &mut |_| {}), Guard::Pass);
        assert!(matches!(guard_logged("codex", "", &codex_payload("pkill -f next"), &mut |_| {}), Guard::Deny(_)));
    }

    #[test]
    fn install_and_trust_local_writes_the_exact_hash_and_keeps_user_bytes() {
        let dir = crate::test_dirs::scratch_dir("am-codex-kill-guard-trust");
        let home = dir.join("codex");
        let data = dir.join("data");
        std::fs::create_dir_all(&home).unwrap();
        let config = "# user\n[projects.\"/x\"]\ntrust_level = \"trusted\"\n";
        std::fs::write(home.join("config.toml"), config).unwrap();
        assert_eq!(local_status(&home, &data, None).unwrap().trust, StopHookStatus::NotInstalled);
        install_and_trust_local(&home, &data, Some(FailurePolicy::Block)).unwrap();
        assert_eq!(local_status(&home, &data, None).unwrap().trust, StopHookStatus::Trusted);
        let after = std::fs::read_to_string(home.join("config.toml")).unwrap();
        assert!(after.starts_with(config));
        assert!(after.contains(&trust_hash(&local_command(&data), FailurePolicy::Block)));
        install_and_trust_local(&home, &data, Some(FailurePolicy::Block)).unwrap();
        let v: serde_json::Value = serde_json::from_slice(&std::fs::read(home.join("hooks.json")).unwrap()).unwrap();
        assert_eq!(v["hooks"][EVENT][0]["hooks"][0]["onFailure"], "block");
        assert_eq!(v["hooks"][EVENT].as_array().unwrap().len(), 1, "a second trust does not add a second group");
    }

    #[test]
    fn health_lists_accounts_where_the_guard_is_not_effective() {
        record("hz-test-host", "/a", "trusted");
        record("hz-test-host", "/b", "untrusted");
        let v = health_json();
        assert_eq!(v["status"], "not_effective");
        let rows = v["not_effective"].as_array().unwrap();
        let row = rows.iter().find(|r| r["host"] == "hz-test-host").unwrap();
        assert_eq!(row["codex_home"], "/b");
        assert_eq!(row["message"], NOT_EFFECTIVE);
        assert!(!rows.iter().any(|r| r["host"] == "hz-test-host" && r["codex_home"] == "/a"));
    }
}
