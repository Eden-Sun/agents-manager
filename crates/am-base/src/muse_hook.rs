//! Meta Muse Code（kind `muse`）的 hook：啟動時以 `-c hooks=<JSON>` 注入的設定、payload 整形、背景執行緒過濾、
//! 從 session log 補這一回合的使用者訊息（#2561，規格見 `reports/muse-cli-probe.md` §3、§9.4）。
//!
//! muse 的 hook 欄位與 Claude Code 同名（`hook_event_name`、`session_id`、`last_assistant_message`），只有回合 id 叫
//! `turn_id`（claude 是 `prompt_id`）。[`normalize`] 補上 `prompt_id`，daemon 其餘部分就能沿用 claude 的接收路徑。

use serde_json::{json, Map, Value};
use std::path::{Path, PathBuf};

/// 訂閱的事件與是否非同步（`Interrupt` 一定要 `async: true`，muse 才肯載入）。其餘事件不訂閱。
pub const EVENTS: [(&str, bool); 7] = [
    ("SessionStart", false),
    ("UserPromptSubmit", false),
    ("Stop", false),
    ("StopFailure", false),
    ("Notification", false),
    ("Interrupt", true),
    ("SessionEnd", false),
];

/// 只有本機 bot 訂閱：payload 帶整段對話與 system prompt，`hook_cmd` 在送出前先瘦身；遠端 `hook.sh` 不瘦身，不訂閱。
pub const LOCAL_ONLY_EVENTS: [&str; 1] = ["PostLLMCall"];

const HOOK_TIMEOUT_SECS: u64 = 5;
const SESSION_LOG_TAIL: u64 = 2 * 1024 * 1024;
const POST_LLM_KEEP: [&str; 6] = ["hook_event_name", "session_id", "turn_id", "prompt_id", "model", "usage"];

/// 這一回合的使用者訊息，放進 Stop payload 的鍵（與遠端 claude `hook.sh` 帶的同名，daemon 已認得）。
pub const CARRIED_USER_TEXT: &str = "agm_user_text";
pub const STOP_FOLLOWUP_PREFIX: &str = "muse-stop-followup:";

/// `-c hooks=<這個 JSON>` 的值：Claude 相容的 `{事件: [{hooks: [{type, command, timeout}]}]}` 物件。
pub fn hooks_config(command: &str, local: bool) -> Value {
    let entry = |is_async: bool| {
        let mut h = json!({"type": "command", "command": command, "timeout": HOOK_TIMEOUT_SECS});
        if is_async {
            h["async"] = json!(true);
        }
        json!([{"hooks": [h]}])
    };
    let mut out = Map::new();
    for (event, is_async) in EVENTS {
        out.insert(event.into(), entry(is_async));
    }
    if local {
        for event in LOCAL_ONLY_EVENTS {
            out.insert(event.into(), entry(false));
        }
    }
    Value::Object(out)
}

/// 啟動參數：`-c` `hooks=<JSON>`（只影響這次執行，不改使用者的 `settings.json`）。
pub fn hook_args(command: &str, local: bool) -> Vec<String> {
    vec!["-c".into(), format!("hooks={}", hooks_config(command, local))]
}

/// 補 `prompt_id`（＝`turn_id`），`PostLLMCall` 只留 usage／model。重複呼叫結果相同。
pub fn normalize(payload: &mut Value) {
    let Some(obj) = payload.as_object_mut() else { return };
    if !obj.contains_key("prompt_id") {
        if let Some(turn) = obj.get("turn_id").and_then(Value::as_str).map(str::to_string) {
            obj.insert("prompt_id".into(), json!(turn));
        }
    }
    if obj.get("hook_event_name").and_then(Value::as_str) == Some("PostLLMCall") {
        obj.retain(|k, _| POST_LLM_KEEP.contains(&k.as_str()));
    }
}

/// 背景 agent（reminder 等）的事件：hook 行程的 `MUSE_THREAD_ID` 不是主線的 `MUSE_SESSION_ID`。兩者有一個沒有就不過濾。
pub fn is_background_thread(thread: Option<&str>, session: Option<&str>) -> bool {
    match (thread.map(str::trim).filter(|t| !t.is_empty()), session.map(str::trim).filter(|s| !s.is_empty())) {
        (Some(t), Some(s)) => t != s,
        _ => false,
    }
}

/// 超過 stdin 上限被截斷的 `PostLLMCall`：解析不了、瘦不了身，整則丟掉（只為 usage 不值得存一份 1 MiB）。
pub fn is_oversized_llm_call(text: &str, truncated: bool) -> bool {
    truncated && text.contains("\"PostLLMCall\"")
}

/// muse 的資料目錄：`$XDG_DATA_HOME/muse`，沒有就 `~/.local/share/muse`。
pub fn data_dir(xdg_data_home: Option<&str>, home: Option<&Path>) -> Option<PathBuf> {
    match xdg_data_home.map(str::trim).filter(|d| Path::new(d).is_absolute()) {
        Some(d) => Some(Path::new(d).join("muse")),
        None => home.map(|h| h.join(".local/share/muse")),
    }
}

fn is_session_id(id: &str) -> bool {
    !id.is_empty() && id.len() <= 64 && id.chars().all(|c| c.is_ascii_hexdigit() || c == '-')
}

fn sorted_desc(dir: &Path) -> Vec<PathBuf> {
    let mut v: Vec<PathBuf> = std::fs::read_dir(dir)
        .map(|rd| rd.filter_map(|e| e.ok()).map(|e| e.path()).filter(|p| p.is_dir()).collect())
        .unwrap_or_default();
    v.sort_by(|a, b| b.cmp(a));
    v
}

/// `sessions/YYYY/MM/DD/<session id>/session.jsonl`。日期是 session 建立那天，從新往舊找。
pub fn session_log(muse_dir: &Path, session_id: &str) -> Option<PathBuf> {
    if !is_session_id(session_id) {
        return None;
    }
    for year in sorted_desc(&muse_dir.join("sessions")) {
        for month in sorted_desc(&year) {
            for day in sorted_desc(&month) {
                let p = day.join(session_id).join("session.jsonl");
                if p.is_file() {
                    return Some(p);
                }
            }
        }
    }
    None
}

/// session log 尾端裡，`run_id` 等於這一回合的 `run.started` 事件帶的 prompt（muse 的 run id 就是 hook 的 `turn_id`）。
pub fn prompt_of_turn(tail: &str, turn_id: &str) -> Option<String> {
    tail.lines().rev().find_map(|line| {
        let v: Value = serde_json::from_str(line).ok()?;
        if v.get("payload_type").and_then(Value::as_str) != Some("runtime.session") {
            return None;
        }
        let p = v.get("payload")?;
        if p.get("kind").and_then(Value::as_str) != Some("run") || p.get("run_id").and_then(Value::as_str) != Some(turn_id) {
            return None;
        }
        let ev = p.get("event")?;
        if ev.get("kind").and_then(Value::as_str) != Some("started") {
            return None;
        }
        ev.get("prompt").and_then(Value::as_str).map(str::trim).filter(|s| !s.is_empty()).map(str::to_string)
    })
}

/// 本機 hook 子行程送出前的整形：[`normalize`]，`Stop` 再從 session log 補 [`CARRIED_USER_TEXT`]（讀不到就不補）。
pub fn enrich(payload: &mut Value, muse_dir: Option<&Path>) {
    normalize(payload);
    let Some(obj) = payload.as_object_mut() else { return };
    if obj.get("hook_event_name").and_then(Value::as_str) != Some("Stop") || obj.contains_key(CARRIED_USER_TEXT) {
        return;
    }
    let (Some(dir), Some(session), Some(turn)) = (
        muse_dir,
        obj.get("session_id").and_then(Value::as_str),
        obj.get("turn_id").and_then(Value::as_str),
    ) else {
        return;
    };
    let Some(path) = session_log(dir, session) else { return };
    let Ok(tail) = crate::agy_support::read_tail(&path, SESSION_LOG_TAIL) else { return };
    if let Some(prompt) = prompt_of_turn(&tail, turn) {
        obj.insert(CARRIED_USER_TEXT.into(), json!(prompt));
    }
}

#[cfg(test)]
#[path = "muse_hook_tests.rs"]
mod tests;
