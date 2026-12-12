#[path = "../../../../../../../daemon/src/zh_convert.rs"]
#[allow(dead_code)]
mod zh_convert;
mod message_translate { pub fn is_mostly_english(_: &str) -> bool { false } }

use axum::body::Body;
use axum::extract::{Form, FromRequest, FromRequestParts, Json, OptionalFromRequest, Query, Request};
use axum::response::IntoResponse;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::collections::BTreeMap;

#[derive(Serialize, Deserialize)]
struct Basic { name: String, n: i64, flag: bool }
#[derive(Serialize, Deserialize)]
struct Opts { a: Option<String>, u: Option<u32>, f: Option<f64>, #[serde(default)] list: Vec<String>, #[serde(default)] on: bool }
#[derive(Serialize, Deserialize)]
struct Inner { x: u8 }
#[derive(Serialize, Deserialize)]
struct Nested { inner: Inner, items: Vec<Inner>, m: BTreeMap<String, i64> }
#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct Strict { a: String, b: Option<bool> }
#[derive(Serialize, Deserialize)]
struct One { v: Value }
#[derive(Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
enum ShareFolderIn { New { name: String }, Existing { path: String } }
#[derive(Serialize, Deserialize)]
struct Tagged { folder: ShareFolderIn }
#[derive(Serialize, Deserialize)]
struct Params { need: String, #[serde(default)] text: String, opt: Option<String>, i: Option<i64>, u: Option<u64>, on: Option<bool> }

async fn refused(r: impl IntoResponse) -> Value {
    let r = r.into_response();
    let status = r.status().as_u16();
    let body = axum::body::to_bytes(r.into_body(), usize::MAX).await.unwrap();
    json!({"status": status, "message": String::from_utf8_lossy(&body)})
}

fn request(method: &str, query: &str, content_type: Option<&str>, body: &str) -> Request {
    let mut b = Request::builder().method(method).uri(format!("/x{query}"));
    if let Some(ct) = content_type { b = b.header("content-type", ct); }
    b.body(Body::from(body.to_string())).unwrap()
}

async fn body<T: Serialize + serde::de::DeserializeOwned>(req: Request) -> Value {
    match <Json<T> as FromRequest<()>>::from_request(req, &()).await {
        Ok(Json(v)) => json!({"ok": v}),
        Err(e) => refused(e).await,
    }
}

async fn run(case: &[Option<String>]) -> Value {
    let what = case[0].as_deref().unwrap();
    let (ct, text) = (case[1].as_deref(), case[2].as_deref().unwrap());
    let req = || request("POST", "", ct, text);
    match what {
        "basic" => body::<Basic>(req()).await,
        "opts" => body::<Opts>(req()).await,
        "nested" => body::<Nested>(req()).await,
        "strict" => body::<Strict>(req()).await,
        "one" => body::<One>(req()).await,
        "value" => body::<Value>(req()).await,
        "tagged" => body::<Tagged>(req()).await,
        "optional" => match <Json<Opts> as OptionalFromRequest<()>>::from_request(req(), &()).await {
            Ok(v) => json!({"ok": v.map(|Json(v)| v)}),
            Err(e) => refused(e).await,
        },
        "form" => match Form::<Params>::from_request(req(), &()).await {
            Ok(Form(v)) => json!({"ok": v}),
            Err(e) => refused(e).await,
        },
        "query" => {
            let (mut parts, _) = request("GET", &format!("?{text}"), None, "").into_parts();
            match Query::<Params>::from_request_parts(&mut parts, &()).await {
                Ok(Query(v)) => json!({"ok": v}),
                Err(e) => refused(e).await,
            }
        }
        "zh" => json!([zh_convert::is_mostly_simplified(text), zh_convert::to_traditional(text)]),
        other => panic!("unknown case {other}"),
    }
}

#[tokio::main(flavor = "current_thread")]
async fn main() {
    let cases: Vec<Vec<Option<String>>> = serde_json::from_reader(std::fs::File::open(std::env::args().nth(1).unwrap()).unwrap()).unwrap();
    for case in &cases {
        println!("{}", run(case).await);
    }
}
