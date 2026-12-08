use crate::external_access::{gateway_secret, GATEWAY_ADDR_HEADER, GATEWAY_SECRET_HEADER};
use crate::state::App;
use axum::body::Bytes;
use axum::extract::{ConnectInfo, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::Json;
use serde::Deserialize;
use serde_json::{json, Value};
use std::net::SocketAddr;
use std::sync::Arc;

pub(crate) const PATH: &str = "/internal/emit";

const KINDS: &[&str] = &[
    "draft_updated",
    "identity_prefs_changed",
    "agy_kickstart_prefs_changed",
    "kind_prefs_changed",
    "bot_read",
    "ledger_updated",
    "schedules_changed",
];

#[derive(Deserialize)]
struct EmitIn {
    kind: String,
    #[serde(default)]
    payload: Value,
}

fn admit(connect: SocketAddr, headers: &HeaderMap, secret: Option<&str>) -> Result<(), StatusCode> {
    let Some(secret) = secret else {
        return Err(StatusCode::NOT_FOUND);
    };
    if !connect.ip().to_canonical().is_loopback() || headers.contains_key(GATEWAY_ADDR_HEADER) {
        return Err(StatusCode::FORBIDDEN);
    }
    let presented = headers.get(GATEWAY_SECRET_HEADER).and_then(|value| value.to_str().ok());
    if presented.is_some_and(|given| crate::api::ct_eq(given, secret)) {
        Ok(())
    } else {
        Err(StatusCode::FORBIDDEN)
    }
}

fn read_seen(app: &Arc<App>, payload: &Value) -> Response {
    let Some(bot_id) = payload.get("bot_id").and_then(Value::as_str) else {
        return (StatusCode::BAD_REQUEST, Json(json!({"error": "bad_body"}))).into_response();
    };
    crate::webpush::on_bot_read(app, bot_id);
    StatusCode::NO_CONTENT.into_response()
}

async fn deliver(app: &Arc<App>, connect: SocketAddr, headers: &HeaderMap, body: &[u8], secret: Option<&str>) -> Response {
    if let Err(status) = admit(connect, headers, secret) {
        return status.into_response();
    }
    let Ok(input) = serde_json::from_slice::<EmitIn>(body) else {
        return (StatusCode::BAD_REQUEST, Json(json!({"error": "bad_body"}))).into_response();
    };
    if input.kind == "bot_read_seen" {
        return read_seen(app, &input.payload);
    }
    if !KINDS.contains(&input.kind.as_str()) {
        return (StatusCode::BAD_REQUEST, Json(json!({"error": "unknown_kind", "kind": input.kind}))).into_response();
    }
    if !input.payload.is_object() {
        return (StatusCode::BAD_REQUEST, Json(json!({"error": "bad_body"}))).into_response();
    }
    app.emit(&input.kind, input.payload).await;
    if input.kind == "kind_prefs_changed" {
        let app_bg = app.clone();
        tokio::spawn(Box::pin(async move {
            crate::runners::upstream_update::refresh_now(&app_bg).await;
        }));
    }
    StatusCode::NO_CONTENT.into_response()
}

pub(crate) async fn post(
    State(app): State<Arc<App>>,
    ConnectInfo(connect): ConnectInfo<SocketAddr>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    deliver(&app, connect, &headers, &body, gateway_secret()).await
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::http::HeaderValue;
    use std::net::Ipv4Addr;

    const SECRET: &str = "s3cret-for-tests";

    fn loopback() -> SocketAddr {
        SocketAddr::from((Ipv4Addr::LOCALHOST, 40123))
    }

    fn headers(secret: Option<&str>) -> HeaderMap {
        let mut h = HeaderMap::new();
        if let Some(secret) = secret {
            h.insert(GATEWAY_SECRET_HEADER, HeaderValue::from_str(secret).unwrap());
        }
        h
    }

    async fn app() -> Arc<App> {
        let dir = crate::testing::scratch_dir("agm-internal-emit");
        let db = crate::app_ports_p1::open(&dir.join("test.sqlite")).await.unwrap();
        let cfg = crate::runners::app_ports_p2::load_config(dir.join("config.toml")).await.unwrap();
        let client = crate::herdr::HerdrClient::new(dir.join("absent.sock"));
        App::new(db, client.clone(), client, cfg, dir.clone(), dir.join("daemon"), 7799, "test".into(), "test".into(), false)
    }

    #[test]
    fn closed_when_no_secret_is_configured() {
        assert_eq!(admit(loopback(), &headers(Some(SECRET)), None), Err(StatusCode::NOT_FOUND));
    }

    #[test]
    fn needs_the_secret_from_loopback_without_a_gateway_hop() {
        assert_eq!(admit(loopback(), &headers(Some(SECRET)), Some(SECRET)), Ok(()));
        assert_eq!(admit(loopback(), &headers(None), Some(SECRET)), Err(StatusCode::FORBIDDEN));
        assert_eq!(admit(loopback(), &headers(Some("nope")), Some(SECRET)), Err(StatusCode::FORBIDDEN));
        assert_eq!(
            admit(SocketAddr::from((Ipv4Addr::new(100, 80, 47, 75), 40123)), &headers(Some(SECRET)), Some(SECRET)),
            Err(StatusCode::FORBIDDEN)
        );
        let mut forwarded = headers(Some(SECRET));
        forwarded.insert(GATEWAY_ADDR_HEADER, HeaderValue::from_static("100.64.0.9:5555"));
        assert_eq!(admit(loopback(), &forwarded, Some(SECRET)), Err(StatusCode::FORBIDDEN));
    }

    #[test]
    fn the_router_guard_keeps_the_go_emitter_local() {
        use crate::external_access::guarded_peer;
        let direct = headers(Some(SECRET));
        assert_eq!(guarded_peer(PATH, &direct, loopback(), Some(SECRET)), loopback());
        assert!(!guarded_peer("/api/state", &direct, loopback(), Some(SECRET)).ip().is_loopback());
        let mut forwarded = headers(Some(SECRET));
        forwarded.insert(GATEWAY_ADDR_HEADER, HeaderValue::from_static("100.64.0.9:5555"));
        assert_eq!(guarded_peer(PATH, &forwarded, loopback(), Some(SECRET)), "100.64.0.9:5555".parse::<SocketAddr>().unwrap());
    }

    #[tokio::test]
    async fn delivers_a_whitelisted_kind_and_pushes_it_to_ws() {
        let app = app().await;
        let mut rx = app.subscribe();
        let body = br#"{"kind":"bot_read","payload":{"bot_id":"b1","at":"2026-12-08T00:00:00Z"}}"#;
        let res = deliver(&app, loopback(), &headers(Some(SECRET)), body, Some(SECRET)).await;
        assert_eq!(res.status(), StatusCode::NO_CONTENT);
        let ev = rx.try_recv().unwrap();
        assert_eq!(ev.kind, "bot_read");
        assert_eq!(ev.data["bot_id"], "b1");
    }

    #[tokio::test]
    async fn rejects_unknown_kinds_and_bad_bodies_without_emitting() {
        let app = app().await;
        let mut rx = app.subscribe();
        let unknown = br#"{"kind":"bots_deleted","payload":{}}"#;
        let res = deliver(&app, loopback(), &headers(Some(SECRET)), unknown, Some(SECRET)).await;
        assert_eq!(res.status(), StatusCode::BAD_REQUEST);
        let garbage = b"not json";
        let res = deliver(&app, loopback(), &headers(Some(SECRET)), garbage, Some(SECRET)).await;
        assert_eq!(res.status(), StatusCode::BAD_REQUEST);
        let bodies: [&[u8]; 4] = [br#"{"kind":"bot_read"}"#, br#"{"kind":"bot_read","payload":null}"#, br#"{"kind":"bot_read","payload":"x"}"#, br#"{"kind":"bot_read","payload":[1]}"#];
        for body in bodies {
            let res = deliver(&app, loopback(), &headers(Some(SECRET)), body, Some(SECRET)).await;
            assert_eq!(res.status(), StatusCode::BAD_REQUEST, "non-object payload must be refused");
        }
        assert!(rx.try_recv().is_err());
    }

    #[tokio::test]
    async fn a_read_seen_signal_reaches_web_push_without_a_ws_event() {
        let app = app().await;
        let mut rx = app.subscribe();
        let ok = br#"{"kind":"bot_read_seen","payload":{"bot_id":"b1"}}"#;
        let res = deliver(&app, loopback(), &headers(Some(SECRET)), ok, Some(SECRET)).await;
        assert_eq!(res.status(), StatusCode::NO_CONTENT);
        let missing = br#"{"kind":"bot_read_seen","payload":{}}"#;
        let res = deliver(&app, loopback(), &headers(Some(SECRET)), missing, Some(SECRET)).await;
        assert_eq!(res.status(), StatusCode::BAD_REQUEST);
        assert!(rx.try_recv().is_err());
    }

    #[tokio::test]
    async fn kind_prefs_changed_answers_without_waiting_for_the_upstream_refresh() {
        let app = app().await;
        let guard = crate::runners::upstream_update::tick_mutex().lock().await;
        let body = br#"{"kind":"kind_prefs_changed","payload":{"host":"local","kind":"grok","disabled":true}}"#;
        let res = deliver(&app, loopback(), &headers(Some(SECRET)), body, Some(SECRET)).await;
        assert_eq!(res.status(), StatusCode::NO_CONTENT);
        drop(guard);
    }
}
