//! 遠端預覽代理（SPEC §6.12）：遠端主機的 dev server 只綁那台的 `127.0.0.1`，瀏覽器只連得到這台 daemon。
//!
//! - 上游：經主機既有的 SSH ControlMaster 加一條本機轉發（[`TunnelOps`]），只綁 loopback；一顆預覽一條。
//! - 入口：單一 listener（`[preview] proxy_port`，預設 7800），跟管理 UI 不同 origin，預覽頁的腳本讀不到 UI token。
//! - 授權：管理端拿一次性短效票（[`ticket`]），iframe 先開 `/__agm_preview/enter?t=<票>` 兌成 HttpOnly cookie；
//!   之後 HTTP 與 WebSocket upgrade 都看 cookie，沒有就 401。cookie 對到的是哪一條轉發就送到哪裡。
//! - 第一期限制：同一個瀏覽器同時只有一個遠端預覽有效（cookie 只有一顆，後兌的票覆蓋前一顆）。

use crate::app_ports_p13::{LcError, LcResult};
use crate::state::App;
use axum::body::Body;
use axum::extract::State;
use axum::http::{header, HeaderMap, HeaderValue, Request, Response, StatusCode};
use axum::Router;
use futures::future::BoxFuture;
use serde_json::{json, Value};
use std::collections::HashMap;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

pub const ENTER_PATH: &str = "/__agm_preview/enter";
pub const COOKIE: &str = "agm_preview";
pub const TICKET_TTL: Duration = Duration::from_secs(60);

/// 一條轉發：本機 `127.0.0.1:<local_port>` → 遠端 `127.0.0.1:<remote_port>`，開在主機連線的第 `generation` 代。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Tunnel {
    pub id: String,
    pub host: String,
    pub local_port: u16,
    pub remote_port: u16,
    pub generation: u64,
}

/// SSH 轉發的三個動作；正式走 [`RealTunnel`]，測試換成指到本機假上游的假貨。
pub trait TunnelOps: Send + Sync {
    /// 開一條到遠端 `127.0.0.1:<remote>` 的轉發，回（本機 port, 主機連線世代）。
    fn open<'a>(&'a self, host: &'a str, remote: u16) -> BoxFuture<'a, anyhow::Result<(u16, u64)>>;
    fn close<'a>(&'a self, host: &'a str, local: u16, remote: u16) -> BoxFuture<'a, ()>;
    /// 主機現在的連線世代；斷線或沒有這台＝`None`。
    fn generation<'a>(&'a self, host: &'a str) -> BoxFuture<'a, Option<u64>>;
}

struct Ticket {
    bot_id: String,
    tunnel_id: String,
    origin: String,
    secure: bool,
    expires: Instant,
}

struct Session {
    tunnel_id: String,
    origin: String,
}

/// 掛在 [`App`] 上的代理狀態：轉發（以 bot 為鍵）、還沒兌的票、已兌成 cookie 的 session。
#[derive(Default)]
pub struct ProxyState {
    tunnels: Mutex<HashMap<String, Tunnel>>,
    tickets: Mutex<HashMap<String, Ticket>>,
    sessions: Mutex<HashMap<String, Session>>,
    #[cfg(test)]
    pub tunnel_override: Mutex<Option<Arc<dyn TunnelOps>>>,
}

impl ProxyState {
    pub fn tunnel(&self, bot_id: &str) -> Option<Tunnel> {
        self.tunnels.lock().unwrap().get(bot_id).cloned()
    }

    fn tunnel_by_id(&self, id: &str) -> Option<Tunnel> {
        self.tunnels.lock().unwrap().values().find(|t| t.id == id).cloned()
    }

    fn forget(&self, bot_id: &str) -> Option<Tunnel> {
        let t = self.tunnels.lock().unwrap().remove(bot_id)?;
        self.tickets.lock().unwrap().retain(|_, k| k.tunnel_id != t.id);
        self.sessions.lock().unwrap().retain(|_, s| s.tunnel_id != t.id);
        Some(t)
    }

    /// 兌票：一次性、過期就不收；成功回 session token 與 cookie 要不要 `Secure`。
    fn redeem(&self, ticket: &str) -> Option<(String, bool)> {
        let k = self.tickets.lock().unwrap().remove(ticket)?;
        if Instant::now() >= k.expires || self.tunnel(&k.bot_id).is_none_or(|t| t.id != k.tunnel_id) {
            return None;
        }
        let token = random_token();
        self.sessions.lock().unwrap().insert(token.clone(), Session { tunnel_id: k.tunnel_id, origin: k.origin });
        Some((token, k.secure))
    }

    #[cfg(test)]
    pub fn expire_tickets_for_test(&self) {
        let past = Instant::now() - Duration::from_secs(1);
        self.tickets.lock().unwrap().values_mut().for_each(|k| k.expires = past);
    }
}

fn random_token() -> String {
    use rand::RngCore;
    let mut b = [0u8; 32];
    rand::thread_rng().fill_bytes(&mut b);
    b.iter().map(|x| format!("{x:02x}")).collect()
}

/// 主機既有的 ControlMaster 上加 `-O forward`。本機 port 先向 OS 借一顆空的再交給 ssh。
pub struct RealTunnel {
    pub app: Arc<App>,
}

impl TunnelOps for RealTunnel {
    fn open<'a>(&'a self, host: &'a str, remote: u16) -> BoxFuture<'a, anyhow::Result<(u16, u64)>> {
        Box::pin(async move {
            let conn = self.app.hosts.get(host).await.ok_or_else(|| anyhow::anyhow!("unknown host `{host}`"))?;
            if !conn.is_connected() {
                anyhow::bail!("host `{host}` is not connected");
            }
            let generation = conn.current_generation();
            let local = std::net::TcpListener::bind("127.0.0.1:0")?.local_addr()?.port();
            conn.forward_loopback(local, remote).await?;
            Ok((local, generation))
        })
    }
    fn close<'a>(&'a self, host: &'a str, local: u16, remote: u16) -> BoxFuture<'a, ()> {
        Box::pin(async move {
            if let Some(conn) = self.app.hosts.get(host).await {
                if let Err(e) = conn.cancel_loopback_forward(local, remote).await {
                    tracing::warn!(host, local, remote, error = %e, "preview proxy: cannot cancel the SSH forward");
                }
            }
        })
    }
    fn generation<'a>(&'a self, host: &'a str) -> BoxFuture<'a, Option<u64>> {
        Box::pin(async move {
            let conn = self.app.hosts.get(host).await?;
            conn.is_connected().then(|| conn.current_generation())
        })
    }
}

/// 測試沒有注入轉發時用的：什麼都不開，主機永遠在第 0 代。
#[cfg(test)]
struct NoopTunnel;

#[cfg(test)]
impl TunnelOps for NoopTunnel {
    fn open<'a>(&'a self, _: &'a str, _: u16) -> BoxFuture<'a, anyhow::Result<(u16, u64)>> {
        Box::pin(async { Ok((0, 0)) })
    }
    fn close<'a>(&'a self, _: &'a str, _: u16, _: u16) -> BoxFuture<'a, ()> {
        Box::pin(async {})
    }
    fn generation<'a>(&'a self, _: &'a str) -> BoxFuture<'a, Option<u64>> {
        Box::pin(async { Some(0) })
    }
}

fn ops(app: &Arc<App>) -> Arc<dyn TunnelOps> {
    #[cfg(test)]
    return app.preview_proxy.tunnel_override.lock().unwrap().clone().unwrap_or_else(|| Arc::new(NoopTunnel));
    #[cfg(not(test))]
    Arc::new(RealTunnel { app: app.clone() })
}

/// 這顆 bot 的預覽接上遠端 `remote_port`：先收掉舊的轉發，再開新的。
pub async fn open(app: &Arc<App>, bot_id: &str, host: &str, remote_port: u16) -> LcResult<Tunnel> {
    close(app, bot_id).await;
    let (local_port, generation) = ops(app)
        .open(host, remote_port)
        .await
        .map_err(|e| LcError::Upstream(format!("cannot forward {host}:127.0.0.1:{remote_port}: {e:#}")))?;
    let t = Tunnel { id: random_token(), host: host.to_string(), local_port, remote_port, generation };
    app.preview_proxy.tunnels.lock().unwrap().insert(bot_id.to_string(), t.clone());
    Ok(t)
}

/// 收掉這顆 bot 的轉發與它的票、cookie。只斷開，不動遠端的行程。
pub async fn close(app: &Arc<App>, bot_id: &str) {
    if let Some(t) = app.preview_proxy.forget(bot_id) {
        ops(app).close(&t.host, t.local_port, t.remote_port).await;
    }
}

/// 確認這顆 bot 的轉發還在：主機斷線＝`None`（問不到，交給預覽的寬限處理）；
/// 還是開轉發那一代＝`Some(true)`；換代（重連後 ControlMaster 換了，舊轉發跟著沒了）或沒有登記（daemon 重啟過）就重開，
/// 沿用同一個 id，已兌的 cookie 繼續有效；重開失敗＝`Some(false)`。
pub async fn ensure(app: &Arc<App>, bot_id: &str, host: &str, remote_port: u16) -> Option<bool> {
    let ops = ops(app);
    let generation = ops.generation(host).await?;
    let cur = app.preview_proxy.tunnel(bot_id);
    if cur.as_ref().is_some_and(|t| t.generation == generation && t.host == host && t.remote_port == remote_port) {
        return Some(true);
    }
    if let Some(t) = &cur {
        ops.close(&t.host, t.local_port, t.remote_port).await;
    }
    match ops.open(host, remote_port).await {
        Ok((local_port, generation)) => {
            let id = cur.map_or_else(random_token, |t| t.id);
            let t = Tunnel { id, host: host.to_string(), local_port, remote_port, generation };
            app.preview_proxy.tunnels.lock().unwrap().insert(bot_id.to_string(), t);
            Some(true)
        }
        Err(e) => {
            tracing::warn!(bot = bot_id, host, remote_port, error = %e, "preview proxy: cannot re-open the SSH forward");
            app.preview_proxy.forget(bot_id);
            Some(false)
        }
    }
}

/// `Origin`（沒有就用 `Host` 拼 `http://`）。
fn ui_origin(headers: &HeaderMap) -> Option<String> {
    let get = |n: header::HeaderName| headers.get(n).and_then(|v| v.to_str().ok()).map(str::trim).filter(|s| !s.is_empty());
    match get(header::ORIGIN) {
        Some(o) if o.starts_with("http://") || o.starts_with("https://") => Some(o.trim_end_matches('/').to_string()),
        Some(_) => None,
        None => get(header::HOST).map(|h| format!("http://{h}")),
    }
}

/// `scheme://host[:port]` 的 host（IPv6 保留方括號）。
fn origin_host(origin: &str) -> &str {
    let rest = origin.split_once("://").map_or(origin, |(_, r)| r);
    if rest.starts_with('[') {
        return rest.find(']').map_or(rest, |i| &rest[..=i]);
    }
    rest.rsplit_once(':').filter(|(_, p)| p.chars().all(|c| c.is_ascii_digit())).map_or(rest, |(h, _)| h)
}

/// `POST /api/bots/{id}/preview/ticket`：預覽是遠端、正在跑、轉發還在才簽。票只能兌一次、60 秒內有效。
pub async fn ticket(app: &Arc<App>, bot_id: &str, headers: &HeaderMap) -> LcResult<Value> {
    let not_running = || LcError::conflict("preview_not_running", json!({"bot_id": bot_id}));
    let row = crate::preview::row(&app.db, bot_id).await.map_err(|e| LcError::Upstream(e.to_string()))?.ok_or_else(not_running)?;
    if row.status != "running" || row.host == crate::config::LOCAL_HOST {
        return Err(not_running());
    }
    let t = app.preview_proxy.tunnel(bot_id).ok_or_else(not_running)?;
    let origin = ui_origin(headers).ok_or_else(|| LcError::Bad("無法從 Origin／Host 判斷管理頁的網址".into()))?;
    let cfg = app.cfg.get().await.preview;
    let base = match cfg.base() {
        Some(b) => b,
        None if origin.starts_with("https://") => {
            return Err(LcError::conflict("preview_public_url_required", json!({"bot_id": bot_id, "proxy_port": cfg.port()})));
        }
        None => format!("http://{}:{}", origin_host(&origin), cfg.port()),
    };
    let secure = base.starts_with("https://");
    let tok = random_token();
    app.preview_proxy.tickets.lock().unwrap().retain(|_, k| Instant::now() < k.expires);
    app.preview_proxy.tickets.lock().unwrap().insert(
        tok.clone(),
        Ticket { bot_id: bot_id.to_string(), tunnel_id: t.id, origin, secure, expires: Instant::now() + TICKET_TTL },
    );
    Ok(json!({"url": format!("{base}{ENTER_PATH}?t={tok}"), "expires_in": TICKET_TTL.as_secs(), "single_preview": true}))
}

pub fn router(app: Arc<App>) -> Router {
    Router::new().fallback(handle).with_state(app.clone())
        .layer(axum::middleware::from_fn_with_state(app, crate::external_access::guard))
}

pub(crate) async fn spawn_loopback_listener(app: &Arc<App>, port: u16) -> bool {
    if port == app.port {
        tracing::error!(port, "preview proxy not started: [preview] proxy_port must differ from the management API port");
        return false;
    }
    let addr = std::net::SocketAddr::from(([127, 0, 0, 1], port));
    let listener = match tokio::net::TcpListener::bind(addr).await {
        Ok(listener) => listener,
        Err(error) => {
            tracing::error!(%addr, %error, "preview proxy not started: bind failed");
            return false;
        }
    };
    tracing::info!(%addr, "preview proxy listening");
    crate::preview::enable_remote_attach();
    let router = router(app.clone());
    let shutdown = app.shutdown.clone();
    tokio::spawn(async move {
        let server = axum::serve(listener, router.into_make_service_with_connect_info::<std::net::SocketAddr>());
        tokio::select! {
            _ = shutdown.cancelled() => {}
            result = server => {
                if let Err(error) = result {
                    tracing::error!(%error, "preview proxy stopped");
                }
            }
        }
    });
    true
}

fn plain(status: StatusCode, msg: &str) -> Response<Body> {
    let mut r = Response::new(Body::from(msg.to_string()));
    *r.status_mut() = status;
    r.headers_mut().insert(header::CONTENT_TYPE, HeaderValue::from_static("text/plain; charset=utf-8"));
    r.headers_mut().insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    r
}

fn cookie_token(headers: &HeaderMap) -> Option<String> {
    headers
        .get_all(header::COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(';'))
        .filter_map(|kv| kv.trim().split_once('='))
        .find(|(k, _)| *k == COOKIE)
        .map(|(_, v)| v.to_string())
}

fn set_cookie(token: &str, secure: bool) -> String {
    let flags = if secure { "Secure; SameSite=None" } else { "SameSite=Lax" };
    format!("{COOKIE}={token}; Path=/; HttpOnly; {flags}")
}

fn enter(app: &Arc<App>, query: Option<&str>) -> Response<Body> {
    let t = query.unwrap_or("").split('&').filter_map(|kv| kv.split_once('=')).find(|(k, _)| *k == "t").map(|(_, v)| v);
    let Some((token, secure)) = t.and_then(|t| app.preview_proxy.redeem(t)) else {
        return plain(StatusCode::UNAUTHORIZED, "預覽票無效或已過期，回 AG Man 重新開預覽。");
    };
    let mut r = plain(StatusCode::FOUND, "");
    r.headers_mut().insert(header::LOCATION, HeaderValue::from_static("/"));
    if let Ok(v) = HeaderValue::from_str(&set_cookie(&token, secure)) {
        r.headers_mut().insert(header::SET_COOKIE, v);
    }
    r
}

/// 轉給上游前：拿掉代理自己的 cookie 與任何憑證，`Host`／`Origin` 改成上游自己的 loopback（Vite 的 `allowedHosts` 才過）。
pub fn sanitize_request_headers(headers: &mut HeaderMap, remote_port: u16) {
    let upstream = format!("127.0.0.1:{remote_port}");
    let kept: Vec<String> = headers
        .get_all(header::COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(';'))
        .map(str::trim)
        .filter(|kv| !kv.is_empty() && kv.split_once('=').is_none_or(|(k, _)| k != COOKIE))
        .map(str::to_string)
        .collect();
    headers.remove(header::COOKIE);
    if !kept.is_empty() {
        if let Ok(v) = HeaderValue::from_str(&kept.join("; ")) {
            headers.insert(header::COOKIE, v);
        }
    }
    headers.remove(header::AUTHORIZATION);
    headers.remove(header::PROXY_AUTHORIZATION);
    if let Ok(v) = HeaderValue::from_str(&upstream) {
        headers.insert(header::HOST, v);
    }
    if headers.contains_key(header::ORIGIN) {
        if let Ok(v) = HeaderValue::from_str(&format!("http://{upstream}")) {
            headers.insert(header::ORIGIN, v);
        }
    }
}

async fn handle(State(app): State<Arc<App>>, req: Request<Body>) -> Response<Body> {
    if req.uri().path() == ENTER_PATH {
        return enter(&app, req.uri().query());
    }
    let Some(token) = cookie_token(req.headers()) else {
        return plain(StatusCode::UNAUTHORIZED, "沒有預覽授權：從 AG Man 的預覽面板開啟。");
    };
    let session = app.preview_proxy.sessions.lock().unwrap().get(&token).map(|s| (s.tunnel_id.clone(), s.origin.clone()));
    let Some((tunnel_id, origin)) = session else {
        return plain(StatusCode::UNAUTHORIZED, "預覽授權已失效：從 AG Man 的預覽面板重新開啟。");
    };
    let Some(t) = app.preview_proxy.tunnel_by_id(&tunnel_id) else {
        return plain(StatusCode::GONE, "這個預覽已經關了。");
    };
    match forward(req, &t).await {
        Ok(mut resp) => {
            let h = resp.headers_mut();
            h.remove(header::X_FRAME_OPTIONS);
            if let Ok(v) = HeaderValue::from_str(&format!("frame-ancestors {origin}")) {
                h.insert(header::CONTENT_SECURITY_POLICY, v);
            }
            resp
        }
        Err(e) => {
            tracing::warn!(host = %t.host, remote = t.remote_port, error = %e, "preview proxy: upstream request failed");
            plain(StatusCode::BAD_GATEWAY, "連不到遠端的 dev server。")
        }
    }
}

fn wants_upgrade(headers: &HeaderMap) -> bool {
    headers.contains_key(header::UPGRADE)
        && headers
            .get(header::CONNECTION)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|v| v.split(',').any(|t| t.trim().eq_ignore_ascii_case("upgrade")))
}

async fn forward(mut req: Request<Body>, t: &Tunnel) -> anyhow::Result<Response<Body>> {
    let lease = req.extensions().get::<crate::external_access::ExternalLease>().cloned();
    let client_upgrade = wants_upgrade(req.headers()).then(|| hyper::upgrade::on(&mut req));
    let (mut parts, body) = req.into_parts();
    sanitize_request_headers(&mut parts.headers, t.remote_port);
    parts.uri = parts.uri.path_and_query().map_or("/", |p| p.as_str()).parse()?;
    let stream = tokio::time::timeout(Duration::from_secs(10), tokio::net::TcpStream::connect(("127.0.0.1", t.local_port))).await??;
    let (mut sender, conn) = hyper::client::conn::http1::handshake(hyper_util::rt::TokioIo::new(stream)).await?;
    tokio::spawn(async move {
        if let Err(e) = conn.with_upgrades().await {
            tracing::debug!(error = %e, "preview proxy: upstream connection ended");
        }
    });
    let mut resp = sender.send_request(Request::from_parts(parts, body)).await?;
    if resp.status() == StatusCode::SWITCHING_PROTOCOLS {
        if let Some(client) = client_upgrade {
            let upstream = hyper::upgrade::on(&mut resp);
            tokio::spawn(async move {
                crate::external_access::until_disconnected(lease, async move {
                    let (Ok(c), Ok(u)) = futures::future::join(client, upstream).await else { return };
                    let (mut c, mut u) = (hyper_util::rt::TokioIo::new(c), hyper_util::rt::TokioIo::new(u));
                    let _ = tokio::io::copy_bidirectional(&mut c, &mut u).await;
                }).await;
            });
        }
    }
    let (parts, body) = resp.into_parts();
    Ok(Response::from_parts(parts, Body::new(body)))
}

#[cfg(test)]
#[path = "preview_proxy_tests.rs"]
mod tests;
