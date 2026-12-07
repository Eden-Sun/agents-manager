use super::*;

#[test]
fn observation_hooks_are_not_turn_or_state_events() {
    for (provider, event) in [("claude", "UserPromptSubmit"), ("claude", "Notification"), ("codex", "SessionStart"), ("codex", "UserPromptSubmit")] {
        let payload = json!({"hook_event_name": event, "session_id": "s1", "prompt": "fixture", "notification_type": "permission_prompt"});
        assert!(matches!(classify(provider, &payload), HookKind::Ignore(_)));
    }
}

/// Captured from grok 1.0.13 (appendix F), trimmed.
const GROK_STOP: &str = r#"{"hookEventName":"stop","sessionId":"01a072c2-9098-7d50-b3d1-f1750320ae28",
  "cwd":"/x","workspaceRoot":"/x","timestamp":"2026-09-05T18:09:13.833011+00:00",
  "transcriptPath":"/Users/me/.grok/sessions/%2Fx/01a072c2/updates.jsonl",
  "promptId":"089f03f9-594f-4e92-bfb0-5180eefaa250","permissionMode":"bypassPermissions",
  "reason":"end_turn","stopHookActive":false,"lastAssistantMessage":"GROK-OK",
  "backgroundTasks":[],"sessionCrons":[],"hook_event_name":"stop",
  "session_id":"01a072c2-9098-7d50-b3d1-f1750320ae28"}"#;

/// #1007：解不開的 claude payload（`{"raw": …}`）沒有事件名，不能猜成 SessionStart；舊形狀（只有 session_id、prompt_id）照舊猜。
#[test]
fn an_unparseable_claude_payload_is_ignored_not_guessed_as_session_start() {
    assert!(matches!(classify("claude", &json!({"raw": "{\"hook_event_name\":\"Stop\",\"last_assistant_mess"})), HookKind::Ignore(_)));
    assert!(matches!(classify("claude", &json!({"raw": ""})), HookKind::Ignore(_)));
    assert!(matches!(classify("claude", &json!({"session_id": "s1"})), HookKind::Identity { .. }), "沒有事件名、沒有 raw 的舊形狀照舊猜");
    assert!(matches!(classify("claude", &json!({"prompt_id": "p1"})), HookKind::TurnComplete { .. }));
}

/// #1757：claude 2.1.299 實錄（`claude -p "/hicmd abc"`、`claude -p "/greet"`，路徑與 session_id 改過）。新版 `UserPromptSubmit`
/// 在 slash 指令／skill 展開前觸發，`prompt` 是原始的 `/指令`。daemon 不掛也不讀這個事件（一律 Ignore），
/// 回合起點與送達看 transcript、結束看 Stop 的 `prompt_id`——同一回合的兩個事件 `prompt_id` 相同，Stop 照舊配得上。
const CLAUDE_2_1_299_SLASH: [(&str, &str); 2] = [
    (
        r#"{"session_id":"9f0c51f6-61b5-4f4e-9d0b-0a4f39b7c1d2","transcript_path":"/x/t.jsonl","cwd":"/x","permission_mode":"default","prompt_id":"3041d9db-7bbc-4a44-a695-bc0ac9ceca3a","hook_event_name":"UserPromptSubmit","prompt":"/hicmd abc"}"#,
        r#"{"session_id":"9f0c51f6-61b5-4f4e-9d0b-0a4f39b7c1d2","transcript_path":"/x/t.jsonl","cwd":"/x","permission_mode":"default","prompt_id":"3041d9db-7bbc-4a44-a695-bc0ac9ceca3a","effort":{"level":"medium"},"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"HI-CMD abc","background_tasks":[],"session_crons":[]}"#,
    ),
    (
        r#"{"session_id":"5b2e8d07-3c1a-4e8f-a2d6-7e9f0c4b1a35","transcript_path":"/x/t2.jsonl","cwd":"/x","permission_mode":"default","prompt_id":"c4ef1704-0d91-4bd4-8722-b8c7c3052d66","hook_event_name":"UserPromptSubmit","prompt":"/greet"}"#,
        r#"{"session_id":"5b2e8d07-3c1a-4e8f-a2d6-7e9f0c4b1a35","transcript_path":"/x/t2.jsonl","cwd":"/x","permission_mode":"default","prompt_id":"c4ef1704-0d91-4bd4-8722-b8c7c3052d66","effort":{"level":"medium"},"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"HI-SKILL","background_tasks":[],"session_crons":[]}"#,
    ),
];

#[test]
fn claude_2_1_299_slash_and_skill_prompt_submit_is_ignored_and_stop_still_pairs() {
    for (submit, stop) in CLAUDE_2_1_299_SLASH {
        let submit: Value = serde_json::from_str(submit).unwrap();
        assert!(submit["prompt"].as_str().unwrap().starts_with('/'), "新版給的是展開前的原始指令");
        assert!(matches!(classify("claude", &submit), HookKind::Ignore(_)), "{submit}");
        match classify("claude", &serde_json::from_str(stop).unwrap()) {
            HookKind::TurnComplete { turn_id, assistant, .. } => {
                assert_eq!(turn_id.as_deref(), submit["prompt_id"].as_str());
                assert!(assistant.unwrap().starts_with("HI-"));
            }
            other => panic!("{other:?}"),
        }
    }
}

#[test]
fn a_claim_collision_spool_event_carries_the_child_bot_id_and_claim_id() {
    let payload = json!({
        "hook_event_name": "AmClaimCollisionCheck",
        "issue": 1797,
        "title": "遠端認領票",
        "child": "worker",
        "child_bot_id": " 01CHILD ",
        "claim_id": "abc123",
    });
    match classify("claude", &payload) {
        HookKind::ClaimCollisionCheck { child, child_bot_id, claim_id, .. } => {
            assert_eq!(child, "worker");
            assert_eq!(child_bot_id.as_deref(), Some("01CHILD"));
            assert_eq!(claim_id.as_deref(), Some("abc123"));
        }
        other => panic!("{other:?}"),
    }
}

#[test]
fn a_claim_collision_spool_event_is_not_treated_as_an_unknown_provider_event() {
    let payload = json!({
        "hook_event_name": "AmClaimCollisionCheck",
        "issue": 1468,
        "title": "遠端認領票",
        "child": "worker",
        "branch": "fix/lx1468",
    });
    assert!(
        !matches!(classify("claude", &payload), HookKind::Ignore(_)),
        "認領撞題 spool 事件應該被 hook receiver 識別，而不是靜默丟棄",
    );
}

#[test]
fn grok_stop_is_a_turn() {
    let v: Value = serde_json::from_str(GROK_STOP).unwrap();
    match classify("grok", &v) {
        HookKind::TurnComplete { session_id, turn_id, transcript_path, assistant, user } => {
            assert_eq!(session_id.as_deref(), Some("01a072c2-9098-7d50-b3d1-f1750320ae28"));
            assert_eq!(turn_id.as_deref(), Some("089f03f9-594f-4e92-bfb0-5180eefaa250"));
            assert!(transcript_path.unwrap().ends_with("updates.jsonl"));
            assert_eq!(assistant.as_deref(), Some("GROK-OK"));
            assert!(user.is_none());
        }
        other => panic!("expected TurnComplete, got {other:?}"),
    }
}

#[test]
fn grok_session_end_stop_is_ignored() {
    let v = json!({"hookEventName":"stop","sessionId":"s","reason":"shutdown","stopHookActive":false});
    assert!(matches!(classify("grok", &v), HookKind::Ignore(_)));
    let v = json!({"hookEventName":"stop","sessionId":"s","reason":"end_turn","stopHookActive":true});
    assert!(matches!(classify("grok", &v), HookKind::Ignore(_)));
    let v = json!({"hookEventName":"session_end","sessionId":"s"});
    assert!(matches!(classify("grok", &v), HookKind::Ignore(_)));
}

#[test]
fn grok_session_start_is_identity() {
    let v = json!({"hookEventName":"session_start","sessionId":"s1","source":"new"});
    match classify("grok", &v) {
        HookKind::Identity { session_id, transcript_path, .. } => {
            assert_eq!(session_id.as_deref(), Some("s1"));
            assert!(transcript_path.is_none());
        }
        other => panic!("expected Identity, got {other:?}"),
    }
}

#[test]
fn codex_classify_stop_and_legacy_turn_complete() {
    let stop_payload = json!({
        "hook_event_name": "Stop",
        "session_id": "sess-codex-123",
        "turn_id": "turn-codex-456",
        "transcript_path": "/path/to/transcript.jsonl",
        "last_assistant_message": "Hello from codex stop",
        "stop_hook_active": false
    });
    match classify("codex", &stop_payload) {
        HookKind::TurnComplete { session_id, turn_id, transcript_path, assistant, user } => {
            assert_eq!(session_id.as_deref(), Some("sess-codex-123"));
            assert_eq!(turn_id.as_deref(), Some("turn-codex-456"));
            assert_eq!(transcript_path.as_deref(), Some("/path/to/transcript.jsonl"));
            assert_eq!(assistant.as_deref(), Some("Hello from codex stop"));
            assert!(user.is_none(), "Stop 不帶使用者原文，必須為 None");
        }
        other => panic!("expected TurnComplete, got {other:?}"),
    }

    let active_payload = json!({
        "hook_event_name": "Stop",
        "session_id": "sess-codex-123",
        "turn_id": "turn-codex-456",
        "stop_hook_active": true
    });
    assert!(matches!(classify("codex", &active_payload), HookKind::Ignore(_)));

    let unk_payload = json!({
        "hook_event_name": "UnknownFutureEvent",
        "session_id": "sess-codex-123"
    });
    assert!(matches!(classify("codex", &unk_payload), HookKind::Ignore(_)));

    let legacy_payload = json!({
        "type": "agent-turn-complete",
        "thread-id": "sess-codex-123",
        "turn-id": "turn-codex-456",
        "input-messages": ["user prompt 1"],
        "last-assistant-message": "Done legacy"
    });
    match classify("codex", &legacy_payload) {
        HookKind::TurnComplete { session_id, turn_id, transcript_path, assistant, user } => {
            assert_eq!(session_id.as_deref(), Some("sess-codex-123"));
            assert_eq!(turn_id.as_deref(), Some("turn-codex-456"));
            assert!(transcript_path.is_none());
            assert_eq!(assistant.as_deref(), Some("Done legacy"));
            assert_eq!(user.as_deref(), Some("user prompt 1"));
        }
        other => panic!("expected TurnComplete, got {other:?}"),
    }

    let title_payload = json!({
        "hook_event_name": "Stop",
        "session_id": "sess-codex-123",
        "turn_id": "turn-codex-title",
        "last_assistant_message": "{\"title\":\"Some title\"}",
        "stop_hook_active": false
    });
    assert!(matches!(classify("codex", &title_payload), HookKind::TurnComplete { assistant: Some(ref text), .. } if text == r#"{"title":"Some title"}"#));
}

/// Redacted captures from codex 0.169.0 (`codex exec`, one turn): the stdin Stop payload and the legacy notify argv of the SAME turn
/// (#1989 live verification). Both must classify to the same session and turn so the shared native-turn key dedups them.
#[test]
fn codex_0_169_stop_and_legacy_notify_share_session_and_turn() {
    let stop: Value = serde_json::from_str(include_str!("../lifecycle/fixtures/codex_0.169_stop.json")).unwrap();
    let legacy: Value = serde_json::from_str(include_str!("../lifecycle/fixtures/codex_0.169_notify.json")).unwrap();
    let (HookKind::TurnComplete { session_id: s1, turn_id: t1, .. }, HookKind::TurnComplete { session_id: s2, turn_id: t2, .. }) = (classify("codex", &stop), classify("codex", &legacy)) else { panic!("both must be TurnComplete") };
    assert_eq!((s1.as_deref(), t1.as_deref()), (Some("SESSION"), Some("TURN")));
    assert_eq!((s1, t1), (s2, t2));
    assert!(legacy.get("input-messages").is_some() && stop.get("input-messages").is_none(), "Stop payload is bounded: no accumulated input-messages");
}

#[test]
fn opencode_session_start_is_identity() {
    let p = json!({"hookEventName": "session_start", "sessionId": "ses_abc123"});
    assert!(matches!(classify("opencode", &p), HookKind::Identity { session_id: Some(ref s), .. } if s == "ses_abc123"));
}

#[test]
fn opencode_turn_complete_carries_the_last_assistant_text() {
    let p = json!({"hookEventName": "turn_complete", "sessionId": "ses_abc123", "lastAssistantMessage": "PONG"});
    match classify("opencode", &p) {
        HookKind::TurnComplete { session_id, assistant, turn_id, .. } => {
            assert_eq!(session_id.as_deref(), Some("ses_abc123"));
            assert_eq!(assistant.as_deref(), Some("PONG"));
            assert!(turn_id.is_none());
        }
        other => panic!("expected TurnComplete, got {other:?}"),
    }
}

#[test]
fn opencode_turn_failed_keeps_the_error_as_detail() {
    let p = json!({"hookEventName": "turn_failed", "sessionId": "ses_abc123", "error": "Cannot connect to API: ECONNREFUSED"});
    match classify("opencode", &p) {
        HookKind::TurnFailed { session_id, detail, .. } => {
            assert_eq!(session_id.as_deref(), Some("ses_abc123"));
            assert_eq!(detail.as_deref(), Some("Cannot connect to API: ECONNREFUSED"));
        }
        other => panic!("expected TurnFailed, got {other:?}"),
    }
}

#[test]
fn opencode_unknown_event_is_ignored() {
    assert!(matches!(classify("opencode", &json!({"hookEventName": "busy"})), HookKind::Ignore(_)));
}
