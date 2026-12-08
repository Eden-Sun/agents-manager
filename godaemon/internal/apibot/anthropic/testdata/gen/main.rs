#![allow(dead_code)]

mod protocol {
    #[derive(serde::Serialize)]
    pub struct Response {
        pub id: String,
        pub model: String,
        pub content: Vec<serde_json::Value>,
        pub stop_reason: String,
        pub usage: serde_json::Value,
    }
}

#[path = "../../../../../../daemon/src/api_bot/sse.rs"]
mod sse;

use serde_json::{json, Value};
use sse::{StreamAssembler, StreamError};

fn run(chunks: &[&[u8]]) -> Value {
    let mut a = StreamAssembler::new();
    for c in chunks {
        if let Err(e) = a.feed(c) {
            return error(e);
        }
    }
    let p = a.progress().clone();
    let progress = json!([p.text_tail, p.generated_chars, p.other_bytes, p.input_tokens, p.output_tokens, p.cache_read_tokens, p.cache_creation_tokens, p.speed]);
    match a.finish() {
        Ok(r) => json!({"response": serde_json::to_string(&r).unwrap(), "progress": progress}),
        Err(e) => error(e),
    }
}

fn error(e: StreamError) -> Value {
    match e {
        StreamError::Invalid => json!({"error": "invalid"}),
        StreamError::Api { kind, message } => json!({"error": "api", "kind": kind, "message": message}),
    }
}

fn data(events: &[&str]) -> Vec<u8> {
    events.iter().map(|e| format!("data: {e}\n\n")).collect::<String>().into_bytes()
}

fn main() {
    const START: &str = r#"{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":25,"output_tokens":1,"cache_read_input_tokens":7,"cache_creation_input_tokens":3,"speed":"standard","service_tier":"standard"}}}"#;
    const TEXT: &str = r#"{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}"#;
    const TOOL: &str = r#"{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"bash","input":{}}}"#;
    const STOP0: &str = r#"{"type":"content_block_stop","index":0}"#;
    const END: &str = r#"{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":15}}"#;
    const DONE: &str = r#"{"type":"message_stop"}"#;
    let delta = |d: &str| format!(r#"{{"type":"content_block_delta","index":0,"delta":{d}}}"#);

    let mut cases: Vec<(&str, Vec<u8>)> = Vec::new();
    let t1 = delta(r#"{"type":"text_delta","text":"héllo 世界 🎉   <a&b> \u0001 😀"}"#);
    let t2 = delta(r#"{"type":"citations_delta","citation":{"z":1.0,"a":1e2,"n":-0,"big":18446744073709551616,"f":0.1}}"#);
    let t3 = delta(r#"{"type":"citations_delta","citation":null}"#);
    cases.push(("text_unicode_citations", data(&[START, TEXT, r#"{"type":"ping"}"#, &t1, &t2, &t3, STOP0, END, DONE])));
    let j1 = delta(r#"{"type":"input_json_delta","partial_json":"{\"command\": \"ls "}"#);
    let j2 = delta(r#"{"type":"input_json_delta","partial_json":"-la 目錄\",\"n\":2.50}"}"#);
    cases.push(("tool_input", data(&[START, TOOL, &j1, &j2, STOP0, END, DONE])));
    let blank = delta(r#"{"type":"input_json_delta","partial_json":"  "}"#);
    cases.push(("tool_blank_input", data(&[START, TOOL, &blank, STOP0, END, DONE])));
    let th = delta(r#"{"type":"thinking_delta","thinking":"想一下"}"#);
    let sig = delta(r#"{"type":"signature_delta","signature":"EqQB"}"#);
    let comp = delta(r#"{"type":"compaction_delta","content":"Summary."}"#);
    let compn = delta(r#"{"type":"compaction_delta","content":null}"#);
    cases.push(("thinking_compaction", data(&[
        START,
        r#"{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":null}}"#,
        &th, &sig, &compn, &comp, STOP0,
        r#"{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9,"speed":null,"extra":null,"iterations":[{"type":"compaction","input_tokens":100}]}}"#,
        DONE,
    ])));
    cases.push(("usage_non_integer", data(&[START, r#"{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":1.0,"output_tokens":-1,"speed":5}}"#, DONE])));
    cases.push(("multi_line_data", b"data: {\"type\":\"message_start\",\ndata:\"message\":{\"id\":\"m\",\"model\":\"x\",\"stop_reason\":\"end_turn\"}}\n\nevent: x\nid: 1\nretry\n\ndata: {\"type\":\"message_stop\"}\n\n".to_vec()));
    let mut crlf = b": keepalive\r\n".to_vec();
    crlf.extend(format!("data: {START}\r\n\r\ndata: {END}\r\n\r\ndata: {DONE}").into_bytes());
    cases.push(("crlf_no_final_blank", crlf));
    cases.push(("error_event", data(&[START, TEXT, r#"{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}"#])));
    cases.push(("error_event_empty", data(&[r#"{"type":"error"}"#])));
    cases.push(("truncated", data(&[START, END])));
    cases.push(("not_started", data(&[TEXT])));
    cases.push(("bad_json", b"data: {not json}\n\n".to_vec()));
    cases.push(("trailing_json", b"data: {\"type\":\"ping\"} x\n\n".to_vec()));
    cases.push(("bad_utf8", b"data: {\"type\":\"\xff\"}\n\n".to_vec()));
    cases.push(("lone_surrogate", data(&[START, TEXT, &delta(r#"{"type":"text_delta","text":"\ud800"}"#), STOP0, END, DONE])));
    cases.push(("bad_index", data(&[START, r#"{"type":"content_block_start","index":2,"content_block":{"type":"text"}}"#])));
    cases.push(("float_index", data(&[START, r#"{"type":"content_block_start","index":0.0,"content_block":{"type":"text"}}"#])));
    let bad = delta(r#"{"type":"input_json_delta","partial_json":"{\"a\":"}"#);
    cases.push(("bad_tool_json", data(&[START, TOOL, &bad, STOP0])));
    cases.push(("unfinished_tool_json", data(&[START, TOOL, &j1, END, DONE])));
    cases.push(("after_stop", data(&[START, END, DONE, r#"{"type":"ping"}"#])));
    cases.push(("double_start", data(&[START, START])));
    cases.push(("text_not_string", data(&[START, r#"{"type":"content_block_start","index":0,"content_block":{"type":"text","text":1}}"#, &delta(r#"{"type":"text_delta","text":"a"}"#)])));
    cases.push(("unknown", data(&[START, r#"{"type":"future"}"#, TEXT, &delta(r#"{"type":"future_delta"}"#), STOP0, END, DONE])));
    cases.push(("no_stop_reason", data(&[START, DONE])));
    cases.push(("empty", Vec::new()));

    let out: Vec<Value> = cases
        .iter()
        .map(|(name, body)| {
            let whole = run(&[body]);
            for size in 1..=17 {
                let chunks: Vec<&[u8]> = body.chunks(size).collect();
                assert_eq!(run(&chunks), whole, "{name} size {size}");
            }
            let hex: String = body.iter().map(|b| format!("{b:02x}")).collect();
            json!({"name": name, "body_hex": hex, "want": whole})
        })
        .collect();
    let path = concat!(env!("CARGO_MANIFEST_DIR"), "/../sse_fixtures.json");
    std::fs::write(path, serde_json::to_string_pretty(&out).unwrap() + "\n").unwrap();
}
