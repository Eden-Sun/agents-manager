use super::protocol::{Message, Options};
use super::sse::StreamProgress;
use serde_json::json;

const NOW: i64 = 1_700_000_000_000;

fn res<T: serde::Serialize>(r: Result<T, QuoteError>) -> Value {
    match r {
        Ok(v) => serde_json::to_value(v).unwrap(),
        Err(e) => json!({ "err": format!("{e:?}") }),
    }
}

fn expand(v: &Value) -> Value {
    match v {
        Value::Object(m) if m.len() == 1 && m.contains_key("$repeat") => {
            let spec = &m["$repeat"];
            let c = spec["c"].as_str().unwrap();
            let n = spec["n"].as_u64().unwrap() as usize;
            Value::String(c.repeat(n))
        }
        Value::Object(m) => Value::Object(m.iter().map(|(k, x)| (k.clone(), expand(x))).collect()),
        Value::Array(a) => Value::Array(a.iter().map(expand).collect()),
        other => other.clone(),
    }
}

fn envelope(body: &Value, messages: &Value, prev: &Value, options: Options, speed: &str) -> RequestEnvelope {
    RequestEnvelope {
        body: body.clone(),
        messages: serde_json::from_value(messages.clone()).unwrap(),
        previous: if prev.is_null() { None } else { Some(serde_json::from_value(prev.clone()).unwrap()) },
        options,
        speed: speed.into(),
    }
}

fn run(name: &str, input: &Value) -> Value {
    let i = &expand(input);
    match name {
        "to_micro" => json!(to_micro(i.as_i64().unwrap())),
        "speed_factor" => res(speed_factor(i.as_str().unwrap())),
        "rates" => res(rates(i.as_str().unwrap()).map(|r| {
            json!({ "input": r.input, "write_5m": r.write_5m, "write_1h": r.write_1h, "read": r.read, "output": r.output, "version": r.version })
        })),
        "media_adjusted_bytes" => res(media_adjusted_bytes(i)),
        "input_token_bound" => {
            let e = envelope(&i["body"], &i["messages"], &i["previous_response"], Options::default(), "standard");
            res(input_token_bound(&e))
        }
        "previous_usage_prefix" => {
            let resp: Response = serde_json::from_value(i.clone()).unwrap();
            json!(previous_usage_prefix(&resp))
        }
        "prefix_cache_warm" => {
            let prev: Response = serde_json::from_value(i["prev"].clone()).unwrap();
            let options: Options = serde_json::from_value(i["options"].clone()).unwrap();
            json!(prefix_cache_warm(&prev, &options, i["now_ms"].as_i64().unwrap()))
        }
        "reserve_microusd" => match rates(i["model"].as_str().unwrap()) {
            Ok(r) => res(reserve_microusd(
                i["input_bound"].as_u64().unwrap(),
                i["max_tokens"].as_u64().unwrap() as u32,
                i["speed"].as_str().unwrap(),
                &r,
                i["previous_prefix"].as_u64(),
                i["ttl_1h"].as_bool().unwrap(),
                i["web_search"].as_bool().unwrap(),
            )),
            Err(e) => res::<i64>(Err(e)),
        },
        "running_cost_microusd" => {
            let p = &i["progress"];
            let progress = StreamProgress {
                text_tail: String::new(),
                generated_chars: p["generated_chars"].as_u64().unwrap() as usize,
                other_bytes: p["other_bytes"].as_u64().unwrap() as usize,
                input_tokens: p["input_tokens"].as_u64().unwrap(),
                output_tokens: p["output_tokens"].as_u64().unwrap(),
                cache_read_tokens: p["cache_read_tokens"].as_u64().unwrap(),
                cache_creation_tokens: p["cache_creation_tokens"].as_u64().unwrap(),
                speed: p["speed"].as_str().map(String::from),
            };
            json!(running_cost_microusd(
                i["model"].as_str().unwrap(),
                i["fast"].as_bool().unwrap(),
                i["ttl_1h"].as_bool().unwrap(),
                &progress,
            ))
        }
        "forbidden" => json!(forbidden(
            &i["value"],
            i["allow_1h"].as_bool().unwrap(),
            i["allow_search"].as_bool().unwrap(),
            i["allow_fetch"].as_bool().unwrap(),
        )),
        "classify_usage_problem" => {
            let r = &i["request"];
            let options: Options = serde_json::from_value(r["options"].clone()).unwrap();
            let e = envelope(&r["body"], &r["messages"], &r["previous_response"], options, r["speed"].as_str().unwrap());
            let resp: Response = serde_json::from_value(i["response"].clone()).unwrap();
            json!(classify_usage_problem(&e, &resp))
        }
        other => panic!("unknown fn {other}"),
    }
}

fn case(out: &mut Vec<Value>, name: &str, input: Value) {
    let result = run(name, &input);
    out.push(json!({ "fn": name, "in": input, "out": serde_json::to_string(&result).unwrap() }));
}

fn resp(model: &str, usage: Value) -> Value {
    json!({ "id": "fake", "model": model, "content": [], "stop_reason": "end_turn", "usage": usage })
}

fn base_options(model: &str) -> Value {
    json!({
        "model": model, "effort": "high", "fast": false, "max_tokens": 1024,
        "compact_at_input_tokens": 0, "clear_tool_uses_at_input_tokens": 0,
        "clear_tool_uses_keep": 3, "clear_tool_uses_clear_at_least": 5000,
        "cache_ttl_1h": false, "web_search": false, "web_fetch": false
    })
}

fn small_body() -> Value {
    json!({ "system": "s", "messages": [{ "role": "user", "content": "hi" }] })
}

fn small_messages() -> Value {
    json!([{ "role": "user", "content": "hi" }])
}

fn classify_case(out: &mut Vec<Value>, name_hint: &str, options: Value, speed: &str, usage: Value, model: &str) {
    let _ = name_hint;
    let request = json!({ "body": small_body(), "messages": small_messages(), "previous_response": null, "options": options, "speed": speed });
    case(out, "classify_usage_problem", json!({ "request": request, "response": resp(model, usage) }));
}

fn valid_usage() -> Value {
    json!({
        "input_tokens": 8, "output_tokens": 12, "speed": "standard",
        "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0
    })
}

fn with_field(mut v: Value, key: &str, value: Value) -> Value {
    v[key] = value;
    v
}

fn without_field(mut v: Value, key: &str) -> Value {
    v.as_object_mut().unwrap().remove(key);
    v
}

fn fixture_messages(fx: &Value, usage: &Value) -> Value {
    if let Some(msgs) = fx.get("request_messages") {
        return msgs.clone();
    }
    let max_iter_tokens = usage
        .get("iterations")
        .and_then(Value::as_array)
        .map(|arr| {
            arr.iter()
                .map(|it| {
                    let i_in = it.get("input_tokens").and_then(Value::as_u64).unwrap_or(0);
                    let i_read = it.get("cache_read_input_tokens").and_then(Value::as_u64).unwrap_or(0);
                    let i_write = it.get("cache_creation_input_tokens").and_then(Value::as_u64).unwrap_or(0);
                    i_in + i_read + i_write
                })
                .max()
                .unwrap_or(0)
        })
        .unwrap_or(0);
    let top_tokens = usage.get("input_tokens").and_then(Value::as_u64).unwrap_or(0)
        + usage.get("cache_read_input_tokens").and_then(Value::as_u64).unwrap_or(0)
        + usage.get("cache_creation_input_tokens").and_then(Value::as_u64).unwrap_or(0);
    let needed = max_iter_tokens.max(top_tokens);
    let prompt_len = (needed as usize * 3).max(100);
    json!([{ "role": "user", "content": { "$repeat": { "c": "x", "n": prompt_len } } }])
}

fn fixture_cases(out: &mut Vec<Value>) {
    let dir = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../../../../daemon/tests/fixtures/api_bot");
    let mut paths: Vec<_> = std::fs::read_dir(&dir).unwrap().map(|e| e.unwrap().path()).collect();
    paths.sort();
    for path in paths {
        if path.extension().and_then(|s| s.to_str()) != Some("json") {
            continue;
        }
        let fx: Value = serde_json::from_str(&std::fs::read_to_string(&path).unwrap()).unwrap();
        let model = fx["model"].as_str().unwrap();
        let o = &fx["request_options"];
        let options = json!({
            "model": o.get("model").and_then(Value::as_str).unwrap_or(model),
            "effort": o.get("effort").and_then(Value::as_str).unwrap_or("high"),
            "fast": o.get("fast").and_then(Value::as_bool).unwrap_or(false),
            "max_tokens": o.get("max_tokens").and_then(Value::as_u64).unwrap_or(32000),
            "compact_at_input_tokens": o.get("compact_at_input_tokens").and_then(Value::as_u64).unwrap_or(0),
            "clear_tool_uses_at_input_tokens": o.get("clear_tool_uses_at_input_tokens").and_then(Value::as_u64).unwrap_or(0),
            "clear_tool_uses_keep": o.get("clear_tool_uses_keep").and_then(Value::as_u64).unwrap_or(3),
            "clear_tool_uses_clear_at_least": o.get("clear_tool_uses_clear_at_least").and_then(Value::as_u64).unwrap_or(5000),
            "cache_ttl_1h": o.get("cache_ttl_1h").and_then(Value::as_bool).unwrap_or(false),
            "web_search": o.get("web_search").and_then(Value::as_bool).unwrap_or(false),
            "web_fetch": o.get("web_fetch").and_then(Value::as_bool).unwrap_or(false),
        });
        let fast = options["fast"].as_bool().unwrap();
        let usage = &fx["response"]["usage"];
        let messages = fixture_messages(&fx, usage);
        let body = json!({ "system": "fixture system", "messages": messages });
        let request = json!({ "body": body, "messages": messages, "previous_response": null, "options": options, "speed": if fast { "fast" } else { "standard" } });
        case(out, "classify_usage_problem", json!({ "request": request, "response": fx["response"] }));
    }
}

fn classify_cases(out: &mut Vec<Value>) {
    let opus = "claude-opus-5-5";
    let std_opts = base_options(opus);
    let fast_opts = with_field(base_options(opus), "fast", json!(true));
    let search_opts = with_field(with_field(base_options(opus), "web_search", json!(true)), "web_fetch", json!(true));
    let v = valid_usage();
    classify_case(out, "valid", std_opts.clone(), "standard", v.clone(), opus);
    classify_case(out, "model_mismatch", std_opts.clone(), "standard", v.clone(), "claude-fable-5-2");
    classify_case(out, "unsupported_request_model", base_options("claude-haiku-5-5"), "standard", v.clone(), "claude-haiku-5-5");
    classify_case(out, "usage_not_object", std_opts.clone(), "standard", json!([1, 2]), opus);
    classify_case(out, "unknown_usage_key", std_opts.clone(), "standard", with_field(v.clone(), "foo", json!(1)), opus);
    classify_case(out, "missing_input", std_opts.clone(), "standard", without_field(v.clone(), "input_tokens"), opus);
    classify_case(out, "missing_output", std_opts.clone(), "standard", without_field(v.clone(), "output_tokens"), opus);
    classify_case(out, "missing_speed", std_opts.clone(), "standard", without_field(v.clone(), "speed"), opus);
    classify_case(out, "unknown_speed", std_opts.clone(), "standard", with_field(v.clone(), "speed", json!("turbo")), opus);
    classify_case(out, "standard_request_fast_response", std_opts.clone(), "standard", with_field(v.clone(), "speed", json!("fast")), opus);
    classify_case(out, "missing_cache_creation", std_opts.clone(), "standard", without_field(v.clone(), "cache_creation_input_tokens"), opus);
    classify_case(out, "missing_cache_read", std_opts.clone(), "standard", without_field(v.clone(), "cache_read_input_tokens"), opus);
    classify_case(out, "cache_creation_detail_not_object", std_opts.clone(), "standard", with_field(v.clone(), "cache_creation", json!("x")), opus);
    classify_case(out, "cache_creation_detail_extra_key", std_opts.clone(), "standard", with_field(v.clone(), "cache_creation", json!({"ephemeral_1h_input_tokens": 0, "ephemeral_5m_input_tokens": 0, "other": 0})), opus);
    classify_case(out, "cache_creation_detail_missing_1h", std_opts.clone(), "standard", with_field(v.clone(), "cache_creation", json!({"ephemeral_5m_input_tokens": 0})), opus);
    classify_case(out, "cache_creation_detail_missing_5m", std_opts.clone(), "standard", with_field(v.clone(), "cache_creation", json!({"ephemeral_1h_input_tokens": 0})), opus);
    classify_case(out, "cache_creation_detail_sum_mismatch", std_opts.clone(), "standard", with_field(with_field(v.clone(), "cache_creation_input_tokens", json!(3)), "cache_creation", json!({"ephemeral_1h_input_tokens": 1, "ephemeral_5m_input_tokens": 1})), opus);
    classify_case(out, "cache_creation_detail_ok", std_opts.clone(), "standard", with_field(with_field(v.clone(), "cache_creation_input_tokens", json!(2)), "cache_creation", json!({"ephemeral_1h_input_tokens": 1, "ephemeral_5m_input_tokens": 1})), opus);
    classify_case(out, "server_tool_not_object", std_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!(1)), opus);
    classify_case(out, "server_tool_extra_key", std_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!({"web_search_requests": 0, "web_fetch_requests": 0, "x": 1})), opus);
    classify_case(out, "server_tool_search_unauthorized", std_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!({"web_search_requests": 1, "web_fetch_requests": 0})), opus);
    classify_case(out, "server_tool_fetch_unauthorized", std_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!({"web_search_requests": 0, "web_fetch_requests": 2})), opus);
    classify_case(out, "server_tool_search_authorized", search_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!({"web_search_requests": 3, "web_fetch_requests": 2})), opus);
    classify_case(out, "server_tool_missing_search", std_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!({"web_fetch_requests": 0})), opus);
    classify_case(out, "server_tool_missing_fetch", std_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!({"web_search_requests": 0})), opus);
    classify_case(out, "server_tool_search_negative", std_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!({"web_search_requests": -1, "web_fetch_requests": 0})), opus);
    classify_case(out, "server_tool_fetch_null_count", std_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!({"web_search_requests": 0, "web_fetch_requests": null})), opus);
    classify_case(out, "server_tool_null_ok", std_opts.clone(), "standard", with_field(v.clone(), "server_tool_use", json!(null)), opus);
    classify_case(out, "thinking_exceeds_output", std_opts.clone(), "standard", with_field(v.clone(), "output_tokens_details", json!({"thinking_tokens": 13})), opus);
    classify_case(out, "details_extra_key", std_opts.clone(), "standard", with_field(v.clone(), "output_tokens_details", json!({"thinking_tokens": 1, "x": 1})), opus);
    classify_case(out, "details_not_object", std_opts.clone(), "standard", with_field(v.clone(), "output_tokens_details", json!(5)), opus);
    classify_case(out, "details_missing_thinking", std_opts.clone(), "standard", with_field(v.clone(), "output_tokens_details", json!({"foo": 1})), opus);
    classify_case(out, "details_ok", std_opts.clone(), "standard", with_field(v.clone(), "output_tokens_details", json!({"thinking_tokens": 12})), opus);
    classify_case(out, "service_tier_string", std_opts.clone(), "standard", with_field(v.clone(), "service_tier", json!("priority")), opus);
    classify_case(out, "service_tier_number", std_opts.clone(), "standard", with_field(v.clone(), "service_tier", json!(5)), opus);
    classify_case(out, "service_tier_bool", std_opts.clone(), "standard", with_field(v.clone(), "service_tier", json!(true)), opus);
    classify_case(out, "service_tier_standard_ok", std_opts.clone(), "standard", with_field(v.clone(), "service_tier", json!("standard")), opus);
    classify_case(out, "inference_geo_string", std_opts.clone(), "standard", with_field(v.clone(), "inference_geo", json!("us")), opus);
    classify_case(out, "inference_geo_global_ok", std_opts.clone(), "standard", with_field(v.clone(), "inference_geo", json!("global")), opus);
    classify_case(out, "total_input_over_bound", std_opts.clone(), "standard", with_field(v.clone(), "input_tokens", json!(1_000_001)), opus);
    classify_case(out, "output_over_max_tokens", std_opts.clone(), "standard", with_field(v.clone(), "output_tokens", json!(2000)), opus);
    classify_case(out, "fast_request_fast_response_ok", fast_opts.clone(), "fast", with_field(v.clone(), "speed", json!("fast")), opus);
    let iters = |items: Value| with_field(v.clone(), "iterations", items);
    classify_case(out, "iteration_not_object", std_opts.clone(), "standard", iters(json!([1])), opus);
    classify_case(out, "iteration_missing_type", std_opts.clone(), "standard", iters(json!([{"input_tokens": 1, "output_tokens": 1}])), opus);
    classify_case(out, "iteration_unknown_type", std_opts.clone(), "standard", iters(json!([{"type": "mystery", "input_tokens": 1, "output_tokens": 1}])), opus);
    classify_case(out, "iteration_missing_input", std_opts.clone(), "standard", iters(json!([{"type": "message", "output_tokens": 1}])), opus);
    classify_case(out, "iteration_missing_output", std_opts.clone(), "standard", iters(json!([{"type": "message", "input_tokens": 1}, {"type": "message", "input_tokens": 1}])), opus);
    classify_case(out, "iteration_total_over_bound", std_opts.clone(), "standard", iters(json!([{"type": "message", "input_tokens": 1_000_000, "output_tokens": 1, "cache_read_input_tokens": 1_000_000}])), opus);
    classify_case(out, "iteration_message_output_over_max", std_opts.clone(), "standard", iters(json!([{"type": "message", "input_tokens": 1, "output_tokens": 1025}])), opus);
    classify_case(out, "iteration_compaction_output_allowed", std_opts.clone(), "standard", iters(json!([{"type": "compaction", "input_tokens": 1, "output_tokens": 5000}])), opus);
    classify_case(out, "iteration_cache_creation_not_object", std_opts.clone(), "standard", iters(json!([{"type": "message", "input_tokens": 1, "output_tokens": 1, "cache_creation_input_tokens": 1, "cache_creation": 1}])), opus);
    classify_case(out, "iteration_cache_creation_unknown_key", std_opts.clone(), "standard", iters(json!([{"type": "message", "input_tokens": 1, "output_tokens": 1, "cache_creation": {"x": 1}}])), opus);
    classify_case(out, "iteration_cache_creation_sum_mismatch", std_opts.clone(), "standard", iters(json!([{"type": "message", "input_tokens": 1, "output_tokens": 1, "cache_creation_input_tokens": 5, "cache_creation": {"ephemeral_1h_input_tokens": 1, "ephemeral_5m_input_tokens": 1}}])), opus);
    classify_case(out, "iterations_ok", std_opts.clone(), "standard", iters(json!([{"type": "compaction", "input_tokens": 40, "output_tokens": 900, "cache_creation_input_tokens": 100}, {"type": "message", "input_tokens": 10, "output_tokens": 500, "cache_read_input_tokens": 200}])), opus);
    classify_case(out, "iterations_empty_falls_back", std_opts.clone(), "standard", iters(json!([])), opus);
    classify_case(out, "iterations_null_top_level_cache_missing", std_opts.clone(), "standard", without_field(iters(json!([{"type": "message", "input_tokens": 1, "output_tokens": 1}])), "cache_creation_input_tokens"), opus);
}

fn forbidden_cases(out: &mut Vec<Value>) {
    let cases = [
        (json!({"cache_control": {"type": "ephemeral"}}), false, false, false),
        (json!({"cache_control": {"type": "ephemeral", "ttl": "1h"}}), false, false, false),
        (json!({"cache_control": {"type": "ephemeral", "ttl": "1h"}}), true, false, false),
        (json!({"cache_control": {"ttl": "1h", "type": "ephemeral"}}), true, false, false),
        (json!({"cache_control": {"type": "ephemeral", "ttl": "24h"}}), true, false, false),
        (json!({"cache_control": null}), true, true, true),
        (json!({"nested": [{"service_tier": "standard"}]}), false, false, false),
        (json!({"inference_geo": "global"}), false, false, false),
        (json!({"container": {}}), false, false, false),
        (json!({"type": "server_tool_use"}), false, false, false),
        (json!({"type": "server_tool_use"}), false, true, false),
        (json!({"type": "server_tool_use"}), false, false, true),
        (json!({"type": "web_search_20250305"}), false, false, true),
        (json!({"type": "web_search_20250305"}), false, true, false),
        (json!({"type": "web_search_20250305"}), false, false, false),
        (json!({"type": "web_fetch_20250910"}), false, false, true),
        (json!({"type": "web_fetch_20250910"}), false, false, false),
        (json!({"type": "text", "text": "ok"}), true, true, true),
        (json!("service_tier"), false, false, false),
        (json!([{"x": {"type": "web_fetch"}}]), false, false, false),
    ];
    for (value, a1, asearch, afetch) in cases {
        case(out, "forbidden", json!({"value": value, "allow_1h": a1, "allow_search": asearch, "allow_fetch": afetch}));
    }
}

fn running_cost_cases(out: &mut Vec<Value>) {
    let base = json!({"generated_chars": 3000, "other_bytes": 0, "input_tokens": 1000, "output_tokens": 10, "cache_read_tokens": 2000, "cache_creation_tokens": 500, "speed": null});
    for (model, fast, ttl, speed) in [
        ("claude-opus-5-5", false, false, None),
        ("claude-opus-5-5", true, false, None),
        ("claude-opus-5-5", false, true, None),
        ("claude-opus-5-5", false, false, Some("fast")),
        ("claude-opus-5-5", true, false, Some("standard")),
        ("claude-opus-5-5", false, false, Some("weird")),
        ("claude-fable-5-2", false, true, None),
        ("claude-fable-5-2", true, false, Some("fast")),
        ("probe-openai", false, false, None),
        ("unknown-model", false, false, None),
    ] {
        let mut p = base.clone();
        p["speed"] = match speed {
            Some(s) => json!(s),
            None => json!(null),
        };
        case(out, "running_cost_microusd", json!({"model": model, "fast": fast, "ttl_1h": ttl, "progress": p}));
    }
    let big = json!({"generated_chars": 0, "other_bytes": 0, "input_tokens": 1000, "output_tokens": 5000, "cache_read_tokens": 2000, "cache_creation_tokens": 500, "speed": null});
    case(out, "running_cost_microusd", json!({"model": "claude-opus-5-5", "fast": false, "ttl_1h": false, "progress": big}));
    let est = json!({"generated_chars": 4000, "other_bytes": 2000, "input_tokens": 0, "output_tokens": 1, "cache_read_tokens": 0, "cache_creation_tokens": 0, "speed": null});
    case(out, "running_cost_microusd", json!({"model": "claude-opus-5-5", "fast": false, "ttl_1h": false, "progress": est}));
}

fn prev_stamped(model: &str, effort: Option<&str>, completed: Option<i64>) -> Value {
    let mut usage = json!({"input_tokens": 10, "cache_read_input_tokens": 149990, "cache_creation_input_tokens": 0, "output_tokens": 100, "speed": "standard"});
    if let Some(e) = effort {
        usage["effort"] = json!(e);
    }
    if let Some(c) = completed {
        usage["completed_at_ms"] = json!(c);
    }
    resp(model, usage)
}

fn warm_cases(out: &mut Vec<Value>) {
    let opts = |ttl: bool, effort: &str, model: &str| {
        let mut o = base_options(model);
        o["cache_ttl_1h"] = json!(ttl);
        o["effort"] = json!(effort);
        o
    };
    let o5 = opts(false, "high", "claude-opus-5-5");
    let o1 = opts(true, "high", "claude-opus-5-5");
    let mk = |prev: Value, options: Value| json!({"prev": prev, "options": options, "now_ms": NOW});
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), Some(NOW - 60_000)), o5.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), Some(NOW)), o5.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), Some(NOW - 269_999)), o5.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), Some(NOW - 270_000)), o5.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), Some(NOW - 6 * 60_000)), o5.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), Some(NOW + 1)), o5.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), Some(NOW - 6 * 60_000)), o1.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), Some(NOW - 3_569_999)), o1.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), Some(NOW - 3_570_000)), o1.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("low"), Some(NOW - 60_000)), o5.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", None, Some(NOW - 60_000)), o5.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-fable-5-2", Some("high"), Some(NOW - 60_000)), o5.clone()));
    case(out, "prefix_cache_warm", mk(prev_stamped("claude-opus-5-5", Some("high"), None), o5.clone()));
}

fn prefix_cases(out: &mut Vec<Value>) {
    case(out, "previous_usage_prefix", resp("claude-opus-5-5", json!({"input_tokens": 2000, "cache_read_input_tokens": 1000, "cache_creation_input_tokens": 500})));
    case(out, "previous_usage_prefix", resp("claude-opus-5-5", json!({"input_tokens": 2000})));
    case(out, "previous_usage_prefix", resp("claude-opus-5-5", json!({"cache_read_input_tokens": 1000})));
    case(out, "previous_usage_prefix", resp("claude-opus-5-5", json!({"input_tokens": 2000.5})));
    case(out, "previous_usage_prefix", resp("claude-opus-5-5", json!(null)));
    case(out, "previous_usage_prefix", resp("claude-opus-5-5", json!({"invalid": true})));
    let mut compact_content = resp("claude-opus-5-5", json!({"input_tokens": 5, "cache_read_input_tokens": 5}));
    compact_content["content"] = json!([{"type": "compaction", "content": "s"}]);
    case(out, "previous_usage_prefix", compact_content);
    case(out, "previous_usage_prefix", resp("claude-opus-5-5", json!({"input_tokens": 5, "iterations": [{"type": "compaction"}]})));
    case(out, "previous_usage_prefix", resp("claude-opus-5-5", json!({"input_tokens": 5, "iterations": [{"type": "message"}]})));
}

fn bound_cases(out: &mut Vec<Value>) {
    case(out, "input_token_bound", json!({"body": small_body(), "messages": small_messages(), "previous_response": null}));
    case(out, "input_token_bound", json!({"body": {"blob": {"$repeat": {"c": "A", "n": 1_000_000}}}, "messages": small_messages(), "previous_response": null}));
    case(out, "input_token_bound", json!({"body": {"blob": {"$repeat": {"c": "中", "n": 3000}}}, "messages": small_messages(), "previous_response": null}));
    case(out, "input_token_bound", json!({"body": small_body(), "messages": small_messages(), "previous_response": resp("claude-opus-5-5", json!({"input_tokens": 2000, "cache_read_input_tokens": 1000, "cache_creation_input_tokens": 500}))}));
    case(out, "input_token_bound", json!({"body": {"blob": {"$repeat": {"c": "B", "n": 300_000}}}, "messages": [{"role": "user", "content": {"$repeat": {"c": "C", "n": 300}}}], "previous_response": resp("claude-opus-5-5", json!({"input_tokens": 2000, "cache_read_input_tokens": 1000, "cache_creation_input_tokens": 500}))}));
    case(out, "input_token_bound", json!({"body": {"blob": {"$repeat": {"c": "B", "n": 300_000}}}, "messages": [{"role": "user", "content": "short"}], "previous_response": resp("claude-opus-5-5", json!({"input_tokens": 2000, "cache_read_input_tokens": 1000, "cache_creation_input_tokens": 500, "compaction": true}))}));
    case(out, "input_token_bound", json!({"body": small_body(), "messages": small_messages(), "previous_response": resp("claude-opus-5-5", json!({"input_tokens": 1, "iterations": [{"type": "compaction"}]}))}));
    case(out, "input_token_bound", json!({"body": small_body(), "messages": small_messages(), "previous_response": resp("claude-opus-5-5", json!({"invalid": true}))}));
    case(out, "input_token_bound", json!({"body": {"images": [{"type": "image", "source": {"type": "base64", "data": {"$repeat": {"c": "A", "n": 4_000_000}}}}]}, "messages": small_messages(), "previous_response": null}));
    case(out, "input_token_bound", json!({"body": {"docs": [{"type": "document", "source": {"type": "base64", "data": {"$repeat": {"c": "B", "n": 5_300_000}}}}, {"type": "document", "source": {"type": "base64", "data": {"$repeat": {"c": "B", "n": 50}}}}]}, "messages": small_messages(), "previous_response": null}));
    case(out, "input_token_bound", json!({"body": {"docs": [{"type": "document", "source": {"type": "url", "data": {"$repeat": {"c": "B", "n": 50}}}}]}, "messages": small_messages(), "previous_response": null}));
}

fn media_cases(out: &mut Vec<Value>) {
    case(out, "media_adjusted_bytes", json!("plain"));
    case(out, "media_adjusted_bytes", json!({"a": [1, 2, {"b": null}]}));
    case(out, "media_adjusted_bytes", json!({"type": "image", "source": {"type": "base64", "data": {"$repeat": {"c": "A", "n": 4000}}}}));
    case(out, "media_adjusted_bytes", json!({"type": "image", "source": {"type": "url", "url": "https://x"}}));
    case(out, "media_adjusted_bytes", json!({"type": "document", "source": {"type": "base64", "data": {"$repeat": {"c": "B", "n": 50}}}}));
    case(out, "media_adjusted_bytes", json!({"type": "document", "source": {"type": "base64", "data": {"$repeat": {"c": "B", "n": 100_000}}}}));
    case(out, "media_adjusted_bytes", json!({"type": "document", "source": {"type": "base64", "data": {"$repeat": {"c": "B", "n": 5_300_000}}}}));
    case(out, "media_adjusted_bytes", json!([{"type": "image", "source": {"type": "base64", "data": "AA"}}, {"type": "image", "source": {"type": "base64", "data": "BB"}}]));
    case(out, "media_adjusted_bytes", json!({"type": "image", "source": {"type": "base64", "data": 7}}));
}

fn tiny_cases(out: &mut Vec<Value>) {
    for t in [-25_i64, -10, -9, -1, 0, 1, 8, 9, 10, 11, 99, 100, 101, 12_345, 1_000_000_007, 999_999_999_999_999_990] {
        case(out, "to_micro", json!(t));
    }
    for s in ["standard", "fast", "bogus", ""] {
        case(out, "speed_factor", json!(s));
    }
    for m in ["claude-opus-5-5", "claude-fable-5-2", "claude-haiku-5-5", ""] {
        case(out, "rates", json!(m));
    }
}

fn reserve_cases(out: &mut Vec<Value>) {
    for model in ["claude-opus-5-5", "claude-fable-5-2", "nope"] {
        for speed in ["standard", "fast", "bogus"] {
            for prefix in [json!(null), json!(0), json!(3500), json!(1_000_000_000_000u64)] {
                for ttl in [false, true] {
                    for web in [false, true] {
                        for bound in [0u64, 3500, 1_000_000_000_000_000] {
                            for max in [1024u32, 0] {
                                case(out, "reserve_microusd", json!({"input_bound": bound, "max_tokens": max, "speed": speed, "model": model, "previous_prefix": prefix, "ttl_1h": ttl, "web_search": web}));
                            }
                        }
                    }
                }
            }
        }
    }
}

pub fn cases() -> Vec<Value> {
    let mut out = Vec::new();
    tiny_cases(&mut out);
    reserve_cases(&mut out);
    media_cases(&mut out);
    bound_cases(&mut out);
    prefix_cases(&mut out);
    warm_cases(&mut out);
    running_cost_cases(&mut out);
    forbidden_cases(&mut out);
    classify_cases(&mut out);
    fixture_cases(&mut out);
    out
}
