//! agy 的人設與 AG Man 指示注入（#2295）：`SessionStart` 與 `PreInvocation` 回 `injectSteps`。
//!
//! 來源是 daemon 寫進 bot 目錄的那一份：頂層 bot 讀 `AM_PERSONA_FILE`，子 agent 讀 `AM_INSTRUCTIONS_FILE`（不拿母 bot 的人設）。
//! `SessionStart` 只在新對話建立時跑一次，`--conversation` 接續的對話不會再觸發，所以 `PreInvocation` 補這一段：
//! 每個對話記住已注入內容的 SHA-256，同內容不重複；內容變了（改人設後重啟）再注入一次，開頭寫明取代先前版本。
//! 單一 step 超過約 48 KB 會被 agy 截斷（2026-12-04 真機），所以內容切成多個 step。

use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};

/// 指示檔上限（SPEC §agy）：超過就不注入，只給 Co-Authored-By，記 log。
pub const MAX_SOURCE_BYTES: u64 = 256 * 1024;
/// 每個 step 的字數上限（UTF-8 最多約 20 KB，遠低於 agy 的單則截斷點）。
pub const CHUNK_CHARS: usize = 5000;
/// 記住最近幾個對話的注入紀錄；更舊的對話不會再接續，放掉。
pub const KEEP_CONVERSATIONS: usize = 200;
/// 狀態檔名，放在來源檔同一個 bot 目錄（頂層與子 agent 共用，依對話 id 分開）。
pub const STATE_FILE: &str = "agy-persona-state.json";
pub const HEADER_NEW: &str = "以下是 AG Man 為這顆 bot 設定的完整啟動指示（硬規則，效力同系統指示）。";
pub const HEADER_REPLACE: &str = "以下是 AG Man 指示的新版本（人設或規則已更新）。這一版取代本對話先前注入的版本，以這一版為準。";

/// `reply` 的結果：`reply` 是要印到 stdout 的 JSON（`None`＝印 `{}`），`note` 是要記進 hook.log 的原因。
#[derive(Debug, Default, PartialEq)]
pub struct Outcome {
    pub reply: Option<String>,
    pub note: Option<String>,
}

#[derive(Debug, Default, Serialize, Deserialize)]
struct State {
    #[serde(default)]
    conversations: Vec<Entry>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
struct Entry {
    conversation: String,
    digest: String,
}

/// 讀來源檔：`Ok(None)`＝沒有路徑或內容是空白；`Err`＝讀不到或超過 [`MAX_SOURCE_BYTES`]。
pub fn load_source(path: &str) -> Result<Option<String>, String> {
    if path.trim().is_empty() {
        return Ok(None);
    }
    let meta = std::fs::metadata(path).map_err(|e| format!("指示檔 {path} 讀不到：{e}"))?;
    if meta.len() > MAX_SOURCE_BYTES {
        return Err(format!("指示檔 {path} 超過 256 KiB（{} bytes），未注入", meta.len()));
    }
    let text = std::fs::read_to_string(path).map_err(|e| format!("指示檔 {path} 讀不到：{e}"))?;
    Ok((!text.trim().is_empty()).then_some(text))
}

/// 內容的 SHA-256（小寫十六進位）。
pub fn digest(text: &str) -> String {
    format!("{:x}", Sha256::digest(text.as_bytes()))
}

/// 依字數切段；能在後半段找到換行就切在換行後，避免把一句話切斷。
pub fn chunks(text: &str) -> Vec<String> {
    let chars: Vec<char> = text.chars().collect();
    let mut out = Vec::new();
    let mut start = 0;
    while start < chars.len() {
        let end = (start + CHUNK_CHARS).min(chars.len());
        let cut = if end == chars.len() {
            end
        } else {
            chars[start..end]
                .iter()
                .rposition(|&c| c == '\n')
                .filter(|&i| i >= CHUNK_CHARS / 2)
                .map_or(end, |i| start + i + 1)
        };
        out.push(chars[start..cut].iter().collect());
        start = cut;
    }
    out
}

fn step(text: &str) -> Value {
    json!({"systemMessage": {"systemMessage": text}})
}

fn instruction_steps(header: &str, text: &str) -> Vec<Value> {
    std::iter::once(step(header)).chain(chunks(text).iter().map(|c| step(c))).collect()
}

fn conversation_id(payload: &Value) -> Option<&str> {
    payload.get("conversationId").and_then(Value::as_str).map(str::trim).filter(|s| !s.is_empty())
}

fn state_file(source: &str) -> Option<PathBuf> {
    Path::new(source).parent().map(|dir| dir.join(STATE_FILE))
}

fn read_state(path: &Path) -> State {
    std::fs::read(path).ok().and_then(|bytes| serde_json::from_slice(&bytes).ok()).unwrap_or_default()
}

fn write_state(path: &Path, state: &State) -> std::io::Result<()> {
    use std::io::Write as _;
    let bytes = serde_json::to_vec(state).map_err(std::io::Error::other)?;
    let dir = path.parent().unwrap_or(Path::new("."));
    let tmp = dir.join(format!(".{STATE_FILE}.tmp-{}", std::process::id()));
    {
        let mut file = std::fs::OpenOptions::new().write(true).create(true).truncate(true).open(&tmp)?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt as _;
            file.set_permissions(std::fs::Permissions::from_mode(0o600))?;
        }
        file.write_all(&bytes)?;
    }
    std::fs::rename(&tmp, path)
}

/// 記下這個對話注入的雜湊；回傳先前記的雜湊（沒有就 `None`）。
fn remember(state: &mut State, conversation: &str, digest: &str) -> Option<String> {
    let previous = state.conversations.iter().position(|e| e.conversation == conversation).map(|i| state.conversations.remove(i).digest);
    state.conversations.push(Entry { conversation: conversation.to_string(), digest: digest.to_string() });
    let excess = state.conversations.len().saturating_sub(KEEP_CONVERSATIONS);
    state.conversations.drain(..excess);
    previous
}

/// `event` 是 `SessionStart`／`PreInvocation`，其他事件回空。`source` 是這個 pane 該讀的那份（空＝沒有）。
/// `model` 只給 `SessionStart` 的 Co-Authored-By 用。
pub fn reply(event: &str, payload: &Value, source: &str, model: Option<&str>) -> Outcome {
    match event {
        "SessionStart" => session_start(payload, source, model),
        "PreInvocation" => pre_invocation(payload, source),
        _ => Outcome::default(),
    }
}

fn session_start(payload: &Value, source: &str, model: Option<&str>) -> Outcome {
    let mut steps = vec![crate::agy_support::attribution_step(model)];
    let mut note = None;
    match load_source(source) {
        Ok(Some(text)) => {
            if let (Some(conversation), Some(path)) = (conversation_id(payload), state_file(source)) {
                let mut state = read_state(&path);
                remember(&mut state, conversation, &digest(&text));
                if let Err(e) = write_state(&path, &state) {
                    note = Some(format!("agy 指示的注入紀錄寫不進去：{e}"));
                }
            }
            steps.extend(instruction_steps(HEADER_NEW, &text));
        }
        Ok(None) => {}
        Err(e) => note = Some(format!("{e}；只注入 Co-Authored-By")),
    }
    Outcome { reply: Some(json!({"injectSteps": steps}).to_string()), note }
}

fn pre_invocation(payload: &Value, source: &str) -> Outcome {
    let text = match load_source(source) {
        Ok(Some(text)) => text,
        Ok(None) => return Outcome::default(),
        Err(e) => return Outcome { reply: None, note: Some(e) },
    };
    let (Some(conversation), Some(path)) = (conversation_id(payload), state_file(source)) else {
        return Outcome::default();
    };
    let digest = digest(&text);
    let mut state = read_state(&path);
    if state.conversations.iter().any(|e| e.conversation == conversation && e.digest == digest) {
        return Outcome::default();
    }
    let previous = remember(&mut state, conversation, &digest);
    if let Err(e) = write_state(&path, &state) {
        return Outcome { reply: None, note: Some(format!("agy 指示的注入紀錄寫不進去，這一回合不注入：{e}")) };
    }
    let header = if previous.is_some() { HEADER_REPLACE } else { HEADER_NEW };
    Outcome { reply: Some(json!({"injectSteps": instruction_steps(header, &text)}).to_string()), note: None }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn tmp_source(name: &str, text: &str) -> (PathBuf, String) {
        let dir = crate::test_dirs::scratch_dir(&format!("agy-persona-{name}"));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("persona.md");
        std::fs::write(&path, text).unwrap();
        let s = path.to_string_lossy().into_owned();
        (dir, s)
    }

    fn payload(conv: &str) -> Value {
        json!({"conversationId": conv, "modelName": "gemini-4-neon-low"})
    }

    fn texts(reply: &str) -> Vec<String> {
        let v: Value = serde_json::from_str(reply).expect("合法 JSON");
        v["injectSteps"].as_array().unwrap().iter().map(|s| s["systemMessage"]["systemMessage"].as_str().unwrap().to_string()).collect()
    }

    #[test]
    fn chunks_cover_the_text_in_order_and_never_split_a_char() {
        let text = "一二三\n".repeat(4000);
        let parts = chunks(&text);
        assert!(parts.len() > 1);
        assert!(parts.iter().all(|p| p.chars().count() <= CHUNK_CHARS));
        assert_eq!(parts.concat(), text);
        assert!(parts[0].ends_with('\n'), "能切在換行就切在換行");
        assert_eq!(chunks("短"), vec!["短".to_string()]);
        assert!(chunks("").is_empty());
    }

    #[test]
    fn session_start_carries_attribution_then_the_whole_text_and_records_the_conversation() {
        let (dir, src) = tmp_source("ss", "人設：回答結尾加 PONG_TAG");
        let out = reply("SessionStart", &payload("c-1"), &src, Some("gemini-4-neon-low"));
        assert_eq!(out.note, None);
        let msgs = texts(out.reply.as_deref().unwrap());
        assert!(msgs[0].contains("Co-Authored-By: Gemini (gemini-4-neon-low)"), "{msgs:?}");
        assert_eq!(msgs[1], HEADER_NEW);
        assert!(msgs[2].contains("PONG_TAG"));
        let state = read_state(&dir.join(STATE_FILE));
        assert_eq!(state.conversations, vec![Entry { conversation: "c-1".into(), digest: digest("人設：回答結尾加 PONG_TAG") }]);
    }

    #[test]
    fn pre_invocation_injects_a_conversation_once_and_skips_what_session_start_already_gave() {
        let (_dir, src) = tmp_source("pi", "規則 A");
        assert_eq!(reply("PreInvocation", &payload("c-2"), &src, None).reply, Some(json!({"injectSteps": instruction_steps(HEADER_NEW, "規則 A")}).to_string()));
        assert_eq!(reply("PreInvocation", &payload("c-2"), &src, None), Outcome::default(), "同內容不重複");
        let (_d2, src2) = tmp_source("pi-ss", "規則 A");
        reply("SessionStart", &payload("c-3"), &src2, None);
        assert_eq!(reply("PreInvocation", &payload("c-3"), &src2, None), Outcome::default(), "SessionStart 已注入的對話不重複");
    }

    #[test]
    fn a_changed_text_is_injected_again_with_a_replace_header_and_other_conversations_get_the_plain_one() {
        let (dir, src) = tmp_source("chg", "舊人設");
        reply("PreInvocation", &payload("c-4"), &src, None);
        std::fs::write(dir.join("persona.md"), "新人設").unwrap();
        let again = texts(reply("PreInvocation", &payload("c-4"), &src, None).reply.as_deref().unwrap());
        assert_eq!(again[0], HEADER_REPLACE);
        assert_eq!(again[1], "新人設");
        assert_eq!(reply("PreInvocation", &payload("c-4"), &src, None), Outcome::default());
        let other = texts(reply("PreInvocation", &payload("c-5"), &src, None).reply.as_deref().unwrap());
        assert_eq!(other[0], HEADER_NEW);
    }

    #[test]
    fn a_missing_or_oversized_source_never_blocks_and_logs_why() {
        let dir = crate::test_dirs::scratch_dir("agy-persona-missing");
        std::fs::create_dir_all(&dir).unwrap();
        let gone = dir.join("nope.md").to_string_lossy().into_owned();
        let out = reply("SessionStart", &payload("c-6"), &gone, Some("gemini-4-neon-low"));
        assert!(out.note.as_deref().is_some_and(|n| n.contains("讀不到") && n.contains("Co-Authored-By")), "{:?}", out.note);
        assert_eq!(texts(out.reply.as_deref().unwrap()).len(), 1, "只剩 Co-Authored-By");
        assert_eq!(reply("PreInvocation", &payload("c-6"), &gone, None).reply, None);

        let (_d, big) = tmp_source("big", "");
        std::fs::write(&big, vec![b'a'; (MAX_SOURCE_BYTES + 1) as usize]).unwrap();
        let out = reply("PreInvocation", &payload("c-7"), &big, None);
        assert!(out.reply.is_none() && out.note.as_deref().is_some_and(|n| n.contains("256 KiB")), "{out:?}");
    }

    #[test]
    fn an_empty_source_or_no_conversation_or_no_path_injects_nothing() {
        let (_d, empty) = tmp_source("empty", "   \n");
        assert_eq!(reply("SessionStart", &payload("c-8"), &empty, None).reply.map(|r| texts(&r).len()), Some(1));
        assert_eq!(reply("PreInvocation", &payload("c-8"), &empty, None), Outcome::default());
        let (_d2, src) = tmp_source("noconv", "規則");
        assert_eq!(reply("PreInvocation", &json!({}), &src, None), Outcome::default());
        assert_eq!(reply("PreInvocation", &payload("c-9"), "", None), Outcome::default());
        assert_eq!(reply("Stop", &payload("c-9"), &src, None), Outcome::default());
    }

    #[test]
    fn the_state_keeps_only_the_latest_conversations_and_survives_a_corrupt_file() {
        let (dir, src) = tmp_source("state", "規則");
        std::fs::write(dir.join(STATE_FILE), "{不是 JSON").unwrap();
        for i in 0..(KEEP_CONVERSATIONS + 5) {
            reply("PreInvocation", &payload(&format!("c-{i}")), &src, None);
        }
        let state = read_state(&dir.join(STATE_FILE));
        assert_eq!(state.conversations.len(), KEEP_CONVERSATIONS);
        assert_eq!(state.conversations.last().unwrap().conversation, format!("c-{}", KEEP_CONVERSATIONS + 4));
    }
}
