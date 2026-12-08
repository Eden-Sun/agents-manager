use serde_json::{json, Value};

#[tokio::test]
async fn ws_frames_match_the_fixture_shared_with_the_go_daemon() {
    let fixture: Value = serde_json::from_str(include_str!("../../../godaemon/internal/eventbus/testdata/ws_frames.json")).unwrap();
    let env = crate::testing::env().await;
    let mut rx = env.app.subscribe();
    for case in fixture["cases"].as_array().unwrap() {
        let payload: Value = serde_json::from_str(case["payload"].as_str().unwrap()).unwrap();
        env.app.emit(case["kind"].as_str().unwrap(), payload).await;
        let event = rx.recv().await.unwrap();
        assert_eq!(super::ws_frame_text(&env.app, &event).await, case["frame"].as_str().unwrap(), "{}", case["name"]);
    }
    assert_eq!(json!({"type": "ping"}).to_string(), fixture["ping"].as_str().unwrap());
    assert_eq!(json!({"type": "resync", "seq": env.app.current_seq()}).to_string(), fixture["resync"].as_str().unwrap());
}
