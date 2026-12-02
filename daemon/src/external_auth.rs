use crate::state::App;
use anyhow::{Context, Result};
use argon2::password_hash::{PasswordHash, PasswordHasher, PasswordVerifier, SaltString};
use argon2::Argon2;
use axum::body::Body;
use axum::extract::{ConnectInfo, Request};
use axum::http::{header, HeaderMap, Method, StatusCode};
use axum::response::{IntoResponse, Response};
use base64::{engine::general_purpose::URL_SAFE_NO_PAD, Engine};
use futures::StreamExt;
use rand::{rngs::OsRng, RngCore};
use serde::Serialize;
use serde_json::json;
use sha2::{Digest, Sha256};
use std::collections::{HashMap, VecDeque};
use std::net::{IpAddr, SocketAddr};
use std::sync::{Arc, Mutex, Weak};
use std::time::{Duration, Instant};
use tokio::sync::Semaphore;
use tokio_util::sync::CancellationToken;

const SESSION_SECONDS: i64 = 90 * 24 * 60 * 60;
const TICKET_LIFETIME: Duration = Duration::from_secs(30);
const LOGIN_WINDOW: Duration = Duration::from_secs(60);
const PROTOCOL: &str = "agm.v1";
const TICKET_PREFIX: &str = "agm.ticket.";

#[derive(Clone, Default)]
pub(crate) struct Policy {
    pub(crate) required: bool,
    hash: Option<crate::config::ExternalPasswordHash>,
    generation: String,
}

impl Policy {
    fn from_config(config: &crate::config::ServerConfig) -> Self {
        Self {
            required: config.external_auth_required.unwrap_or(false),
            hash: config.external_password_hash.clone(),
            generation: config.external_auth_generation.clone().unwrap_or_default(),
        }
    }

    pub(crate) fn password_set(&self) -> bool {
        self.hash.is_some()
    }

    pub(crate) fn rotate(&mut self) {
        self.generation = secret();
    }

    pub(crate) fn write(&self, config: &mut crate::config::ServerConfig) {
        config.external_auth_required = Some(self.required);
        config.external_password_hash = self.hash.clone();
        config.external_auth_generation = Some(self.generation.clone());
    }
}

#[derive(Clone)]
pub(crate) struct Session(Arc<SessionInner>);

struct SessionInner {
    id: String,
    expires: i64,
    cancel: CancellationToken,
}

impl Session {
    pub(crate) fn active(&self) -> bool {
        self.0.expires > now() && !self.0.cancel.is_cancelled()
    }

    pub(crate) async fn ended(&self) {
        tokio::select! {
            _ = self.0.cancel.cancelled() => {}
            _ = tokio::time::sleep(Duration::from_secs(self.0.expires.saturating_sub(now()).max(0) as u64)) => {}
        }
    }
}

#[derive(Clone)]
pub(crate) struct Grant {
    pub(crate) session: Option<Session>,
    epoch: CancellationToken,
}

impl Grant {
    pub(crate) fn active(&self) -> bool {
        !self.epoch.is_cancelled() && self.session.as_ref().is_none_or(Session::active)
    }

    pub(crate) async fn ended(&self) {
        if let Some(session) = &self.session {
            session.ended().await;
        } else {
            self.epoch.cancelled().await;
        }
    }

    pub(crate) async fn run(self, work: impl std::future::Future<Output = ()>) {
        tokio::select! {
            biased;
            _ = self.ended() => {}
            _ = work => {}
        }
    }

    pub(crate) fn stream(self, response: Response) -> Response {
        let (mut parts, body) = response.into_parts();
        parts.headers.insert(
            header::CACHE_CONTROL,
            header::HeaderValue::from_static("no-store"),
        );
        let stream = body
            .into_data_stream()
            .take_until(async move { self.ended().await });
        Response::from_parts(parts, Body::from_stream(stream))
    }
}

struct Ticket {
    scope: String,
    origin: String,
    session: Session,
    deadline: Instant,
}

#[derive(Default)]
struct Live {
    policy: Policy,
    epoch: CancellationToken,
    sessions: HashMap<String, Weak<SessionInner>>,
    tickets: HashMap<[u8; 32], Ticket>,
}

struct Limits {
    recent: VecDeque<(IpAddr, Instant)>,
}

impl Limits {
    fn take(&mut self, ip: IpAddr, time: Instant) -> bool {
        while self
            .recent
            .front()
            .is_some_and(|(_, start)| time.duration_since(*start) >= LOGIN_WINDOW)
        {
            self.recent.pop_front();
        }
        if self.recent.len() >= 30
            || self.recent.iter().filter(|(peer, _)| *peer == ip).count() >= 5
        {
            return false;
        }
        self.recent.push_back((ip, time));
        true
    }
}

pub(crate) struct ExternalAuth {
    live: Mutex<Live>,
    pub(crate) changes: tokio::sync::Mutex<()>,
    limits: Mutex<Limits>,
    hashes: Arc<Semaphore>,
}

impl Default for ExternalAuth {
    fn default() -> Self {
        Self {
            live: Mutex::new(Live::default()),
            changes: tokio::sync::Mutex::new(()),
            limits: Mutex::new(Limits {
                recent: VecDeque::new(),
            }),
            hashes: Arc::new(Semaphore::new(2)),
        }
    }
}

impl ExternalAuth {
    pub(crate) fn policy(&self) -> Policy {
        self.live.lock().unwrap().policy.clone()
    }

    pub(crate) fn required(&self) -> bool {
        self.live.lock().unwrap().policy.required
    }

    pub(crate) fn replace(&self, policy: Policy) {
        let mut live = self.live.lock().unwrap();
        live.epoch.cancel();
        *live = Live {
            policy,
            ..Live::default()
        };
    }

    pub(crate) fn legacy_grant(&self) -> Option<Grant> {
        let live = self.live.lock().unwrap();
        (!live.policy.required).then(|| Grant {
            session: None,
            epoch: live.epoch.clone(),
        })
    }

    fn session(&self, id: String, expires: i64) -> Session {
        let mut live = self.live.lock().unwrap();
        live.sessions.retain(|_, value| value.strong_count() > 0);
        if let Some(session) = live.sessions.get(&id).and_then(Weak::upgrade) {
            return Session(session);
        }
        let session = Arc::new(SessionInner {
            id: id.clone(),
            expires,
            cancel: live.epoch.child_token(),
        });
        live.sessions.insert(id, Arc::downgrade(&session));
        Session(session)
    }

    fn grant(&self, session: Session) -> Grant {
        Grant {
            session: Some(session),
            epoch: self.live.lock().unwrap().epoch.clone(),
        }
    }
}

fn secret() -> String {
    let mut bytes = [0_u8; 32];
    OsRng.fill_bytes(&mut bytes);
    URL_SAFE_NO_PAD.encode(bytes)
}

fn digest(value: &str) -> [u8; 32] {
    Sha256::digest(value.as_bytes()).into()
}

fn now() -> i64 {
    chrono::Utc::now().timestamp()
}

pub(crate) async fn initialize(app: &App, already_external: bool) -> Result<()> {
    let existing = app.cfg.get().await.server;
    if existing.external_auth_required.is_some() && existing.external_auth_generation.is_some() {
        app.external_auth.replace(Policy::from_config(&existing));
        return Ok(());
    }
    let policy = app
        .cfg
        .update(|config| {
            config
                .server
                .external_auth_required
                .get_or_insert(!already_external);
            config
                .server
                .external_auth_generation
                .get_or_insert_with(secret);
            Ok(Policy::from_config(&config.server))
        })
        .await?;
    app.external_auth.replace(policy);
    Ok(())
}

pub(crate) fn peer(request: &Request) -> Option<SocketAddr> {
    request
        .extensions()
        .get::<ConnectInfo<SocketAddr>>()
        .map(|value| value.0)
}

pub(crate) fn is_external(app: &App, peer: Option<SocketAddr>, headers: &HeaderMap) -> bool {
    app.allow_lan() && !crate::external_access::is_local(peer, headers)
}

fn one_header<'a>(headers: &'a HeaderMap, name: &str) -> Option<&'a str> {
    let mut values = headers.get_all(name).iter();
    let value = values.next()?.to_str().ok()?;
    values.next().is_none().then_some(value)
}

pub(crate) fn effective_origin(peer: Option<SocketAddr>, headers: &HeaderMap) -> Option<String> {
    let authority: axum::http::uri::Authority = one_header(headers, "host")?.parse().ok()?;
    let name = authority.host().to_ascii_lowercase();
    let proxy = peer.is_some_and(|peer| peer.ip().to_canonical().is_loopback())
        && (name.ends_with(".ts.net")
            || crate::api::extra_allowed_hosts()
                .iter()
                .any(|allowed| allowed == &name));
    let scheme = if proxy && one_header(headers, "x-forwarded-proto") == Some("https") {
        "https"
    } else {
        "http"
    };
    canonical_origin(scheme, &authority)
}

fn canonical_origin(scheme: &str, authority: &axum::http::uri::Authority) -> Option<String> {
    if !matches!(scheme, "http" | "https") {
        return None;
    }
    let url = reqwest::Url::parse(&format!("{scheme}://{authority}")).ok()?;
    if !url.username().is_empty() || url.password().is_some() {
        return None;
    }
    Some(url.origin().ascii_serialization())
}

fn supplied_origin(headers: &HeaderMap) -> Option<String> {
    let (scheme, authority) = one_header(headers, "origin")?.split_once("://")?;
    canonical_origin(scheme, &authority.parse().ok()?)
}

pub(crate) fn exact_origin(peer: Option<SocketAddr>, headers: &HeaderMap) -> Option<String> {
    let origin = effective_origin(peer, headers)?;
    (supplied_origin(headers).as_ref() == Some(&origin)).then_some(origin)
}

pub(crate) fn login_required() -> Response {
    (
        StatusCode::UNAUTHORIZED,
        [(header::CACHE_CONTROL, "no-store")],
        axum::Json(json!({"error":"login_required"})),
    )
        .into_response()
}

pub(crate) fn bad_origin() -> Response {
    (
        StatusCode::FORBIDDEN,
        axum::Json(json!({"error":"bad_origin"})),
    )
        .into_response()
}

fn unavailable(error: impl std::fmt::Display) -> Response {
    tracing::warn!(%error, "external device authentication is unavailable");
    StatusCode::SERVICE_UNAVAILABLE.into_response()
}

pub(crate) async fn authorize(
    app: &App,
    peer: Option<SocketAddr>,
    headers: &HeaderMap,
    method: &Method,
) -> Result<Grant, Response> {
    let Some(raw) =
        one_header(headers, "authorization").and_then(|value| value.strip_prefix("Bearer "))
    else {
        return Err(login_required());
    };
    if raw.len() != 43 {
        return Err(login_required());
    }
    let origin = effective_origin(peer, headers).ok_or_else(bad_origin)?;
    if (!matches!(*method, Method::GET | Method::HEAD) || headers.contains_key(header::ORIGIN))
        && supplied_origin(headers).as_ref() != Some(&origin)
    {
        return Err(bad_origin());
    }
    let _guard = app.external_auth.changes.lock().await;
    let policy = app.external_auth.policy();
    if !policy.required || !is_external(app, peer, headers) {
        return Err(login_required());
    }
    let row: Option<(String, i64)> = sqlx::query_as(
        "SELECT id, expires_at FROM external_device_sessions WHERE digest = ? AND generation = ? AND origin = ? AND expires_at > ?",
    ).bind(&digest(raw)[..]).bind(&policy.generation).bind(origin).bind(now()).fetch_optional(&app.db).await.map_err(unavailable)?;
    let (id, expires) = row.ok_or_else(login_required)?;
    Ok(app
        .external_auth
        .grant(app.external_auth.session(id, expires)))
}

fn failed_login() -> Response {
    (
        StatusCode::UNAUTHORIZED,
        [(header::CACHE_CONTROL, "no-store")],
        axum::Json(json!({"error":"invalid_login"})),
    )
        .into_response()
}

fn rate_limited() -> Response {
    (
        StatusCode::TOO_MANY_REQUESTS,
        [
            (header::CACHE_CONTROL, "no-store"),
            (header::RETRY_AFTER, "60"),
        ],
        axum::Json(json!({"error":"login_rate_limited"})),
    )
        .into_response()
}

pub(crate) async fn login(
    axum::extract::State(app): axum::extract::State<Arc<App>>,
    ConnectInfo(peer): ConnectInfo<SocketAddr>,
    headers: HeaderMap,
    input: Result<axum::Json<Login>, axum::extract::rejection::JsonRejection>,
) -> Response {
    if crate::api::has_machine_headers(&headers) {
        return crate::api::bot_user_only().into_response();
    }
    let Some(origin) = exact_origin(Some(peer), &headers) else {
        return bad_origin();
    };
    if !is_external(&app, Some(peer), &headers) || !app.external_auth.required() {
        return failed_login();
    }
    if !app
        .external_auth
        .limits
        .lock()
        .unwrap()
        .take(peer.ip().to_canonical(), Instant::now())
    {
        return rate_limited();
    }
    let policy = app.external_auth.policy();
    let Some(hash) = policy.hash else {
        return failed_login();
    };
    let Ok(axum::Json(input)) = input else {
        return failed_login();
    };
    if input.password.len() > 1024 {
        return failed_login();
    }
    let Ok(worker) = app.external_auth.hashes.clone().try_acquire_owned() else {
        return rate_limited();
    };
    let valid = tokio::task::spawn_blocking(move || {
        let _worker = worker;
        PasswordHash::new(&hash.0).is_ok_and(|stored| {
            Argon2::default()
                .verify_password(input.password.as_bytes(), &stored)
                .is_ok()
        })
    })
    .await
    .unwrap_or(false);
    let _guard = app.external_auth.changes.lock().await;
    let active = app.external_auth.policy();
    if !valid || !active.required || !app.allow_lan() || active.generation != policy.generation {
        return failed_login();
    }
    let token = secret();
    let result = issue(&app, &token, &origin, &active.generation).await;
    match result {
        Ok(()) => (
            [(header::CACHE_CONTROL, "no-store")],
            axum::Json(json!({"access_token":token})),
        )
            .into_response(),
        Err(error) => unavailable(error),
    }
}

#[derive(serde::Deserialize)]
pub(crate) struct Login {
    password: String,
}

async fn issue(app: &App, raw: &str, origin: &str, generation: &str) -> Result<(), sqlx::Error> {
    sqlx::query("DELETE FROM external_device_sessions WHERE expires_at <= ? OR generation != ?")
        .bind(now())
        .bind(generation)
        .execute(&app.db)
        .await?;
    sqlx::query("INSERT INTO external_device_sessions(id, digest, generation, origin, expires_at) VALUES (?, ?, ?, ?, ?)")
        .bind(crate::db::ulid()).bind(&digest(raw)[..]).bind(generation).bind(origin).bind(now() + SESSION_SECONDS)
        .execute(&app.db).await?;
    Ok(())
}

pub(crate) async fn password_hash(
    app: &App,
    password: String,
) -> Result<crate::config::ExternalPasswordHash> {
    anyhow::ensure!(
        !password.is_empty() && password.len() <= 1024,
        "invalid password length"
    );
    let permit = app
        .external_auth
        .hashes
        .clone()
        .try_acquire_owned()
        .context("password verifier is busy")?;
    let hash = tokio::task::spawn_blocking(move || {
        let _permit = permit;
        let salt = SaltString::generate(&mut OsRng);
        Argon2::default()
            .hash_password(password.as_bytes(), &salt)
            .map(|hash| hash.to_string())
            .map_err(|_| anyhow::anyhow!("could not hash password"))
    })
    .await??;
    Ok(crate::config::ExternalPasswordHash(hash))
}

pub(crate) fn set_password(policy: &mut Policy, hash: Option<crate::config::ExternalPasswordHash>) {
    if let Some(hash) = hash {
        policy.hash = Some(hash);
    }
}

#[derive(Serialize, sqlx::FromRow)]
pub(crate) struct Device {
    id: String,
    origin: String,
    expires_at: i64,
}

pub(crate) async fn devices(app: &App) -> Result<Vec<Device>, sqlx::Error> {
    sqlx::query_as("SELECT id, origin, expires_at FROM external_device_sessions WHERE generation = ? AND expires_at > ? ORDER BY id DESC")
        .bind(app.external_auth.policy().generation).bind(now()).fetch_all(&app.db).await
}

pub(crate) async fn revoke_device(app: &App, id: &str) -> Result<(), sqlx::Error> {
    sqlx::query("DELETE FROM external_device_sessions WHERE id = ? AND generation = ?")
        .bind(id)
        .bind(app.external_auth.policy().generation)
        .execute(&app.db)
        .await?;
    let mut live = app.external_auth.live.lock().unwrap();
    if let Some(session) = live.sessions.remove(id).and_then(|entry| entry.upgrade()) {
        session.cancel.cancel();
    }
    live.tickets.retain(|_, ticket| ticket.session.0.id != id);
    Ok(())
}

#[derive(serde::Deserialize)]
pub(crate) struct TicketRequest {
    path: String,
}

pub(crate) async fn ws_ticket(
    axum::extract::State(app): axum::extract::State<Arc<App>>,
    ConnectInfo(peer): ConnectInfo<SocketAddr>,
    headers: HeaderMap,
    grant: Option<axum::Extension<Grant>>,
    axum::Json(input): axum::Json<TicketRequest>,
) -> Response {
    let Some(origin) = exact_origin(Some(peer), &headers) else {
        return bad_origin();
    };
    let Some(session) = grant.and_then(|grant| grant.0.session) else {
        return login_required();
    };
    let path = match input.path.parse::<axum::http::Uri>() {
        Ok(uri) if uri.scheme().is_none() && uri.authority().is_none() && uri.query().is_none() => {
            uri.path().to_owned()
        }
        _ => return StatusCode::BAD_REQUEST.into_response(),
    };
    if path != "/ws"
        && !matches!(path.split('/').collect::<Vec<_>>().as_slice(), ["", "api", "hosts", name, "shells", pane, "stream"] if !name.is_empty() && !pane.is_empty())
    {
        return StatusCode::BAD_REQUEST.into_response();
    }
    let mut live = app.external_auth.live.lock().unwrap();
    if !session.active() {
        return login_required();
    }
    live.tickets
        .retain(|_, t| t.deadline > Instant::now() && t.session.active());
    if live.tickets.len() >= 1024 {
        return StatusCode::TOO_MANY_REQUESTS.into_response();
    }
    let raw = secret();
    live.tickets.insert(
        digest(&raw),
        Ticket {
            scope: path,
            origin,
            session,
            deadline: Instant::now() + TICKET_LIFETIME,
        },
    );
    (
        [(header::CACHE_CONTROL, "no-store")],
        axum::Json(json!({"ticket":raw})),
    )
        .into_response()
}

pub(crate) fn redeem_ws(
    app: &App,
    peer: Option<SocketAddr>,
    headers: &HeaderMap,
    path: &str,
    ws: axum::extract::WebSocketUpgrade,
    legacy_token: &str,
) -> Result<(axum::extract::WebSocketUpgrade, Option<Grant>), Response> {
    let external = is_external(app, peer, headers);
    if external && app.external_auth.required() {
        let origin = exact_origin(peer, headers).ok_or_else(bad_origin)?;
        let offered = one_header(headers, "sec-websocket-protocol").ok_or_else(login_required)?;
        if !offered.split(',').any(|value| value.trim() == PROTOCOL) {
            return Err(login_required());
        }
        let raw = offered
            .split(',')
            .find_map(|value| value.trim().strip_prefix(TICKET_PREFIX))
            .ok_or_else(login_required)?;
        let mut live = app.external_auth.live.lock().unwrap();
        let key = digest(raw);
        if !live.policy.required
            || !live.tickets.get(&key).is_some_and(|t| {
                t.deadline > Instant::now()
                    && t.scope == path
                    && t.origin == origin
                    && t.session.active()
            })
        {
            return Err(login_required());
        }
        let ticket = live.tickets.remove(&key).ok_or_else(login_required)?;
        let grant = Grant {
            session: Some(ticket.session),
            epoch: live.epoch.clone(),
        };
        Ok((ws.protocols([PROTOCOL]), Some(grant)))
    } else {
        if headers.contains_key(header::ORIGIN) && exact_origin(peer, headers).is_none() {
            return Err(bad_origin());
        }
        if !crate::api::ct_eq(legacy_token, &app.ui_token) {
            return Err(login_required());
        }
        let live = app.external_auth.live.lock().unwrap();
        if external && live.policy.required {
            return Err(login_required());
        }
        let grant = external.then(|| Grant {
            session: None,
            epoch: live.epoch.clone(),
        });
        Ok((ws, grant))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn login_limit_covers_each_source_and_all_sources() {
        let mut limits = Limits {
            recent: VecDeque::new(),
        };
        let begin = Instant::now();
        for source in 1..=6 {
            let ip = IpAddr::from([192, 0, 2, source]);
            for _ in 0..5 {
                assert!(limits.take(ip, begin));
            }
            assert!(!limits.take(ip, begin));
        }
        assert!(!limits.take(IpAddr::from([192, 0, 2, 7]), begin));
        assert!(limits.take(
            IpAddr::from([192, 0, 2, 1]),
            begin + Duration::from_secs(61)
        ));
    }

    #[test]
    fn default_ports_normalize_but_other_ports_and_schemes_stay_distinct() {
        let peer = Some("127.0.0.1:9999".parse().unwrap());
        let mut headers = HeaderMap::new();
        headers.insert(header::HOST, "device.test.ts.net".parse().unwrap());
        headers.insert(
            header::ORIGIN,
            "http://device.test.ts.net:80".parse().unwrap(),
        );
        assert_eq!(
            exact_origin(peer, &headers).as_deref(),
            Some("http://device.test.ts.net")
        );
        headers.insert(
            header::ORIGIN,
            "http://device.test.ts.net:7800".parse().unwrap(),
        );
        assert!(exact_origin(peer, &headers).is_none());
        headers.insert("x-forwarded-proto", "https".parse().unwrap());
        headers.insert(
            header::ORIGIN,
            "https://device.test.ts.net:443".parse().unwrap(),
        );
        assert_eq!(
            exact_origin(peer, &headers).as_deref(),
            Some("https://device.test.ts.net")
        );
        assert!(exact_origin(Some("192.0.2.7:9999".parse().unwrap()), &headers).is_none());
        headers.insert(header::ORIGIN, "null".parse().unwrap());
        assert!(exact_origin(peer, &headers).is_none());
    }

    #[tokio::test]
    async fn the_existing_installation_migrates_and_a_saved_device_survives_restart() {
        let env = crate::testing::env().await;
        let app = &env.app;
        initialize(app, true).await.unwrap();
        assert!(!app.external_auth.required());
        let mut policy = app.external_auth.policy();
        policy.hash = Some(
            password_hash(app, "isolated test password".into())
                .await
                .unwrap(),
        );
        policy.required = true;
        policy.rotate();
        app.cfg
            .update(|config| {
                policy.write(&mut config.server);
                Ok(())
            })
            .await
            .unwrap();
        let token = secret();
        let generation = policy.generation.clone();
        issue(app, &token, "http://192.0.2.4:7788", &generation)
            .await
            .unwrap();
        let restarted = crate::testing::restart_app_lan(&env, true).await;
        initialize(&restarted, true).await.unwrap();
        assert!(restarted.external_auth.required());
        assert_eq!(restarted.external_auth.policy().generation, generation);
        let mut headers = HeaderMap::new();
        headers.insert(
            header::HOST,
            header::HeaderValue::from_static("192.0.2.4:7788"),
        );
        headers.insert(
            header::AUTHORIZATION,
            format!("Bearer {token}").parse().unwrap(),
        );
        let peer = Some("192.0.2.10:10000".parse().unwrap());
        assert!(authorize(&restarted, peer, &headers, &Method::GET)
            .await
            .is_ok());
        sqlx::query("UPDATE external_device_sessions SET expires_at = ?")
            .bind(now() - 1)
            .execute(&restarted.db)
            .await
            .unwrap();
        assert!(authorize(&restarted, peer, &headers, &Method::GET)
            .await
            .is_err());
    }
}
