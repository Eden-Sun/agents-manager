//! Rust 側斷言 godaemon 的對照 fixture；不符時失敗訊息印出以 Rust 實際行為重產的整份檔案。

use serde_json::{json, Value};

fn check(relative: &str, actual: impl Fn(&str, &str) -> Value) {
    let path = format!("{}/../../godaemon/internal/{relative}", env!("CARGO_MANIFEST_DIR"));
    let mut fixture: Value = serde_json::from_str(&std::fs::read_to_string(&path).unwrap()).unwrap();
    let mut stale = 0;
    for case in fixture.as_array_mut().unwrap() {
        let got = actual(case["group"].as_str().unwrap(), case["in"].as_str().unwrap());
        if case.get("want") != Some(&got) {
            case["want"] = got;
            stale += 1;
        }
    }
    assert!(stale == 0, "{stale} stale cases; expected content of godaemon/internal/{relative}:\nBEGIN-FIXTURE {relative}\n{}\nEND-FIXTURE", serde_json::to_string_pretty(&fixture).unwrap());
}

fn instant(t: chrono::DateTime<chrono::Utc>) -> Value {
    json!({"ms": t.timestamp_millis(), "iso": crate::db::iso_at(t), "sec": t.timestamp(), "nanos": t.timestamp_subsec_nanos()})
}

#[test]
fn cache_clock_fixture_matches_rust() {
    check("cacheclock/testdata/rust.json", |_, input| {
        let (at, compacted) = input.split_once('|').unwrap();
        let last = crate::cache_clock::LastTurn { compacted_at: Some(compacted.to_owned()), ..Default::default() };
        json!(crate::cache_clock::compacted_since(Some(at), Some(&last)))
    });
}

#[test]
fn rstime_fixture_matches_chrono_and_parse_version() {
    check("rstime/testdata/rust.json", |group, input| match group {
        "rfc3339" => crate::db::parse_ts(input)
            .map_or(Value::Null, instant),
        "since" => {
            let (ts, now) = input.split_once('|').unwrap();
            json!((crate::db::parse_ts(now).unwrap() - crate::db::parse_ts(ts).unwrap()).num_seconds())
        }
        "tz" => {
            use chrono::{Offset, TimeZone};
            let (zone, at) = input.split_once('|').unwrap();
            let tz: chrono_tz::Tz = zone.parse().unwrap();
            let at: chrono::DateTime<chrono::Utc> = at.parse().unwrap();
            json!(tz.offset_from_utc_datetime(&at.naive_utc()).fix().local_minus_utc())
        }
        "relaxed" => input.parse::<chrono::DateTime<chrono::Utc>>().map_or(Value::Null, instant),
        "add" => {
            let (base, nanos) = input.split_once('|').unwrap();
            instant(crate::db::parse_ts(base).unwrap() + chrono::Duration::nanoseconds(nanos.parse().unwrap()))
        }
        "version" => json!(crate::changelog::parse_version(input)),
        other => panic!("{other}"),
    });
}

#[test]
fn prompt_cache_fixture_matches_rust() {
    check("promptcache/testdata/rust.json", |group, input| match group {
        "token_count" => crate::prompt_cache::parse_token_count_with_total(input).map_or(Value::Null, |(u, t)| {
            json!({"at_ms": u.at_ms, "input": u.input, "cached": u.cached, "window": u.window,
                   "total": t.map(|t| json!({"input": t.input, "cached": t.cached, "output": t.output}))})
        }),
        "statusline" => crate::prompt_cache::from_statusline(input),
        "mask" => json!(crate::prompt_cache::mask_invalidated_context(input)),
        other => panic!("{other}"),
    });
}
