use super::*;

const SESSION: &str = "01a265dc-0c80-7863-bd76-13b0a3b82700";
const TURN: &str = "01a265dc-2d9d-7aa2-9fc2-67e906bf7b10";

fn fixture(name: &str) -> Value {
    let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../am-base/tests/fixtures/muse").join(name);
    serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap()
}

#[test]
fn session_start_binds_the_native_session_without_a_transcript() {
    match classify("muse", &fixture("session_start.json")) {
        HookKind::Identity { session_id, transcript_path, agent_id, agent_type } => {
            assert_eq!(session_id.as_deref(), Some(SESSION));
            assert_eq!(transcript_path, None);
            assert!(agent_id.is_none() && agent_type.is_none());
        }
        other => panic!("{other:?}"),
    }
}

#[test]
fn main_stop_completes_the_turn_with_the_last_assistant_message() {
    match classify("muse", &fixture("stop.json")) {
        HookKind::TurnComplete { session_id, turn_id, transcript_path, assistant, user } => {
            assert_eq!(session_id.as_deref(), Some(SESSION));
            assert_eq!(turn_id.as_deref(), Some(TURN));
            assert_eq!(transcript_path, None);
            assert_eq!(assistant.as_deref(), Some("You chose Red."));
            assert_eq!(user, None);
        }
        other => panic!("{other:?}"),
    }
}

#[test]
fn an_active_stop_hook_continuation_is_not_a_turn_end() {
    let mut p = fixture("stop.json");
    p["stop_hook_active"] = json!(true);
    assert!(matches!(classify("muse", &p), HookKind::Ignore(_)));
}

#[test]
fn observation_events_are_ignored_by_name() {
    for (file, event) in [
        ("user_prompt_submit.json", "UserPromptSubmit"),
        ("notification.json", "Notification"),
        ("session_end.json", "SessionEnd"),
        ("post_llm_call.json", "PostLLMCall"),
    ] {
        match classify("muse", &fixture(file)) {
            HookKind::Ignore(why) => assert_eq!(why, event),
            other => panic!("{file}: {other:?}"),
        }
    }
}

#[test]
fn stop_failure_closes_the_turn_as_failed_with_its_turn_id() {
    let p = json!({"hook_event_name": "StopFailure", "session_id": SESSION, "turn_id": TURN, "error": "rate_limit", "transcript_path": null});
    match classify("muse", &p) {
        HookKind::TurnFailed { session_id, turn_id, reason, .. } => {
            assert_eq!(session_id.as_deref(), Some(SESSION));
            assert_eq!(turn_id.as_deref(), Some(TURN));
            assert_eq!(reason, FailureReason::RateLimit);
        }
        other => panic!("{other:?}"),
    }
}

#[test]
fn only_a_muse_stop_failure_whose_whole_original_text_is_the_login_error_marks_auth() {
    let contains = "API Error 403: credential check failed while calling the tool; retrying with another account";
    assert_eq!(classify_failure(Some(contains)), FailureReason::Auth);
    assert!(!muse_auth_failure(&json!({"last_assistant_message": contains})), "內文含 403/credential 只是被分類成授權失敗，不標登入失效");
    assert!(muse_auth_failure(&json!({"last_assistant_message": "not logged in: run `muse login` first"})));
    assert!(!muse_auth_failure(&json!({"last_assistant_message": "我正在處理：not logged in: run `muse login` first，請稍等"})));
    assert!(muse_auth_failure(&json!({"error_details": "missing meta credentials: run `muse login` or set META_API_KEY"})));
    assert!(!muse_auth_failure(&json!({"error": "authentication_failed"})), "只有錯誤列舉的原文不算整則登入錯誤");
}

#[test]
fn interrupt_targets_the_turn_by_its_turn_id() {
    let p = json!({"hook_event_name": "Interrupt", "session_id": SESSION, "turn_id": TURN, "source": "user"});
    match classify("muse", &p) {
        HookKind::UserInterrupt { session_id, prompt_id, source } => {
            assert_eq!(session_id.as_deref(), Some(SESSION));
            assert_eq!(prompt_id.as_deref(), Some(TURN));
            assert_eq!(source.as_deref(), Some("user"));
        }
        other => panic!("{other:?}"),
    }
}

#[test]
fn tool_and_subagent_events_never_touch_a_turn() {
    for event in ["SubagentStart", "SubagentStop", "PreToolUse", "PostToolUse", "PreLLMCall", "PostToolBatch", "ToolUseStart"] {
        let p = json!({"hook_event_name": event, "session_id": SESSION, "turn_id": TURN, "tool_name": "bash"});
        assert!(matches!(classify("muse", &p), HookKind::Ignore(_)), "{event}");
    }
}
