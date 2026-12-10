use super::with_golden;
use axum::routing::get;
use axum::Router;
use std::sync::Arc;

async fn serve(router: Router) -> (String, tokio::task::JoinHandle<()>) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });
    (format!("http://{addr}"), handle)
}

fn info_router() -> Router {
    Router::new().route("/s/{token}/api/info", get(|| async { ([("x-probe", "1")], "{\"ok\":true}") }))
}

async fn fetch(base: &str, path: &str) -> (u16, Vec<(String, String)>, String) {
    let res = reqwest::get(format!("{base}{path}")).await.unwrap();
    let status = res.status().as_u16();
    let mut headers: Vec<(String, String)> = res.headers().iter().filter(|(k, _)| k.as_str() != "date").map(|(k, v)| (k.to_string(), v.to_str().unwrap().to_string())).collect();
    headers.sort();
    (status, headers, res.text().await.unwrap())
}

#[tokio::test]
async fn without_a_trace_recorder_the_portal_router_is_left_as_is() {
    let path = "/s/AbCdEfGhIjKlMnOpQrStUvWxYz0123456789_-abcde/api/info";
    let (plain, h1) = serve(info_router()).await;
    let (wrapped, h2) = serve(with_golden(info_router(), None)).await;
    assert_eq!(fetch(&plain, path).await, fetch(&wrapped, path).await);
    h1.abort();
    h2.abort();
}

#[tokio::test]
async fn with_a_trace_recorder_portal_requests_are_recorded_with_the_token_hashed() {
    let token = "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789_-abcde";
    let dir = am_base::test_dirs::scratch_dir("am-share-portal-golden");
    let _ = std::fs::remove_dir_all(&dir);
    let rec = am_base::golden_record::GoldenRecorder::new(dir.clone(), true);
    let (base, handle) = serve(with_golden(info_router(), Some(Arc::clone(&rec)))).await;
    let (status, _, body) = fetch(&base, &format!("/s/{token}/api/info")).await;
    assert_eq!((status, body.as_str()), (200, "{\"ok\":true}"));
    handle.abort();
    let text = std::fs::read_to_string(dir.join("http.jsonl")).unwrap();
    assert!(!text.contains(token));
    let entry: serde_json::Value = serde_json::from_str(text.trim()).unwrap();
    let hash = am_share_token_double_hash(token);
    assert_eq!(entry["path"], format!("/s/<sha256:{hash}>/api/info"));
    let _ = std::fs::remove_dir_all(&dir);
}

fn am_share_token_double_hash(token: &str) -> String {
    use sha2::Digest;
    let hex = |b: &[u8]| sha2::Sha256::digest(b).iter().map(|x| format!("{x:02x}")).collect::<String>();
    hex(crate::share::store::token_hash(token).as_bytes())
}
