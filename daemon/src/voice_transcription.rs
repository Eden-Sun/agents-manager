use std::collections::HashMap;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use axum::extract::{Extension, FromRequest, Multipart, Path, Request, State};
use axum::http::StatusCode;
use axum::response::{IntoResponse, Response};
use axum::Json;
use serde::{Deserialize, Serialize};
use serde_json::json;
use sha2::{Digest, Sha256};
use tokio::sync::Semaphore;

use crate::api::RequestPrincipal;
use crate::state::App;
use crate::voice_audio::{self, AudioError, AudioFormat, MAX_AUDIO_BYTES};

pub(crate) const MAX_MULTIPART_BYTES: usize = MAX_AUDIO_BYTES + 16 * 1024;
const UPLOAD_TIMEOUT: Duration = Duration::from_secs(30);
const UPSTREAM_TIMEOUT: Duration = Duration::from_secs(45);
const RESULT_TTL: Duration = Duration::from_secs(120);
const MAX_TRANSCRIPT_BYTES: usize = 64 * 1024;
#[cfg(not(test))]
const ENDPOINT: &str = "https://api.openai.com/v1/audio/transcriptions";
const MODEL: &str = "gpt-transcribe";
const PROMPT: &str = "台灣軟體團隊的開發口述。中文以繁體書寫，英文名稱、指令與路徑保留原文。";

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
struct VoiceError(StatusCode, &'static str);

impl IntoResponse for VoiceError {
    fn into_response(self) -> Response {
        (self.0, Json(json!({"error":self.1,"reason":self.1}))).into_response()
    }
}

const INVALID_UPLOAD: VoiceError = VoiceError(StatusCode::BAD_REQUEST, "invalid_voice_upload");
const INVALID_REQUEST_ID: VoiceError = VoiceError(StatusCode::BAD_REQUEST, "invalid_request_id");
const AUDIO_TOO_LARGE: VoiceError = VoiceError(StatusCode::PAYLOAD_TOO_LARGE, "audio_too_large");
const USER_ONLY: VoiceError = VoiceError(StatusCode::FORBIDDEN, "user_only");
const DISABLED: VoiceError = VoiceError(StatusCode::SERVICE_UNAVAILABLE, "voice_disabled");
const BUSY: VoiceError = VoiceError(StatusCode::CONFLICT, "voice_busy");
const IN_PROGRESS: VoiceError = VoiceError(StatusCode::CONFLICT, "transcription_in_progress");
const ID_CONFLICT: VoiceError = VoiceError(StatusCode::CONFLICT, "request_id_conflict");
const UNCONFIRMED: VoiceError = VoiceError(StatusCode::CONFLICT, "transcription_unconfirmed");
const EXPIRED: VoiceError = VoiceError(StatusCode::GONE, "transcription_expired");
const STORAGE: VoiceError =
    VoiceError(StatusCode::SERVICE_UNAVAILABLE, "voice_storage_unavailable");
const KEY: VoiceError = VoiceError(StatusCode::SERVICE_UNAVAILABLE, "voice_key_unavailable");
const TIMEOUT: VoiceError = VoiceError(StatusCode::GATEWAY_TIMEOUT, "transcription_timeout");
const UPSTREAM: VoiceError = VoiceError(StatusCode::BAD_GATEWAY, "transcription_upstream_error");
const RATE_LIMITED: VoiceError =
    VoiceError(StatusCode::TOO_MANY_REQUESTS, "transcription_rate_limited");
const BOT_NOT_FOUND: VoiceError = VoiceError(StatusCode::NOT_FOUND, "bot_not_found");

impl From<AudioError> for VoiceError {
    fn from(error: AudioError) -> Self {
        match error {
            AudioError::Empty => Self(StatusCode::BAD_REQUEST, "empty_audio"),
            AudioError::TooLarge => AUDIO_TOO_LARGE,
            AudioError::Invalid => Self(StatusCode::BAD_REQUEST, "invalid_audio"),
            AudioError::Unsupported => Self(
                StatusCode::UNSUPPORTED_MEDIA_TYPE,
                "unsupported_audio_format",
            ),
            AudioError::TooLong => Self(StatusCode::UNPROCESSABLE_ENTITY, "audio_too_long"),
            AudioError::DurationUnverified => Self(
                StatusCode::UNPROCESSABLE_ENTITY,
                "audio_duration_unverified",
            ),
        }
    }
}

#[derive(Clone, Deserialize, Serialize)]
struct Transcript {
    request_id: String,
    text: String,
}

type VoiceResult = Result<Transcript, VoiceError>;
type Fingerprint = [u8; 32];

struct Cached {
    fingerprint: Fingerprint,
    expires: Instant,
    outcome: VoiceResult,
}

#[derive(Default)]
struct Admissions {
    active: Option<(String, Fingerprint)>,
    results: HashMap<String, Cached>,
}

pub(crate) struct VoiceRuntime {
    uploads: Semaphore,
    admissions: Mutex<Admissions>,
    #[cfg(test)]
    endpoint: Mutex<Option<String>>,
}

impl Default for VoiceRuntime {
    fn default() -> Self {
        Self {
            uploads: Semaphore::new(1),
            admissions: Mutex::new(Admissions::default()),
            #[cfg(test)]
            endpoint: Mutex::new(None),
        }
    }
}

struct Active {
    app: Arc<App>,
    id: String,
    fingerprint: Fingerprint,
}

impl Drop for Active {
    fn drop(&mut self) {
        self.app
            .voice_transcription
            .admissions
            .lock()
            .unwrap()
            .active = None;
    }
}

impl VoiceRuntime {
    fn replay(&self, id: &str, fingerprint: &Fingerprint) -> Option<VoiceResult> {
        let mut state = self.admissions.lock().unwrap();
        state.results.retain(|_, c| c.expires > Instant::now());
        if let Some(cached) = state.results.get(id) {
            return Some(if &cached.fingerprint == fingerprint {
                cached.outcome.clone()
            } else {
                Err(ID_CONFLICT)
            });
        }
        if let Some((active_id, active_fingerprint)) = &state.active {
            if id == active_id {
                return Some(Err(if fingerprint == active_fingerprint {
                    IN_PROGRESS
                } else {
                    ID_CONFLICT
                }));
            }
        }
        None
    }
}

impl Active {
    fn acquire(app: Arc<App>, id: String, fingerprint: Fingerprint) -> Result<Self, VoiceError> {
        {
            let mut state = app.voice_transcription.admissions.lock().unwrap();
            if state.active.is_some() {
                return Err(BUSY);
            }
            state.active = Some((id.clone(), fingerprint));
        }
        Ok(Self {
            app,
            id,
            fingerprint,
        })
    }

    fn cache(&self, outcome: VoiceResult) {
        let expiry = Instant::now() + RESULT_TTL;
        {
            let mut state = self.app.voice_transcription.admissions.lock().unwrap();
            state.results.insert(
                self.id.clone(),
                Cached {
                    fingerprint: self.fingerprint,
                    expires: expiry,
                    outcome,
                },
            );
        }
        let (app, id) = (self.app.clone(), self.id.clone());
        self.app.background_tasks.spawn(async move {
            tokio::select! {
                _ = tokio::time::sleep_until(expiry.into()) => (),
                _ = app.shutdown.cancelled() => (),
            }
            app.voice_transcription
                .admissions
                .lock()
                .unwrap()
                .results
                .remove(&id);
        });
    }

    async fn run(self, audio: Vec<u8>, keywords: Vec<String>) -> VoiceResult {
        let (audio, format) = tokio::task::spawn_blocking(move || {
            let format = voice_audio::validate(&audio)?;
            Ok::<_, AudioError>((audio, format))
        })
        .await
        .map_err(|_| VoiceError::from(AudioError::Invalid))??;

        let (url, key) = endpoint_and_key(&self.app).await?;
        let upstream = UpstreamRequest::new(url, key, audio, format, &keywords)?;
        if self.app.shutdown.is_cancelled() {
            return Err(DISABLED);
        }

        let inserted = sqlx::query("INSERT INTO voice_transcription_requests (request_id, fingerprint) VALUES (?, ?) ON CONFLICT (request_id) DO NOTHING")
            .bind(&self.id).bind(self.fingerprint.as_slice()).execute(&self.app.db).await.map_err(|_| STORAGE)?;
        if inserted.rows_affected() == 0 {
            let saved = stored_admission(&self.app, &self.id, &self.fingerprint)
                .await?
                .unwrap_or(STORAGE);
            let state = self.app.voice_transcription.admissions.lock().unwrap();
            return match state.results.get(&self.id) {
                Some(cached) if cached.expires > Instant::now() => {
                    if cached.fingerprint == self.fingerprint {
                        cached.outcome.clone()
                    } else {
                        Err(ID_CONFLICT)
                    }
                }
                _ => Err(saved),
            };
        }

        if self.app.shutdown.is_cancelled() {
            return Err(UNCONFIRMED);
        }
        let outcome = match upstream.send().await {
            Ok(text) => {
                let updated = sqlx::query("UPDATE voice_transcription_requests SET completed=1 WHERE request_id=? AND fingerprint=? AND completed=0")
                    .bind(&self.id).bind(self.fingerprint.as_slice()).execute(&self.app.db).await;
                match updated {
                    Ok(res) if res.rows_affected() == 1 => Ok(Transcript {
                        request_id: self.id.clone(),
                        text,
                    }),
                    _ => Err(STORAGE),
                }
            }
            Err(error) => Err(error),
        };
        self.cache(outcome.clone());
        outcome
    }
}

async fn stored_admission(
    app: &App,
    id: &str,
    fingerprint: &Fingerprint,
) -> Result<Option<VoiceError>, VoiceError> {
    let row: Option<(Vec<u8>, bool)> = sqlx::query_as(
        "SELECT fingerprint, completed FROM voice_transcription_requests WHERE request_id=?",
    )
    .bind(id)
    .fetch_optional(&app.db)
    .await
    .map_err(|_| STORAGE)?;
    Ok(row.map(|(saved, completed)| {
        if saved != *fingerprint {
            ID_CONFLICT
        } else if completed {
            EXPIRED
        } else {
            UNCONFIRMED
        }
    }))
}

pub(crate) async fn transcribe(
    State(app): State<Arc<App>>,
    Extension(principal): Extension<RequestPrincipal>,
    Path(bot_id): Path<String>,
    request: Request,
) -> Response {
    transcribe_inner(app, principal, bot_id, request)
        .await
        .map(Json)
        .into_response()
}

async fn transcribe_inner(
    app: Arc<App>,
    principal: RequestPrincipal,
    bot_id: String,
    request: Request,
) -> VoiceResult {
    if principal != RequestPrincipal::User {
        return Err(USER_ONLY);
    }
    let cfg = app.cfg.claude_fresh().await.openai_api;
    if !cfg.enabled || !cfg.voice_input.enabled {
        return Err(DISABLED);
    }
    let upload = app
        .voice_transcription
        .uploads
        .try_acquire()
        .map_err(|_| BUSY)?;
    let bot = crate::db::bot(&app.db, &bot_id)
        .await
        .map_err(|_| STORAGE)?
        .filter(|b| b.deleted_at.is_none())
        .ok_or(BOT_NOT_FOUND)?;
    let project = crate::db::project(&app.db, &bot.project_id)
        .await
        .map_err(|_| STORAGE)?
        .filter(|p| p.deleted_at.is_none())
        .ok_or(BOT_NOT_FOUND)?;
    let grant = request.extensions().get::<crate::external_auth::Grant>().cloned();
    let (id, audio) = tokio::time::timeout(UPLOAD_TIMEOUT, read_upload(request, &app))
        .await
        .map_err(|_| INVALID_UPLOAD)??;
    if grant.as_ref().is_some_and(|grant| !grant.active()) {
        return Err(VoiceError(StatusCode::UNAUTHORIZED, "login_required"));
    }
    let mut hash = Sha256::new();
    hash.update(bot.id.as_bytes());
    hash.update([0]);
    hash.update(&audio);
    let fingerprint = hash.finalize().into();

    if let Some(replay) = app.voice_transcription.replay(&id, &fingerprint) {
        return replay;
    }
    if let Some(saved) = stored_admission(&app, &id, &fingerprint).await? {
        return app
            .voice_transcription
            .replay(&id, &fingerprint)
            .unwrap_or(Err(saved));
    }
    let active = Active::acquire(app.clone(), id, fingerprint)?;
    let keywords = keywords(&bot.name, &project.label);
    drop(upload);
    app.background_tasks
        .spawn(Box::pin(active.run(audio, keywords)))
        .await
        .map_err(|_| UNCONFIRMED)?
}

fn multipart_error(error: axum::extract::multipart::MultipartError) -> VoiceError {
    if error.status() == StatusCode::PAYLOAD_TOO_LARGE {
        AUDIO_TOO_LARGE
    } else {
        INVALID_UPLOAD
    }
}

async fn read_upload(request: Request, app: &Arc<App>) -> Result<(String, Vec<u8>), VoiceError> {
    let mut form = Multipart::from_request(request, app)
        .await
        .map_err(|_| INVALID_UPLOAD)?;
    let (mut request_id, mut audio) = (None, None);
    while let Some(mut field) = form.next_field().await.map_err(multipart_error)? {
        match field.name() {
            Some("request_id") if request_id.is_none() && field.file_name().is_none() => {
                let mut bytes = Vec::new();
                while let Some(chunk) = field.chunk().await.map_err(multipart_error)? {
                    if bytes.len() + chunk.len() > 36 {
                        return Err(INVALID_REQUEST_ID);
                    }
                    bytes.extend_from_slice(&chunk);
                }
                request_id = Some(parse_id(&bytes)?);
            }
            Some("audio")
                if audio.is_none() && field.file_name().is_some_and(|name| !name.is_empty()) =>
            {
                let mut bytes = Vec::new();
                while let Some(chunk) = field.chunk().await.map_err(multipart_error)? {
                    if bytes.len() + chunk.len() > MAX_AUDIO_BYTES {
                        return Err(AUDIO_TOO_LARGE);
                    }
                    bytes.extend_from_slice(&chunk);
                }
                audio = Some(bytes);
            }
            _ => return Err(INVALID_UPLOAD),
        }
    }
    Ok((
        request_id.ok_or(INVALID_UPLOAD)?,
        audio.ok_or(INVALID_UPLOAD)?,
    ))
}

fn parse_id(bytes: &[u8]) -> Result<String, VoiceError> {
    let valid = bytes.len() == 36
        && bytes[14] == b'4'
        && matches!(bytes[19].to_ascii_lowercase(), b'8' | b'9' | b'a' | b'b')
        && bytes.iter().enumerate().all(|(i, ch)| {
            if matches!(i, 8 | 13 | 18 | 23) {
                *ch == b'-'
            } else {
                ch.is_ascii_hexdigit()
            }
        });
    if !valid {
        return Err(INVALID_REQUEST_ID);
    }
    Ok(std::str::from_utf8(bytes)
        .map_err(|_| INVALID_REQUEST_ID)?
        .to_ascii_lowercase())
}

fn keywords(bot: &str, project: &str) -> Vec<String> {
    let mut words = Vec::<String>::new();
    for name in [bot, project, "herdr", "AG Man", "SQLite", "m4p"] {
        let word = name.trim();
        let lower = word.to_ascii_lowercase();
        if word.is_empty()
            || word.chars().count() > 48
            || name.chars().any(char::is_control)
            || word.contains(['<', '>', '/', '\\'])
            || ["sk-", "api_key", "token=", "bearer ", "password", "secret"]
                .iter()
                .any(|s| lower.contains(s))
            || words.iter().any(|w| w.eq_ignore_ascii_case(word))
        {
            continue;
        }
        words.push(word.to_owned());
    }
    words
}

#[cfg(not(test))]
async fn endpoint_and_key(app: &App) -> Result<(String, String), VoiceError> {
    let cfg = app.cfg.claude_fresh().await.openai_api;
    if !cfg.enabled || !cfg.voice_input.enabled {
        return Err(DISABLED);
    }
    let key = crate::key_file::read_key(&cfg.key_file).map_err(|_| KEY)?;
    Ok((ENDPOINT.into(), key))
}

#[cfg(test)]
async fn endpoint_and_key(app: &App) -> Result<(String, String), VoiceError> {
    let url = app
        .voice_transcription
        .endpoint
        .lock()
        .unwrap()
        .clone()
        .ok_or(KEY)?;
    let url = reqwest::Url::parse(&url).map_err(|_| KEY)?;
    if url.scheme() != "http"
        || !url.host_str().is_some_and(|h| {
            h.parse::<std::net::IpAddr>()
                .is_ok_and(|ip| ip.is_loopback())
        })
    {
        return Err(KEY);
    }
    Ok((url.into(), "sk-test-voice".into()))
}

struct UpstreamRequest(reqwest::RequestBuilder);

impl UpstreamRequest {
    fn new(
        url: String,
        key: String,
        audio: Vec<u8>,
        format: AudioFormat,
        keywords: &[String],
    ) -> Result<Self, VoiceError> {
        let mut form = reqwest::multipart::Form::new()
            .text("model", MODEL)
            .text("prompt", PROMPT)
            .text("languages[]", "zh-tw")
            .text("languages[]", "en")
            .part(
                "file",
                reqwest::multipart::Part::bytes(audio)
                    .file_name(format.filename())
                    .mime_str(format.mime())
                    .map_err(|_| UPSTREAM)?,
            );
        for word in keywords {
            form = form.text("keywords[]", word.clone());
        }
        let http = reqwest::Client::builder()
            .no_proxy()
            .redirect(reqwest::redirect::Policy::none())
            .retry(reqwest::retry::never())
            .connect_timeout(Duration::from_secs(5))
            .timeout(UPSTREAM_TIMEOUT)
            .build()
            .map_err(|_| UPSTREAM)?;
        Ok(Self(http.post(url).bearer_auth(key).multipart(form)))
    }

    async fn send(self) -> Result<String, VoiceError> {
        let transport = |error: reqwest::Error| {
            if error.is_timeout() {
                TIMEOUT
            } else {
                UNCONFIRMED
            }
        };
        let mut response = self.0.send().await.map_err(transport)?;
        if response.status() == StatusCode::TOO_MANY_REQUESTS {
            return Err(RATE_LIMITED);
        }
        if !response.status().is_success() {
            return Err(UPSTREAM);
        }
        let mut body = Vec::new();
        while let Some(chunk) = response.chunk().await.map_err(transport)? {
            if body.len() + chunk.len() > MAX_TRANSCRIPT_BYTES {
                return Err(UPSTREAM);
            }
            body.extend_from_slice(&chunk);
        }
        #[derive(Deserialize)]
        struct Reply {
            text: String,
        }
        let reply: Reply = serde_json::from_slice(&body).map_err(|_| UPSTREAM)?;
        Ok(reply.text.trim().to_owned())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::body::{to_bytes, Body};
    use axum::routing::post;
    use axum::Router;
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tokio::sync::Notify;
    use tower::ServiceExt;

    const AUDIO: &[u8] = include_bytes!("../tests/fixtures/voice/short.ogg");
    const TOO_LONG: &[u8] = include_bytes!("../tests/fixtures/voice/too-long.webm");
    const ID: &str = "00112233-4455-4677-8899-aabbccddeeff";
    const NEXT_ID: &str = "00112233-4455-4677-8899-aabbccddee00";
    const CONTENT_TYPE: &str = "multipart/form-data; boundary=voice-test";

    #[derive(Default)]
    struct Fake {
        calls: AtomicUsize,
        entered: Notify,
        resume: Notify,
        fields: Mutex<Vec<(String, Vec<u8>)>>,
    }

    async fn fake_transcribe(
        State(state): State<Arc<Fake>>,
        headers: axum::http::HeaderMap,
        mut form: Multipart,
    ) -> Response {
        assert_eq!(headers["authorization"], "Bearer sk-test-voice");
        state.calls.fetch_add(1, Ordering::SeqCst);
        let mut fields = Vec::new();
        while let Some(field) = form.next_field().await.unwrap() {
            let name = field.name().unwrap().to_owned();
            if name == "file" {
                assert_eq!(field.file_name(), Some("audio.ogg"));
                assert_eq!(field.content_type(), Some("audio/ogg"));
            }
            fields.push((name, field.bytes().await.unwrap().to_vec()));
        }
        *state.fields.lock().unwrap() = fields;
        state.entered.notify_one();
        state.resume.notified().await;
        Json(json!({"text":"語音測試"})).into_response()
    }

    async fn fixture() -> (crate::testing::Env, crate::db::Bot) {
        let e = crate::testing::env().await;
        e.app
            .cfg
            .update(|cfg| {
                cfg.openai_api.enabled = true;
                Ok(())
            })
            .await
            .unwrap();
        let bot = crate::testing::claude_bot(&e.app, &e.project_id, "Voice Fixture").await;
        sqlx::query("UPDATE projects SET label='Test Project' WHERE id=?")
            .bind(&e.project_id)
            .execute(&e.app.db)
            .await
            .unwrap();
        (e, bot)
    }

    fn payload(id: &str, audio: &[u8]) -> Vec<u8> {
        let mut body = format!("--voice-test\r\nContent-Disposition: form-data; name=\"request_id\"\r\n\r\n{id}\r\n--voice-test\r\nContent-Disposition: form-data; name=\"audio\"; filename=\"recording\"\r\nContent-Type: application/octet-stream\r\n\r\n").into_bytes();
        body.extend_from_slice(audio);
        body.extend_from_slice(b"\r\n--voice-test--\r\n");
        body
    }

    async fn send(
        app: &Arc<App>,
        bot_id: &str,
        body: Vec<u8>,
        auth: &[(&str, &str)],
    ) -> (StatusCode, serde_json::Value) {
        let mut request = Request::builder()
            .method("POST")
            .uri(format!("/api/bots/{bot_id}/voice/transcriptions"))
            .header("Host", "127.0.0.1")
            .header("content-type", CONTENT_TYPE);
        for (key, value) in auth {
            request = request.header(*key, *value);
        }
        let reply = crate::api::router(app.clone())
            .oneshot(request.body(Body::from(body)).unwrap())
            .await
            .unwrap();
        let status = reply.status();
        let bytes = to_bytes(reply.into_body(), 1 << 16).await.unwrap();
        (
            status,
            serde_json::from_slice(&bytes)
                .unwrap_or_else(|_| panic!("status {status}, non-JSON response")),
        )
    }

    async fn user(
        app: &Arc<App>,
        bot_id: &str,
        id: &str,
        audio: &[u8],
    ) -> (StatusCode, serde_json::Value) {
        send(
            app,
            bot_id,
            payload(id, audio),
            &[("X-AM-Token", &app.ui_token)],
        )
        .await
    }

    #[tokio::test]
    async fn voice_transcription_user_only_and_rejects_invalid_audio_before_admission() {
        let (e, bot) = fixture().await;
        let shared = crate::testing::claude_bot(&e.app, &e.project_id, "Shared Fixture").await;
        crate::share::store::insert_share_bot(&e.app.db, &shared.id, "trusted", "/voice-test")
            .await
            .unwrap();
        let share_token = crate::share::store::enable(&e.app.db, &shared.id)
            .await
            .unwrap()
            .unwrap();
        for auth in [
            vec![
                ("X-AM-Bot-Id", bot.id.as_str()),
                ("X-AM-Bot-Token", bot.hook_token.as_str()),
            ],
            vec![("X-AM-Token", share_token.as_str())],
            vec![
                ("X-AM-Child-Spawn-Id", "child"),
                ("X-AM-Child-Token", "fake"),
            ],
            vec![
                ("X-AM-Service-Id", "service"),
                ("X-AM-Service-Token", "fake"),
            ],
        ] {
            let (status, result) = send(&e.app, &bot.id, payload(ID, AUDIO), &auth).await;
            assert_eq!(
                (status, result["reason"].as_str()),
                (StatusCode::FORBIDDEN, Some("user_only"))
            );
        }
        let big = vec![0; MAX_AUDIO_BYTES + 1];
        for (id, audio, status, reason) in [
            (ID, &[][..], StatusCode::BAD_REQUEST, "empty_audio"),
            (
                ID,
                b"not-audio".as_slice(),
                StatusCode::UNSUPPORTED_MEDIA_TYPE,
                "unsupported_audio_format",
            ),
            (
                ID,
                &AUDIO[..AUDIO.len() - 1],
                StatusCode::BAD_REQUEST,
                "invalid_audio",
            ),
            (
                ID,
                TOO_LONG,
                StatusCode::UNPROCESSABLE_ENTITY,
                "audio_too_long",
            ),
            (
                ID,
                big.as_slice(),
                StatusCode::PAYLOAD_TOO_LARGE,
                "audio_too_large",
            ),
            (
                "not-a-uuid",
                AUDIO,
                StatusCode::BAD_REQUEST,
                "invalid_request_id",
            ),
        ] {
            let (got, result) = user(&e.app, &bot.id, id, audio).await;
            assert_eq!((got, result["reason"].as_str()), (status, Some(reason)));
        }
        let count: i64 = sqlx::query_scalar("SELECT count(*) FROM voice_transcription_requests")
            .fetch_one(&e.app.db)
            .await
            .unwrap();
        assert_eq!(count, 0);
    }

    #[tokio::test]
    async fn voice_transcription_is_claimed_once_even_when_the_caller_drops() {
        let (e, bot) = fixture().await;
        let fake = Arc::new(Fake::default());
        let server = Router::new()
            .route("/v1/audio/transcriptions", post(fake_transcribe))
            .with_state(fake.clone());
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let server = tokio::spawn(async move { axum::serve(listener, server).await.unwrap() });
        *e.app.voice_transcription.endpoint.lock().unwrap() =
            Some(format!("http://{addr}/v1/audio/transcriptions"));

        let app = e.app.clone();
        let id = bot.id.clone();
        let first = tokio::spawn(async move { user(&app, &id, ID, AUDIO).await });
        tokio::time::timeout(Duration::from_secs(4), fake.entered.notified())
            .await
            .unwrap();
        first.abort();
        assert!(first.await.unwrap_err().is_cancelled());
        for (id, audio, reason) in [
            (ID, AUDIO, "transcription_in_progress"),
            (NEXT_ID, AUDIO, "voice_busy"),
            (ID, b"changed", "request_id_conflict"),
        ] {
            let (status, value) = user(&e.app, &bot.id, id, audio).await;
            assert_eq!(
                (status, value["reason"].as_str()),
                (StatusCode::CONFLICT, Some(reason))
            );
        }
        fake.resume.notify_one();
        let result = tokio::time::timeout(Duration::from_secs(4), async {
            loop {
                let result = user(&e.app, &bot.id, ID, AUDIO).await;
                if result.0 != StatusCode::CONFLICT {
                    break result;
                }
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        assert_eq!(
            result,
            (StatusCode::OK, json!({"request_id":ID,"text":"語音測試"}))
        );
        assert_eq!(fake.calls.load(Ordering::SeqCst), 1);
        {
            let fields = fake.fields.lock().unwrap();
            let values = |name: &str| {
                fields
                    .iter()
                    .filter(|(key, _)| key == name)
                    .map(|(_, v)| v.as_slice())
                    .collect::<Vec<_>>()
            };
            assert_eq!(values("model"), [MODEL.as_bytes()]);
            assert_eq!(values("prompt"), [PROMPT.as_bytes()]);
            assert_eq!(values("file"), [AUDIO]);
            assert_eq!(values("languages[]"), [b"zh-tw".as_slice(), b"en"]);
            assert_eq!(
                values("keywords[]"),
                [
                    b"Voice Fixture".as_slice(),
                    b"Test Project",
                    b"herdr",
                    b"AG Man",
                    b"SQLite",
                    b"m4p"
                ]
            );
        }
        e.app
            .voice_transcription
            .admissions
            .lock()
            .unwrap()
            .results
            .clear();
        let (status, result) = user(&e.app, &bot.id, ID, AUDIO).await;
        assert_eq!(
            (status, result["reason"].as_str()),
            (StatusCode::GONE, Some("transcription_expired"))
        );
        assert_eq!(fake.calls.load(Ordering::SeqCst), 1);
        e.app.shutdown.cancel();
        server.abort();
    }

    #[tokio::test]
    async fn voice_transcription_explicit_upstream_errors_are_not_retried() {
        let (e, bot) = fixture().await;
        let calls = Arc::new(AtomicUsize::new(0));
        let count = calls.clone();
        let server = Router::new().route(
            "/v1/audio/transcriptions",
            post(move || {
                let calls = count.clone();
                async move {
                    if calls.fetch_add(1, Ordering::SeqCst) == 0 {
                        StatusCode::TOO_MANY_REQUESTS
                    } else {
                        StatusCode::BAD_GATEWAY
                    }
                }
            }),
        );
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let server = tokio::spawn(async move { axum::serve(listener, server).await.unwrap() });
        *e.app.voice_transcription.endpoint.lock().unwrap() =
            Some(format!("http://{addr}/v1/audio/transcriptions"));
        for (id, status, reason) in [
            (
                ID,
                StatusCode::TOO_MANY_REQUESTS,
                "transcription_rate_limited",
            ),
            (
                NEXT_ID,
                StatusCode::BAD_GATEWAY,
                "transcription_upstream_error",
            ),
        ] {
            let first = user(&e.app, &bot.id, id, AUDIO).await;
            assert_eq!(
                (first.0, first.1["reason"].as_str()),
                (status, Some(reason))
            );
            assert_eq!(user(&e.app, &bot.id, id, AUDIO).await, first);
        }
        assert_eq!(calls.load(Ordering::SeqCst), 2);
        e.app
            .voice_transcription
            .admissions
            .lock()
            .unwrap()
            .results
            .clear();
        let (status, result) = user(&e.app, &bot.id, ID, AUDIO).await;
        assert_eq!(
            (status, result["reason"].as_str()),
            (StatusCode::CONFLICT, Some("transcription_unconfirmed"))
        );
        assert_eq!(calls.load(Ordering::SeqCst), 2);
        e.app.shutdown.cancel();
        server.abort();
    }

    #[tokio::test]
    async fn voice_transcription_names_the_http_timeout() {
        let server = Router::new().route(
            "/v1/audio/transcriptions",
            post(|| async { std::future::pending::<StatusCode>().await }),
        );
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let server = tokio::spawn(async move { axum::serve(listener, server).await.unwrap() });
        let endpoint = format!("http://{addr}/v1/audio/transcriptions");
        let request = UpstreamRequest::new(
            endpoint,
            "sk-test-voice".into(),
            AUDIO.to_vec(),
            AudioFormat::Ogg,
            &[],
        )
        .unwrap();
        let request = UpstreamRequest(request.0.timeout(Duration::from_millis(100)));
        assert_eq!(request.send().await, Err(TIMEOUT));
        server.abort();
    }
}
