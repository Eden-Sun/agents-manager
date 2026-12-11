//! HTTP、hook 與 Trace Bundle v2 的黃金錄製（issue #2348、#2411，預設關閉）。

use std::collections::{BTreeMap, HashMap};
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex, MutexGuard, OnceLock};
use std::time::{Instant, SystemTime, UNIX_EPOCH};

use anyhow::Context;
use axum::body::{Body, Bytes};
use axum::extract::{Request, State};
use axum::http::{header, HeaderMap, StatusCode};
use axum::middleware::Next;
use axum::response::Response;
use http_body::{Body as _, Frame, SizeHint};
use http_body_util::BodyExt;
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use sqlx::sqlite::{SqliteConnectOptions, SqliteJournalMode, SqlitePoolOptions};
use sqlx::{Row, SqlitePool};

pub const ENV_RECORD_DIR: &str = "AM_GOLDEN_RECORD_DIR";
pub const ENV_REDACT_CONTENT: &str = "AM_GOLDEN_REDACT_CONTENT";
pub const ENV_TRACE: &str = "AM_GOLDEN_TRACE";
pub const TRACE_FILE: &str = "trace.jsonl";
pub const INIT_DB_FILE: &str = "init.sqlite3";
pub const FINAL_DB_FILE: &str = "expected_final.sqlite3";
const CURRENT_FILE: &str = "current";
const BOOT_PREFIX: &str = "boot-";
const MAX_BODY_BYTES: usize = 2 * 1024 * 1024;
const MAX_SSE_PENDING_BYTES: usize = 64 * 1024;
const REDACTED: &str = "[REDACTED]";

static BOOT_SEQ: AtomicU64 = AtomicU64::new(0);

#[derive(Default)]
struct Placeholders {
    ulids: HashMap<String, String>,
    timestamps: HashMap<String, String>,
    epochs: HashMap<i64, String>,
    seq: u64,
    raw: bool,
}

impl Placeholders {
    fn raw() -> Self {
        Self { raw: true, ..Self::default() }
    }

    fn ulid(&mut self, raw: &str) -> String {
        if self.raw {
            return raw.to_string();
        }
        if let Some(existing) = self.ulids.get(raw) {
            return existing.clone();
        }
        let next = format!("<ULID_{}>", self.ulids.len() + 1);
        self.ulids.insert(raw.to_string(), next.clone());
        next
    }

    fn timestamp(&mut self, raw: &str) -> String {
        if self.raw {
            return raw.to_string();
        }
        if let Some(existing) = self.timestamps.get(raw) {
            return existing.clone();
        }
        let next = format!("<TS_{}>", self.timestamps.len() + 1);
        self.timestamps.insert(raw.to_string(), next.clone());
        next
    }

    fn epoch(&mut self, raw: i64) -> String {
        if let Some(existing) = self.epochs.get(&raw) {
            return existing.clone();
        }
        let next = format!("<EPOCH_{}>", self.epochs.len() + 1);
        self.epochs.insert(raw, next.clone());
        next
    }

    fn next_seq(&mut self) -> u64 {
        self.seq += 1;
        self.seq
    }
}

static TRACE: OnceLock<Arc<GoldenRecorder>> = OnceLock::new();

pub struct GoldenRecorder {
    dir: PathBuf,
    redact_content: bool,
    trace: bool,
    armed: AtomicBool,
    state: Mutex<Placeholders>,
    trace_state: Mutex<Placeholders>,
}

struct HookCall<'a> {
    provider: &'a str,
    event: &'a str,
    bot: &'a str,
    stdin: &'a str,
    stdout: &'a str,
    exit_code: i32,
}

struct HttpCall<'a> {
    method: &'a str,
    path: &'a str,
    query: Option<&'a str>,
    req_headers: &'a HeaderMap,
    req_body: BodyCapture<'a>,
    status: u16,
    res_headers: &'a HeaderMap,
    res_body: BodyCapture<'a>,
}

impl GoldenRecorder {
    fn build(dir: PathBuf, redact_content: bool, trace: bool) -> Arc<Self> {
        Arc::new(Self {
            dir,
            redact_content,
            trace,
            armed: AtomicBool::new(false),
            state: Mutex::new(Placeholders::default()),
            trace_state: Mutex::new(Placeholders::raw()),
        })
    }

    pub fn new(dir: PathBuf, redact_content: bool) -> Arc<Self> {
        Self::build(dir, redact_content, false)
    }

    pub fn with_trace(dir: PathBuf, redact_content: bool, trace: bool) -> Arc<Self> {
        Self::build(dir, redact_content, trace)
    }

    pub fn open(base: PathBuf, redact_content: bool, trace: bool) -> Arc<Self> {
        if !trace {
            let _ = fs::remove_file(base.join(CURRENT_FILE));
            return Self::build(base, redact_content, false);
        }
        let boot = format!("{BOOT_PREFIX}{}-{}-{}", now_ms(), std::process::id(), BOOT_SEQ.fetch_add(1, Ordering::SeqCst));
        let dir = base.join(&boot);
        let made = create_private_dir(&dir).and_then(|()| fs::write(base.join(CURRENT_FILE), &boot));
        if let Err(e) = made {
            tracing::warn!(error = %e, dir = %dir.display(), "golden trace bundle directory could not be created");
        }
        Self::build(dir, redact_content, true)
    }

    pub fn from_cfg(cfg: &am_config::GoldenCfg) -> Option<Arc<Self>> {
        let base = env_non_empty(ENV_RECORD_DIR).or_else(|| cfg.record_dir.as_deref().and_then(non_empty_str))?;
        let redact = env_bool(ENV_REDACT_CONTENT).unwrap_or(cfg.redact_content);
        let trace = env_bool(ENV_TRACE).unwrap_or(cfg.trace);
        Some(Self::open(PathBuf::from(base), redact, trace))
    }

    pub fn from_env() -> Option<Arc<Self>> {
        let base = PathBuf::from(env_non_empty(ENV_RECORD_DIR)?);
        let redact = env_bool(ENV_REDACT_CONTENT).unwrap_or(true);
        Some(Self::hook_recorder(base, redact))
    }

    fn hook_recorder(base: PathBuf, redact_content: bool) -> Arc<Self> {
        let dir = match fs::read_to_string(base.join(CURRENT_FILE)) {
            Ok(name) => {
                let name = name.trim();
                if name.starts_with(BOOT_PREFIX) && !name.contains('/') && !name.contains('\\') && !name.contains("..") {
                    base.join(name)
                } else {
                    base
                }
            }
            Err(_) => base,
        };
        Self::build(dir, redact_content, false)
    }

    pub fn dir(&self) -> &Path {
        &self.dir
    }

    pub fn trace_enabled(&self) -> bool {
        self.trace
    }

    fn trace_on(&self) -> bool {
        self.trace && self.armed.load(Ordering::Acquire)
    }

    pub async fn arm_trace(&self, pool: &SqlitePool) -> anyhow::Result<()> {
        if !self.trace {
            return Ok(());
        }
        self.snapshot_db(pool, INIT_DB_FILE).await?;
        self.armed.store(true, Ordering::Release);
        Ok(())
    }

    pub fn disarm_trace(&self) {
        self.armed.store(false, Ordering::Release);
    }

    pub fn record_hook(&self, provider: &str, event: &str, bot: &str, stdin: &str, stdout: &str, exit_code: i32) {
        let call = HookCall { provider, event, bot, stdin, stdout, exit_code };
        let line = {
            let mut ph = lock_ph(&self.state);
            let seq = ph.next_seq();
            trace_line(seq, "hook", hook_body(&mut ph, &call, self.redact_content))
        };
        let _ = append_jsonl(&self.dir.join("hook.jsonl"), &line);
        if self.trace_on() {
            let line = {
                let mut ph = lock_ph(&self.trace_state);
                let seq = ph.next_seq();
                trace_line(seq, "hook", hook_body(&mut ph, &call, self.redact_content))
            };
            self.append_trace(line);
        }
    }

    pub fn record_trace(&self, kind: &str, body: Value) {
        if !self.trace_on() {
            return;
        }
        let line = {
            let mut ph = lock_ph(&self.trace_state);
            let seq = ph.next_seq();
            let body = redact_json(&mut ph, body, self.redact_content);
            trace_line(seq, kind, body)
        };
        self.append_trace(line);
    }

    fn record_sse(&self, method: &str, path: &str, text: Option<&str>) {
        if !self.trace_on() {
            return;
        }
        let line = {
            let mut ph = lock_ph(&self.trace_state);
            let seq = ph.next_seq();
            let path = normalize_str(&mut ph, &mask_share_tokens(path));
            let lines = match text {
                Some(text) => sse_lines(&mut ph, text, self.redact_content),
                None => json!([{ "omitted": true, "reason": "line_too_large" }]),
            };
            trace_line(seq, "sse_out", json!({"method": method, "path": path, "lines": lines}))
        };
        self.append_trace(line);
    }

    fn append_trace(&self, line: Value) {
        let _ = append_jsonl(&self.dir.join(TRACE_FILE), &stamp(line));
    }

    pub async fn snapshot_db(&self, pool: &SqlitePool, file: &str) -> anyhow::Result<()> {
        if !self.trace {
            return Ok(());
        }
        let started = Instant::now();
        create_private_dir(&self.dir)?;
        let dest = self.dir.join(file);
        let tmp = self.dir.join(format!(".{file}.tmp"));
        let _ = fs::remove_file(&tmp);
        if let Err(e) = build_snapshot(pool, &tmp, self.redact_content).await {
            let _ = fs::remove_file(&tmp);
            return Err(e);
        }
        if let Err(e) = fs::rename(&tmp, &dest) {
            let _ = fs::remove_file(&tmp);
            return Err(e.into());
        }
        restrict_file(&dest);
        tracing::info!(file, elapsed_ms = started.elapsed().as_millis() as u64, "golden trace bundle snapshot written");
        Ok(())
    }

    fn record_http(&self, call: &HttpCall) {
        let line = {
            let mut ph = lock_ph(&self.state);
            let seq = ph.next_seq();
            trace_line(seq, "http", http_body(&mut ph, call, self.redact_content))
        };
        if let Err(e) = append_jsonl(&self.dir.join("http.jsonl"), &line) {
            tracing::warn!(error = %e, dir = %self.dir.display(), "golden record write failed");
        }
        if self.trace_on() {
            let line = {
                let mut ph = lock_ph(&self.trace_state);
                let seq = ph.next_seq();
                trace_line(seq, "http", http_body(&mut ph, call, self.redact_content))
            };
            self.append_trace(line);
        }
    }
}

pub fn install_trace(rec: &Arc<GoldenRecorder>) -> bool {
    rec.trace && TRACE.set(rec.clone()).is_ok()
}

pub fn trace_recorder() -> Option<&'static Arc<GoldenRecorder>> {
    TRACE.get()
}

pub fn trace(kind: &str, build: impl FnOnce() -> Value) {
    if let Some(rec) = TRACE.get() {
        rec.record_trace(kind, build());
    }
}

pub fn trace_rpc(socket: &Path, method: &str, params: &Value, out: &anyhow::Result<Value>) {
    let Some(rec) = TRACE.get() else {
        return;
    };
    let write = is_herdr_write(method);
    rec.record_trace(if write { "herdr_write_intent" } else { "herdr_read" }, rpc_body(socket, method, params, out, write));
}

pub fn trace_transcript(what: &str, path: &str, offset: u64, content: &[u8]) {
    trace("transcript_snap", || transcript_fields(what, path, offset, content));
}

fn is_herdr_write(method: &str) -> bool {
    matches!(
        method.rsplit('.').next(),
        Some("send_text" | "send_keys" | "split" | "close" | "create" | "start" | "rename" | "focus" | "move_to_new_tab" | "kill")
    )
}

fn rpc_body(socket: &Path, method: &str, params: &Value, out: &anyhow::Result<Value>, write: bool) -> Value {
    let mut body = json!({
        "socket": socket.to_string_lossy(),
        "method": method,
        "params": params,
        "is_write": write,
        "ok": out.is_ok(),
    });
    match out {
        Ok(value) => body["result"] = value.clone(),
        Err(e) => body["error"] = json!(format!("{e:#}")),
    }
    body
}

fn transcript_fields(what: &str, path: &str, offset: u64, content: &[u8]) -> Value {
    let file_name = Path::new(path).file_name().map(|n| n.to_string_lossy().into_owned()).unwrap_or_default();
    json!({
        "what": what,
        "path_sha256": sha256_hex(path.as_bytes()),
        "file_name": file_name,
        "offset": offset,
        "content": String::from_utf8_lossy(content),
    })
}

fn lock_ph(m: &Mutex<Placeholders>) -> MutexGuard<'_, Placeholders> {
    m.lock().unwrap_or_else(|e| e.into_inner())
}

fn now_ms() -> u64 {
    SystemTime::now().duration_since(UNIX_EPOCH).map(|d| d.as_millis() as u64).unwrap_or(0)
}

fn stamp(mut line: Value) -> Value {
    if let Value::Object(map) = &mut line {
        map.insert("ts_ms".to_string(), json!(now_ms()));
        map.insert("pid".to_string(), json!(std::process::id()));
    }
    line
}

fn trace_line(seq: u64, kind: &str, body: Value) -> Value {
    let mut map = serde_json::Map::new();
    map.insert("seq".to_string(), json!(seq));
    map.insert("kind".to_string(), json!(kind));
    match body {
        Value::Object(fields) => map.extend(fields),
        other => {
            map.insert("value".to_string(), other);
        }
    }
    Value::Object(map)
}

fn hook_body(ph: &mut Placeholders, call: &HookCall, redact_content: bool) -> Value {
    let bot = normalize_str(ph, call.bot);
    let stdin = redact_text_or_json(ph, call.stdin, redact_content);
    let stdout = redact_text_or_json(ph, call.stdout, redact_content);
    json!({
        "provider": call.provider,
        "event": call.event,
        "bot": bot,
        "stdin": stdin,
        "stdout": stdout,
        "exit_code": call.exit_code,
    })
}

fn http_body(ph: &mut Placeholders, call: &HttpCall, redact_content: bool) -> Value {
    json!({
        "method": call.method,
        "path": normalize_str(ph, &mask_share_tokens(call.path)),
        "query": call.query.map(|q| redact_query(ph, q)),
        "req_headers": redact_headers(ph, call.req_headers),
        "req_body": capture_to_value(ph, call.req_body, redact_content),
        "status": call.status,
        "res_headers": redact_headers(ph, call.res_headers),
        "res_body": capture_to_value(ph, call.res_body, redact_content),
    })
}

fn quote_ident(name: &str) -> String {
    format!("\"{}\"", name.replace('"', "\"\""))
}

fn is_db_secret_column(column: &str) -> bool {
    let lower = column.to_ascii_lowercase();
    matches!(lower.as_str(), "token" | "password" | "secret" | "cookie" | "api_key")
        || ["_token", "token_hash", "_secret", "_password", "_cookie", "_api_key"].iter().any(|s| lower.ends_with(s))
}

enum ColumnMask {
    Json,
    Secret,
    Content,
    ShareLinks,
}

fn column_mask(column: &str, redact_content: bool) -> Option<ColumnMask> {
    if column.ends_with("_json") {
        Some(ColumnMask::Json)
    } else if is_db_secret_column(column) {
        Some(ColumnMask::Secret)
    } else if redact_content && is_content_key(column) {
        Some(ColumnMask::Content)
    } else {
        Some(ColumnMask::ShareLinks)
    }
}

impl ColumnMask {
    fn apply(&self, value: &str, redact_content: bool) -> String {
        match self {
            ColumnMask::Json => match serde_json::from_str::<Value>(value) {
                Ok(v) => {
                    let masked = redact_json(&mut Placeholders::raw(), v, redact_content);
                    serde_json::to_string(&masked).unwrap_or_else(|_| value.to_string())
                }
                Err(_) if redact_content => serde_json::to_string(&Value::String(content_digest(value))).unwrap_or_default(),
                Err(_) => value.to_string(),
            },
            ColumnMask::Secret => format!("<sha256:{}>", sha256_hex(value.as_bytes())),
            ColumnMask::Content => content_digest(value),
            ColumnMask::ShareLinks => mask_share_tokens(value).into_owned(),
        }
    }
}

async fn build_snapshot(pool: &SqlitePool, tmp: &Path, redact_content: bool) -> anyhow::Result<()> {
    let target = tmp.to_str().context("golden bundle path is not UTF-8")?;
    sqlx::query("VACUUM INTO ?1").bind(target).execute(pool).await?;
    let opts = SqliteConnectOptions::new()
        .filename(tmp)
        .journal_mode(SqliteJournalMode::Delete)
        .foreign_keys(false)
        .pragma("secure_delete", "ON");
    let masked = SqlitePoolOptions::new().max_connections(1).connect_with(opts).await?;
    let result = async {
        mask_all(&masked, redact_content).await?;
        sqlx::query("VACUUM").execute(&masked).await?;
        anyhow::Ok(())
    }
    .await;
    masked.close().await;
    result
}

async fn mask_all(pool: &SqlitePool, redact_content: bool) -> anyhow::Result<()> {
    let mut tx = pool.begin().await?;
    let tables: Vec<String> =
        sqlx::query_scalar("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").fetch_all(&mut *tx).await?;
    for table in tables {
        let columns: Vec<String> = sqlx::query_scalar("SELECT name FROM pragma_table_info(?1)").bind(table.clone()).fetch_all(&mut *tx).await?;
        let plan: Vec<(String, ColumnMask)> = columns.into_iter().filter_map(|c| column_mask(&c, redact_content).map(|m| (c, m))).collect();
        if plan.is_empty() {
            continue;
        }
        let select_cols: Vec<String> = plan.iter().map(|(c, _)| format!("CAST({} AS TEXT)", quote_ident(c))).collect();
        let select = format!("SELECT rowid, {} FROM {}", select_cols.join(", "), quote_ident(&table));
        let rows = sqlx::query(&select)
            .fetch_all(&mut *tx)
            .await
            .with_context(|| format!("golden snapshot: table {table} has no rowid to mask by"))?;
        for row in rows {
            let rowid: i64 = row.try_get(0)?;
            let mut updates: Vec<(usize, String)> = Vec::new();
            for (i, (_, mask)) in plan.iter().enumerate() {
                let value: Option<String> = match row.try_get(i + 1) {
                    Ok(v) => v,
                    Err(_) if matches!(mask, ColumnMask::ShareLinks) => continue,
                    Err(e) => return Err(e.into()),
                };
                let Some(value) = value else {
                    continue;
                };
                let masked = mask_share_tokens(&mask.apply(&value, redact_content)).into_owned();
                if masked != value {
                    updates.push((i, masked));
                }
            }
            if updates.is_empty() {
                continue;
            }
            let sets: Vec<String> = updates.iter().map(|(i, _)| format!("{} = ?", quote_ident(&plan[*i].0))).collect();
            let update = format!("UPDATE {} SET {} WHERE rowid = ?", quote_ident(&table), sets.join(", "));
            let mut query = sqlx::query(&update);
            for (_, value) in &updates {
                query = query.bind(value.clone());
            }
            query.bind(rowid).execute(&mut *tx).await?;
        }
    }
    tx.commit().await?;
    Ok(())
}

#[derive(Clone, Copy)]
enum BodyCapture<'a> {
    Bytes(&'a [u8]),
    Omitted(&'static str),
}

fn capture_to_value(ph: &mut Placeholders, cap: BodyCapture<'_>, redact_content: bool) -> Value {
    match cap {
        BodyCapture::Omitted(reason) => json!({ "omitted": true, "reason": reason }),
        BodyCapture::Bytes(bytes) => redact_body(ph, bytes, redact_content),
    }
}

pub async fn http_middleware(State(rec): State<Arc<GoldenRecorder>>, req: Request, next: Next) -> Response {
    if is_websocket_upgrade(req.headers()) {
        return next.run(req).await;
    }
    let method = req.method().as_str().to_string();
    let path = req.uri().path().to_string();
    let query = req.uri().query().map(str::to_string);
    let req_headers = req.headers().clone();

    let (req_to_run, req_tap) = if content_len_exceeds(&req_headers, MAX_BODY_BYTES) {
        (req, None)
    } else {
        let (parts, body) = req.into_parts();
        let (body, tap) = ReqTee::wrap(body, MAX_BODY_BYTES);
        (Request::from_parts(parts, body), Some(tap))
    };

    let res = next.run(req_to_run).await;
    let status = res.status().as_u16();
    let res_headers = res.headers().clone();
    let req_seen = req_tap.as_ref().map(|t| std::mem::take(&mut *lock_tap(t)));

    if status == StatusCode::SWITCHING_PROTOCOLS.as_u16() || is_event_stream(&res_headers) || content_len_exceeds(&res_headers, MAX_BODY_BYTES) {
        let reason = if is_event_stream(&res_headers) || status == 101 { "stream" } else { "too_large" };
        rec.record_http(&HttpCall {
            method: &method,
            path: &path,
            query: query.as_deref(),
            req_headers: &req_headers,
            req_body: req_capture(&req_seen),
            status,
            res_headers: &res_headers,
            res_body: BodyCapture::Omitted(reason),
        });
        if reason == "stream" && status != StatusCode::SWITCHING_PROTOCOLS.as_u16() && rec.trace_on() {
            return trace_sse(rec, method, path, res);
        }
        return res;
    }

    let (res_parts, res_body) = res.into_parts();
    let call = PendingCall { method, path, query, req_headers, req_seen, status, res_headers };
    Response::from_parts(res_parts, ResTee::wrap(res_body, MAX_BODY_BYTES, rec, call))
}

#[derive(Default)]
enum ReqState {
    #[default]
    Reading,
    Done,
    TooLarge,
    Failed,
}

#[derive(Default)]
struct ReqSeen {
    buf: Vec<u8>,
    state: ReqState,
}

impl ReqSeen {
    fn capture(&self) -> BodyCapture<'_> {
        match self.state {
            ReqState::Done => BodyCapture::Bytes(&self.buf),
            ReqState::TooLarge => BodyCapture::Omitted("too_large"),
            ReqState::Failed => BodyCapture::Omitted("body_error"),
            ReqState::Reading => BodyCapture::Omitted("unread"),
        }
    }
}

fn lock_tap(tap: &Mutex<ReqSeen>) -> MutexGuard<'_, ReqSeen> {
    tap.lock().unwrap_or_else(|e| e.into_inner())
}

struct ReqTee {
    inner: Body,
    max: usize,
    seen: Arc<Mutex<ReqSeen>>,
}

impl ReqTee {
    fn wrap(inner: Body, max: usize) -> (Body, Arc<Mutex<ReqSeen>>) {
        let state = if inner.is_end_stream() { ReqState::Done } else { ReqState::Reading };
        let seen = Arc::new(Mutex::new(ReqSeen { buf: Vec::new(), state }));
        (Body::new(ReqTee { inner, max, seen: seen.clone() }), seen)
    }
}

impl http_body::Body for ReqTee {
    type Data = Bytes;
    type Error = axum::Error;

    fn poll_frame(mut self: std::pin::Pin<&mut Self>, cx: &mut std::task::Context<'_>) -> std::task::Poll<Option<Result<Frame<Bytes>, axum::Error>>> {
        let polled = std::pin::Pin::new(&mut self.inner).poll_frame(cx);
        if let std::task::Poll::Ready(item) = &polled {
            let ended = self.inner.is_end_stream();
            let mut seen = lock_tap(&self.seen);
            if matches!(seen.state, ReqState::Reading) {
                match item {
                    Some(Ok(frame)) => {
                        if let Some(data) = frame.data_ref() {
                            if seen.buf.len() + data.len() <= self.max {
                                seen.buf.extend_from_slice(data);
                            } else {
                                seen.buf = Vec::new();
                                seen.state = ReqState::TooLarge;
                            }
                        }
                        if ended && matches!(seen.state, ReqState::Reading) {
                            seen.state = ReqState::Done;
                        }
                    }
                    Some(Err(_)) => seen.state = ReqState::Failed,
                    None => seen.state = ReqState::Done,
                }
            }
        }
        polled
    }

    fn is_end_stream(&self) -> bool {
        self.inner.is_end_stream()
    }

    fn size_hint(&self) -> SizeHint {
        self.inner.size_hint()
    }
}

fn req_capture(seen: &Option<ReqSeen>) -> BodyCapture<'_> {
    match seen {
        None => BodyCapture::Omitted("too_large"),
        Some(seen) => seen.capture(),
    }
}

struct PendingCall {
    method: String,
    path: String,
    query: Option<String>,
    req_headers: HeaderMap,
    req_seen: Option<ReqSeen>,
    status: u16,
    res_headers: HeaderMap,
}

struct ResTee {
    inner: Body,
    max: usize,
    buf: Vec<u8>,
    rec: Arc<GoldenRecorder>,
    call: Option<PendingCall>,
}

impl ResTee {
    fn wrap(inner: Body, max: usize, rec: Arc<GoldenRecorder>, call: PendingCall) -> Body {
        let mut tee = ResTee { inner, max, buf: Vec::new(), rec, call: Some(call) };
        if tee.inner.is_end_stream() {
            tee.finish(None);
        }
        Body::new(tee)
    }

    fn finish(&mut self, omitted: Option<&'static str>) {
        let Some(call) = self.call.take() else {
            return;
        };
        let buf = std::mem::take(&mut self.buf);
        self.rec.record_http(&HttpCall {
            method: &call.method,
            path: &call.path,
            query: call.query.as_deref(),
            req_headers: &call.req_headers,
            req_body: req_capture(&call.req_seen),
            status: call.status,
            res_headers: &call.res_headers,
            res_body: match omitted {
                Some(reason) => BodyCapture::Omitted(reason),
                None => BodyCapture::Bytes(&buf),
            },
        });
    }
}

impl http_body::Body for ResTee {
    type Data = Bytes;
    type Error = axum::Error;

    fn poll_frame(mut self: std::pin::Pin<&mut Self>, cx: &mut std::task::Context<'_>) -> std::task::Poll<Option<Result<Frame<Bytes>, axum::Error>>> {
        let polled = std::pin::Pin::new(&mut self.inner).poll_frame(cx);
        if let std::task::Poll::Ready(item) = &polled {
            match item {
                Some(Ok(frame)) => {
                    if let Some(data) = frame.data_ref() {
                        if self.call.is_some() && self.buf.len() + data.len() > self.max {
                            self.finish(Some("too_large"));
                        } else if self.call.is_some() {
                            self.buf.extend_from_slice(data);
                        }
                    }
                    if self.inner.is_end_stream() {
                        self.finish(None);
                    }
                }
                Some(Err(_)) => self.finish(Some("body_error")),
                None => self.finish(None),
            }
        }
        polled
    }

    fn is_end_stream(&self) -> bool {
        self.inner.is_end_stream()
    }

    fn size_hint(&self) -> SizeHint {
        self.inner.size_hint()
    }
}

impl Drop for ResTee {
    fn drop(&mut self) {
        self.finish(Some("incomplete"));
    }
}

fn trace_sse(rec: Arc<GoldenRecorder>, method: String, path: String, res: Response) -> Response {
    let (parts, body) = res.into_parts();
    let mut tap = SseTap::new(rec, method, path);
    let body = body.map_frame(move |frame| {
        if let Some(chunk) = frame.data_ref() {
            tap.feed(chunk);
        }
        frame
    });
    Response::from_parts(parts, Body::new(body))
}

struct SseTap {
    rec: Arc<GoldenRecorder>,
    method: String,
    path: String,
    pending: Vec<u8>,
    skipping: bool,
}

impl SseTap {
    fn new(rec: Arc<GoldenRecorder>, method: String, path: String) -> Self {
        SseTap { rec, method, path, pending: Vec::new(), skipping: false }
    }

    fn feed(&mut self, chunk: &[u8]) {
        let mut ready: Vec<u8> = Vec::new();
        let mut rest = chunk;
        while !rest.is_empty() {
            let (seg, ended, next) = match rest.iter().position(|b| *b == b'\n') {
                Some(i) => (&rest[..i], true, &rest[i + 1..]),
                None => (rest, false, &rest[rest.len()..]),
            };
            rest = next;
            if self.skipping {
                self.skipping = !ended;
                continue;
            }
            if self.pending.len() + seg.len() > MAX_SSE_PENDING_BYTES {
                self.flush(&mut ready);
                self.pending = Vec::new();
                self.skipping = !ended;
                self.rec.record_sse(&self.method, &self.path, None);
                continue;
            }
            self.pending.extend_from_slice(seg);
            if ended {
                ready.append(&mut self.pending);
                ready.push(b'\n');
            }
        }
        self.flush(&mut ready);
    }

    fn flush(&self, ready: &mut Vec<u8>) {
        if let Some((_, lines)) = ready.split_last() {
            self.emit(lines);
        }
        ready.clear();
    }

    fn emit(&self, bytes: &[u8]) {
        self.rec.record_sse(&self.method, &self.path, Some(&String::from_utf8_lossy(bytes)));
    }
}

impl Drop for SseTap {
    fn drop(&mut self) {
        if !self.pending.is_empty() {
            let rest = std::mem::take(&mut self.pending);
            self.emit(&rest);
        }
    }
}

fn sse_lines(ph: &mut Placeholders, text: &str, redact_content: bool) -> Value {
    let lines = text
        .split('\n')
        .map(|raw| {
            let line = raw.strip_suffix('\r').unwrap_or(raw);
            match line.split_once(':') {
                Some(("data", v)) => json!({ "data": redact_text_or_json(ph, v.strip_prefix(' ').unwrap_or(v), redact_content) }),
                Some((field @ ("event" | "id" | "retry"), v)) => {
                    let mut m = serde_json::Map::new();
                    m.insert(field.to_string(), Value::String(normalize_str(ph, v.strip_prefix(' ').unwrap_or(v))));
                    Value::Object(m)
                }
                _ if line.is_empty() => Value::String(String::new()),
                _ if redact_content => Value::String(content_digest(line)),
                _ => Value::String(normalize_str(ph, line)),
            }
        })
        .collect();
    Value::Array(lines)
}

const SHARE_TOKEN_LEN: usize = 43;

fn next_share_marker(s: &str) -> Option<(usize, usize)> {
    ["/s/", "%2Fs%2F", "%2fs%2f", "%2Fs%2f", "%2fs%2F"].iter().filter_map(|m| s.find(m).map(|i| (i, m.len()))).min()
}

fn mask_share_tokens(s: &str) -> std::borrow::Cow<'_, str> {
    if next_share_marker(s).is_none() {
        return std::borrow::Cow::Borrowed(s);
    }
    let mut out = String::with_capacity(s.len());
    let mut rest = s;
    let mut at_start = true;
    while let Some((idx, marker)) = next_share_marker(rest) {
        let head = idx + marker;
        out.push_str(&rest[..head]);
        let tail = &rest[head..];
        let run = tail.bytes().take_while(|b| b.is_ascii_alphanumeric() || *b == b'-' || *b == b'_').count();
        if run > 0 && ((at_start && idx == 0) || run == SHARE_TOKEN_LEN) {
            let hash = sha256_hex(&tail.as_bytes()[..run]);
            out.push_str(&format!("<sha256:{}>", sha256_hex(hash.as_bytes())));
        } else {
            out.push_str(&tail[..run]);
        }
        rest = &tail[run..];
        at_start = false;
    }
    out.push_str(rest);
    std::borrow::Cow::Owned(out)
}

fn is_websocket_upgrade(headers: &HeaderMap) -> bool {
    headers
        .get(header::UPGRADE)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.eq_ignore_ascii_case("websocket"))
}

fn is_event_stream(headers: &HeaderMap) -> bool {
    headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.to_ascii_lowercase().contains("text/event-stream"))
}

fn content_len_exceeds(headers: &HeaderMap, max: usize) -> bool {
    headers
        .get(header::CONTENT_LENGTH)
        .and_then(|v| v.to_str().ok())
        .and_then(|s| s.parse::<usize>().ok())
        .is_some_and(|n| n > max)
}

fn env_non_empty(name: &str) -> Option<String> {
    let val = std::env::var_os(name)?;
    let s = val.to_string_lossy();
    non_empty_str(&s)
}

fn non_empty_str(s: &str) -> Option<String> {
    let t = s.trim();
    if t.is_empty() { None } else { Some(t.to_string()) }
}

fn env_bool(name: &str) -> Option<bool> {
    let val = std::env::var_os(name)?;
    match val.to_string_lossy().trim().to_ascii_lowercase().as_str() {
        "1" | "true" | "yes" | "on" => Some(true),
        "0" | "false" | "no" | "off" => Some(false),
        _ => None,
    }
}

fn create_private_dir(dir: &Path) -> std::io::Result<()> {
    fs::create_dir_all(dir)?;
    restrict_dir(dir);
    Ok(())
}

#[cfg(unix)]
fn restrict_dir(dir: &Path) {
    use std::os::unix::fs::PermissionsExt;
    let _ = fs::set_permissions(dir, fs::Permissions::from_mode(0o700));
}

#[cfg(not(unix))]
fn restrict_dir(_dir: &Path) {}

#[cfg(unix)]
fn restrict_file(path: &Path) {
    use std::os::unix::fs::PermissionsExt;
    let _ = fs::set_permissions(path, fs::Permissions::from_mode(0o600));
}

#[cfg(not(unix))]
fn restrict_file(_path: &Path) {}

fn append_jsonl(path: &Path, value: &Value) -> std::io::Result<()> {
    if let Some(parent) = path.parent() {
        create_private_dir(parent)?;
    }
    let mut line = mask_share_tokens(&serde_json::to_string(value).map_err(std::io::Error::other)?).into_owned();
    line.push('\n');
    let mut opts = OpenOptions::new();
    opts.create(true).append(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    let mut file = opts.open(path)?;
    file.write_all(line.as_bytes())
}

fn is_sensitive_key(key: &str) -> bool {
    let lower = key.to_ascii_lowercase();
    matches!(lower.as_str(), "authorization" | "cookie" | "set-cookie" | "token" | "secret" | "password" | "key" | "api_key" | "api-key")
        || ["_token", "-token", "_secret", "-secret", "_password", "-password", "_key", "-key", "_cookie", "token_hash"]
            .iter()
            .any(|s| lower.ends_with(s))
}

fn is_content_key(key: &str) -> bool {
    matches!(
        key.to_ascii_lowercase().as_str(),
        "content"
            | "prompt"
            | "prompt_text"
            | "text"
            | "body"
            | "message"
            | "summary"
            | "transcript"
            | "reply"
            | "last_message"
            | "last_assistant_message"
            | "last-assistant-message"
            | "tool_input"
            | "tool_response"
            | "input-messages"
            | "input_messages"
            | "final_text"
            | "outcome_summary"
    )
}

fn is_epoch_key(key: &str) -> bool {
    let lower = key.to_ascii_lowercase();
    lower.ends_with("_at") || matches!(lower.as_str(), "timestamp" | "modified" | "created" | "updated" | "expires_at" | "resets_at")
}

fn sha256_hex(bytes: &[u8]) -> String {
    Sha256::digest(bytes).iter().map(|b| format!("{b:02x}")).collect()
}

fn sha256_prefix(bytes: &[u8]) -> String {
    sha256_hex(bytes)[..16].to_string()
}

fn content_digest(s: &str) -> String {
    format!("<redacted:len={}:sha256={}>", s.len(), sha256_prefix(s.as_bytes()))
}

fn digest_value(v: Value) -> Value {
    match v {
        Value::Null => Value::Null,
        Value::String(s) => Value::String(content_digest(&s)),
        other => Value::String(content_digest(&other.to_string())),
    }
}

fn redact_headers(ph: &mut Placeholders, headers: &HeaderMap) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
    for (k, v) in headers {
        let name = k.as_str().to_ascii_lowercase();
        let val = if is_sensitive_key(&name) {
            REDACTED.to_string()
        } else {
            normalize_str(ph, &mask_share_tokens(v.to_str().unwrap_or("")))
        };
        out.insert(name, val);
    }
    out
}

fn redact_query(ph: &mut Placeholders, query: &str) -> String {
    query
        .split('&')
        .map(|pair| match pair.split_once('=') {
            Some((k, _)) if is_sensitive_key(k) => format!("{k}={REDACTED}"),
            Some((k, v)) => format!("{k}={}", normalize_str(ph, &mask_share_tokens(v))),
            None => normalize_str(ph, pair),
        })
        .collect::<Vec<_>>()
        .join("&")
}

fn redact_body(ph: &mut Placeholders, bytes: &[u8], redact_content: bool) -> Value {
    if bytes.is_empty() {
        return Value::Null;
    }
    match std::str::from_utf8(bytes) {
        Ok(s) => redact_text_or_json(ph, s, redact_content),
        Err(_) => json!({ "binary": true, "len": bytes.len(), "sha256": sha256_prefix(bytes) }),
    }
}

fn redact_text_or_json(ph: &mut Placeholders, s: &str, redact_content: bool) -> Value {
    if s.is_empty() {
        return Value::Null;
    }
    if let Ok(v) = serde_json::from_str::<Value>(s) {
        return redact_json(ph, v, redact_content);
    }
    if redact_content {
        Value::String(content_digest(s))
    } else {
        Value::String(normalize_str(ph, s))
    }
}

fn redact_json(ph: &mut Placeholders, v: Value, redact_content: bool) -> Value {
    match v {
        Value::Object(map) => {
            let mut out = serde_json::Map::with_capacity(map.len());
            for (k, val) in map {
                let next = if is_sensitive_key(&k) {
                    Value::String(REDACTED.to_string())
                } else if redact_content && is_content_key(&k) {
                    digest_value(val)
                } else if is_epoch_key(&k) && !ph.raw {
                    match val.as_i64() {
                        Some(n) if n >= 1_500_000_000 => Value::String(ph.epoch(n)),
                        _ => redact_json(ph, val, redact_content),
                    }
                } else {
                    redact_json(ph, val, redact_content)
                };
                out.insert(k, next);
            }
            Value::Object(out)
        }
        Value::Array(arr) => Value::Array(arr.into_iter().map(|x| redact_json(ph, x, redact_content)).collect()),
        Value::String(s) => Value::String(normalize_str(ph, &s)),
        other => other,
    }
}

fn normalize_str(ph: &mut Placeholders, s: &str) -> String {
    let bytes = s.as_bytes();
    let mut out = String::with_capacity(s.len());
    let mut i = 0;
    while i < bytes.len() {
        if let Some(len) = match_rfc3339(bytes, i) {
            out.push_str(&ph.timestamp(&s[i..i + len]));
            i += len;
            continue;
        }
        if is_ulid_at(bytes, i) {
            out.push_str(&ph.ulid(&s[i..i + 26]));
            i += 26;
            continue;
        }
        let ch = s[i..].chars().next().unwrap();
        out.push(ch);
        i += ch.len_utf8();
    }
    out
}

fn is_boundary(bytes: &[u8], idx: usize) -> bool {
    idx == 0 || idx >= bytes.len() || !bytes[idx].is_ascii_alphanumeric()
}

fn is_crockford_upper(b: u8) -> bool {
    matches!(b, b'0'..=b'9' | b'A'..=b'H' | b'J'..=b'K' | b'M'..=b'N' | b'P'..=b'T' | b'V'..=b'Z')
}

fn is_ulid_at(bytes: &[u8], i: usize) -> bool {
    if i + 26 > bytes.len() {
        return false;
    }
    if i > 0 && bytes[i - 1].is_ascii_alphanumeric() {
        return false;
    }
    if i + 26 < bytes.len() && bytes[i + 26].is_ascii_alphanumeric() {
        return false;
    }
    if !matches!(bytes[i], b'0'..=b'7') {
        return false;
    }
    let slice = &bytes[i..i + 26];
    let mut has_alpha = false;
    let mut has_digit = false;
    for &b in slice {
        if !is_crockford_upper(b) {
            return false;
        }
        if b.is_ascii_alphabetic() {
            has_alpha = true;
        } else {
            has_digit = true;
        }
    }
    has_alpha && has_digit
}

fn match_rfc3339(bytes: &[u8], i: usize) -> Option<usize> {
    if i + 20 > bytes.len() {
        return None;
    }
    if i > 0 && bytes[i - 1].is_ascii_alphanumeric() {
        return None;
    }
    let d = |idx: usize| bytes[i + idx].is_ascii_digit();
    if !(d(0) && d(1) && d(2) && d(3)
        && bytes[i + 4] == b'-'
        && d(5) && d(6)
        && bytes[i + 7] == b'-'
        && d(8) && d(9)
        && matches!(bytes[i + 10], b'T' | b't')
        && d(11) && d(12)
        && bytes[i + 13] == b':'
        && d(14) && d(15)
        && bytes[i + 16] == b':'
        && d(17) && d(18))
    {
        return None;
    }
    let mut pos = i + 19;
    if pos < bytes.len() && bytes[pos] == b'.' {
        pos += 1;
        let start = pos;
        while pos < bytes.len() && bytes[pos].is_ascii_digit() {
            pos += 1;
        }
        if pos == start {
            return None;
        }
    }
    if pos >= bytes.len() {
        return None;
    }
    if matches!(bytes[pos], b'Z' | b'z') {
        pos += 1;
    } else if matches!(bytes[pos], b'+' | b'-') && pos + 6 <= bytes.len() {
        if bytes[pos + 1].is_ascii_digit()
            && bytes[pos + 2].is_ascii_digit()
            && bytes[pos + 3] == b':'
            && bytes[pos + 4].is_ascii_digit()
            && bytes[pos + 5].is_ascii_digit()
        {
            pos += 6;
        } else {
            return None;
        }
    } else {
        return None;
    }
    if is_boundary(bytes, pos) { Some(pos - i) } else { None }
}

#[cfg(test)]
mod tests {
    use super::*;
    use futures::StreamExt;
    use http_body_util::{BodyStream, StreamBody};
    use axum::routing::{get, post};
    use axum::Router;
    use sqlx::sqlite::SqliteConnectOptions;

    fn temp_dir(tag: &str) -> PathBuf {
        let p = crate::test_dirs::scratch_dir(&format!("am-golden-test-{tag}"));
        let _ = fs::remove_dir_all(&p);
        p
    }

    async fn spawn(app: Router) -> (String, tokio::task::JoinHandle<()>) {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let handle = tokio::spawn(async move {
            let _ = axum::serve(listener, app).await;
        });
        (format!("http://{addr}"), handle)
    }

    fn read_lines(path: &Path) -> Vec<Value> {
        fs::read_to_string(path).unwrap().lines().map(|l| serde_json::from_str(l).unwrap()).collect()
    }

    async fn test_pool(path: &Path) -> SqlitePool {
        let opts = SqliteConnectOptions::new().filename(path).create_if_missing(true);
        SqlitePoolOptions::new().max_connections(1).connect_with(opts).await.unwrap()
    }

    fn armed(rec: Arc<GoldenRecorder>) -> Arc<GoldenRecorder> {
        rec.armed.store(true, Ordering::Release);
        rec
    }

    fn file_names(dir: &Path) -> Vec<String> {
        let mut names: Vec<String> = fs::read_dir(dir).unwrap().map(|e| e.unwrap().file_name().to_string_lossy().into_owned()).collect();
        names.sort();
        names
    }

    #[test]
    fn disabled_by_default_produces_no_recorder() {
        let cfg = am_config::GoldenCfg::default();
        assert!(cfg.is_default());
        assert!(cfg.record_dir.is_none());
        assert!(cfg.redact_content);
        if std::env::var_os(ENV_RECORD_DIR).is_none() {
            assert!(GoldenRecorder::from_cfg(&cfg).is_none());
            assert!(GoldenRecorder::from_env().is_none());
        }
    }

    #[tokio::test]
    async fn disabled_router_writes_nothing_and_preserves_response() {
        let dir = temp_dir("disabled");
        let app = Router::new().route("/ping", get(|| async { (StatusCode::OK, r#"{"ok":true}"#) }));
        let (base, handle) = spawn(app).await;
        let res = reqwest::get(format!("{base}/ping")).await.unwrap();
        assert_eq!(res.status(), StatusCode::OK);
        assert_eq!(res.text().await.unwrap(), r#"{"ok":true}"#);
        handle.abort();
        assert!(!dir.exists());
    }

    #[tokio::test]
    async fn http_middleware_redacts_secrets_content_and_stabilizes_ulids_and_timestamps() {
        let dir = temp_dir("http");
        let rec = GoldenRecorder::new(dir.clone(), true);
        let bot_id = "01M980P9VF5M7PHQPFXGS57MA8";
        let turn_id = "01M980P9VF5M7PHQPFXGS57MA9";
        let ts = "2026-12-07T10:24:32.123Z";

        let app = Router::new()
            .route(
                "/api/bots/{id}/send",
                post(move |body: String| async move {
                    let _ = body;
                    let resp = json!({
                        "bot_id": bot_id,
                        "turn_id": turn_id,
                        "created_at": ts,
                        "expires_at": 1796635862,
                        "hook_token": "super-secret-hook",
                        "nested": { "api_key": "sk-123", "content": "assistant reply body" },
                    });
                    (
                        StatusCode::OK,
                        [(header::SET_COOKIE, "session=abc123; HttpOnly"), (header::CONTENT_TYPE, "application/json")],
                        resp.to_string(),
                    )
                }),
            )
            .layer(axum::middleware::from_fn_with_state(rec.clone(), http_middleware));

        let (base, handle) = spawn(app).await;
        let req_body = json!({
            "bot_id": bot_id,
            "sent_at": ts,
            "password": "hunter2",
            "client_secret": "s3cr3t",
            "prompt": "hello secret user prompt",
        })
        .to_string();

        let res = reqwest::Client::new()
            .post(format!("{base}/api/bots/{bot_id}/send?token=tok123&bot={bot_id}"))
            .header("X-AM-Bot-Token", "bot-tok-xyz")
            .header(header::AUTHORIZATION, "Bearer ui-tok-xyz")
            .header(header::COOKIE, "am_session=xyz")
            .header(header::CONTENT_TYPE, "application/json")
            .body(req_body)
            .send()
            .await
            .unwrap();

        assert_eq!(res.status(), StatusCode::OK);
        let raw_json: Value = res.json().await.unwrap();
        handle.abort();
        assert_eq!(raw_json["bot_id"], bot_id);
        assert_eq!(raw_json["hook_token"], "super-secret-hook");

        let recorded = fs::read_to_string(dir.join("http.jsonl")).unwrap();
        let entry: Value = serde_json::from_str(recorded.trim()).unwrap();
        assert_eq!(entry["kind"], "http");
        assert_eq!(entry["method"], "POST");
        assert_eq!(entry["status"], 200);
        assert_eq!(entry["path"], "/api/bots/<ULID_1>/send");
        assert_eq!(entry["query"], "token=[REDACTED]&bot=<ULID_1>");
        assert_eq!(entry["req_headers"]["x-am-bot-token"], REDACTED);
        assert_eq!(entry["req_headers"]["authorization"], REDACTED);
        assert_eq!(entry["req_headers"]["cookie"], REDACTED);
        assert_eq!(entry["res_headers"]["set-cookie"], REDACTED);
        assert_eq!(entry["req_body"]["bot_id"], "<ULID_1>");
        assert_eq!(entry["req_body"]["sent_at"], "<TS_1>");
        assert_eq!(entry["req_body"]["password"], REDACTED);
        assert_eq!(entry["req_body"]["client_secret"], REDACTED);
        let prompt_val = entry["req_body"]["prompt"].as_str().unwrap();
        assert!(prompt_val.starts_with("<redacted:len=24:sha256="), "got {prompt_val}");
        assert_eq!(entry["res_body"]["bot_id"], "<ULID_1>");
        assert_eq!(entry["res_body"]["turn_id"], "<ULID_2>");
        assert_eq!(entry["res_body"]["created_at"], "<TS_1>");
        assert_eq!(entry["res_body"]["expires_at"], "<EPOCH_1>");
        assert_eq!(entry["res_body"]["hook_token"], REDACTED);
        assert_eq!(entry["res_body"]["nested"]["api_key"], REDACTED);
        assert!(entry["res_body"]["nested"]["content"].as_str().unwrap().starts_with("<redacted:len=20:sha256="));

        let _ = fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn sse_response_is_not_buffered_and_marked_stream() {
        let dir = temp_dir("sse");
        let rec = GoldenRecorder::new(dir.clone(), true);
        let app = Router::new()
            .route("/stream", get(|| async { (StatusCode::OK, [(header::CONTENT_TYPE, "text/event-stream")], "data: hi\n\n") }))
            .layer(axum::middleware::from_fn_with_state(rec, http_middleware));

        let (base, handle) = spawn(app).await;
        let res = reqwest::get(format!("{base}/stream")).await.unwrap();
        assert_eq!(res.status(), StatusCode::OK);
        assert_eq!(res.text().await.unwrap(), "data: hi\n\n");
        handle.abort();
        let recorded = fs::read_to_string(dir.join("http.jsonl")).unwrap();
        let entry: Value = serde_json::from_str(recorded.trim()).unwrap();
        assert_eq!(entry["res_body"]["omitted"], true);
        assert_eq!(entry["res_body"]["reason"], "stream");
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn redact_content_false_keeps_message_body_while_normalizing_ids_and_timestamps() {
        let dir = temp_dir("nocontentredact");
        let rec = GoldenRecorder::new(dir.clone(), false);
        let stdin = r#"{"bot_id":"01M980P9VF5M7PHQPFXGS57MA8","content":"hi 01M980P9VF5M7PHQPFXGS57MA8 at 2026-12-07T10:24:32Z","token":"secret"}"#;
        let stdout = r#"{"decision":"allow"}"#;
        rec.record_hook("claude", "Stop", "01M980P9VF5M7PHQPFXGS57MA8", stdin, stdout, 0);

        let recorded = fs::read_to_string(dir.join("hook.jsonl")).unwrap();
        let entry: Value = serde_json::from_str(recorded.trim()).unwrap();
        assert_eq!(entry["kind"], "hook");
        assert_eq!(entry["provider"], "claude");
        assert_eq!(entry["event"], "Stop");
        assert_eq!(entry["bot"], "<ULID_1>");
        assert_eq!(entry["stdin"]["bot_id"], "<ULID_1>");
        assert_eq!(entry["stdin"]["content"], "hi <ULID_1> at <TS_1>");
        assert_eq!(entry["stdin"]["token"], REDACTED);
        assert_eq!(entry["stdout"]["decision"], "allow");
        assert_eq!(entry["exit_code"], 0);
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn disabled_trace_writes_nothing_and_keeps_p1_files() {
        let dir = temp_dir("trace-off");
        let rec = armed(GoldenRecorder::with_trace(dir.clone(), true, false));
        assert!(!rec.trace_enabled());
        rec.record_hook("claude", "Stop", "bot", "{}", "{}", 0);
        rec.record_trace("herdr_read", json!({"result": {"text": "screen"}}));
        assert!(dir.join("hook.jsonl").exists());
        assert!(!dir.join(TRACE_FILE).exists());
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn global_trace_is_a_no_op_until_a_recorder_is_installed() {
        let mut evaluated = false;
        trace("herdr_read", || {
            evaluated = true;
            json!({})
        });
        assert!(!evaluated);
        assert!(trace_recorder().is_none());
        assert!(!install_trace(&GoldenRecorder::with_trace(temp_dir("trace-refused"), true, false)));
        assert!(trace_recorder().is_none());
    }

    #[test]
    fn trace_is_off_by_default_and_follows_the_config_flag() {
        let cfg = am_config::GoldenCfg::default();
        assert!(!cfg.trace);
        assert!(cfg.is_default());
        let on = am_config::GoldenCfg { record_dir: Some("unused".into()), redact_content: true, trace: true };
        assert!(!on.is_default());
        assert!(on.trace);
    }

    #[test]
    fn rpc_bodies_keep_results_and_errors_for_writes_and_reads() {
        let socket = Path::new("/run/herdr.sock");
        let ok = rpc_body(socket, "workspace.create", &json!({"cwd": "/w"}), &Ok(json!({"workspace_id": "w1", "pane_id": "p9"})), true);
        assert_eq!(ok["is_write"], true);
        assert_eq!(ok["ok"], true);
        assert_eq!(ok["result"]["pane_id"], "p9");
        assert_eq!(ok["socket"], "/run/herdr.sock");
        let err = rpc_body(socket, "pane.get", &json!({"pane_id": "p9"}), &Err(anyhow::anyhow!("pane gone")), false);
        assert_eq!(err["is_write"], false);
        assert_eq!(err["ok"], false);
        assert!(err["error"].as_str().unwrap().contains("pane gone"));
        assert!(is_herdr_write("pane.send_text") && is_herdr_write("agent.start") && is_herdr_write("tab.create"));
        assert!(!is_herdr_write("pane.read") && !is_herdr_write("agent.list") && !is_herdr_write("session.snapshot"));
    }

    #[test]
    fn trace_masks_content_and_secrets_when_redacting() {
        let dir = temp_dir("trace-redact");
        let rec = armed(GoldenRecorder::with_trace(dir.clone(), true, true));
        rec.record_trace("herdr_read", json!({"method": "pane.read", "result": {"text": "screen body", "token": "t"}}));
        let lines = read_lines(&dir.join(TRACE_FILE));
        assert_eq!(lines[0]["kind"], "herdr_read");
        assert!(lines[0]["result"]["text"].as_str().unwrap().starts_with("<redacted:len=11:sha256="));
        assert_eq!(lines[0]["result"]["token"], REDACTED);
        assert_eq!(lines[0]["method"], "pane.read");
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn trace_keeps_content_when_not_redacting_but_still_masks_secrets() {
        let dir = temp_dir("trace-raw");
        let rec = armed(GoldenRecorder::with_trace(dir.clone(), false, true));
        rec.record_trace("herdr_read", json!({"result": {"text": "screen body", "token": "t"}}));
        let lines = read_lines(&dir.join(TRACE_FILE));
        assert_eq!(lines[0]["result"]["text"], "screen body");
        assert_eq!(lines[0]["result"]["token"], REDACTED);
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn cli_hook_content_fields_are_digested_in_trace_and_hook_log() {
        let dir = temp_dir("cli-keys");
        let rec = armed(GoldenRecorder::with_trace(dir.clone(), true, true));
        rec.record_trace(
            "ws_out",
            json!({"data": {
                "last_assistant_message": "PLAIN-A",
                "last-assistant-message": "PLAIN-B",
                "tool_input": {"command": "PLAIN-C"},
                "tool_response": ["PLAIN-D"],
                "input-messages": "PLAIN-E",
            }}),
        );
        let text = fs::read_to_string(dir.join(TRACE_FILE)).unwrap();
        for marker in ["PLAIN-A", "PLAIN-B", "PLAIN-C", "PLAIN-D", "PLAIN-E"] {
            assert!(!text.contains(marker), "{marker} leaked into trace");
        }
        rec.record_hook("claude", "Stop", "bot", r#"{"last_assistant_message":"PLAIN-H"}"#, "{}", 0);
        let hook = fs::read_to_string(dir.join("hook.jsonl")).unwrap();
        assert!(!hook.contains("PLAIN-H"));
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn narrowed_sensitive_keys_keep_non_secret_fields() {
        assert!(!is_sensitive_key("keys"));
        assert!(!is_sensitive_key("max_tokens"));
        assert!(is_sensitive_key("api_key"));
        assert!(is_sensitive_key("x-am-bot-token"));
        assert!(is_sensitive_key("HOOK_TOKEN"));
        let mut ph = Placeholders::raw();
        let v = redact_json(&mut ph, json!({"keys": ["Enter"], "max_tokens": 4096}), true);
        assert_eq!(v["keys"][0], "Enter");
        assert_eq!(v["max_tokens"], 4096);
    }

    #[test]
    fn transcript_fields_hash_the_path_and_keep_the_basename() {
        let v = transcript_fields("read_since", "/home/someone/.codex/sessions/rollout-1.jsonl", 7, b"abc");
        let text = v.to_string();
        assert!(!text.contains("/home/someone"));
        assert_eq!(v["file_name"], "rollout-1.jsonl");
        assert_eq!(v["path_sha256"].as_str().unwrap().len(), 64);
        assert_eq!(v["offset"], 7);
    }

    #[tokio::test]
    async fn trace_is_silent_before_arming_and_starts_after_the_init_snapshot() {
        let dir = temp_dir("arm");
        let live_dir = temp_dir("arm-live");
        fs::create_dir_all(&live_dir).unwrap();
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE bots (id TEXT PRIMARY KEY, hook_token TEXT NOT NULL UNIQUE)").execute(&live).await.unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
        rec.record_trace("ws_out", json!({"x": 1}));
        assert!(!dir.join(TRACE_FILE).exists());
        rec.arm_trace(&live).await.unwrap();
        assert!(dir.join(INIT_DB_FILE).exists());
        rec.record_trace("ws_out", json!({"x": 2}));
        let lines = read_lines(&dir.join(TRACE_FILE));
        assert_eq!(lines.len(), 1);
        assert_eq!(lines[0]["x"], 2);
        rec.disarm_trace();
        rec.record_trace("ws_out", json!({"x": 3}));
        assert_eq!(read_lines(&dir.join(TRACE_FILE)).len(), 1);
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[test]
    fn each_boot_gets_its_own_directory_and_hook_children_follow_the_pointer() {
        let base = temp_dir("boots");
        let first = GoldenRecorder::open(base.clone(), true, true);
        let first_dir = first.dir().to_path_buf();
        assert_ne!(first_dir, base);
        first.armed.store(true, Ordering::Release);
        first.record_trace("ws_out", json!({"x": 1}));
        let second = GoldenRecorder::open(base.clone(), true, true);
        assert_ne!(second.dir(), first_dir);
        second.armed.store(true, Ordering::Release);
        second.record_trace("ws_out", json!({"x": 2}));
        assert_eq!(read_lines(&first_dir.join(TRACE_FILE)).len(), 1);
        let second_lines = read_lines(&second.dir().join(TRACE_FILE));
        assert_eq!(second_lines.len(), 1);
        assert_eq!(second_lines[0]["seq"], 1);
        let hook = GoldenRecorder::hook_recorder(base.clone(), true);
        assert_eq!(hook.dir(), second.dir());
        assert!(!hook.trace_enabled());
        let off = GoldenRecorder::open(base.clone(), true, false);
        assert_eq!(off.dir(), base);
        assert!(!base.join(CURRENT_FILE).exists());
        let _ = fs::remove_dir_all(&base);
    }

    #[tokio::test]
    async fn enabled_bundle_has_unified_trace_and_masked_db_snapshots() {
        let dir = temp_dir("trace-bundle");
        let live_dir = temp_dir("trace-bundle-live");
        fs::create_dir_all(&live_dir).unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE bots (id TEXT PRIMARY KEY, hook_token TEXT NOT NULL UNIQUE)").execute(&live).await.unwrap();
        sqlx::query("CREATE TABLE messages (id TEXT PRIMARY KEY, bot_id TEXT NOT NULL REFERENCES bots(id), content TEXT NOT NULL)")
            .execute(&live)
            .await
            .unwrap();
        sqlx::query("INSERT INTO bots VALUES ('b1', 'tok-secret')").execute(&live).await.unwrap();
        sqlx::query("INSERT INTO messages VALUES ('m1', 'b1', 'hello secret prompt')").execute(&live).await.unwrap();

        rec.arm_trace(&live).await.unwrap();
        rec.record_hook("claude", "Stop", "01M980P9VF5M7PHQPFXGS57MA8", r#"{"content":"x"}"#, "{}", 0);
        rec.record_trace("herdr_read", json!({"method": "pane.read", "result": {"text": "screen body"}}));
        rec.record_trace("ws_out", json!({"ws_seq": 1, "event_kind": "turn_updated", "data": {"hook_token": "t"}}));
        rec.record_trace("herdr_write_intent", json!({"method": "pane.send_text", "params": {"pane_id": "p1", "text": "hi"}}));
        rec.snapshot_db(&live, FINAL_DB_FILE).await.unwrap();

        let lines = read_lines(&dir.join(TRACE_FILE));
        let kinds: Vec<&str> = lines.iter().map(|l| l["kind"].as_str().unwrap()).collect();
        assert_eq!(kinds, ["hook", "herdr_read", "ws_out", "herdr_write_intent"]);
        assert!(lines.iter().all(|l| l["ts_ms"].as_u64().is_some() && l["pid"].as_u64().is_some()));
        let seqs: Vec<u64> = lines.iter().map(|l| l["seq"].as_u64().unwrap()).collect();
        assert!(seqs.windows(2).all(|w| w[0] < w[1]));
        assert!(lines[1]["result"]["text"].as_str().unwrap().starts_with("<redacted:len=11:"));
        assert_eq!(lines[2]["data"]["hook_token"], REDACTED);
        assert!(lines[3]["params"]["text"].as_str().unwrap().starts_with("<redacted:len=2:"));
        assert_eq!(lines[3]["params"]["pane_id"], "p1");
        assert_eq!(file_names(&dir), [FINAL_DB_FILE, "hook.jsonl", INIT_DB_FILE, TRACE_FILE]);

        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[tokio::test]
    async fn ids_match_between_trace_and_snapshots_because_both_stay_raw() {
        let dir = temp_dir("ids");
        let live_dir = temp_dir("ids-live");
        fs::create_dir_all(&live_dir).unwrap();
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE bots (id TEXT PRIMARY KEY, hook_token TEXT NOT NULL UNIQUE)").execute(&live).await.unwrap();
        let bot = "01M9AAXRWDJFWGVEC3HKQVN22E";
        sqlx::query("INSERT INTO bots VALUES (?1, 'tok')").bind(bot).execute(&live).await.unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
        rec.arm_trace(&live).await.unwrap();
        rec.record_trace("ws_out", json!({"data": {"bot_id": bot, "at": "2026-12-08T01:02:03Z"}}));
        let trace_text = fs::read_to_string(dir.join(TRACE_FILE)).unwrap();
        assert!(trace_text.contains(bot));
        assert!(!trace_text.contains("<ULID_"));
        let init = test_pool(&dir.join(INIT_DB_FILE)).await;
        let found: String = sqlx::query_scalar("SELECT id FROM bots").fetch_one(&init).await.unwrap();
        assert_eq!(found, bot);
        init.close().await;
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[tokio::test]
    async fn snapshot_files_contain_no_plaintext_and_no_temp_file_is_left() {
        let dir = temp_dir("strings");
        let live_dir = temp_dir("strings-live");
        fs::create_dir_all(&live_dir).unwrap();
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE bots (id TEXT PRIMARY KEY, hook_token TEXT NOT NULL UNIQUE, args_json TEXT NOT NULL)").execute(&live).await.unwrap();
        sqlx::query("CREATE TABLE messages (id TEXT PRIMARY KEY, content TEXT NOT NULL)").execute(&live).await.unwrap();
        sqlx::query("INSERT INTO bots VALUES ('b1', 'TOKEN-PLAINTEXT-7741', ?1)")
            .bind(r#"{"argv":["claude"],"tool_input":{"command":"MARKER-TOOL-9913"}}"#)
            .execute(&live)
            .await
            .unwrap();
        sqlx::query("INSERT INTO messages VALUES ('m1', 'MARKER-CONTENT-5521 command -v claude')").execute(&live).await.unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
        rec.snapshot_db(&live, INIT_DB_FILE).await.unwrap();
        let bytes = fs::read(dir.join(INIT_DB_FILE)).unwrap();
        for marker in [b"TOKEN-PLAINTEXT-7741".as_slice(), b"MARKER-TOOL-9913", b"MARKER-CONTENT-5521", b"command -v claude"] {
            assert!(!bytes.windows(marker.len()).any(|w| w == marker), "plaintext {:?} survived", String::from_utf8_lossy(marker));
        }
        assert_eq!(file_names(&dir), [INIT_DB_FILE]);
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[tokio::test]
    async fn failed_snapshot_leaves_neither_final_nor_temp_file() {
        let dir = temp_dir("fail");
        let live_dir = temp_dir("fail-live");
        fs::create_dir_all(&live_dir).unwrap();
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE guarded (id TEXT PRIMARY KEY, content TEXT NOT NULL CHECK (length(content) < 5))").execute(&live).await.unwrap();
        sqlx::query("INSERT INTO guarded VALUES ('g1', 'abc')").execute(&live).await.unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
        assert!(rec.snapshot_db(&live, FINAL_DB_FILE).await.is_err());
        assert!(file_names(&dir).is_empty());
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[tokio::test]
    async fn json_columns_stay_valid_json_after_masking() {
        let dir = temp_dir("json");
        let live_dir = temp_dir("json-live");
        fs::create_dir_all(&live_dir).unwrap();
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE bots (id TEXT PRIMARY KEY, args_json TEXT NOT NULL, env_json TEXT NOT NULL, raw_json TEXT NOT NULL)")
            .execute(&live)
            .await
            .unwrap();
        sqlx::query("INSERT INTO bots VALUES ('b1', ?1, ?2, 'not json at all')")
            .bind(r#"["claude","--flag"]"#)
            .bind(r#"{"HOOK_TOKEN":"tok-1","PATH":"/usr/bin","max_tokens":4096}"#)
            .execute(&live)
            .await
            .unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
        rec.snapshot_db(&live, INIT_DB_FILE).await.unwrap();
        let snap = test_pool(&dir.join(INIT_DB_FILE)).await;
        let args: String = sqlx::query_scalar("SELECT args_json FROM bots").fetch_one(&snap).await.unwrap();
        assert_eq!(serde_json::from_str::<Value>(&args).unwrap(), json!(["claude", "--flag"]));
        let env: String = sqlx::query_scalar("SELECT env_json FROM bots").fetch_one(&snap).await.unwrap();
        let env: Value = serde_json::from_str(&env).unwrap();
        assert_eq!(env["HOOK_TOKEN"], REDACTED);
        assert_eq!(env["PATH"], "/usr/bin");
        assert_eq!(env["max_tokens"], 4096);
        let raw: String = sqlx::query_scalar("SELECT raw_json FROM bots").fetch_one(&snap).await.unwrap();
        assert!(serde_json::from_str::<Value>(&raw).is_ok());
        snap.close().await;
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[tokio::test]
    async fn unique_secret_hashes_match_between_init_and_final() {
        let dir = temp_dir("hash");
        let live_dir = temp_dir("hash-live");
        fs::create_dir_all(&live_dir).unwrap();
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE bots (id TEXT PRIMARY KEY, hook_token TEXT NOT NULL UNIQUE)").execute(&live).await.unwrap();
        sqlx::query("INSERT INTO bots VALUES ('b1', 'tok-same')").execute(&live).await.unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
        rec.snapshot_db(&live, INIT_DB_FILE).await.unwrap();
        rec.snapshot_db(&live, FINAL_DB_FILE).await.unwrap();
        let mut values = Vec::new();
        for file in [INIT_DB_FILE, FINAL_DB_FILE] {
            let snap = test_pool(&dir.join(file)).await;
            let token: String = sqlx::query_scalar("SELECT hook_token FROM bots").fetch_one(&snap).await.unwrap();
            snap.close().await;
            values.push(token);
        }
        assert_eq!(values[0], values[1]);
        assert_eq!(values[0], format!("<sha256:{}>", sha256_hex(b"tok-same")));
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn bundle_files_are_private_to_the_owner() {
        use std::os::unix::fs::PermissionsExt;
        let dir = temp_dir("perms");
        let live_dir = temp_dir("perms-live");
        fs::create_dir_all(&live_dir).unwrap();
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE t (id TEXT PRIMARY KEY)").execute(&live).await.unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
        rec.snapshot_db(&live, INIT_DB_FILE).await.unwrap();
        rec.record_hook("claude", "Stop", "bot", "{}", "{}", 0);
        let mode = fs::metadata(dir.join(INIT_DB_FILE)).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);
        let hook_mode = fs::metadata(dir.join("hook.jsonl")).unwrap().permissions().mode() & 0o777;
        assert_eq!(hook_mode, 0o600);
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    async fn armed_trace(tag: &str) -> (Arc<GoldenRecorder>, PathBuf, PathBuf, SqlitePool) {
        let dir = temp_dir(tag);
        let live_dir = temp_dir(&format!("{tag}-live"));
        fs::create_dir_all(&live_dir).unwrap();
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE t (id TEXT PRIMARY KEY)").execute(&live).await.unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
        rec.arm_trace(&live).await.unwrap();
        (rec, dir, live_dir, live)
    }

    fn sse_router(rec: Arc<GoldenRecorder>, gate: Arc<Mutex<Option<tokio::sync::oneshot::Receiver<()>>>>, dropped: Arc<Mutex<Option<tokio::sync::oneshot::Sender<()>>>>) -> Router {
        struct OnDrop(Option<tokio::sync::oneshot::Sender<()>>);
        impl Drop for OnDrop {
            fn drop(&mut self) {
                if let Some(tx) = self.0.take() {
                    let _ = tx.send(());
                }
            }
        }
        Router::new()
            .route(
                "/stream",
                get(move || {
                    let gate = gate.lock().unwrap().take();
                    let guard = OnDrop(dropped.lock().unwrap().take());
                    async move {
                        let first = futures::stream::once(async { Ok::<_, std::io::Error>(axum::body::Bytes::from_static(b"event: m\ndata: {\"text\":\"secret words\",\"n\":1}\n\n")) });
                        let second = futures::stream::once(async move {
                            let _guard = guard;
                            match gate {
                                Some(rx) => {
                                    let _ = rx.await;
                                }
                                None => futures::future::pending::<()>().await,
                            }
                            Ok(axum::body::Bytes::from_static(b": ping\n\n"))
                        });
                        (StatusCode::OK, [(header::CONTENT_TYPE, "text/event-stream")], Body::from_stream(first.chain(second)))
                    }
                }),
            )
            .layer(axum::middleware::from_fn_with_state(rec, http_middleware))
    }

    #[tokio::test]
    async fn sse_without_trace_is_passed_through_unwrapped() {
        let dir = temp_dir("sse-plain");
        let rec = GoldenRecorder::new(dir.clone(), true);
        let app = Router::new()
            .route("/stream", get(|| async { (StatusCode::OK, [(header::CONTENT_TYPE, "text/event-stream")], "data: hi\n\n") }))
            .layer(axum::middleware::from_fn_with_state(rec, http_middleware));
        let (base, handle) = spawn(app).await;
        let res = reqwest::get(format!("{base}/stream")).await.unwrap();
        assert_eq!(res.headers().get(header::CONTENT_LENGTH).and_then(|v| v.to_str().ok()), Some("10"));
        assert_eq!(res.text().await.unwrap(), "data: hi\n\n");
        handle.abort();
        assert!(!dir.join(TRACE_FILE).exists());
        let _ = fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn traced_sse_streams_each_chunk_without_buffering_and_redacts_it() {
        let (rec, dir, live_dir, live) = armed_trace("sse-trace").await;
        let (gate_tx, gate_rx) = tokio::sync::oneshot::channel();
        let app = sse_router(rec, Arc::new(Mutex::new(Some(gate_rx))), Arc::new(Mutex::new(None)));
        let (base, handle) = spawn(app).await;
        let mut res = reqwest::get(format!("{base}/stream")).await.unwrap();
        let first = tokio::time::timeout(std::time::Duration::from_secs(5), res.chunk()).await.expect("first event must arrive before the stream ends").unwrap().unwrap();
        assert_eq!(&first[..], b"event: m\ndata: {\"text\":\"secret words\",\"n\":1}\n\n");
        gate_tx.send(()).unwrap();
        let mut rest = Vec::new();
        while let Some(c) = res.chunk().await.unwrap() {
            rest.extend_from_slice(&c);
        }
        assert_eq!(rest, b": ping\n\n");
        handle.abort();
        let text = fs::read_to_string(dir.join(TRACE_FILE)).unwrap();
        assert!(!text.contains("secret words"));
        let sse: Vec<Value> = read_lines(&dir.join(TRACE_FILE)).into_iter().filter(|l| l["kind"] == "sse_out").collect();
        assert_eq!(sse.len(), 2);
        assert_eq!(sse[0]["path"], "/stream");
        assert_eq!(sse[0]["lines"][0]["event"], "m");
        assert!(sse[0]["lines"][1]["data"]["text"].as_str().unwrap().starts_with("<redacted:len=12:sha256="));
        assert_eq!(sse[0]["lines"][1]["data"]["n"], 1);
        assert!(sse[1]["lines"][0].as_str().unwrap().starts_with("<redacted:len=6:sha256="));
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[tokio::test]
    async fn traced_sse_client_disconnect_still_drops_the_upstream_stream() {
        let (rec, dir, live_dir, live) = armed_trace("sse-drop").await;
        let (drop_tx, drop_rx) = tokio::sync::oneshot::channel();
        let app = sse_router(rec, Arc::new(Mutex::new(None)), Arc::new(Mutex::new(Some(drop_tx))));
        let (base, handle) = spawn(app).await;
        let mut res = reqwest::get(format!("{base}/stream")).await.unwrap();
        tokio::time::timeout(std::time::Duration::from_secs(5), res.chunk()).await.unwrap().unwrap().unwrap();
        drop(res);
        tokio::time::timeout(std::time::Duration::from_secs(5), drop_rx).await.expect("upstream stream must be dropped after the client leaves").unwrap();
        handle.abort();
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[test]
    fn share_tokens_only_appear_as_the_hash_of_their_token_hash() {
        let token = "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789_-abcde";
        assert_eq!(token.len(), SHARE_TOKEN_LEN);
        let hashed = format!("<sha256:{}>", sha256_hex(sha256_hex(token.as_bytes()).as_bytes()));
        assert_eq!(mask_share_tokens(&format!("/s/{token}/api/events")), format!("/s/{hashed}/api/events"));
        assert_eq!(mask_share_tokens("/s/short/api/info"), format!("/s/<sha256:{}>/api/info", sha256_hex(sha256_hex(b"short").as_bytes())));
        assert_eq!(mask_share_tokens(&format!("https://x.example/s/{token}")), format!("https://x.example/s/{hashed}"));
        assert_eq!(mask_share_tokens("/api/hosts/s/short"), "/api/hosts/s/short");
        assert!(matches!(mask_share_tokens("/api/bots"), std::borrow::Cow::Borrowed(_)));

        let dir = temp_dir("share-token");
        let rec = GoldenRecorder::new(dir.clone(), true);
        let mut headers = HeaderMap::new();
        headers.insert(header::REFERER, format!("https://x.example/s/{token}").parse().unwrap());
        rec.record_http(&HttpCall {
            method: "GET",
            path: &format!("/s/{token}/api/info"),
            query: Some(&format!("back=/s/{token}")),
            req_headers: &headers,
            req_body: BodyCapture::Bytes(&[]),
            status: 200,
            res_headers: &HeaderMap::new(),
            res_body: BodyCapture::Bytes(b"{}"),
        });
        let text = fs::read_to_string(dir.join("http.jsonl")).unwrap();
        assert!(!text.contains(token));
        assert_eq!(text.matches(&hashed).count(), 3);
        let _ = fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn a_synthetic_share_token_appears_nowhere_in_the_recording() {
        let token = "ZyXwVuTsRqPoNmLkJiHgFeDcBa9876543210-_zyxwv";
        assert_eq!(token.len(), SHARE_TOKEN_LEN);
        let url = format!("https://x.example/s/{token}");
        let dir = temp_dir("share-scan");
        let live_dir = temp_dir("share-scan-live");
        fs::create_dir_all(&live_dir).unwrap();
        let live = test_pool(&live_dir.join("live.sqlite3")).await;
        sqlx::query("CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT, meta_json TEXT)").execute(&live).await.unwrap();
        sqlx::query("INSERT INTO notes VALUES ('a', ?1, ?2)")
            .bind(format!("see {url}"))
            .bind(json!({ "link": url }).to_string())
            .execute(&live)
            .await
            .unwrap();
        let rec = GoldenRecorder::with_trace(dir.clone(), false, true);
        rec.arm_trace(&live).await.unwrap();
        let res_body = json!({ "shareable": true, "url": url }).to_string();
        rec.record_http(&HttpCall {
            method: "GET",
            path: "/api/bots/b/share",
            query: Some(&format!("back=%2Fs%2F{token}")),
            req_headers: &HeaderMap::new(),
            req_body: BodyCapture::Bytes(url.as_bytes()),
            status: 200,
            res_headers: &HeaderMap::new(),
            res_body: BodyCapture::Bytes(res_body.as_bytes()),
        });
        rec.record_trace("ws_out", json!({ "event": "share", "data": { "url": url } }));
        rec.record_hook("claude", "Stop", "b", &format!("{{\"msg\":\"{url}\"}}"), &url, 0);
        let mut tap = SseTap::new(rec.clone(), "GET".into(), format!("/s/{token}/api/events"));
        tap.feed(format!("data: {{\"url\":\"{url}\"}}\n\ndata: {url}").as_bytes());
        drop(tap);
        rec.snapshot_db(&live, FINAL_DB_FILE).await.unwrap();
        let hashed = format!("<sha256:{}>", sha256_hex(sha256_hex(token.as_bytes()).as_bytes()));
        let mut seen_hash = 0;
        let mut files = 0;
        for entry in fs::read_dir(&dir).unwrap() {
            let path = entry.unwrap().path();
            if !path.is_file() {
                continue;
            }
            files += 1;
            let bytes = fs::read(&path).unwrap();
            assert!(!bytes.windows(token.len()).any(|w| w == token.as_bytes()), "{} leaks the share token", path.display());
            seen_hash += String::from_utf8_lossy(&bytes).matches(&hashed).count();
        }
        assert!(files >= 4);
        assert!(seen_hash >= 6);
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    fn big_router(rec: Arc<GoldenRecorder>) -> Router {
        Router::new()
            .route(
                "/upload",
                post(|body: Body| async move { axum::body::to_bytes(body, usize::MAX).await.unwrap().len().to_string() }),
            )
            .route(
                "/download",
                get(|| async {
                    let chunks = (0..3).map(|_| Ok::<_, std::io::Error>(Bytes::from(vec![b'x'; 1024 * 1024])));
                    Body::from_stream(futures::stream::iter(chunks))
                }),
            )
            .layer(axum::middleware::from_fn_with_state(rec, http_middleware))
    }

    #[tokio::test]
    async fn recording_does_not_cap_unsized_uploads_or_downloads() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        let dir = temp_dir("big-bodies");
        let rec = GoldenRecorder::new(dir.clone(), true);
        let (base, handle) = spawn(big_router(rec)).await;
        let addr = base.trim_start_matches("http://").to_string();
        let mut sock = tokio::net::TcpStream::connect(&addr).await.unwrap();
        sock.write_all(format!("POST /upload HTTP/1.1\r\nHost: {addr}\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n").as_bytes()).await.unwrap();
        let chunk = vec![b'y'; 512 * 1024];
        for _ in 0..6 {
            sock.write_all(format!("{:x}\r\n", chunk.len()).as_bytes()).await.unwrap();
            sock.write_all(&chunk).await.unwrap();
            sock.write_all(b"\r\n").await.unwrap();
        }
        sock.write_all(b"0\r\n\r\n").await.unwrap();
        let mut reply = Vec::new();
        sock.read_to_end(&mut reply).await.unwrap();
        let reply = String::from_utf8_lossy(&reply);
        assert!(reply.starts_with("HTTP/1.1 200"), "{reply}");
        assert!(reply.ends_with(&(3 * 1024 * 1024).to_string()), "{reply}");

        let res = reqwest::get(format!("{base}/download")).await.unwrap();
        assert_eq!(res.status(), 200);
        assert_eq!(res.bytes().await.unwrap().len(), 3 * 1024 * 1024);
        handle.abort();

        let lines = read_lines(&dir.join("http.jsonl"));
        let upload = lines.iter().find(|l| l["path"] == "/upload").unwrap();
        assert_eq!(upload["req_body"], json!({ "omitted": true, "reason": "too_large" }));
        assert_eq!(upload["status"], 200);
        let download = lines.iter().find(|l| l["path"] == "/download").unwrap();
        assert_eq!(download["res_body"], json!({ "omitted": true, "reason": "too_large" }));
        let _ = fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn sse_lines_are_reassembled_across_chunk_boundaries() {
        let (_, dir, live_dir, live) = armed_trace("sse-split").await;
        let rec = GoldenRecorder::with_trace(dir.clone(), false, true);
        rec.arm_trace(&live).await.unwrap();
        let mut tap = SseTap::new(rec.clone(), "GET".into(), "/stream".into());
        let text = "event: msg\ndata: 中文\n\n".as_bytes();
        let cut = text.iter().position(|b| *b == 0xe4).unwrap() + 1;
        tap.feed(&text[..4]);
        tap.feed(&text[4..cut]);
        tap.feed(&text[cut..]);
        tap.feed(b"data: tail");
        tap.feed(&vec![b'z'; MAX_SSE_PENDING_BYTES]);
        assert!(tap.pending.is_empty());
        tap.feed(b"zzz");
        tap.feed("zz\ndata: 尾".as_bytes());
        drop(tap);
        let raw = fs::read_to_string(dir.join(TRACE_FILE)).unwrap();
        assert!(!raw.contains('\u{fffd}'));
        assert!(!raw.contains("tail") && !raw.contains("zzz"));
        let sse: Vec<Value> = read_lines(&dir.join(TRACE_FILE)).into_iter().filter(|l| l["kind"] == "sse_out").collect();
        assert_eq!(sse.len(), 4);
        assert_eq!(sse[0]["lines"], json!([{ "event": "msg" }]));
        assert_eq!(sse[1]["lines"], json!([{ "data": "中文" }, ""]));
        assert_eq!(sse[2]["lines"], json!([{ "omitted": true, "reason": "line_too_large" }]));
        assert_eq!(sse[3]["lines"], json!([{ "data": "尾" }]));
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    #[tokio::test]
    async fn a_share_token_inside_an_overlong_sse_line_never_reaches_the_bundle() {
        let token = "QwErTyUiOpAsDfGhJkLzXcVbNm0123456789-_qwert";
        assert_eq!(token.len(), SHARE_TOKEN_LEN);
        let (_, dir, live_dir, live) = armed_trace("sse-long-token").await;
        let rec = GoldenRecorder::with_trace(dir.clone(), false, true);
        rec.arm_trace(&live).await.unwrap();
        let line = format!("data: {}https://x.example/s/{token}{} tail\n", "x".repeat(MAX_SSE_PENDING_BYTES - 40), "y".repeat(3 * 4096));
        let stream = format!("data: before\n{line}data: after /s/{token}\n\n");
        let mut tap = SseTap::new(rec.clone(), "GET".into(), "/stream".into());
        for chunk in stream.as_bytes().chunks(4096) {
            tap.feed(chunk);
        }
        drop(tap);
        let mut files = 0;
        for entry in fs::read_dir(&dir).unwrap() {
            let path = entry.unwrap().path();
            if path.is_file() {
                files += 1;
                let bytes = fs::read(&path).unwrap();
                assert!(!bytes.windows(token.len()).any(|w| w == token.as_bytes()), "{} leaks the share token", path.display());
            }
        }
        assert!(files >= 2);
        let sse: Vec<Value> = read_lines(&dir.join(TRACE_FILE)).into_iter().filter(|l| l["kind"] == "sse_out").collect();
        let omitted = sse.iter().filter(|l| l["lines"] == json!([{ "omitted": true, "reason": "line_too_large" }])).count();
        assert_eq!(omitted, 1);
        let text = fs::read_to_string(dir.join(TRACE_FILE)).unwrap();
        assert!(text.contains("before") && text.contains("after"));
        assert!(!text.contains(" tail"));
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }

    async fn frames_of(body: Body) -> Vec<Result<Frame<Bytes>, String>> {
        BodyStream::new(body).map(|f| f.map_err(|e| e.to_string())).collect().await
    }

    fn describe(frames: &[Result<Frame<Bytes>, String>]) -> Vec<String> {
        frames
            .iter()
            .map(|f| match f {
                Ok(f) if f.is_data() => format!("data:{}", String::from_utf8_lossy(f.data_ref().unwrap())),
                Ok(f) => format!("trailers:{}", f.trailers_ref().unwrap().get("x-sum").unwrap().to_str().unwrap()),
                Err(_) => "error".into(),
            })
            .collect()
    }

    fn framed(items: Vec<Result<Frame<Bytes>, std::io::Error>>) -> Body {
        Body::new(StreamBody::new(futures::stream::iter(items)))
    }

    fn trailers() -> Frame<Bytes> {
        let mut map = HeaderMap::new();
        map.insert("x-sum", "42".parse().unwrap());
        Frame::trailers(map)
    }

    fn pending_call() -> PendingCall {
        PendingCall { method: "GET".into(), path: "/x".into(), query: None, req_headers: HeaderMap::new(), req_seen: None, status: 200, res_headers: HeaderMap::new() }
    }

    async fn tee_through(body: Body, max: usize, tag: &str) -> (Vec<String>, Value) {
        let dir = temp_dir(tag);
        let rec = GoldenRecorder::new(dir.clone(), false);
        let frames = describe(&frames_of(ResTee::wrap(body, max, rec, pending_call())).await);
        let lines = read_lines(&dir.join("http.jsonl"));
        assert_eq!(lines.len(), 1, "exactly one http record per response");
        let _ = fs::remove_dir_all(&dir);
        (frames, lines[0]["res_body"].clone())
    }

    #[tokio::test]
    async fn captured_bodies_pass_every_frame_through_including_errors_and_trailers() {
        let body = framed(vec![Ok(Frame::data(Bytes::from("A"))), Err(std::io::Error::other("boom")), Ok(Frame::data(Bytes::from("B"))), Ok(trailers())]);
        let (frames, res) = tee_through(body, MAX_BODY_BYTES, "tee-error").await;
        assert_eq!(res, json!({ "omitted": true, "reason": "body_error" }));
        assert_eq!(frames, ["data:A", "error", "data:B", "trailers:42"]);

        let body = framed(vec![Ok(Frame::data(Bytes::from("A"))), Ok(Frame::data(Bytes::from("B"))), Ok(trailers())]);
        let (frames, res) = tee_through(body, MAX_BODY_BYTES, "tee-trailers").await;
        assert_eq!(res, "AB");
        assert_eq!(frames, ["data:A", "data:B", "trailers:42"]);

        let body = framed(vec![Ok(Frame::data(Bytes::from("A"))), Ok(Frame::data(Bytes::from("B")))]);
        let (frames, res) = tee_through(body, MAX_BODY_BYTES, "tee-frames").await;
        assert_eq!(res, "AB");
        assert_eq!(frames, ["data:A", "data:B"], "frames without trailers must not be merged");

        let body = framed(vec![Ok(Frame::data(Bytes::from("AB"))), Ok(Frame::data(Bytes::from("CD"))), Ok(trailers())]);
        let (frames, res) = tee_through(body, 3, "tee-large").await;
        assert_eq!(res, json!({ "omitted": true, "reason": "too_large" }));
        assert_eq!(frames, ["data:AB", "data:CD", "trailers:42"]);

        let (out, seen) = ReqTee::wrap(framed(vec![Ok(Frame::data(Bytes::from("A"))), Err(std::io::Error::other("boom")), Ok(Frame::data(Bytes::from("B"))), Ok(trailers())]), MAX_BODY_BYTES);
        assert!(matches!(lock_tap(&seen).capture(), BodyCapture::Omitted("unread")));
        assert_eq!(describe(&frames_of(out).await), ["data:A", "error", "data:B", "trailers:42"]);
        assert!(matches!(lock_tap(&seen).capture(), BodyCapture::Omitted("body_error")));

        let (out, seen) = ReqTee::wrap(framed(vec![Ok(Frame::data(Bytes::from("A"))), Ok(Frame::data(Bytes::from("B"))), Ok(trailers())]), MAX_BODY_BYTES);
        assert_eq!(describe(&frames_of(out).await), ["data:A", "data:B", "trailers:42"]);
        assert!(matches!(lock_tap(&seen).capture(), BodyCapture::Bytes(b"AB")));
    }

    #[tokio::test]
    async fn the_first_frame_reaches_the_client_before_the_second_exists() {
        let dir = temp_dir("tee-live");
        let rec = GoldenRecorder::new(dir.clone(), false);
        let (tx, rx) = futures::channel::mpsc::unbounded::<Result<Frame<Bytes>, std::io::Error>>();
        tx.unbounded_send(Ok(Frame::data(Bytes::from("A")))).unwrap();
        let mut body = ResTee::wrap(Body::new(StreamBody::new(rx)), MAX_BODY_BYTES, rec, pending_call());
        let first = tokio::time::timeout(std::time::Duration::from_secs(5), body.frame()).await.expect("the first frame must not wait for the second");
        assert_eq!(first.unwrap().unwrap().into_data().unwrap(), "A");
        assert!(!dir.join("http.jsonl").exists() || read_lines(&dir.join("http.jsonl")).is_empty(), "nothing is recorded before the body ends");
        tx.unbounded_send(Ok(Frame::data(Bytes::from("B")))).unwrap();
        drop(tx);
        assert_eq!(describe(&frames_of(body).await), ["data:B"]);
        assert_eq!(read_lines(&dir.join("http.jsonl"))[0]["res_body"], "AB");
        let _ = fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn an_overlong_sse_line_is_skipped_however_the_stream_is_chunked() {
        let max = MAX_SSE_PENDING_BYTES;
        let at_limit = format!("data: {}", "a".repeat(max - 6));
        let over = format!("data: {}", "b".repeat(max - 5));
        assert_eq!((at_limit.len(), over.len()), (max, max + 1));
        let stream = format!("data: before\n{at_limit}\n{over}\ndata: after\n\n");
        let bytes = stream.as_bytes();
        let over_end = bytes.len() - "\ndata: after\n\n".len();
        let at_end = "data: before\n".len() + at_limit.len();
        let cuts: Vec<Vec<usize>> = vec![vec![], vec![at_end, over_end], vec![at_end + 1, over_end + 1], (1..bytes.len() / 4096 + 1).map(|i| i * 4096).collect(), vec![over_end - 1, over_end]];
        let mut seen: Vec<Vec<Value>> = Vec::new();
        for (i, cut) in cuts.iter().enumerate() {
            let (_, dir, live_dir, live) = armed_trace(&format!("sse-cut-{i}")).await;
            let rec = GoldenRecorder::with_trace(dir.clone(), false, true);
            rec.arm_trace(&live).await.unwrap();
            let mut tap = SseTap::new(rec.clone(), "GET".into(), "/stream".into());
            let mut from = 0;
            for &to in cut.iter().chain(std::iter::once(&bytes.len())) {
                tap.feed(&bytes[from..to]);
                from = to;
            }
            drop(tap);
            let lines: Vec<Value> = read_lines(&dir.join(TRACE_FILE)).into_iter().filter(|l| l["kind"] == "sse_out").flat_map(|l| l["lines"].as_array().unwrap().clone()).collect();
            seen.push(lines);
            live.close().await;
            let _ = fs::remove_dir_all(&dir);
            let _ = fs::remove_dir_all(&live_dir);
        }
        let omitted = json!({ "omitted": true, "reason": "line_too_large" });
        for (i, lines) in seen.iter().enumerate() {
            assert_eq!(lines.iter().filter(|l| **l == omitted).count(), 1, "cut {i}: the over-limit line is omitted exactly once");
            assert!(lines.iter().any(|l| l["data"].as_str().is_some_and(|d| d.len() == max - 6)), "cut {i}: a line of exactly the limit is recorded");
            assert!(!lines.iter().any(|l| l["data"].as_str().is_some_and(|d| d.starts_with("bbbb"))), "cut {i}: no part of the over-limit line is recorded");
            assert!(lines.contains(&json!({ "data": "before" })) && lines.contains(&json!({ "data": "after" })), "cut {i}: neighbours are recorded");
        }
    }

    #[tokio::test]
    async fn the_request_body_is_only_recorded_as_the_handler_reads_it() {
        let dir = temp_dir("req-tee");
        let rec = GoldenRecorder::new(dir.clone(), false);
        let app = Router::new()
            .route("/read", post(|body: String| async move { body.len().to_string() }))
            .route("/reject", post(|| async { StatusCode::NOT_FOUND }))
            .layer(axum::middleware::from_fn_with_state(rec, http_middleware));
        let (base, handle) = spawn(app).await;
        let client = reqwest::Client::new();
        let read = client.post(format!("{base}/read")).body("hello").send().await.unwrap();
        assert_eq!(read.text().await.unwrap(), "5");
        let reject = client.post(format!("{base}/reject")).body("ignored").send().await.unwrap();
        assert_eq!(reject.status(), 404);
        let get = client.get(format!("{base}/read")).send().await.unwrap();
        assert_eq!(get.status(), 405);
        handle.abort();
        let lines = read_lines(&dir.join("http.jsonl"));
        assert_eq!(lines[0]["req_body"], "hello");
        assert_eq!(lines[1]["req_body"], json!({ "omitted": true, "reason": "unread" }));
        assert_eq!(lines[2]["req_body"], Value::Null);
        let _ = fs::remove_dir_all(&dir);
    }
}
