

type Attempt = (
    String,
    Option<String>,
    i64,
    String,
    Option<String>,
    String,
    Option<String>,
    i64,
    Option<i64>,
    String,
    Option<String>,
);

fn s(v: &Value) -> Option<String> {
    v.as_str().map(String::from)
}

fn attempt(a: &Value) -> Attempt {
    (
        a["id"].as_str().unwrap().into(),
        s(&a["session_id"]),
        a["ordinal"].as_i64().unwrap(),
        a["requested_speed"].as_str().unwrap().into(),
        s(&a["actual_speed"]),
        a["state"].as_str().unwrap().into(),
        if a["usage"].is_null() { None } else { Some(a["usage"].to_string()) },
        a["reserved"].as_i64().unwrap(),
        a["estimated"].as_i64(),
        a["created_at"].as_str().unwrap().into(),
        s(&a["finished_at"]),
    )
}

fn run(input: &Value) -> Value {
    let i = input;
    let attempts: Vec<Attempt> = i["attempts"].as_array().unwrap().iter().map(attempt).collect();
    let completed = s(&i["turn_completed_at"]);
    let start_error = s(&i["turn_start_error"]);
    let checkpoint = if i["checkpoint"].is_null() { None } else { Some(i["checkpoint"].clone()) };
    let result = build_timeline_and_summary(
        i["bot_id"].as_str().unwrap(),
        i["turn_id"].as_str().unwrap(),
        i["turn_status"].as_str().unwrap(),
        i["turn_created_at"].as_str().unwrap(),
        completed.as_deref(),
        start_error.as_deref(),
        i["model"].as_str().unwrap(),
        i["bot_fast"].as_bool().unwrap(),
        i["cache_ttl_secs"].as_i64().unwrap(),
        i["turn_duration_ms"].as_u64(),
        &attempts,
        checkpoint.as_ref(),
    );
    result
}

fn case(out: &mut Vec<Value>, name: &str, input: Value) {
    let result = run(&input);
    out.push(json!({ "name": name, "in": input, "out": serde_json::to_string(&result).unwrap() }));
}

fn turn(bot: &str, status: &str, completed: Value, start_error: Value, model: &str, fast: bool, ttl: i64, duration: Value, attempts: Value, checkpoint: Value) -> Value {
    json!({
        "bot_id": bot, "turn_id": format!("t-{bot}"), "turn_status": status,
        "turn_created_at": "2026-11-15T01:00:00.000Z", "turn_completed_at": completed,
        "turn_start_error": start_error, "model": model, "bot_fast": fast, "cache_ttl_secs": ttl,
        "turn_duration_ms": duration, "attempts": attempts, "checkpoint": checkpoint
    })
}

fn attempt_json(id: &str, session: Value, ordinal: i64, req: &str, act: Value, state: &str, usage: Value, estimated: Value, created: &str, finished: Value) -> Value {
    json!({
        "id": id, "session_id": session, "ordinal": ordinal, "requested_speed": req, "actual_speed": act,
        "state": state, "usage": usage, "reserved": 10000, "estimated": estimated, "created_at": created, "finished_at": finished
    })
}

pub fn cases() -> Vec<Value> {
    let mut out = Vec::new();
    let opus = "claude-opus-5-5";
    let fable = "claude-fable-5-2";
    let done = json!("2026-11-15T02:00:02.000Z");
    let started = "2026-11-15T02:00:00.000Z";

    case(&mut out, "empty_turn_queued", turn("b1", "queued", json!(null), json!(null), opus, false, 300, json!(null), json!([]), json!(null)));

    let comp_usage = json!({
        "duration_ms": 1500, "stop_reason": "end_turn",
        "iterations": [
            {"type": "compaction", "input_tokens": 50, "cache_creation_input_tokens": 100000, "cache_read_input_tokens": 0, "output_tokens": 4000},
            {"type": "message", "input_tokens": 10, "cache_creation_input_tokens": 1000, "cache_read_input_tokens": 20000, "output_tokens": 500}
        ]
    });
    case(&mut out, "compaction_and_message_iterations", turn("b-comp", "completed", done.clone(), json!(null), opus, false, 300, json!(2000), json!([
        attempt_json("att-1", json!("sess-1"), 0, "standard", json!("standard"), "recorded", comp_usage, json!(58544), started, json!("2026-11-15T02:00:01.500Z"))
    ]), json!(null)));

    let cold_usage = json!({"input_tokens": 100, "output_tokens": 100, "cache_creation_input_tokens": 50000, "cache_read_input_tokens": 0, "duration_ms": 2000, "stop_reason": "end_turn"});
    case(&mut out, "cache_miss_rewrite_suggestion", turn("b-cold", "completed", json!("2026-11-15T03:00:02.000Z"), json!(null), opus, false, 300, json!(2000), json!([
        attempt_json("att-cold", json!(null), 0, "standard", json!(null), "recorded", cold_usage, json!(25240), "2026-11-15T03:00:00.000Z", json!("2026-11-15T03:00:02.000Z"))
    ]), json!(null)));

    let tools_usage = json!({
        "input_tokens": 200, "output_tokens": 50, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 1000,
        "stop_reason": "tool_use", "duration_ms": 1100,
        "tools": [{"name": "bash", "duration_ms": 320, "is_error": false}, {"name": "read_file", "duration_ms": 15, "is_error": true}]
    });
    case(&mut out, "recorded_tools", turn("b-tools", "completed", json!("2026-11-15T04:00:02.000Z"), json!(null), opus, false, 300, json!(2000), json!([
        attempt_json("att-tools", json!(null), 0, "standard", json!(null), "recorded", tools_usage, json!(1100), "2026-11-15T04:00:00.000Z", json!("2026-11-15T04:00:01.100Z"))
    ]), json!(null)));

    let plain_usage = json!({"input_tokens": 150, "output_tokens": 40, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 500, "stop_reason": "tool_use"});
    let checkpoint = json!({
        "responses": [{"stop_reason": "tool_use", "content": [
            {"type": "text", "text": "let me search"},
            {"type": "tool_use", "id": "tu_1", "name": "search_code"}
        ]}],
        "messages": [{"role": "user", "content": [
            {"type": "tool_result", "tool_use_id": "tu_1", "content": "found 1 result", "is_error": false}
        ]}]
    });
    case(&mut out, "tools_from_checkpoint", turn("b-old", "completed", json!("2026-11-15T05:00:02.000Z"), json!(null), opus, false, 300, json!(2000), json!([
        attempt_json("att-old", json!("sess-old"), 0, "standard", json!(null), "recorded", plain_usage, json!(1000), "2026-11-15T05:00:00.000Z", json!("2026-11-15T05:00:01.000Z"))
    ]), checkpoint.clone()));

    let fail_checkpoint = json!({
        "responses": [{"stop_reason": "tool_use", "content": [
            {"type": "function_call", "call_id": "c1", "name": "lookup"},
            {"type": "tool_use", "id": "tu_9", "name": "write"},
            {"type": "tool_use", "id": "tu_8"}
        ]}],
        "messages": [
            {"role": "tool_results", "content": {"results": [{"call_id": "c1", "is_error": true}]}},
            {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "tu_9", "is_error": true}]}
        ]
    });
    case(&mut out, "tools_from_checkpoint_errors", turn("b-err", "completed", json!("2026-11-15T05:10:02.000Z"), json!(null), opus, false, 300, json!(2000), json!([
        attempt_json("att-err", json!("sess-err"), 0, "standard", json!(null), "recorded", json!({"input_tokens": 1, "output_tokens": 1, "stop_reason": "tool_use"}), json!(100), "2026-11-15T05:10:00.000Z", json!(null))
    ]), fail_checkpoint));

    case(&mut out, "fast_bot_standard_attempt", turn("b-fast", "completed", done.clone(), json!(null), opus, true, 300, json!(2000), json!([
        attempt_json("att-f", json!(null), 0, "standard", json!("standard"), "recorded", json!({"input_tokens": 1000, "output_tokens": 100, "speed": "standard", "stop_reason": "end_turn"}), json!(5000), started, json!(null))
    ]), json!(null)));

    case(&mut out, "one_hour_ttl_cache_write", turn("b-1h", "completed", done.clone(), json!(null), fable, false, 3600, json!(2000), json!([
        attempt_json("att-1h", json!(null), 0, "standard", json!("fast"), "recorded", json!({"input_tokens": 10, "output_tokens": 10, "cache_creation_input_tokens": 200000, "cache_read_input_tokens": 0, "speed": "fast", "stop_reason": "end_turn"}), json!(9999), started, json!(null))
    ]), json!(null)));

    case(&mut out, "output_dominant_suggestion", turn("b-out", "completed", done.clone(), json!(null), opus, false, 300, json!(2000), json!([
        attempt_json("att-out", json!(null), 0, "standard", json!("standard"), "recorded", json!({"input_tokens": 10, "output_tokens": 60000, "speed": "standard", "stop_reason": "end_turn"}), json!(12000000), started, json!(null))
    ]), json!(null)));

    let four: Vec<Value> = (0..4).map(|n| attempt_json(&format!("att-{n}"), json!(null), n, "standard", json!(null), "recorded", json!({"input_tokens": 100, "output_tokens": 10, "speed": "standard"}), json!(1000), started, json!(null))).collect();
    case(&mut out, "four_attempts_batching_suggestion", turn("b-four", "completed", done.clone(), json!(null), opus, false, 300, json!(2000), json!(four), json!(null)));

    case(&mut out, "start_error_halt_reason", turn("b-err2", "failed", json!(null), json!("rate_limited: 429"), opus, false, 300, json!(null), json!([]), json!(null)));

    case(&mut out, "failed_attempt_not_counted", turn("b-fail", "failed", json!("2026-11-15T06:00:02.000Z"), json!(null), opus, false, 300, json!(null), json!([
        attempt_json("att-ok", json!(null), 0, "standard", json!("standard"), "recorded", json!({"input_tokens": 1000, "output_tokens": 100, "speed": "standard"}), json!(3000), started, json!(null)),
        attempt_json("att-bad", json!(null), 1, "standard", json!(null), "failed", json!(null), json!(999999), started, json!(null))
    ]), json!(null)));

    case(&mut out, "openai_table_long_context", turn("b-oai", "completed", done.clone(), json!(null), "probe-openai", false, 300, json!(2000), json!([
        attempt_json("att-oai", json!(null), 0, "standard", json!("standard"), "recorded", json!({"input_tokens": 300000, "output_tokens": 1000, "cached_tokens": 50000, "cache_write_tokens": 1000, "speed": "standard", "stop_reason": "end_turn"}), json!(7000), started, json!(null))
    ]), json!(null)));

    case(&mut out, "openai_table_iterations", turn("b-oai2", "completed", done.clone(), json!(null), "probe-openai", true, 3600, json!(null), json!([
        attempt_json("att-oai2", json!(null), 0, "standard", json!(null), "recorded", json!({"input_tokens": 10, "output_tokens": 20, "iterations": [{"type": "compaction", "input_tokens": 5, "output_tokens": 6, "cache_read_input_tokens": 7, "cache_creation_input_tokens": 8}, {"input_tokens": 1, "output_tokens": 2}]}), json!(4000), "2026-11-15T07:00:00.000Z", json!("2026-11-15T07:00:03.000Z"))
    ]), json!(null)));

    case(&mut out, "no_duration_and_negative_span", turn("b-neg", "completed", json!("2026-11-15T08:00:00.000Z"), json!(null), opus, false, 300, json!(null), json!([
        attempt_json("att-neg", json!(null), 0, "standard", json!(null), "recorded", json!({"input_tokens": 5, "output_tokens": 5, "speed": "standard"}), json!(100), "2026-11-15T08:00:05.000Z", json!("2026-11-15T08:00:01.000Z"))
    ]), json!(null)));

    case(&mut out, "zero_cost_defaults", turn("b-zero", "completed", json!(null), json!(null), opus, false, 300, json!(null), json!([
        attempt_json("att-zero", json!(null), 0, "standard", json!(null), "recorded", json!(null), json!(0), started, json!(null))
    ]), json!(null)));

    case(&mut out, "tool_use_missing_name_and_iteration_type", turn("b-misc", "completed", done.clone(), json!(null), opus, false, 300, json!(2000), json!([
        attempt_json("att-misc", json!(null), 0, "standard", json!(null), "recorded", json!({"input_tokens": 5, "output_tokens": 5, "speed": "standard", "iterations": [{"input_tokens": 3, "output_tokens": 4}], "tools": [{"is_error": true}]}), json!(50), started, json!(null))
    ]), json!({"responses": [], "messages": []})));

    out
}
