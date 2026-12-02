use super::HookHost;
use crate::db;
use serde_json::Value;
use std::collections::HashMap;
use std::path::{Path, PathBuf};

const TAIL_BYTES: u64 = 512 * 1024;
const POLICY_REASON: &str =
    "PreToolUse hook failed. This hook is configured to block continuation on failure";

pub(super) async fn record(
    app: &impl HookHost,
    bot: &db::Bot,
    run: &db::Run,
    session: &str,
    turn: &str,
    local_stop_path: Option<&str>,
) {
    let Some(path) = rollout_path(app, bot, run, session, local_stop_path).await else {
        return;
    };
    let native_turn = turn.to_owned();
    let blocks = tokio::task::spawn_blocking(move || {
        crate::transcript_read::read_tail(&path, TAIL_BYTES)
            .map(|tail| scan(&tail, &native_turn))
            .unwrap_or_default()
    })
    .await
    .unwrap_or_default();
    for block in blocks {
        tracing::warn!(bot = %bot.id, run = %run.id, session, native_turn = turn,
            tool = %block.tool, call_id = %block.call_id, failure = block.failure, reason = block.reason,
            "codex PreToolUse hook blocked a tool");
    }
}

async fn rollout_path(
    app: &impl HookHost,
    bot: &db::Bot,
    run: &db::Run,
    session: &str,
    local_stop_path: Option<&str>,
) -> Option<PathBuf> {
    let suffix = format!("-{session}.jsonl");
    let matches_session = |path: &str| {
        Path::new(path)
            .file_name()
            .and_then(|n| n.to_str())
            .is_some_and(|n| n.starts_with("rollout-") && n.ends_with(&suffix))
    };
    if let Some(path) = local_stop_path.filter(|p| matches_session(p)) {
        return Some(PathBuf::from(path));
    }
    if let Some(path) = run
        .transcript_path
        .as_deref()
        .filter(|p| matches_session(p))
    {
        if app.local_transcript_allowed(bot, path).await {
            return Some(PathBuf::from(path));
        }
    }
    let home = app.local_codex_home(bot).await?;
    let path =
        crate::lifecycle::delivery::codex_session_log_async(home, session.to_owned()).await?;
    app.local_transcript_allowed(bot, path.to_str()?)
        .await
        .then_some(path)
}

#[derive(Debug, PartialEq, Eq)]
struct Block {
    tool: String,
    call_id: String,
    failure: &'static str,
    reason: &'static str,
}

/// Codex 0.173 persists the blocked tool output but leaves hook/completed diagnostics on the live event stream.
fn scan(tail: &str, turn: &str) -> Vec<Block> {
    if !tail.contains("blocked by PreToolUse hook:") {
        return Vec::new();
    }
    let mut calls = HashMap::new();
    let mut blocks = Vec::new();
    for line in tail.lines() {
        let Ok(row) = serde_json::from_str::<Value>(line) else {
            continue;
        };
        if row.get("type").and_then(Value::as_str) != Some("response_item")
            || row
                .pointer("/metadata/client_authored")
                .and_then(Value::as_bool)
                == Some(true)
        {
            continue;
        }
        let p = &row["payload"];
        if p.pointer("/internal_chat_message_metadata_passthrough/turn_id")
            .and_then(Value::as_str)
            != Some(turn)
        {
            continue;
        }
        let Some(call_id) = label(p.get("call_id")) else {
            continue;
        };
        match p.get("type").and_then(Value::as_str) {
            Some("function_call" | "custom_tool_call") => {
                if let Some(tool) = label(p.get("name")) {
                    calls.insert(call_id.to_owned(), tool.to_owned());
                }
            }
            Some("function_call_output" | "custom_tool_call_output") => {
                if let Some(tool) = calls.remove(call_id) {
                    if let Some((failure, reason)) = p
                        .get("output")
                        .and_then(Value::as_str)
                        .and_then(block_reason)
                    {
                        blocks.push(Block {
                            tool,
                            call_id: call_id.to_owned(),
                            failure,
                            reason,
                        });
                    }
                }
            }
            _ => {}
        }
    }
    blocks
}

fn label(field: Option<&Value>) -> Option<&str> {
    field
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty() && s.len() <= 256 && !s.chars().any(char::is_control))
}

fn block_reason(output: &str) -> Option<(&'static str, &'static str)> {
    let (reason, _) =
        if let Some(text) = output.strip_prefix("Command blocked by PreToolUse hook: ") {
            text.split_once(". Command: ")?
        } else {
            output
                .strip_prefix("Tool call blocked by PreToolUse hook: ")?
                .split_once(". Tool: ")?
        };
    let unavailable = crate::kill_guard::KILL_GUARD_UNAVAILABLE_MSG;
    if reason == POLICY_REASON {
        Some(("hook_failed", POLICY_REASON))
    } else if reason.lines().last() == Some(unavailable) {
        Some(("guard_unavailable", unavailable))
    } else {
        None
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn row(turn: &str, kind: &str, call: &str, fields: Value) -> String {
        let mut p = json!({
            "type": kind, "call_id": call,
            "internal_chat_message_metadata_passthrough": {"turn_id": turn},
        });
        p.as_object_mut()
            .unwrap()
            .extend(fields.as_object().unwrap().clone());
        json!({"type": "response_item", "payload": p}).to_string()
    }

    #[test]
    fn codex_pre_tool_use_failures_require_a_call_in_the_same_native_turn() {
        let blocked = format!(
            "Command blocked by PreToolUse hook: {POLICY_REASON}. Command: fixture command"
        );
        let first = row(
            "target",
            "function_call",
            "call-a",
            json!({"name": "exec_command"}),
        );
        let unrelated = row(
            "other",
            "function_call",
            "call-b",
            json!({"name": "exec_command"}),
        );
        let unrelated_output = row(
            "other",
            "function_call_output",
            "call-a",
            json!({"output": blocked}),
        );
        let unpaired = row(
            "target",
            "function_call_output",
            "call-b",
            json!({"output": blocked}),
        );
        let matched = row(
            "target",
            "function_call_output",
            "call-a",
            json!({"output": blocked}),
        );
        let rollout = [
            first,
            unrelated,
            unrelated_output,
            unpaired,
            matched.clone(),
            matched,
        ]
        .join("\n");
        assert_eq!(
            scan(&rollout, "target"),
            vec![Block {
                tool: "exec_command".into(),
                call_id: "call-a".into(),
                failure: "hook_failed",
                reason: POLICY_REASON,
            }]
        );
    }

    #[test]
    fn codex_pre_tool_use_reports_guard_unavailability_without_shell_output() {
        let unavailable = crate::kill_guard::KILL_GUARD_UNAVAILABLE_MSG;
        let failed = format!("Command blocked by PreToolUse hook: sh: fixture: not found\n{unavailable}. Command: private");
        assert_eq!(
            block_reason(&failed),
            Some(("guard_unavailable", unavailable))
        );
        let denied = "Command blocked by PreToolUse hook: fixture policy denied. Command: private";
        assert_eq!(block_reason(denied), None);
        assert_eq!(block_reason(&format!("Output:\n{failed}")), None);
        let tool = format!(
            "Tool call blocked by PreToolUse hook: {POLICY_REASON}. Tool: mcp__fixture__lookup"
        );
        assert_eq!(block_reason(&tool), Some(("hook_failed", POLICY_REASON)));
    }
}
