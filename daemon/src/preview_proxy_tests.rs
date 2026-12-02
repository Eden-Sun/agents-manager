//! 遠端預覽代理的測試：遠端掃描與 SSH 轉發一律注入假貨，上游是本機 loopback 上的假 dev server，不碰真 SSH。

use super::*;
use crate::preview::{self, PreviewEnv, RepoKey, StartReq, ViteProc};
use crate::testing;
use std::collections::HashSet;
use std::sync::atomic::{AtomicU64, Ordering};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tower::ServiceExt;

const HOST: &str = "m4p";

#[derive(Default)]
struct RemoteEnv {
    servers: Mutex<Vec<ViteProc>>,
    closed: Mutex<Vec<String>>,
}

impl RemoteEnv {
    fn serve(&self, pid: i32, port: u16, cwd: &str) {
        let mut s = self.servers.lock().unwrap();
        s.retain(|p| p.port != port);
        s.push(ViteProc { pid, port, cwd: cwd.into(), kind: "vite".into() });
    }
}

impl PreviewEnv for RemoteEnv {
    fn spawn<'a>(&'a self, _: &'a str, _: &'a str, _: &'a str) -> BoxFuture<'a, anyhow::Result<String>> {
        Box::pin(async { anyhow::bail!("remote spawn must not be attempted") })
    }
    fn pane_alive<'a>(&'a self, _: &'a str) -> BoxFuture<'a, Option<bool>> {
        Box::pin(async { Some(false) })
    }
    fn pane_tail<'a>(&'a self, _: &'a str) -> BoxFuture<'a, String> {
        Box::pin(async { String::new() })
    }
    fn close_pane<'a>(&'a self, pane: &'a str) -> BoxFuture<'a, bool> {
        Box::pin(async move {
            self.closed.lock().unwrap().push(pane.into());
            true
        })
    }
    fn port_listening(&self, port: u16) -> BoxFuture<'_, bool> {
        Box::pin(async move { self.servers.lock().unwrap().iter().any(|p| p.port == port) })
    }
    fn scan_servers<'a>(&'a self, _: &'a [String]) -> BoxFuture<'a, Option<Vec<ViteProc>>> {
        Box::pin(async move { Some(self.servers.lock().unwrap().clone()) })
    }
    fn pane_listeners<'a>(&'a self, _: &'a str) -> BoxFuture<'a, Option<Vec<(String, u16)>>> {
        Box::pin(async { Some(Vec::new()) })
    }
    fn repo_key<'a>(&'a self, _: &'a str) -> BoxFuture<'a, Option<RepoKey>> {
        Box::pin(async { None })
    }
}

#[derive(Default)]
struct FakeTunnel {
    upstream: Mutex<u16>,
    generation: AtomicU64,
    down: std::sync::atomic::AtomicBool,
    open_fails: std::sync::atomic::AtomicBool,
    opened: Mutex<Vec<(String, u16)>>,
    closed: Mutex<Vec<(String, u16, u16)>>,
}

impl TunnelOps for FakeTunnel {
    fn open<'a>(&'a self, host: &'a str, remote: u16) -> BoxFuture<'a, anyhow::Result<(u16, u64)>> {
        Box::pin(async move {
            self.opened.lock().unwrap().push((host.into(), remote));
            if self.open_fails.load(Ordering::SeqCst) {
                anyhow::bail!("ssh -O forward failed");
            }
            Ok((*self.upstream.lock().unwrap(), self.generation.load(Ordering::SeqCst)))
        })
    }
    fn close<'a>(&'a self, host: &'a str, local: u16, remote: u16) -> BoxFuture<'a, ()> {
        Box::pin(async move { self.closed.lock().unwrap().push((host.into(), local, remote)) })
    }
    fn generation<'a>(&'a self, _: &'a str) -> BoxFuture<'a, Option<u64>> {
        Box::pin(async move { (!self.down.load(Ordering::SeqCst)).then(|| self.generation.load(Ordering::SeqCst)) })
    }
}

struct Rig {
    e: testing::Env,
    env: Arc<RemoteEnv>,
    tunnel: Arc<FakeTunnel>,
    bot: String,
    dir: String,
}

async fn rig() -> Rig {
    preview::enable_remote_attach();
    let e = testing::env().await;
    let env = Arc::new(RemoteEnv::default());
    let tunnel = Arc::new(FakeTunnel::default());
    *e.app.preview_env.lock().unwrap() = Some(env.clone());
    *e.app.preview_proxy.tunnel_override.lock().unwrap() = Some(tunnel.clone());
    sqlx::query("UPDATE projects SET host = ? WHERE id = ?").bind(HOST).bind(&e.project_id).execute(&e.app.db).await.unwrap();
    let b = testing::claude_bot(&e.app, &e.project_id, "remote-lead").await;
    testing::fake_run(&e.app, &b.id).await;
    let dir = e.repo.to_string_lossy().into_owned();
    Rig { e, env, tunnel, bot: b.id, dir }
}

async fn attach(r: &Rig, port: u16) -> Value {
    r.env.serve(4100, port, &r.dir);
    preview::start(&r.e.app, &r.bot, StartReq::default()).await.unwrap()
}

fn ui_origin(origin: &str) -> String {
    origin.to_owned()
}

async fn send(app: &Arc<App>, mut req: Request<Body>) -> Response<Body> {
    req.extensions_mut().insert(axum::extract::ConnectInfo("127.0.0.1:9000".parse::<std::net::SocketAddr>().unwrap()));
    req.headers_mut().entry(header::HOST).or_insert(HeaderValue::from_static("127.0.0.1:7800"));
    router(app.clone()).oneshot(req).await.unwrap()
}

fn enter_req(url: &str) -> Request<Body> {
    let url = reqwest::Url::parse(url).unwrap();
    let mut req = Request::post(url.path())
        .header(header::HOST, url.as_str().split("://").nth(1).unwrap().split("/").next().unwrap())
        .header(header::ORIGIN, url.origin().ascii_serialization());
    if url.scheme() == "https" {
        req = req.header("x-forwarded-proto", "https");
    }
    req.body(Body::from(url.fragment().unwrap().to_string())).unwrap()
}

async fn cookie_for(r: &Rig) -> String {
    let t = ticket(&r.e.app, &r.bot, ui_origin("http://127.0.0.1:7788"), None).await.unwrap();
    let resp = send(&r.e.app, enter_req(t["url"].as_str().unwrap())).await;
    assert_eq!(resp.status(), StatusCode::NO_CONTENT);
    let set = resp.headers()[header::SET_COOKIE].to_str().unwrap().to_string();
    set.split(';').next().unwrap().to_string()
}

async fn echo_upstream() -> u16 {
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = l.local_addr().unwrap().port();
    let app = Router::new().fallback(|req: Request<Body>| async move {
        let h = req.headers();
        let get = |n: &str| h.get(n).and_then(|v| v.to_str().ok()).map(str::to_string);
        axum::Json(json!({
            "path": req.uri().to_string(),
            "host": get("host"),
            "cookie": get("cookie"),
            "authorization": get("authorization"),
            "origin": get("origin"),
        }))
    });
    tokio::spawn(async move { axum::serve(l, app).await.ok() });
    port
}

#[tokio::test]
async fn a_remote_bot_auto_attaches_to_its_same_dir_server_through_an_ssh_forward() {
    let r = rig().await;
    let body = attach(&r, 5173).await;
    assert_eq!((body["status"].as_str(), body["source"].as_str(), body["port"].as_i64()), (Some("running"), Some("attached"), Some(5173)));
    assert_eq!(*r.tunnel.opened.lock().unwrap(), vec![(HOST.to_string(), 5173)]);
    assert_eq!(r.e.app.preview_proxy.tunnel(&r.bot).map(|t| t.remote_port), Some(5173));
}

#[tokio::test]
async fn a_remote_bot_never_spawns_a_dev_server() {
    let r = rig().await;
    let spawn = StartReq { mode: Some("spawn".into()), ..Default::default() };
    let LcError::Conflict(v) = preview::start(&r.e.app, &r.bot, spawn).await.unwrap_err() else { panic!() };
    assert_eq!(v["reason"], "remote_spawn_unsupported");
    let LcError::Conflict(v) = preview::start(&r.e.app, &r.bot, StartReq::default()).await.unwrap_err() else { panic!() };
    assert_eq!(v["reason"], "remote_spawn_unsupported", "auto 沒有同目錄的 server 也不能起新的");
    assert!(r.tunnel.opened.lock().unwrap().is_empty());
    assert!(preview::row(&r.e.app.db, &r.bot).await.unwrap().is_none());
}

#[tokio::test]
async fn an_explicit_attach_on_a_remote_bot_forwards_the_chosen_port() {
    let r = rig().await;
    r.env.serve(4200, 3000, "/Users/me/other");
    let req = StartReq { mode: Some("attach".into()), port: Some(3000), ..Default::default() };
    let body = preview::start(&r.e.app, &r.bot, req).await.unwrap();
    assert_eq!(body["dir"], "/Users/me/other");
    assert_eq!(*r.tunnel.opened.lock().unwrap(), vec![(HOST.to_string(), 3000)]);
}

#[tokio::test]
async fn a_ticket_is_single_use_and_expires() {
    let r = rig().await;
    attach(&r, 5173).await;
    let t = ticket(&r.e.app, &r.bot, ui_origin("http://127.0.0.1:7788"), None).await.unwrap();
    let url = t["url"].as_str().unwrap();
    assert!(url.starts_with("http://127.0.0.1:7800/__agm_preview/enter#"), "{url}");
    let first = send(&r.e.app, enter_req(url)).await;
    assert_eq!(first.status(), StatusCode::NO_CONTENT);
    let cookie = first.headers()[header::SET_COOKIE].to_str().unwrap();
    assert!(cookie.starts_with("agm_preview=") && cookie.contains("HttpOnly") && cookie.contains("SameSite=Lax"), "{cookie}");
    assert!(!cookie.contains("Secure"), "http 不能帶 Secure");
    assert_eq!(send(&r.e.app, enter_req(url)).await.status(), StatusCode::UNAUTHORIZED, "票只能兌一次");

    let late = ticket(&r.e.app, &r.bot, ui_origin("http://127.0.0.1:7788"), None).await.unwrap();
    r.e.app.preview_proxy.expire_tickets_for_test();
    assert_eq!(send(&r.e.app, enter_req(late["url"].as_str().unwrap())).await.status(), StatusCode::UNAUTHORIZED, "過期的票不收");
}

#[tokio::test]
async fn an_https_ui_needs_a_public_base_url_and_then_gets_a_secure_cross_site_cookie() {
    let r = rig().await;
    attach(&r, 5173).await;
    r.e.app.set_allow_lan_for_test(true);
    let https = ui_origin("https://agm.example.ts.net");
    let LcError::Conflict(v) = ticket(&r.e.app, &r.bot, https.clone(), None).await.unwrap_err() else { panic!() };
    assert_eq!(v["reason"], "preview_public_url_required");
    r.e.app.cfg.update(|c| {
        c.preview.public_base_url = Some("https://agm.example.ts.net:9443/".into());
        Ok(())
    }).await.unwrap();
    let local = ticket(&r.e.app, &r.bot, ui_origin("http://127.0.0.1:7788"), None).await.unwrap();
    assert!(local["url"].as_str().unwrap().starts_with("http://127.0.0.1:7800/__agm_preview/enter#"));
    assert_eq!(send(&r.e.app, enter_req(local["url"].as_str().unwrap())).await.status(), StatusCode::NO_CONTENT);
    let t = ticket(&r.e.app, &r.bot, https.clone(), None).await.unwrap();
    let url = t["url"].as_str().unwrap();
    assert!(url.starts_with("https://agm.example.ts.net:9443/__agm_preview/enter#"), "{url}");
    let resp = send(&r.e.app, enter_req(url)).await;
    assert_eq!(resp.status(), StatusCode::NO_CONTENT);
    let cookie = resp.headers()[header::SET_COOKIE].to_str().unwrap();
    assert!(cookie.contains("Secure") && cookie.contains("SameSite=None"), "{cookie}");
}

#[tokio::test]
async fn tickets_need_a_running_remote_preview() {
    let r = rig().await;
    let LcError::Conflict(v) = ticket(&r.e.app, &r.bot, ui_origin("http://127.0.0.1:7788"), None).await.unwrap_err() else { panic!() };
    assert_eq!(v["reason"], "preview_not_running");
}

#[tokio::test]
async fn requests_without_the_cookie_get_401_for_http_and_websocket() {
    let r = rig().await;
    attach(&r, 5173).await;
    let plain_get = Request::get("/").body(Body::empty()).unwrap();
    assert_eq!(send(&r.e.app, plain_get).await.status(), StatusCode::UNAUTHORIZED);
    let ws = Request::get("/?token=x")
        .header(header::CONNECTION, "Upgrade")
        .header(header::UPGRADE, "websocket")
        .header("sec-websocket-version", "13")
        .header("sec-websocket-key", "dGhlIHNhbXBsZSBub25jZQ==")
        .body(Body::empty())
        .unwrap();
    assert_eq!(send(&r.e.app, ws).await.status(), StatusCode::UNAUTHORIZED);
    let forged = Request::get("/").header(header::COOKIE, "agm_preview=forged").body(Body::empty()).unwrap();
    assert_eq!(send(&r.e.app, forged).await.status(), StatusCode::UNAUTHORIZED);
}

#[tokio::test]
async fn the_proxy_strips_its_cookie_and_credentials_and_rewrites_host_for_the_upstream() {
    let r = rig().await;
    *r.tunnel.upstream.lock().unwrap() = echo_upstream().await;
    attach(&r, 5173).await;
    let cookie = cookie_for(&r).await;
    let req = Request::get("/@vite/client?x=1")
        .header(header::COOKIE, format!("theme=dark; {cookie}"))
        .header(header::AUTHORIZATION, "Bearer ui-token")
        .header(header::HOST, "127.0.0.1:7800")
        .header(header::ORIGIN, "http://127.0.0.1:7800")
        .body(Body::empty())
        .unwrap();
    let resp = send(&r.e.app, req).await;
    assert_eq!(resp.status(), StatusCode::OK);
    assert_eq!(resp.headers()[header::CONTENT_SECURITY_POLICY], "frame-ancestors http://127.0.0.1:7788");
    let bytes = axum::body::to_bytes(resp.into_body(), 1 << 20).await.unwrap();
    let seen: Value = serde_json::from_slice(&bytes).unwrap();
    assert_eq!(seen["path"], "/@vite/client?x=1");
    assert_eq!(seen["host"], "127.0.0.1:5173");
    assert_eq!(seen["origin"], "http://127.0.0.1:5173");
    assert_eq!(seen["cookie"], "theme=dark", "代理自己的 cookie 不給上游");
    assert_eq!(seen["authorization"], Value::Null);
}

#[tokio::test]
async fn a_websocket_upgrade_with_the_cookie_is_spliced_through() {
    let r = rig().await;
    let up = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    *r.tunnel.upstream.lock().unwrap() = up.local_addr().unwrap().port();
    tokio::spawn(async move {
        let (mut s, _) = up.accept().await.unwrap();
        let mut buf = vec![0u8; 4096];
        let mut got = Vec::new();
        while !got.windows(4).any(|w| w == b"\r\n\r\n") {
            let n = s.read(&mut buf).await.unwrap();
            got.extend_from_slice(&buf[..n]);
        }
        let head = String::from_utf8_lossy(&got).to_ascii_lowercase();
        assert!(head.contains("host: 127.0.0.1:5173") && !head.contains("agm_preview"), "{head}");
        s.write_all(b"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n").await.unwrap();
        let n = s.read(&mut buf).await.unwrap();
        s.write_all(&buf[..n]).await.unwrap();
    });
    attach(&r, 5173).await;
    let cookie = cookie_for(&r).await;
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    let app = r.e.app.clone();
    tokio::spawn(async move { axum::serve(l, router(app).into_make_service_with_connect_info::<std::net::SocketAddr>()).await.ok() });
    let mut c = tokio::net::TcpStream::connect(addr).await.unwrap();
    let hello = format!(
        "GET /hmr HTTP/1.1\r\nHost: 127.0.0.1:7800\r\nOrigin: http://127.0.0.1:7800\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nCookie: {cookie}\r\n\r\n"
    );
    c.write_all(hello.as_bytes()).await.unwrap();
    let mut buf = vec![0u8; 4096];
    let mut got = Vec::new();
    while !got.windows(4).any(|w| w == b"\r\n\r\n") {
        let n = tokio::time::timeout(Duration::from_secs(5), c.read(&mut buf)).await.unwrap().unwrap();
        assert!(n > 0, "proxy closed before answering");
        got.extend_from_slice(&buf[..n]);
    }
    assert!(String::from_utf8_lossy(&got).starts_with("HTTP/1.1 101"), "{}", String::from_utf8_lossy(&got));
    c.write_all(b"ping").await.unwrap();
    let n = tokio::time::timeout(Duration::from_secs(5), c.read(&mut buf)).await.unwrap().unwrap();
    assert_eq!(&buf[..n], b"ping");
}

#[tokio::test]
async fn a_remote_port_taken_by_another_process_turns_the_preview_off_and_closes_the_forward() {
    let r = rig().await;
    attach(&r, 5173).await;
    let cookie = cookie_for(&r).await;
    r.env.serve(9999, 5173, "/Users/me/unrelated");
    assert_eq!(preview::observe_now(&r.e.app, &r.bot).await.unwrap()["status"], "off");
    assert_eq!(r.tunnel.closed.lock().unwrap().len(), 1);
    assert!(r.e.app.preview_proxy.tunnel(&r.bot).is_none());
    let req = Request::get("/").header(header::COOKIE, cookie).body(Body::empty()).unwrap();
    assert_eq!(send(&r.e.app, req).await.status(), StatusCode::UNAUTHORIZED, "斷開後舊 cookie 失效");
}

#[tokio::test]
async fn an_ssh_reconnect_reopens_the_forward_and_keeps_the_cookie_but_a_failed_reopen_turns_it_off() {
    let r = rig().await;
    *r.tunnel.upstream.lock().unwrap() = echo_upstream().await;
    attach(&r, 5173).await;
    let cookie = cookie_for(&r).await;
    r.tunnel.down.store(true, Ordering::SeqCst);
    assert_eq!(preview::observe_now(&r.e.app, &r.bot).await.unwrap()["status"], "running", "斷線＝問不到，不動");
    assert_eq!(r.tunnel.opened.lock().unwrap().len(), 1);
    r.tunnel.down.store(false, Ordering::SeqCst);
    r.tunnel.generation.store(2, Ordering::SeqCst);
    assert_eq!(preview::observe_now(&r.e.app, &r.bot).await.unwrap()["status"], "running");
    assert_eq!(r.tunnel.opened.lock().unwrap().len(), 2, "換代＝舊轉發跟著舊 master 沒了，重開一條");
    assert_eq!(r.e.app.preview_proxy.tunnel(&r.bot).map(|t| t.generation), Some(2));
    let req = Request::get("/").header(header::COOKIE, cookie.clone()).body(Body::empty()).unwrap();
    assert_eq!(send(&r.e.app, req).await.status(), StatusCode::OK, "重開後舊 cookie 繼續有效");
    r.tunnel.generation.store(3, Ordering::SeqCst);
    r.tunnel.open_fails.store(true, Ordering::SeqCst);
    assert_eq!(preview::observe_now(&r.e.app, &r.bot).await.unwrap()["status"], "off", "重開失敗才轉 off");
    let req = Request::get("/").header(header::COOKIE, cookie).body(Body::empty()).unwrap();
    assert_eq!(send(&r.e.app, req).await.status(), StatusCode::UNAUTHORIZED);
}

#[tokio::test]
async fn stopping_only_disconnects_and_never_kills_the_remote_server() {
    let r = rig().await;
    attach(&r, 5173).await;
    preview::stop(&r.e.app, &r.bot).await.unwrap();
    assert_eq!(*r.tunnel.closed.lock().unwrap(), vec![(HOST.to_string(), 0, 5173)]);
    assert!(r.env.closed.lock().unwrap().is_empty(), "不關任何 pane");
    let ports: HashSet<u16> = r.env.servers.lock().unwrap().iter().map(|p| p.port).collect();
    assert!(ports.contains(&5173), "遠端 server 還活著");
    assert!(preview::stop_for_bot(&r.e.app, &r.bot).await);
}

#[test]
fn origin_host_drops_scheme_and_port() {
    assert_eq!(origin_host("http://127.0.0.1:7788"), "127.0.0.1");
    assert_eq!(origin_host("http://[::1]:7788"), "[::1]");
    assert_eq!(origin_host("http://agm-box"), "agm-box");
}

#[tokio::test]
async fn preview_handoff_is_read_only_and_cookie_lifetime_tracks_the_management_grant() {
    let r = rig().await;
    *r.tunnel.upstream.lock().unwrap() = echo_upstream().await;
    attach(&r, 5173).await;
    let grant = r.e.app.external_auth.legacy_grant().unwrap();
    let ticket = ticket(&r.e.app, &r.bot, ui_origin("http://127.0.0.1:7788"), Some(grant)).await.unwrap();
    let url = ticket["url"].as_str().unwrap();

    let landing = send(&r.e.app, Request::get(ENTER_PATH).body(Body::empty()).unwrap()).await;
    assert_eq!(landing.status(), StatusCode::OK);
    assert!(landing.headers().get(header::SET_COOKIE).is_none());
    let mut foreign = enter_req(url);
    foreign.headers_mut().insert(header::ORIGIN, HeaderValue::from_static("http://127.0.0.1:7801"));
    assert_eq!(send(&r.e.app, foreign).await.status(), StatusCode::FORBIDDEN);

    let entered = send(&r.e.app, enter_req(url)).await;
    assert_eq!(entered.status(), StatusCode::NO_CONTENT);
    let cookie = entered.headers()[header::SET_COOKIE].to_str().unwrap().split(';').next().unwrap();
    let page = || Request::get("/").header(header::COOKIE, cookie);
    assert_eq!(send(&r.e.app, page().body(Body::empty()).unwrap()).await.status(), StatusCode::OK);
    assert_eq!(send(&r.e.app, page().header(header::HOST, "127.0.0.1:7801").body(Body::empty()).unwrap()).await.status(), StatusCode::UNAUTHORIZED);

    let mut policy = r.e.app.external_auth.policy();
    policy.rotate();
    r.e.app.external_auth.replace(policy);
    assert_eq!(send(&r.e.app, page().body(Body::empty()).unwrap()).await.status(), StatusCode::UNAUTHORIZED);
}
