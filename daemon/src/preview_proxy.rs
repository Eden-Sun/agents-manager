//! 遠端預覽代理（SPEC §6.12）：遠端主機的 dev server 只綁那台的 `127.0.0.1`，瀏覽器只連得到這台 daemon。
//!
//! - 上游：經主機既有的 SSH ControlMaster 加一條本機轉發（[`TunnelOps`]），只綁 loopback；一顆預覽一條。
//! - 入口：單一 listener（`[preview] proxy_port`，預設 7800），跟管理 UI 不同 origin，預覽頁的腳本讀不到 UI token。
//! - 授權：管理端拿一次性短效票，iframe 在預覽 origin 以 POST 兌成 HttpOnly cookie；
//!   之後 HTTP 與 WebSocket upgrade 都看 cookie，沒有就 401。cookie 對到的是哪一條轉發就送到哪裡。
//! - 第一期限制：同一個瀏覽器同時只有一個遠端預覽有效（cookie 只有一顆，後兌的票覆蓋前一顆）。

use crate::app_ports_p13::{LcError, LcResult};
use crate::state::App;
use axum::body::Body;
use axum::extract::State;
use crate::external_auth::Grant;
use axum::http::{header, HeaderMap, HeaderValue, Method, Request, Response, StatusCode};
use axum::Router;
use futures::future::BoxFuture;
use serde_json::{json, Value};
use std::collections::HashMap;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};
use tokio_util::sync::CancellationToken;

pub const ENTER_PATH: &str = "/__agm_preview/enter";
pub const COOKIE: &str = "agm_preview";
pub const TICKET_TTL: Duration = Duration::from_secs(60);
const SESSION_TTL: Duration = Duration::from_secs(30 * 60);
const SESSION_SECS: u64 = SESSION_TTL.as_secs();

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
    preview_origin: String,
    secure: bool,
    expires: Instant,
    grant: Option<Grant>,
}

#[derive(Clone)]
struct Session {
    tunnel_id: String,
    origin: String,
    preview_origin: String,
    expires: Instant,
    grant: Option<Grant>,
    revoked: CancellationToken,
}

impl Session {
    fn active(&self, origin: &str, protected: bool) -> bool {
        self.preview_origin == origin
            && self.expires > Instant::now()
            && !self.revoked.is_cancelled()
            && self.grant.as_ref().is_none_or(Grant::active)
            && (!protected || self.grant.as_ref().is_some_and(|grant| grant.session.is_some()))
    }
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
        self.retire_sessions(&t.id);
        Some(t)
    }

    fn retire_sessions(&self, id: &str) {
        self.sessions.lock().unwrap().retain(|_, session| {
            if session.tunnel_id != id {
                return true;
            }
            session.revoked.cancel();
            false
        });
    }

    fn redeem(&self, ticket: &str, origin: &str, protected: bool) -> Option<(String, bool)> {
        let k = {
            let mut tickets = self.tickets.lock().unwrap();
            let record = tickets.get(ticket)?;
            if record.preview_origin != origin || record.expires <= Instant::now() {
                return None;
            }
            tickets.remove(ticket)?
        };
        if self.tunnel(&k.bot_id).is_none_or(|t| t.id != k.tunnel_id) {
            return None;
        }
        let token = random_token();
        let session = Session {
            tunnel_id: k.tunnel_id,
            origin: k.origin,
            preview_origin: k.preview_origin,
            expires: Instant::now() + SESSION_TTL,
            grant: k.grant,
            revoked: CancellationToken::new(),
        };
        if !session.active(origin, protected) {
            return None;
        }
        let mut sessions = self.sessions.lock().unwrap();
        sessions.retain(|_, session| session.active(&session.preview_origin, false));
        if sessions.len() >= 1024 { return None; }
        sessions.insert(token.clone(), session);
        Some((token, k.secure))
    }

    fn local_tunnel(&self, bot_id: &str, port: u16) -> Tunnel {
        let mut tunnels = self.tunnels.lock().unwrap();
        let tunnel = tunnels.entry(bot_id.to_string()).or_insert_with(|| Tunnel {
            id: random_token(), host: crate::config::LOCAL_HOST.into(), remote_port: port, local_port: port, generation: 0,
        });
        if tunnel.remote_port != port {
            let old_id = std::mem::replace(&mut tunnel.id, random_token());
            tunnel.remote_port = port;
            tunnel.local_port = port;
            self.retire_sessions(&old_id);
        }
        tunnel.clone()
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
    if let Some(t) = app.preview_proxy.forget(bot_id).filter(|t| t.host != crate::config::LOCAL_HOST) {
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

/// `scheme://host[:port]` 的 host（IPv6 保留方括號）。
fn origin_host(origin: &str) -> &str {
    let rest = origin.split_once("://").map_or(origin, |(_, r)| r);
    if rest.starts_with('[') {
        return rest.find(']').map_or(rest, |i| &rest[..=i]);
    }
    rest.rsplit_once(':').filter(|(_, p)| p.chars().all(|c| c.is_ascii_digit())).map_or(rest, |(h, _)| h)
}

pub(crate) async fn ticket(app: &Arc<App>, bot_id: &str, origin: String, grant: Option<Grant>) -> LcResult<Value> {
    let _guard = crate::preview::gate().lock().await;
    let not_running = || LcError::conflict("preview_not_running", json!({"bot_id": bot_id}));
    let row = crate::preview::row(&app.db, bot_id).await.map_err(|e| LcError::Upstream(e.to_string()))?.ok_or_else(not_running)?;
    if row.status != "running" {
        return Err(not_running());
    }
    let tunnel = if row.host == crate::config::LOCAL_HOST && grant.as_ref().is_some_and(|grant| grant.session.is_some()) {
        let port = row.port.and_then(|port| u16::try_from(port).ok()).ok_or_else(not_running)?;
        app.preview_proxy.local_tunnel(bot_id, port)
    } else {
        app.preview_proxy.tunnel(bot_id).ok_or_else(not_running)?
    };
    let cfg = app.cfg.get().await.preview;
    let fallback = || format!("http://{}:{}", origin_host(&origin), cfg.port());
    let base = if crate::api::is_loopback_host(origin_host(&origin)) {
        fallback()
    } else {
        match cfg.base() {
            Some(base) => base,
            None if origin.starts_with("https://") => {
                return Err(LcError::conflict("preview_public_url_required", json!({"bot_id": bot_id, "proxy_port": cfg.port()})));
            }
            None => fallback(),
        }
    };
    let url = reqwest::Url::parse(&base).map_err(|_| LcError::Bad("invalid preview public URL".into()))?;
    let preview_origin = url.origin().ascii_serialization();
    if preview_origin == origin || !matches!(url.scheme(), "http" | "https") || !url.username().is_empty() || url.password().is_some() {
        return Err(LcError::Bad("preview requires a separate origin".into()));
    }
    let secure = url.scheme() == "https";
    let tok = random_token();
    let mut tickets = app.preview_proxy.tickets.lock().unwrap();
    tickets.retain(|_, ticket| ticket.expires > Instant::now() && ticket.grant.as_ref().is_none_or(Grant::active));
    if tickets.len() >= 1024 {
        return Err(LcError::conflict("preview_tickets_busy", json!({})));
    }
    tickets.insert(
        tok.clone(),
        Ticket { bot_id: bot_id.to_string(), tunnel_id: tunnel.id, origin, preview_origin, secure, expires: Instant::now() + TICKET_TTL, grant },
    );
    Ok(json!({"url": format!("{base}{ENTER_PATH}#{tok}"), "expires_in": TICKET_TTL.as_secs(), "single_preview": true}))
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
    format!("{COOKIE}={token}; Path=/; HttpOnly; Max-Age={SESSION_SECS}; {flags}")
}

fn handoff() -> Response<Body> {
    let mut r = plain(StatusCode::OK, include_str!("preview_handoff.html"));
    r.headers_mut().insert(header::CONTENT_TYPE, HeaderValue::from_static("text/html; charset=utf-8"));
    r.headers_mut().insert(header::REFERRER_POLICY, HeaderValue::from_static("no-referrer"));
    r.headers_mut().insert(header::CONTENT_SECURITY_POLICY, HeaderValue::from_static("default-src 'none'; connect-src 'self'; base-uri 'none'; script-src 'sha256-Mv9enNciyXLEeor/wjoY+LESYUHXitNHkKLOrG3dqA0='"));
    r
}

async fn enter(app: &Arc<App>, origin: &str, protected: bool, body: Body) -> Response<Body> {
    let Some((token, secure)) = axum::body::to_bytes(body, 64).await.ok()
        .and_then(|bytes| std::str::from_utf8(&bytes).ok().and_then(|ticket| app.preview_proxy.redeem(ticket, origin, protected)))
    else {
        return plain(StatusCode::UNAUTHORIZED, "預覽票無效或已過期，回 AG Man 重新開預覽。");
    };
    let mut r = plain(StatusCode::NO_CONTENT, "");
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
    let internal = headers.keys().filter(|name| name.as_str().starts_with("x-am-")).cloned().collect::<Vec<_>>();
    for name in internal {
        headers.remove(name);
    }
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
    let peer = crate::external_auth::peer(&req);
    let protected = app.external_auth.required() && !crate::external_access::is_local(peer, req.headers());
    if req.uri().path() == ENTER_PATH {
        return match *req.method() {
            Method::GET => handoff(),
            Method::POST => match crate::external_auth::exact_origin(peer, req.headers()) {
                Some(origin) => enter(&app, &origin, protected, req.into_body()).await,
                None => crate::external_auth::bad_origin(),
            },
            _ => plain(StatusCode::METHOD_NOT_ALLOWED, ""),
        };
    }
    let Some(token) = cookie_token(req.headers()) else {
        return plain(StatusCode::UNAUTHORIZED, "沒有預覽授權：從 AG Man 的預覽面板開啟。");
    };
    let origin = crate::external_auth::effective_origin(peer, req.headers());
    let session = app.preview_proxy.sessions.lock().unwrap().get(&token)
        .filter(|session| origin.as_ref().is_some_and(|origin| session.active(origin, protected))).cloned();
    let Some(session) = session else {
        return plain(StatusCode::UNAUTHORIZED, "預覽授權已失效：從 AG Man 的預覽面板重新開啟。");
    };
    if (wants_upgrade(req.headers()) || !matches!(*req.method(), Method::GET | Method::HEAD))
        && crate::external_auth::exact_origin(peer, req.headers()).is_none()
    {
        return crate::external_auth::bad_origin();
    }
    let Some(t) = app.preview_proxy.tunnel_by_id(&session.tunnel_id) else {
        return plain(StatusCode::GONE, "這個預覽已經關了。");
    };
    let response = if let Some(grant) = &session.grant {
        tokio::select! {
            biased;
            _ = grant.ended() => return crate::external_auth::login_required(),
            response = forward(req, &t, session.clone()) => response,
        }
    } else {
        forward(req, &t, session.clone()).await
    };
    match response {
        Ok(mut resp) => {
            let h = resp.headers_mut();
            h.remove(header::X_FRAME_OPTIONS);
            h.remove("clear-site-data");
            let cookies = h.get_all(header::SET_COOKIE).iter().filter(|value| {
                value.to_str().ok().and_then(|cookie| cookie.split_once('=')).is_some_and(|(name, _)| !name.trim().eq_ignore_ascii_case(COOKIE))
            }).cloned().collect::<Vec<_>>();
            h.remove(header::SET_COOKIE);
            for cookie in cookies {
                h.append(header::SET_COOKIE, cookie);
            }
            if let Ok(v) = HeaderValue::from_str(&format!("frame-ancestors {}", session.origin)) {
                h.append(header::CONTENT_SECURITY_POLICY, v);
            }
            if resp.status() == StatusCode::SWITCHING_PROTOCOLS { return resp; }
            let (parts, body) = resp.into_parts();
            let stream = futures::StreamExt::take_until(body.into_data_stream(), async move { session_ended(&session).await });
            Response::from_parts(parts, Body::from_stream(stream))
        }
        Err(e) => {
            tracing::warn!(host = %t.host, remote = t.remote_port, error = %e, "preview proxy: upstream request failed");
            plain(StatusCode::BAD_GATEWAY, "連不到遠端的 dev server。")
        }
    }
}

async fn session_ended(session: &Session) {
    let expiry = tokio::time::sleep_until(tokio::time::Instant::from_std(session.expires));
    if let Some(grant) = &session.grant {
        tokio::select! {
            _ = grant.ended() => {}
            _ = session.revoked.cancelled() => {}
            _ = expiry => {}
        }
    } else {
        tokio::select! {
            _ = session.revoked.cancelled() => {}
            _ = expiry => {}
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

async fn forward(mut req: Request<Body>, t: &Tunnel, session: Session) -> anyhow::Result<Response<Body>> {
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
                    tokio::select! {
                        _ = session_ended(&session) => {}
                        _ = tokio::io::copy_bidirectional(&mut c, &mut u) => {}
                    }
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
