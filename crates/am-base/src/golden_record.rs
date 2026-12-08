//! HTTP 與 hook 子命令的黃金錄製 middleware（issue #2348，預設關閉）。

use std::collections::{BTreeMap, HashMap};
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, OnceLock};
use std::time::{SystemTime, UNIX_EPOCH};

use anyhow::Context;
use axum::body::{to_bytes, Body};
use axum::extract::{Request, State};
use axum::http::{header, HeaderMap, StatusCode};
use axum::middleware::Next;
use axum::response::Response;
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use sqlx::sqlite::{SqliteConnectOptions, SqlitePoolOptions};
use sqlx::SqlitePool;

pub const ENV_RECORD_DIR: &str = "AM_GOLDEN_RECORD_DIR";
pub const ENV_REDACT_CONTENT: &str = "AM_GOLDEN_REDACT_CONTENT";
pub const ENV_TRACE: &str = "AM_GOLDEN_TRACE";
pub const TRACE_FILE: &str = "trace.jsonl";
pub const INIT_DB_FILE: &str = "init.sqlite3";
pub const FINAL_DB_FILE: &str = "expected_final.sqlite3";
const MAX_BODY_BYTES: usize = 2 * 1024 * 1024;
const REDACTED: &str = "[REDACTED]";

#[derive(Default)]
struct Placeholders {
    ulids: HashMap<String, String>,
    timestamps: HashMap<String, String>,
    epochs: HashMap<i64, String>,
    seq: u64,
}

impl Placeholders {
    fn ulid(&mut self, raw: &str) -> String {
        if let Some(existing) = self.ulids.get(raw) {
            return existing.clone();
        }
        let next = format!("<ULID_{}>", self.ulids.len() + 1);
        self.ulids.insert(raw.to_string(), next.clone());
        next
    }

    fn timestamp(&mut self, raw: &str) -> String {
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
    state: Mutex<Placeholders>,
}

impl GoldenRecorder {
    pub fn new(dir: PathBuf, redact_content: bool) -> Arc<Self> {
        Self::with_trace(dir, redact_content, false)
    }

    pub fn with_trace(dir: PathBuf, redact_content: bool, trace: bool) -> Arc<Self> {
        Arc::new(Self { dir, redact_content, trace, state: Mutex::new(Placeholders::default()) })
    }

    pub fn from_cfg(cfg: &am_config::GoldenCfg) -> Option<Arc<Self>> {
        let dir = env_non_empty(ENV_RECORD_DIR).or_else(|| cfg.record_dir.as_deref().and_then(non_empty_str))?;
        let redact = env_bool(ENV_REDACT_CONTENT).unwrap_or(cfg.redact_content);
        let trace = env_bool(ENV_TRACE).unwrap_or(cfg.trace);
        Some(Self::with_trace(PathBuf::from(dir), redact, trace))
    }

    pub fn from_env() -> Option<Arc<Self>> {
        let dir = env_non_empty(ENV_RECORD_DIR)?;
        let redact = env_bool(ENV_REDACT_CONTENT).unwrap_or(true);
        let trace = env_bool(ENV_TRACE).unwrap_or(false);
        Some(Self::with_trace(PathBuf::from(dir), redact, trace))
    }

    pub fn dir(&self) -> &Path {
        &self.dir
    }

    pub fn trace_enabled(&self) -> bool {
        self.trace
    }

    pub fn record_hook(&self, provider: &str, event: &str, bot: &str, stdin: &str, stdout: &str, exit_code: i32) {
        let line = {
            let mut ph = self.state.lock().unwrap_or_else(|e| e.into_inner());
            let seq = ph.next_seq();
            let bot_norm = normalize_str(&mut ph, bot);
            let stdin_val = redact_text_or_json(&mut ph, stdin, self.redact_content);
            let stdout_val = redact_text_or_json(&mut ph, stdout, self.redact_content);
            json!({
                "seq": seq,
                "kind": "hook",
                "provider": provider,
                "event": event,
                "bot": bot_norm,
                "stdin": stdin_val,
                "stdout": stdout_val,
                "exit_code": exit_code,
            })
        };
        let _ = append_jsonl(&self.dir.join("hook.jsonl"), &line);
        self.append_trace(line);
    }

    pub fn record_trace(&self, kind: &str, body: Value) {
        if !self.trace {
            return;
        }
        let line = {
            let mut ph = self.state.lock().unwrap_or_else(|e| e.into_inner());
            let seq = ph.next_seq();
            let body = redact_json(&mut ph, body, self.redact_content);
            trace_line(seq, kind, body)
        };
        self.append_trace(line);
    }

    fn append_trace(&self, line: Value) {
        if self.trace {
            let _ = append_jsonl(&self.dir.join(TRACE_FILE), &stamp(line));
        }
    }

    pub async fn snapshot_db(&self, pool: &SqlitePool, file: &str) -> anyhow::Result<()> {
        if !self.trace {
            return Ok(());
        }
        fs::create_dir_all(&self.dir)?;
        let dest = self.dir.join(file);
        let target = dest.to_str().context("golden bundle path is not UTF-8")?;
        sqlx::query("VACUUM INTO ?1").bind(target).execute(pool).await?;
        mask_copy(&dest, self.redact_content).await
    }

    fn record_http(
        &self,
        method: &str,
        path: &str,
        query: Option<&str>,
        req_headers: &HeaderMap,
        req_body: BodyCapture<'_>,
        status: u16,
        res_headers: &HeaderMap,
        res_body: BodyCapture<'_>,
    ) {
        let line = {
            let mut ph = self.state.lock().unwrap_or_else(|e| e.into_inner());
            let seq = ph.next_seq();
            json!({
                "seq": seq,
                "kind": "http",
                "method": method,
                "path": normalize_str(&mut ph, path),
                "query": query.map(|q| redact_query(&mut ph, q)),
                "req_headers": redact_headers(&mut ph, req_headers),
                "req_body": capture_to_value(&mut ph, req_body, self.redact_content),
                "status": status,
                "res_headers": redact_headers(&mut ph, res_headers),
                "res_body": capture_to_value(&mut ph, res_body, self.redact_content),
            })
        };
        if let Err(e) = append_jsonl(&self.dir.join("http.jsonl"), &line) {
            tracing::warn!(error = %e, dir = %self.dir.display(), "golden record write failed");
        }
        self.append_trace(line);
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

pub fn trace_herdr_write(method: &str, params: &Value) {
    let Some(rec) = TRACE.get() else {
        return;
    };
    if matches!(
        method.rsplit('.').next(),
        Some("send_text" | "send_keys" | "split" | "close" | "create" | "start" | "rename" | "focus" | "move_to_new_tab" | "kill")
    ) {
        rec.record_trace("herdr_write_intent", json!({"method": method, "params": params}));
    }
}

pub fn trace_herdr_read(method: &str, params: &Value, result: &Value) {
    let Some(rec) = TRACE.get() else {
        return;
    };
    if method.starts_with("pane.read") {
        rec.record_trace("herdr_read", json!({"method": method, "params": params, "result": result}));
    }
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

fn quote_ident(name: &str) -> String {
    format!("\"{}\"", name.replace('"', "\"\""))
}

fn is_db_content_column(column: &str) -> bool {
    is_content_key(column) || ["_text", "_summary", "_json", "_body", "_reply", "_prompt"].iter().any(|suffix| column.ends_with(suffix))
}

fn mask_value(column: &str, unique: bool, redact_content: bool) -> Option<String> {
    let content = redact_content && is_db_content_column(column);
    if !content && !is_sensitive_key(column) {
        return None;
    }
    Some(if unique {
        "hex(randomblob(16))".to_string()
    } else if content {
        format!("'<redacted:len=' || length({}) || '>'", quote_ident(column))
    } else {
        "'[REDACTED]'".to_string()
    })
}

async fn mask_copy(path: &Path, redact_content: bool) -> anyhow::Result<()> {
    let opts = SqliteConnectOptions::new().filename(path).foreign_keys(false);
    let pool = SqlitePoolOptions::new().max_connections(1).connect_with(opts).await?;
    let tables: Vec<String> = sqlx::query_scalar("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'").fetch_all(&pool).await?;
    for table in &tables {
        let columns: Vec<(String, i64)> = sqlx::query_as("SELECT name, pk FROM pragma_table_info(?1)").bind(table).fetch_all(&pool).await?;
        let unique: Vec<Option<String>> = sqlx::query_scalar(
            "SELECT ii.name FROM pragma_index_list(?1) AS il, pragma_index_info(il.name) AS ii WHERE il.\"unique\" = 1",
        )
        .bind(table)
        .fetch_all(&pool)
        .await?;
        let unique: Vec<String> = unique.into_iter().flatten().collect();
        for (column, pk) in columns {
            if pk > 0 {
                continue;
            }
            let Some(value) = mask_value(&column, unique.contains(&column), redact_content) else {
                continue;
            };
            let (t, c) = (quote_ident(table), quote_ident(&column));
            sqlx::query(&format!("UPDATE {t} SET {c} = {value} WHERE {c} IS NOT NULL")).execute(&pool).await?;
        }
    }
    pool.close().await;
    Ok(())
}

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

    let (req_to_run, req_bytes, req_omitted) = if content_len_exceeds(&req_headers, MAX_BODY_BYTES) {
        (req, None, Some("too_large"))
    } else {
        let (parts, body) = req.into_parts();
        match to_bytes(body, MAX_BODY_BYTES).await {
            Ok(bytes) => (Request::from_parts(parts, Body::from(bytes.clone())), Some(bytes), None),
            Err(_) => {
                let res = Response::builder().status(StatusCode::PAYLOAD_TOO_LARGE).body(Body::empty()).unwrap();
                rec.record_http(&method, &path, query.as_deref(), &req_headers, BodyCapture::Omitted("too_large"), 413, res.headers(), BodyCapture::Bytes(&[]));
                return res;
            }
        }
    };

    let res = next.run(req_to_run).await;
    let status = res.status().as_u16();
    let res_headers = res.headers().clone();
    let req_cap = match (&req_bytes, req_omitted) {
        (Some(b), _) => BodyCapture::Bytes(b.as_ref()),
        (None, Some(r)) => BodyCapture::Omitted(r),
        (None, None) => BodyCapture::Bytes(&[]),
    };

    if status == StatusCode::SWITCHING_PROTOCOLS.as_u16() || is_event_stream(&res_headers) || content_len_exceeds(&res_headers, MAX_BODY_BYTES) {
        let reason = if is_event_stream(&res_headers) || status == 101 { "stream" } else { "too_large" };
        rec.record_http(&method, &path, query.as_deref(), &req_headers, req_cap, status, &res_headers, BodyCapture::Omitted(reason));
        return res;
    }

    let (res_parts, res_body) = res.into_parts();
    match to_bytes(res_body, MAX_BODY_BYTES).await {
        Ok(bytes) => {
            rec.record_http(&method, &path, query.as_deref(), &req_headers, req_cap, status, &res_headers, BodyCapture::Bytes(bytes.as_ref()));
            Response::from_parts(res_parts, Body::from(bytes))
        }
        Err(_) => {
            rec.record_http(&method, &path, query.as_deref(), &req_headers, req_cap, status, &res_headers, BodyCapture::Omitted("too_large"));
            Response::from_parts(res_parts, Body::empty())
        }
    }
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

fn append_jsonl(path: &Path, value: &Value) -> std::io::Result<()> {
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent)?;
    }
    let mut line = serde_json::to_string(value).map_err(std::io::Error::other)?;
    line.push('\n');
    let mut file = OpenOptions::new().create(true).append(true).open(path)?;
    file.write_all(line.as_bytes())
}

fn is_sensitive_key(key: &str) -> bool {
    let lower = key.to_ascii_lowercase();
    lower == "authorization"
        || lower == "cookie"
        || lower == "set-cookie"
        || lower.contains("token")
        || lower.contains("secret")
        || lower.contains("password")
        || lower.contains("key")
}

fn is_content_key(key: &str) -> bool {
    matches!(
        key.to_ascii_lowercase().as_str(),
        "content" | "prompt" | "prompt_text" | "text" | "body" | "message" | "summary" | "transcript" | "reply" | "last_message"
    )
}

fn is_epoch_key(key: &str) -> bool {
    let lower = key.to_ascii_lowercase();
    lower.ends_with("_at") || matches!(lower.as_str(), "timestamp" | "modified" | "created" | "updated" | "expires_at" | "resets_at")
}

fn sha256_prefix(bytes: &[u8]) -> String {
    let digest = Sha256::digest(bytes);
    let mut out = String::with_capacity(16);
    for b in &digest[..8] {
        use std::fmt::Write as _;
        let _ = write!(&mut out, "{b:02x}");
    }
    out
}

fn content_digest(s: &str) -> String {
    format!("<redacted:len={}:sha256={}>", s.len(), sha256_prefix(s.as_bytes()))
}

fn redact_headers(ph: &mut Placeholders, headers: &HeaderMap) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
    for (k, v) in headers {
        let name = k.as_str().to_ascii_lowercase();
        let val = if is_sensitive_key(&name) {
            REDACTED.to_string()
        } else {
            normalize_str(ph, v.to_str().unwrap_or(""))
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
            Some((k, v)) => format!("{k}={}", normalize_str(ph, v)),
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
                    match val {
                        Value::String(s) => Value::String(content_digest(&s)),
                        other => redact_json(ph, other, redact_content),
                    }
                } else if is_epoch_key(&k) {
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
    use axum::routing::{get, post};
    use axum::Router;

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

    fn read_lines(path: &Path) -> Vec<Value> {
        fs::read_to_string(path).unwrap().lines().map(|l| serde_json::from_str(l).unwrap()).collect()
    }

    async fn test_pool(path: &Path) -> SqlitePool {
        let opts = SqliteConnectOptions::new().filename(path).create_if_missing(true);
        SqlitePoolOptions::new().max_connections(1).connect_with(opts).await.unwrap()
    }

    #[test]
    fn disabled_trace_writes_nothing_and_keeps_p1_files() {
        let dir = temp_dir("trace-off");
        let rec = GoldenRecorder::with_trace(dir.clone(), true, false);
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
    fn herdr_write_classification_is_a_no_op_without_a_recorder() {
        trace_herdr_write("pane.send_text", &json!({"text": "hi"}));
        trace_herdr_read("pane.read", &json!({}), &json!({"text": "screen"}));
        assert!(trace_recorder().is_none());
    }

    #[test]
    fn trace_masks_content_and_secrets_when_redacting() {
        let dir = temp_dir("trace-redact");
        let rec = GoldenRecorder::with_trace(dir.clone(), true, true);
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
        let rec = GoldenRecorder::with_trace(dir.clone(), false, true);
        rec.record_trace("herdr_read", json!({"result": {"text": "screen body", "token": "t"}}));
        let lines = read_lines(&dir.join(TRACE_FILE));
        assert_eq!(lines[0]["result"]["text"], "screen body");
        assert_eq!(lines[0]["result"]["token"], REDACTED);
        let _ = fs::remove_dir_all(&dir);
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

        rec.snapshot_db(&live, INIT_DB_FILE).await.unwrap();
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
        assert!(lines[2]["data"]["hook_token"] == REDACTED);
        assert!(lines[3]["params"]["text"].as_str().unwrap().starts_with("<redacted:len=2:"));
        assert_eq!(lines[3]["params"]["pane_id"], "p1");

        let mut names: Vec<String> = fs::read_dir(&dir).unwrap().map(|e| e.unwrap().file_name().to_string_lossy().into_owned()).collect();
        names.sort();
        assert_eq!(names, [FINAL_DB_FILE, "hook.jsonl", INIT_DB_FILE, TRACE_FILE]);

        for file in [INIT_DB_FILE, FINAL_DB_FILE] {
            let snap = test_pool(&dir.join(file)).await;
            let token: String = sqlx::query_scalar("SELECT hook_token FROM bots").fetch_one(&snap).await.unwrap();
            assert_eq!(token.len(), 32);
            assert_ne!(token, "tok-secret");
            let content: String = sqlx::query_scalar("SELECT content FROM messages").fetch_one(&snap).await.unwrap();
            assert_eq!(content, format!("<redacted:len={}>", "hello secret prompt".len()));
            snap.close().await;
        }
        let live_token: String = sqlx::query_scalar("SELECT hook_token FROM bots").fetch_one(&live).await.unwrap();
        assert_eq!(live_token, "tok-secret");
        live.close().await;
        let _ = fs::remove_dir_all(&dir);
        let _ = fs::remove_dir_all(&live_dir);
    }
}
