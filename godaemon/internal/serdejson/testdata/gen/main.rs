use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::path::Path;

#[derive(Debug, Default, Serialize, Deserialize, PartialEq)]
struct Inner {
    #[serde(default)]
    count: i64,
    #[serde(default)]
    label: String,
}

#[derive(Debug, Default, Serialize, Deserialize, PartialEq)]
struct AllowCfg {
    #[serde(default)]
    keep_warm: bool,
    #[serde(default)]
    name: String,
    #[serde(default)]
    inner: Inner,
    #[serde(default)]
    items: Vec<Inner>,
    #[serde(default)]
    raw_bytes: Vec<u8>,
}

#[derive(Debug, Default, Deserialize, PartialEq)]
#[serde(deny_unknown_fields)]
struct DenyInner {
    #[serde(default)]
    count: i64,
    #[serde(default)]
    label: String,
}

#[derive(Debug, Default, Deserialize, PartialEq)]
#[serde(deny_unknown_fields)]
struct DenyCfg {
    #[serde(default)]
    keep_warm: bool,
    #[serde(default)]
    name: String,
    #[serde(default)]
    inner: DenyInner,
    #[serde(default)]
    items: Vec<DenyInner>,
    #[serde(default)]
    raw_bytes: Vec<u8>,
}

#[derive(Debug, Serialize)]
struct OrderedSample {
    z_first: i64,
    a_bytes: Vec<u8>,
    m_f32: f32,
    b_f64: f64,
    c_text: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    opt_none: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    opt_some: Option<String>,
    empty_bytes: Vec<u8>,
    nested: Inner,
}

fn nested_arrays(depth: usize) -> String {
    format!("{}{}", "[".repeat(depth), "]".repeat(depth))
}

fn nested_objects(depth: usize) -> String {
    let mut s = String::new();
    for _ in 0..depth {
        s.push_str("{\"a\":");
    }
    s.push('0');
    for _ in 0..depth {
        s.push('}');
    }
    s
}

fn main() {
    let canonical_inputs: Vec<(&str, &str)> = vec![
        ("null", "null"),
        ("bool_true", "true"),
        ("bool_false", "false"),
        ("int_zero", "0"),
        ("int_neg_zero", "-0"),
        ("int_pos", "42"),
        ("int_neg", "-42"),
        ("int_js_unsafe", "9007199254740993"),
        ("int_i64_max", "9223372036854775807"),
        ("int_i64_min", "-9223372036854775808"),
        ("int_u64_max", "18446744073709551615"),
        ("int_u64_overflow", "18446744073709551616"),
        ("float_zero", "0.0"),
        ("float_neg_zero", "-0.0"),
        ("float_one", "1.0"),
        ("float_neg_one", "-1.0"),
        ("float_trailing_zeros", "1.500"),
        ("float_exp_zero", "1e0"),
        ("float_exp_5", "1e5"),
        ("float_exp_15", "1e15"),
        ("float_exp_16", "1e16"),
        ("float_1_5e15", "1.5e15"),
        ("float_1_5e16", "1.5e16"),
        ("float_exp_20", "1e20"),
        ("float_exp_21", "1e21"),
        ("float_exp_neg4", "1e-4"),
        ("float_exp_neg5", "1e-5"),
        ("float_exp_neg6", "1e-6"),
        ("float_1_23e_neg5", "1.23e-5"),
        ("float_1_23e_neg6", "1.23e-6"),
        ("float_exp_neg10", "1e-10"),
        ("float_0_1", "0.1"),
        ("float_precision", "1.2345678901234567"),
        ("float_large_fixed", "1234567890123456.0"),
        ("float_large_sci_ulp", "12345678901234567.0"),
        ("float_long_1_4_ulp", "1.4000000000000001"),
        ("float_long_0_3_ulp", "0.30000000000000004"),
        ("float_long_17d_a", "1.7976931348623157e308"),
        ("float_long_17d_b", "2.2250738585072014e-308"),
        ("float_long_subnormal", "5e-324"),
        ("float_long_20_digits", "1.234567890123456789012345"),
        ("float_long_decimal_overflow", "0.00000000000000000000123456789012345678901"),
        ("float_huge", "1e100"),
        ("float_tiny", "1e-100"),
        ("str_u2028_u2029", "\"hello\\u2028world\\u2029!\""),
        ("str_html_chars", "\"<script>&\\\"'\\\\</script>\""),
        ("str_controls", "\"\\u0000\\b\\f\\n\\r\\t\\u001f\\u007f\""),
        ("str_unicode_emoji", "\"繁體中文🚀αβγ\""),
        ("str_valid_surrogate_pair", "\"\\ud83d\\ude80\""),
        ("obj_empty", "{}"),
        ("arr_empty", "[]"),
        ("obj_key_sort", "{\"z\":1,\"a\":2,\"m\":3,\"A\":4,\"_\":5}"),
        ("obj_nested_sort", "{\"z\":{\"b\":1.50,\"a\":[{\"y\":\"a\\u2028b\",\"x\":1e5}]},\"a\":true}"),
        ("obj_unicode_keys", "{\"中文\":1,\"a\":2,\"\\u2028\":3,\"B\":4}"),
        ("checkpoint_like", "{\"api_pending\":false,\"messages\":[{\"content\":\"line1\\u2028line2\\u2029\",\"role\":\"user\"}],\"usage\":{\"cost\":0.00001,\"input_tokens\":100}}"),
    ];

    let mut canonical_cases: Vec<Value> = canonical_inputs
        .into_iter()
        .map(|(name, raw)| {
            let v: Value = serde_json::from_str(raw).unwrap_or_else(|e| panic!("{name}: {e}"));
            json!({"name": name, "input": raw, "expected": serde_json::to_string(&v).unwrap()})
        })
        .collect();

    let depth_ok_arr = nested_arrays(127);
    assert!(serde_json::from_str::<Value>(&depth_ok_arr).is_ok());
    canonical_cases.push(json!({
        "name": "depth_127_arrays_ok",
        "input": depth_ok_arr,
        "expected": serde_json::to_string(&serde_json::from_str::<Value>(&nested_arrays(127)).unwrap()).unwrap(),
    }));

    let depth_ok_obj = nested_objects(127);
    assert!(serde_json::from_str::<Value>(&depth_ok_obj).is_ok());
    canonical_cases.push(json!({
        "name": "depth_127_objects_ok",
        "input": depth_ok_obj,
        "expected": serde_json::to_string(&serde_json::from_str::<Value>(&nested_objects(127)).unwrap()).unwrap(),
    }));

    let f32_values: Vec<f32> = vec![
        0.0, -0.0, 1.0, -1.0, 0.5, 1.5, 0.1, 0.2, 0.3,
        1e-8, 1e-7, 1e-6, 1e-5, 1e-4, 1e-3,
        1.23e-7, 1.23e-6, 1.23e-5, 9.99e-7, 9.99e-6,
        1e5, 1e10, 1e11, 1e12, 1e13, 1e14, 1e15, 1e20,
        1.25e12, 1.25e13, 9.999999e12, 1.0000001e12,
        f32::MIN_POSITIVE, f32::MAX, -f32::MAX, 1.0e-38, 1.0e38, 1.4e-45,
    ];
    let f32_cases: Vec<Value> = f32_values
        .into_iter()
        .map(|f| {
            json!({
                "bits": f.to_bits(),
                "expected": serde_json::to_string(&f).unwrap(),
            })
        })
        .collect();

    let sample = OrderedSample {
        z_first: 7,
        a_bytes: vec![0, 1, 2, 255],
        m_f32: 1e12_f32,
        b_f64: 1.0_f64,
        c_text: "x\u{2028}y\u{2029}z&<>".to_string(),
        opt_none: None,
        opt_some: Some("present".to_string()),
        empty_bytes: Vec::new(),
        nested: Inner { count: 3, label: "hi".to_string() },
    };
    let struct_marshal = json!({
        "ordered": serde_json::to_string(&sample).unwrap(),
        "sorted": serde_json::to_string(&serde_json::to_value(&sample).unwrap()).unwrap(),
        "pretty_ordered": serde_json::to_string_pretty(&sample).unwrap(),
        "pretty_sorted": serde_json::to_string_pretty(&serde_json::to_value(&sample).unwrap()).unwrap(),
    });

    let invalid_inputs: Vec<(&str, String)> = vec![
        ("trailing_word", "{\"a\":1} garbage".into()),
        ("trailing_json", "{\"a\":1} {\"b\":2}".into()),
        ("trailing_number", "1 2".into()),
        ("trailing_comma", "{\"a\":1,}".into()),
        ("empty", "".into()),
        ("whitespace_only", "   \n\t ".into()),
        ("truncated", "{\"a\":".into()),
        ("float_overflow_pos", "1e400".into()),
        ("float_overflow_neg", "-1e400".into()),
        ("float_overflow_nested", "{\"x\":1e400}".into()),
        ("lone_high_surrogate", "\"\\ud800\"".into()),
        ("lone_low_surrogate", "\"\\udc00\"".into()),
        ("high_surrogate_then_ascii", "\"\\ud800a\"".into()),
        ("two_high_surrogates", "\"\\ud800\\ud801\"".into()),
        ("reversed_surrogates", "\"\\udc00\\ud800\"".into()),
        ("lone_surrogate_in_key", "{\"\\ud800\":1}".into()),
        ("depth_128_arrays_err", nested_arrays(128)),
        ("depth_129_arrays_err", nested_arrays(129)),
        ("depth_128_objects_err", nested_objects(128)),
        ("depth_129_objects_err", nested_objects(129)),
    ];
    let mut invalid_cases = Vec::new();
    for (name, raw) in invalid_inputs {
        assert!(serde_json::from_str::<Value>(&raw).is_err(), "expected err for {name}");
        invalid_cases.push(json!({"name": name, "input": raw}));
    }

    let struct_cases = vec![
        ("exact_match", r#"{"keep_warm":true,"name":"bot","inner":{"count":3,"label":"x"},"items":[{"count":1,"label":"a"}],"raw_bytes":[1,2,255]}"#),
        ("uppercase_key_ignored_or_denied", r#"{"KEEP_WARM":true,"Name":"bot"}"#),
        ("mixed_case_and_exact", r#"{"KEEP_WARM":true,"keep_warm":false,"name":"ok"}"#),
        ("unknown_field", r#"{"keep_warm":true,"extra":123}"#),
        ("duplicate_known_key", r#"{"keep_warm":true,"keep_warm":false}"#),
        ("duplicate_unknown_key", r#"{"extra":1,"extra":2,"keep_warm":true}"#),
        ("nested_uppercase_key", r#"{"inner":{"COUNT":9,"label":"ok"}}"#),
        ("nested_duplicate_key", r#"{"inner":{"count":1,"count":2}}"#),
        ("nested_unknown_key", r#"{"inner":{"count":1,"bogus":true}}"#),
        ("slice_item_uppercase_key", r#"{"items":[{"COUNT":5,"label":"z"}]}"#),
        ("slice_item_duplicate_key", r#"{"items":[{"count":1,"count":2}]}"#),
        ("slice_item_unknown_key", r#"{"items":[{"count":1,"extra":true}]}"#),
        ("trailing_garbage", r#"{"keep_warm":true} garbage"#),
        ("lone_surrogate_in_struct", "{\"name\":\"\\ud800\"}"),
    ];
    let mut struct_unmarshal_cases = Vec::new();
    for (name, raw) in struct_cases {
        let allow_res = serde_json::from_str::<AllowCfg>(raw);
        let deny_res = serde_json::from_str::<DenyCfg>(raw);
        let to_json = |c: &AllowCfg| {
            json!({
                "keep_warm": c.keep_warm,
                "name": c.name,
                "inner": {"count": c.inner.count, "label": c.inner.label},
                "items": c.items.iter().map(|it| json!({"count": it.count, "label": it.label})).collect::<Vec<_>>(),
                "raw_bytes": c.raw_bytes,
            })
        };
        let deny_to_json = |c: &DenyCfg| {
            json!({
                "keep_warm": c.keep_warm,
                "name": c.name,
                "inner": {"count": c.inner.count, "label": c.inner.label},
                "items": c.items.iter().map(|it| json!({"count": it.count, "label": it.label})).collect::<Vec<_>>(),
                "raw_bytes": c.raw_bytes,
            })
        };
        struct_unmarshal_cases.push(json!({
            "name": name,
            "input": raw,
            "allow_ok": allow_res.is_ok(),
            "allow_value": allow_res.as_ref().ok().map(to_json),
            "deny_ok": deny_res.is_ok(),
            "deny_value": deny_res.as_ref().ok().map(deny_to_json),
        }));
    }

    #[allow(dead_code)]
    #[derive(Debug, Deserialize)]
    struct StrictModel {
        n: i64,
        s: String,
        b: bool,
        inner: Inner,
        pair: [i64; 2],
        list: Vec<i64>,
        #[serde(default)]
        def_n: i64,
        opt_n: Option<i64>,
    }

    let strict_typed_inputs = vec![
        ("valid_all", r#"{"n":1,"s":"ok","b":true,"inner":{"count":2,"label":"x"},"pair":[1,2],"list":[3],"opt_n":null}"#),
        ("null_root", "null"),
        ("null_int", r#"{"n":null,"s":"ok","b":true,"inner":{"count":2,"label":"x"},"pair":[1,2],"list":[]}"#),
        ("null_string", r#"{"n":1,"s":null,"b":true,"inner":{"count":2,"label":"x"},"pair":[1,2],"list":[]}"#),
        ("null_bool", r#"{"n":1,"s":"ok","b":null,"inner":{"count":2,"label":"x"},"pair":[1,2],"list":[]}"#),
        ("null_struct", r#"{"n":1,"s":"ok","b":true,"inner":null,"pair":[1,2],"list":[]}"#),
        ("null_array", r#"{"n":1,"s":"ok","b":true,"inner":{"count":2,"label":"x"},"pair":null,"list":[]}"#),
        ("null_slice", r#"{"n":1,"s":"ok","b":true,"inner":{"count":2,"label":"x"},"pair":[1,2],"list":null}"#),
        ("missing_required_n", r#"{"s":"ok","b":true,"inner":{"count":2,"label":"x"},"pair":[1,2],"list":[]}"#),
        ("array_too_short", r#"{"n":1,"s":"ok","b":true,"inner":{"count":2,"label":"x"},"pair":[1],"list":[]}"#),
        ("array_too_long", r#"{"n":1,"s":"ok","b":true,"inner":{"count":2,"label":"x"},"pair":[1,2,3],"list":[]}"#),
        ("neg_zero_int", r#"{"n":-0,"s":"ok","b":true,"inner":{"count":2,"label":"x"},"pair":[1,2],"list":[]}"#),
    ];
    let strict_typed_cases: Vec<Value> = strict_typed_inputs
        .into_iter()
        .map(|(name, raw)| {
            let ok = serde_json::from_str::<StrictModel>(raw).is_ok();
            json!({"name": name, "input": raw, "ok": ok})
        })
        .collect();

    let bundle = json!({
        "canonical": canonical_cases,
        "f32_format": f32_cases,
        "struct_marshal": struct_marshal,
        "invalid_unmarshal": invalid_cases,
        "struct_unmarshal": struct_unmarshal_cases,
        "strict_typed": strict_typed_cases,
    });
    let out = Path::new(env!("CARGO_MANIFEST_DIR")).parent().unwrap().join("serde_fixtures.json");
    std::fs::write(&out, serde_json::to_string_pretty(&bundle).unwrap() + "\n").unwrap();
    println!(
        "Wrote {} fixtures (canonical={}, f32={}, struct_marshal=4, invalid={}, struct_unmarshal={}, strict_typed={})",
        canonical_cases.len() + f32_cases.len() + 4 + invalid_cases.len() + struct_unmarshal_cases.len() + strict_typed_cases.len(),
        canonical_cases.len(),
        f32_cases.len(),
        invalid_cases.len(),
        struct_unmarshal_cases.len(),
        strict_typed_cases.len(),
    );
}
