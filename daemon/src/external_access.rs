use crate::api::{is_loopback_host, RequestPrincipal};
use crate::config::ConfigStore;
use crate::state::App;
use anyhow::{Context, Result};
use axum::body::Body;
use axum::extract::{ConnectInfo, Request, State};
use axum::http::{header, HeaderMap, StatusCode};
use axum::middleware::Next;
use axum::response::{IntoResponse, Response};
use axum::serve::{Listener, ListenerExt};
use axum::{Extension, Json, Router};
use futures::{FutureExt, StreamExt};
use serde::{Deserialize, Serialize};
use serde_json::json;
use std::collections::{BTreeMap, BTreeSet};
use std::future::Future;
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::path::Path;
use std::pin::Pin;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, OnceLock, RwLock};
use std::task::{Context as PollContext, Poll};
use std::time::Duration;
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::Mutex;
use tokio::task::JoinHandle;
use tokio_util::sync::{CancellationToken, WaitForCancellationFutureOwned};

pub(crate) struct ExternalAccess {
    epoch: RwLock<Option<CancellationToken>>,
    listeners: Mutex<BTreeMap<SocketAddr, BoundListener>>,
    preview: OnceLock<PreviewPort>,
    retry_start: AtomicBool,
}

struct PreviewPort {
    port: u16,
    ready: AtomicBool,
}

struct BoundListener {
    cancel: CancellationToken,
    task: JoinHandle<()>,
}

#[derive(Clone)]
pub(crate) struct ExternalLease(CancellationToken);

impl ExternalAccess {
    pub(crate) fn new(enabled: bool) -> Self {
        Self {
            epoch: RwLock::new(enabled.then(CancellationToken::new)),
            listeners: Mutex::new(BTreeMap::new()),
            preview: OnceLock::new(),
            retry_start: AtomicBool::new(false),
        }
    }

    pub(crate) fn enabled(&self) -> bool {
        self.epoch.read().unwrap().is_some()
    }

    fn replace_epoch(&self, token: Option<CancellationToken>) {
        self.retry_start.store(false, Ordering::Relaxed);
        if let Some(previous) = std::mem::replace(&mut *self.epoch.write().unwrap(), token) {
            previous.cancel();
        }
    }

    fn epoch(&self) -> Option<CancellationToken> {
        self.epoch.read().unwrap().clone()
    }

    #[cfg(test)]
    pub(crate) fn set_enabled_for_test(&self, enabled: bool) {
        self.replace_epoch(enabled.then(CancellationToken::new));
    }
}

pub(crate) async fn initialize_config(
    store: &ConfigStore,
    existing: bool,
    windows: bool,
    exe: &Path,
) -> Result<bool> {
    if let Some(enabled) = store.get().await.server.external_access {
        return Ok(enabled);
    }
    store
        .update(|cfg| {
            Ok(*cfg
                .server
                .external_access
                .get_or_insert(existing && !windows && !in_app_bundle(exe)))
        })
        .await
}

pub(crate) fn in_app_bundle(exe: &Path) -> bool {
    exe.parent()
        .and_then(Path::file_name)
        .is_some_and(|name| name == "MacOS")
        && exe
            .ancestors()
            .nth(2)
            .and_then(Path::file_name)
            .is_some_and(|name| name == "Contents")
        && exe
            .ancestors()
            .nth(3)
            .and_then(Path::extension)
            .is_some_and(|ext| ext == "app")
}

pub(crate) fn management_address(configured: SocketAddr) -> SocketAddr {
    SocketAddr::from(([127, 0, 0, 1], configured.port()))
}

fn addresses() -> io::Result<BTreeSet<IpAddr>> {
    Ok(if_addrs::get_if_addrs()?.into_iter().filter(|interface| interface.is_oper_up())
        .map(|interface| interface.ip())
        .filter(|ip| !ip.is_loopback() && !ip.is_unspecified() && !ip.is_multicast()
            && !matches!(ip, IpAddr::V6(v6) if v6.is_unicast_link_local() || v6.to_ipv4_mapped().is_some()))
        .collect())
}

fn management_urls(listeners: &BTreeMap<SocketAddr, BoundListener>, port: u16) -> Vec<String> {
    listeners
        .keys()
        .filter(|addr| addr.port() == port)
        .map(|addr| format!("http://{addr}"))
        .collect()
}

#[derive(Serialize)]
pub(crate) struct Settings {
    enabled: bool,
    available: bool,
    urls: Vec<String>,
    require_password: bool,
    password_set: bool,
    can_manage_password: bool,
}

#[derive(Serialize)]
struct SettingsConflict {
    #[serde(flatten)]
    settings: Settings,
    error: &'static str,
    message: String,
}

#[derive(Deserialize)]
pub(crate) struct SettingsChange {
    enabled: Option<bool>,
    require_password: Option<bool>,
    password: Option<String>,
}

async fn settings(
    app: &App,
    listeners: &BTreeMap<SocketAddr, BoundListener>,
    can_manage_password: bool,
    origin: Option<String>,
) -> Settings {
    let policy = app.external_auth.policy();
    let available = app.allow_lan();
    let mut urls = management_urls(listeners, app.port);
    if let Some(https) = origin.filter(|origin| available && origin.starts_with("https://")) {
        urls.insert(0, https);
    }
    Settings {
        enabled: app.cfg.get().await.server.external_access == Some(true),
        available,
        urls,
        require_password: policy.required,
        password_set: policy.password_set(),
        can_manage_password,
    }
}

fn tailscale_https_urls(status: &serde_json::Value, port: u16) -> Vec<String> {
    let Some(web) = status["Web"].as_object() else { return Vec::new() };
    web.iter().filter_map(|(host, web)| {
        let url = reqwest::Url::parse(&format!("https://{host}")).ok()?;
        let proxy = reqwest::Url::parse(web["Handlers"]["/"]["Proxy"].as_str()?).ok()?;
        let matching_port = proxy.port_or_known_default() == Some(port);
        let matching_host = matches!(proxy.host_str(), Some("localhost" | "127.0.0.1" | "[::1]"));
        let https_port = url.port_or_known_default()?.to_string();
        if url.host_str()?.ends_with(".ts.net")
            && status["TCP"][https_port]["HTTPS"].as_bool() == Some(true)
            && matching_host && matching_port
            && proxy.path() == "/" && proxy.query().is_none() && proxy.fragment().is_none()
        {
            Some(url.origin().ascii_serialization())
        } else {
            None
        }
    }).collect()
}

async fn discover_tailscale_https(port: u16) -> Vec<String> {
    let mut command = tokio::process::Command::new("tailscale");
    command.args(["serve", "status", "--json"]).kill_on_drop(true);
    let Ok(Ok(output)) = tokio::time::timeout(Duration::from_millis(750), command.output()).await else { return Vec::new() };
    if !output.status.success() || output.stdout.len() > 1024 * 1024 {
        return Vec::new();
    }
    serde_json::from_slice(&output.stdout).map_or_else(|_| Vec::new(), |status| tailscale_https_urls(&status, port))
}

pub(crate) fn is_local(peer: Option<SocketAddr>, headers: &HeaderMap) -> bool {
    peer.is_some_and(|peer| peer.ip().to_canonical().is_loopback())
        && headers.get(header::HOST).and_then(|value| value.to_str().ok()).is_some_and(is_loopback_host)
}

fn managed(local: bool, grant: Option<&Extension<crate::external_auth::Grant>>) -> bool {
    local || grant.and_then(|value| value.0.session.as_ref()).is_some_and(crate::external_auth::Session::active)
}

fn external_denied() -> Response {
    (
        StatusCode::FORBIDDEN,
        Json(json!({"error":"external_access_disabled"})),
    )
        .into_response()
}

pub(crate) async fn guard(
    State(app): State<Arc<App>>,
    mut request: Request,
    next: Next,
) -> Response {
    let peer = request
        .extensions()
        .get::<ConnectInfo<SocketAddr>>()
        .map(|info| info.0);
    let external = peer.is_some_and(|peer| !peer.ip().to_canonical().is_loopback())
        || request
            .headers()
            .get(header::HOST)
            .and_then(|value| value.to_str().ok())
            .is_some_and(|host| !is_loopback_host(host));
    if !external {
        return next.run(request).await;
    }
    let Some(epoch) = app.external_access.epoch() else {
        return external_denied();
    };
    request
        .extensions_mut()
        .insert(ExternalLease(epoch.clone()));
    let response = tokio::select! {
        biased;
        _ = epoch.cancelled() => return external_denied(),
        response = next.run(request) => response,
    };
    let (parts, body) = response.into_parts();
    let stream = body.into_data_stream().take_until(epoch.cancelled_owned());
    Response::from_parts(parts, Body::from_stream(stream))
}

pub(crate) async fn until_disconnected(
    lease: Option<ExternalLease>,
    work: impl Future<Output = ()>,
) {
    if let Some(ExternalLease(epoch)) = lease {
        tokio::select! {
            biased;
            _ = epoch.cancelled() => {}
            _ = work => {}
        }
    } else {
        work.await;
    }
}

pub(crate) async fn get(
    State(app): State<Arc<App>>,
    Extension(principal): Extension<RequestPrincipal>,
    connect: Result<ConnectInfo<SocketAddr>, axum::extract::rejection::ExtensionRejection>,
    grant: Option<Extension<crate::external_auth::Grant>>,
    headers: HeaderMap,
) -> Response {
    if principal != RequestPrincipal::User {
        return crate::api::bot_user_only().into_response();
    }
    let peer = connect.ok().map(|value| value.0);
    let local = is_local(peer, &headers);
    let mut settings = {
        let listeners = app.external_access.listeners.lock().await;
        settings(&app, &listeners, managed(local, grant.as_ref()), crate::external_auth::effective_origin(peer, &headers)).await
    };
    if settings.available {
        let mut https = discover_tailscale_https(app.port).await;
        https.retain(|url| !settings.urls.contains(url));
        settings.urls.splice(0..0, https);
    }
    Json(settings).into_response()
}

pub(crate) async fn put(
    State(app): State<Arc<App>>,
    Extension(principal): Extension<RequestPrincipal>,
    connect: Result<ConnectInfo<SocketAddr>, axum::extract::rejection::ExtensionRejection>,
    grant: Option<Extension<crate::external_auth::Grant>>,
    headers: HeaderMap,
    Json(change): Json<SettingsChange>,
) -> Response {
    if principal != RequestPrincipal::User {
        return crate::api::bot_user_only().into_response();
    }
    let peer = connect.ok().map(|value| value.0);
    let Some(origin) = crate::external_auth::exact_origin(peer, &headers) else { return crate::external_auth::bad_origin() };
    let local = is_local(peer, &headers);
    let can_manage_password = managed(local, grant.as_ref());
    if (change.password.is_some() || change.require_password.is_some()) && !can_manage_password {
        return StatusCode::FORBIDDEN.into_response();
    }
    let password_changed = change.password.is_some();
    let hash = if let Some(password) = change.password {
        match crate::external_auth::password_hash(&app, password).await {
            Ok(hash) => Some(hash),
            Err(_) => return (StatusCode::BAD_REQUEST, Json(json!({"error":"invalid_password"}))).into_response(),
        }
    } else {
        None
    };
    let mut listeners = app.external_access.listeners.lock().await;
    let _authority = app.external_auth.changes.lock().await;
    if grant.as_ref().is_some_and(|value| !value.0.active()) {
        return crate::external_auth::login_required();
    }
    let was_enabled = app.allow_lan();
    let saved_enabled = app.cfg.get().await.server.external_access == Some(true);
    let enabled = change.enabled.unwrap_or(saved_enabled || was_enabled);
    let enabling = change.enabled == Some(true) && !was_enabled;
    let disabling = change.enabled == Some(false) && (saved_enabled || was_enabled);
    if enabling && !local {
        return StatusCode::FORBIDDEN.into_response();
    }
    let mut policy = app.external_auth.policy();
    let required = change.require_password.unwrap_or(if enabling && !saved_enabled { true } else { policy.required });
    crate::external_auth::set_password(&mut policy, hash);
    if required && !policy.password_set() && (enabled || change.require_password == Some(true)) {
        return (StatusCode::CONFLICT, Json(json!({"error":"password_required"}))).into_response();
    }
    let changed = enabling || disabling || policy.required != required || password_changed;
    let result = if changed {
        policy.required = required;
        policy.rotate();
        if enabling {
            enable(&app, &mut listeners, addresses().context("list network interfaces"), Some(policy)).await
        } else if disabling {
            disable(&app, &mut listeners, policy).await
        } else {
            async {
                persist(&app, None, &policy).await?;
                app.external_auth.replace(policy);
                if was_enabled && required {
                    crate::preview::restrict_local_previews(&app).await;
                }
                Ok(())
            }.await
        }
    } else {
        Ok(())
    };
    let settings = settings(&app, &listeners, can_manage_password, Some(origin)).await;
    match result {
        Ok(()) => Json(settings).into_response(),
        Err(error) => (
            StatusCode::CONFLICT,
            Json(SettingsConflict {
                settings,
                error: "external_access_failed",
                message: format!("{error:#}"),
            }),
        )
            .into_response(),
    }
}

async fn persist(app: &App, enabled: Option<bool>, policy: &crate::external_auth::Policy) -> Result<()> {
    app.cfg.update(|cfg| {
        if let Some(enabled) = enabled {
            cfg.server.external_access = Some(enabled);
        }
        policy.write(&mut cfg.server);
        Ok(())
    }).await.context("save external access setting")
}

pub(crate) async fn devices(
    State(app): State<Arc<App>>,
    Extension(principal): Extension<RequestPrincipal>,
    connect: Result<ConnectInfo<SocketAddr>, axum::extract::rejection::ExtensionRejection>,
    grant: Option<Extension<crate::external_auth::Grant>>,
    headers: HeaderMap,
) -> Response {
    if principal != RequestPrincipal::User {
        return crate::api::bot_user_only().into_response();
    }
    if !managed(is_local(connect.ok().map(|value| value.0), &headers), grant.as_ref()) {
        return StatusCode::FORBIDDEN.into_response();
    }
    match crate::external_auth::devices(&app).await {
        Ok(devices) => ([(header::CACHE_CONTROL, "no-store")], Json(devices)).into_response(),
        Err(_) => StatusCode::SERVICE_UNAVAILABLE.into_response(),
    }
}

pub(crate) async fn revoke_device(
    State(app): State<Arc<App>>,
    Extension(principal): Extension<RequestPrincipal>,
    connect: Result<ConnectInfo<SocketAddr>, axum::extract::rejection::ExtensionRejection>,
    grant: Option<Extension<crate::external_auth::Grant>>,
    axum::extract::Path(id): axum::extract::Path<String>,
    headers: HeaderMap,
) -> Response {
    if principal != RequestPrincipal::User {
        return crate::api::bot_user_only().into_response();
    }
    let peer = connect.ok().map(|value| value.0);
    if crate::external_auth::exact_origin(peer, &headers).is_none() {
        return crate::external_auth::bad_origin();
    }
    let _authority = app.external_auth.changes.lock().await;
    if !managed(is_local(peer, &headers), grant.as_ref()) {
        return StatusCode::FORBIDDEN.into_response();
    }
    match crate::external_auth::revoke_device(&app, &id).await {
        Ok(()) => StatusCode::NO_CONTENT.into_response(),
        Err(_) => StatusCode::SERVICE_UNAVAILABLE.into_response(),
    }
}

pub(crate) async fn revoke_all(
    State(app): State<Arc<App>>,
    Extension(principal): Extension<RequestPrincipal>,
    connect: Result<ConnectInfo<SocketAddr>, axum::extract::rejection::ExtensionRejection>,
    grant: Option<Extension<crate::external_auth::Grant>>,
    headers: HeaderMap,
) -> Response {
    if principal != RequestPrincipal::User {
        return crate::api::bot_user_only().into_response();
    }
    let peer = connect.ok().map(|value| value.0);
    if crate::external_auth::exact_origin(peer, &headers).is_none() {
        return crate::external_auth::bad_origin();
    }
    let _authority = app.external_auth.changes.lock().await;
    if !managed(is_local(peer, &headers), grant.as_ref()) {
        return StatusCode::FORBIDDEN.into_response();
    }
    let mut policy = app.external_auth.policy();
    policy.rotate();
    if persist(&app, None, &policy).await.is_err() {
        return StatusCode::SERVICE_UNAVAILABLE.into_response();
    }
    app.external_auth.replace(policy);
    StatusCode::NO_CONTENT.into_response()
}

async fn enable(
    app: &Arc<App>,
    listeners: &mut BTreeMap<SocketAddr, BoundListener>,
    ips: Result<BTreeSet<IpAddr>>,
    policy: Option<crate::external_auth::Policy>,
) -> Result<()> {
    let ips = ips?;
    if policy.is_some() {
        anyhow::ensure!(!ips.is_empty(), "no active external network interfaces");
        ensure_preview_loopback(app).await?;
    }
    let epoch = app.shutdown.child_token();
    let sockets = bind_external(app, &ips, listeners, policy.is_some()).await?;
    if let Some(policy) = policy {
        persist(app, Some(true), &policy).await?;
        app.external_auth.replace(policy);
    }
    app.external_access.replace_epoch(Some(epoch.clone()));
    activate(app, listeners, sockets, &epoch);
    Ok(())
}

async fn ensure_preview_loopback(app: &Arc<App>) -> Result<()> {
    let preview = app
        .external_access
        .preview
        .get()
        .context("preview listener has not started")?;
    if !preview.ready.load(Ordering::Acquire) {
        let ready = crate::preview_proxy::spawn_loopback_listener(app, preview.port).await;
        preview.ready.store(ready, Ordering::Release);
        anyhow::ensure!(ready, "preview listener is unavailable on port {}", preview.port);
    }
    Ok(())
}

async fn disable(
    app: &Arc<App>,
    listeners: &mut BTreeMap<SocketAddr, BoundListener>,
    policy: crate::external_auth::Policy,
) -> Result<()> {
    persist(app, Some(false), &policy).await?;
    app.external_auth.replace(policy);
    app.external_access.replace_epoch(None);
    let stopped = std::mem::take(listeners);
    for bound in stopped.values() {
        bound.task.abort();
    }
    let preview_app = app.clone();
    let previews = tokio::spawn(Box::pin(async move {
        crate::preview::restrict_local_previews(&preview_app).await
    }));
    for bound in stopped.into_values() {
        let _ = bound.task.await;
    }
    if let Err(error) = previews.await {
        tracing::warn!(%error, "could not check previews after external access was disabled");
    }
    Ok(())
}

fn external_targets(app: &App, ips: &BTreeSet<IpAddr>) -> BTreeSet<SocketAddr> {
    let preview = app
        .external_access
        .preview
        .get()
        .filter(|preview| preview.ready.load(Ordering::Acquire))
        .map(|preview| preview.port);
    ips.iter()
        .flat_map(|ip| {
            std::iter::once(app.port)
                .chain(preview)
                .map(move |port| SocketAddr::new(*ip, port))
        })
        .collect()
}

async fn bind_external(
    app: &App,
    ips: &BTreeSet<IpAddr>,
    existing: &BTreeMap<SocketAddr, BoundListener>,
    strict: bool,
) -> Result<Vec<(SocketAddr, TcpListener)>> {
    let mut sockets = Vec::new();
    for addr in external_targets(app, ips)
        .into_iter()
        .filter(|addr| !existing.contains_key(addr))
    {
        match bind_external_listener(addr, strict)
            .await
            .with_context(|| format!("bind {addr}"))
        {
            Ok(listener) => sockets.push((addr, listener)),
            Err(error) if strict => return Err(error),
            Err(error) => {
                tracing::warn!(%addr, error = %format!("{error:#}"), "external listener unavailable")
            }
        }
    }
    Ok(sockets)
}

async fn bind_external_listener(addr: SocketAddr, strict: bool) -> io::Result<TcpListener> {
    let retry_until = tokio::time::Instant::now() + Duration::from_millis(100);
    loop {
        match TcpListener::bind(addr).await {
            Err(error)
                if cfg!(target_os = "macos")
                    && strict
                    && error.kind() == io::ErrorKind::AddrInUse
                    && tokio::time::Instant::now() < retry_until =>
            {
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
            result => return result,
        }
    }
}

fn activate(
    app: &Arc<App>,
    live: &mut BTreeMap<SocketAddr, BoundListener>,
    sockets: Vec<(SocketAddr, TcpListener)>,
    epoch: &CancellationToken,
) {
    for (addr, listener) in sockets {
        let router = if addr.port() == app.port {
            crate::api::router(app.clone())
        } else {
            crate::preview_proxy::router(app.clone())
        };
        let cancel = epoch.child_token();
        let task = tokio::spawn(serve_external(listener, router, cancel.clone()));
        live.insert(addr, BoundListener { cancel, task });
        tracing::info!(%addr, "external listener bound");
    }
}

async fn serve_external(listener: TcpListener, router: Router, cancel: CancellationToken) {
    let listener = ExternalListener {
        listener,
        cancel: cancel.clone(),
    }
    .tap_io(|_| {});
    let serve = axum::serve(
        listener,
        router.into_make_service_with_connect_info::<SocketAddr>(),
    )
    .with_graceful_shutdown(async move { cancel.cancelled().await });
    if let Err(error) = serve.await {
        tracing::warn!(%error, "external listener stopped");
    }
}

pub(crate) async fn start(app: &Arc<App>, enabled: bool) {
    start_listeners(app, enabled, addresses).await;
    crate::background_loop::spawn_periodic(
        app,
        "external interface refresh",
        Duration::from_secs(5),
        Duration::from_secs(5),
        |app| async move { refresh_interfaces(&app, addresses).await },
    );
}

async fn start_listeners(
    app: &Arc<App>,
    enabled: bool,
    list_interfaces: impl FnOnce() -> io::Result<BTreeSet<IpAddr>>,
) {
    let port = app.cfg.get().await.preview.port();
    let _ = app.external_access.preview.set(PreviewPort {
        port,
        ready: AtomicBool::new(false),
    });
    let _ = ensure_preview_loopback(app).await;
    if enabled {
        let mut listeners = app.external_access.listeners.lock().await;
        if let Err(error) = enable(
            app,
            &mut listeners,
            list_interfaces().context("list network interfaces"),
            None,
        )
        .await
        {
            app.external_access.retry_start.store(true, Ordering::Relaxed);
            tracing::error!(error = %format!("{error:#}"), "external access could not start");
        }
    }
}

async fn refresh_interfaces(
    app: &Arc<App>,
    list_interfaces: impl FnOnce() -> io::Result<BTreeSet<IpAddr>>,
) {
    let mut live = app.external_access.listeners.lock().await;
    let _ = ensure_preview_loopback(app).await;
    let epoch = app.external_access.epoch();
    if epoch.is_none() {
        if !app.external_access.retry_start.load(Ordering::Relaxed) {
            return;
        }
        if app.cfg.get().await.server.external_access != Some(true) {
            app.external_access.retry_start.store(false, Ordering::Relaxed);
            return;
        }
    }
    let Ok(ips) = list_interfaces() else { return };
    let Some(epoch) = epoch else {
        let _ = enable(app, &mut live, Ok(ips), None).await;
        return;
    };
    let targets = external_targets(app, &ips);
    live.retain(|addr, bound| {
        if targets.contains(addr) && !bound.task.is_finished() {
            true
        } else {
            bound.cancel.cancel();
            bound.task.abort();
            false
        }
    });
    if let Ok(sockets) = bind_external(app, &ips, &live, false).await {
        activate(app, &mut live, sockets, &epoch);
    }
}

struct ExternalListener {
    listener: TcpListener,
    cancel: CancellationToken,
}

impl Listener for ExternalListener {
    type Io = ExternalIo;
    type Addr = SocketAddr;

    async fn accept(&mut self) -> (ExternalIo, SocketAddr) {
        let (stream, peer) = Listener::accept(&mut self.listener).await;
        (
            ExternalIo {
                stream,
                read_cancel: Box::pin(self.cancel.clone().cancelled_owned()),
                write_cancel: Box::pin(self.cancel.clone().cancelled_owned()),
            },
            peer,
        )
    }

    fn local_addr(&self) -> io::Result<SocketAddr> {
        self.listener.local_addr()
    }
}

struct ExternalIo {
    stream: TcpStream,
    read_cancel: Pin<Box<WaitForCancellationFutureOwned>>,
    write_cancel: Pin<Box<WaitForCancellationFutureOwned>>,
}

fn disconnected() -> io::Error {
    io::Error::new(io::ErrorKind::ConnectionAborted, "external access disabled")
}

impl AsyncRead for ExternalIo {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut PollContext<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        if self.read_cancel.poll_unpin(cx).is_ready() {
            return Poll::Ready(Err(disconnected()));
        }
        Pin::new(&mut self.stream).poll_read(cx, buf)
    }
}

impl AsyncWrite for ExternalIo {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut PollContext<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        if self.write_cancel.poll_unpin(cx).is_ready() {
            return Poll::Ready(Err(disconnected()));
        }
        Pin::new(&mut self.stream).poll_write(cx, buf)
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut PollContext<'_>) -> Poll<io::Result<()>> {
        if self.write_cancel.poll_unpin(cx).is_ready() {
            return Poll::Ready(Err(disconnected()));
        }
        Pin::new(&mut self.stream).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut PollContext<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.stream).poll_shutdown(cx)
    }
}

#[cfg(test)]
#[path = "external_access_tests.rs"]
mod tests;
