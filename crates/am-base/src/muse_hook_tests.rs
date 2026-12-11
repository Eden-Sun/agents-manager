use super::*;

fn fixture(name: &str) -> Value {
    let path = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures/muse").join(name);
    serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap()
}

fn session_log_text() -> String {
    std::fs::read_to_string(Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures/muse/session.jsonl")).unwrap()
}

const SESSION: &str = "01a265dc-0c80-7863-bd76-13b0a3b82700";
const TURN: &str = "01a265dc-2d9d-7aa2-9fc2-67e906bf7b10";
const PROMPT: &str = "Use your request_user_input tool to ask me: red or blue? Do nothing else.";

#[test]
fn hooks_config_subscribes_only_the_mapped_events_in_claude_shape() {
    let cfg = hooks_config("/bin/agents-managerd hook muse --bot b1", true);
    let mut events: Vec<&str> = cfg.as_object().unwrap().keys().map(String::as_str).collect();
    events.sort();
    assert_eq!(
        events,
        ["Interrupt", "Notification", "PostLLMCall", "SessionEnd", "SessionStart", "Stop", "StopFailure", "UserPromptSubmit"]
    );
    let stop = &cfg["Stop"][0]["hooks"][0];
    assert_eq!(stop["type"], "command");
    assert_eq!(stop["command"], "/bin/agents-managerd hook muse --bot b1");
    assert_eq!(stop["timeout"], 5);
    assert!(stop.get("async").is_none());
    assert_eq!(cfg["Interrupt"][0]["hooks"][0]["async"], true);
}

#[test]
fn remote_hooks_leave_out_the_large_llm_call_event() {
    let cfg = hooks_config("hook.sh muse b1 -", false);
    assert!(cfg.get("PostLLMCall").is_none());
    assert!(cfg.get("Stop").is_some());
}

#[test]
fn hook_args_pass_one_config_override() {
    let args = hook_args("cmd", true);
    assert_eq!(args[0], "-c");
    let (key, json) = args[1].split_once('=').unwrap();
    assert_eq!(key, "hooks");
    assert_eq!(serde_json::from_str::<Value>(json).unwrap(), hooks_config("cmd", true));
}

#[test]
fn normalize_aliases_turn_id_as_prompt_id_and_is_idempotent() {
    let mut p = fixture("stop.json");
    normalize(&mut p);
    assert_eq!(p["prompt_id"], TURN);
    let once = p.clone();
    normalize(&mut p);
    assert_eq!(p, once);
    let mut s = fixture("session_start.json");
    normalize(&mut s);
    assert!(s.get("prompt_id").is_none());
}

#[test]
fn normalize_keeps_only_usage_and_model_of_an_llm_call() {
    let mut p = fixture("post_llm_call.json");
    assert!(p.get("messages").is_some() && p.get("options").is_some());
    let usage = p["usage"].clone();
    normalize(&mut p);
    let mut keys: Vec<&str> = p.as_object().unwrap().keys().map(String::as_str).collect();
    keys.sort();
    assert_eq!(keys, ["hook_event_name", "model", "prompt_id", "session_id", "turn_id", "usage"]);
    assert_eq!(p["usage"], usage);
    assert_eq!(p["model"], "muse-spark-1.3");
}

#[test]
fn background_threads_are_filtered_and_missing_env_is_not() {
    assert!(is_background_thread(Some("01a265dc-89f3-7cd1-87d4-02b75bd0dc5f"), Some(SESSION)));
    assert!(!is_background_thread(Some(SESSION), Some(SESSION)));
    assert!(!is_background_thread(None, Some(SESSION)));
    assert!(!is_background_thread(Some(SESSION), None));
    assert!(!is_background_thread(Some(" "), Some(SESSION)));
}

#[test]
fn only_a_truncated_llm_call_is_dropped_whole() {
    assert!(is_oversized_llm_call("{\"hook_event_name\":\"PostLLMCall\",\"messages\":[", true));
    assert!(!is_oversized_llm_call("{\"hook_event_name\":\"PostLLMCall\"}", false));
    assert!(!is_oversized_llm_call("{\"hook_event_name\":\"Stop\",\"last_assistant_message\":\"", true));
}

#[test]
fn data_dir_prefers_an_absolute_xdg_data_home() {
    let home = Path::new("/home/u");
    assert_eq!(data_dir(Some("/x/data"), Some(home)), Some(PathBuf::from("/x/data/muse")));
    assert_eq!(data_dir(Some("relative"), Some(home)), Some(PathBuf::from("/home/u/.local/share/muse")));
    assert_eq!(data_dir(None, Some(home)), Some(PathBuf::from("/home/u/.local/share/muse")));
    assert_eq!(data_dir(None, None), None);
}

#[test]
fn prompt_of_turn_reads_the_started_record_of_that_run_only() {
    let text = session_log_text();
    assert_eq!(prompt_of_turn(&text, TURN).as_deref(), Some(PROMPT));
    assert_eq!(prompt_of_turn(&text, "01a265dc-0000-7000-8000-000000000000"), None);
    let cut = format!("ord\":1}}\n{text}");
    assert_eq!(prompt_of_turn(&cut, TURN).as_deref(), Some(PROMPT));
}

fn muse_dir_with_log(day: &str) -> PathBuf {
    let dir = crate::test_dirs::scratch_dir("am-muse-hook").join("muse");
    let session = dir.join("sessions").join(day).join(SESSION);
    std::fs::create_dir_all(&session).unwrap();
    std::fs::write(session.join("session.jsonl"), session_log_text()).unwrap();
    dir
}

#[test]
fn session_log_is_found_under_its_creation_day_and_rejects_path_tricks() {
    let dir = muse_dir_with_log("2026/12/11");
    std::fs::create_dir_all(dir.join("sessions/2026/12/12")).unwrap();
    assert_eq!(session_log(&dir, SESSION), Some(dir.join("sessions/2026/12/11").join(SESSION).join("session.jsonl")));
    assert_eq!(session_log(&dir, "01a265dc-0000-7000-8000-000000000000"), None);
    assert_eq!(session_log(&dir, "../../etc"), None);
    assert_eq!(session_log(&dir, ""), None);
}

#[test]
fn enrich_carries_the_user_text_on_stop_only() {
    let dir = muse_dir_with_log("2026/12/11");
    let mut stop = fixture("stop.json");
    enrich(&mut stop, Some(&dir));
    assert_eq!(stop[CARRIED_USER_TEXT], PROMPT);
    assert_eq!(stop["prompt_id"], TURN);
    let mut submit = fixture("user_prompt_submit.json");
    enrich(&mut submit, Some(&dir));
    assert!(submit.get(CARRIED_USER_TEXT).is_none());
    let mut no_dir = fixture("stop.json");
    enrich(&mut no_dir, None);
    assert!(no_dir.get(CARRIED_USER_TEXT).is_none());
    assert_eq!(no_dir["prompt_id"], TURN);
}
