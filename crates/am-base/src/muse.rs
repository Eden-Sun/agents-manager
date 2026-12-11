//! Muse Code（kind `muse`）的模型清單與額度：指令列與純解析。
//!
//! * 模型：`muse exec --list-models`，stdout 一行一個 id。
//! * 額度：`muse usage --json`，`allowance.window`＝短窗（5h）、`allowance.weekly`＝週窗，`usedPercent` 是已用。
//! * 身份＝`XDG_CONFIG_HOME`。

use crate::config::LOCAL_HOST;
use crate::hosts::sh_quote;
use crate::quota::{unix_to_rfc3339, Quota, Window};
use serde_json::{json, Value};

pub const CONFIG_HOME_VAR: &str = "XDG_CONFIG_HOME";
pub const EFFORT_ORDER: [&str; 6] = ["minimal", "low", "medium", "high", "xhigh", "max"];
pub const FALLBACK_EFFORTS: [&str; 5] = ["minimal", "low", "medium", "high", "xhigh"];
pub const DEFAULT_EFFORT: &str = "high";
pub const CONTRIBUTOR_SUFFIX: &str = "-contributor";

/// CLI 的模型目錄檔（只讀 `*.json`，不碰同目錄的 `*.credential`／`*.lock`）；沒有就印空。
pub fn catalog_script() -> String {
    "for f in \"${XDG_DATA_HOME:-$HOME/.local/share}\"/muse/model-catalog/*.json; do [ -f \"$f\" ] && head -c 1048576 \"$f\" && echo; done 2>/dev/null || true\n".to_string()
}

pub fn settings_script(config_home: Option<&str>) -> String {
    format!("{}\n", crate::models::optional_cat_script(&crate::models::home_file_expr(config_home, ".config", "muse/settings.json")))
}

/// 在 `$HOME` 跑（`/tmp` 當工作目錄時 `exec` 起不來）、不自動更新、stderr 併進 stdout（未登入的訊息在 stderr）。
pub fn cli_script(exe: &str, config_home: Option<&str>, args: &str) -> String {
    let env = config_home.map(|dir| crate::models::home_env_prefix(CONFIG_HOME_VAR, dir)).unwrap_or_default();
    format!("cd \"$HOME\" && {{ {env}MUSE_NO_AUTO_UPDATE=1 {} {args} </dev/null 2>&1 || true; }}\n", sh_quote(exe))
}

pub fn not_logged_in(text: &str) -> bool {
    let t = text.to_ascii_lowercase();
    t.contains("not logged in") || t.contains("missing meta credentials")
}

fn is_model_id(line: &str) -> bool {
    line.starts_with(|c: char| c.is_ascii_lowercase())
        && line.contains('-')
        && line.chars().all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || matches!(c, '.' | '-'))
}

pub fn ids_from_text(text: &str) -> Vec<String> {
    let mut ids: Vec<String> = Vec::new();
    for line in text.lines().map(str::trim) {
        if is_model_id(line) && !ids.iter().any(|x| x == line) {
            ids.push(line.to_string());
        }
    }
    ids
}

fn catalog_rows(catalog: &str) -> Vec<Value> {
    serde_json::Deserializer::from_str(catalog)
        .into_iter::<Value>()
        .map_while(Result::ok)
        .filter(|doc| doc.get("provider_id").and_then(Value::as_str).is_none_or(|p| p == "meta"))
        .filter_map(|doc| doc.get("rows").and_then(Value::as_array).cloned())
        .flatten()
        .collect()
}

fn model_row(id: &str, row: Option<&Value>, settings: &Value) -> Value {
    let field = |k: &str| row.and_then(|r| r.get(k));
    let tiers: Vec<&str> = field("reasoning_effort_variants")
        .and_then(Value::as_array)
        .map(|v| v.iter().filter_map(|x| x.get("tier").and_then(Value::as_str)).collect())
        .unwrap_or_default();
    let mut efforts: Vec<&str> = EFFORT_ORDER.iter().copied().filter(|e| tiers.contains(e)).collect();
    if efforts.is_empty() {
        efforts = FALLBACK_EFFORTS.to_vec();
    }
    let mut m = json!({
        "id": id,
        "display_name": field("display_label").and_then(Value::as_str).unwrap_or(id),
        "description": "",
        "is_default": field("is_default").and_then(Value::as_bool).unwrap_or(false),
        "default_effort": DEFAULT_EFFORT,
        "efforts": efforts,
        "service_tiers": [],
    });
    if let Some(n) = field("context_limit").and_then(Value::as_u64) {
        m["context_window"] = json!(n);
    }
    let remembered = settings.pointer("/model_reasoning_efforts").and_then(|v| v.get(id)).or_else(|| settings.get("reasoning_effort")).and_then(Value::as_str);
    if let Some(e) = remembered {
        m["account_default_effort"] = json!(e);
    }
    m
}

/// 清單以 CLI 為準；目錄檔只補欄位與 `<id>-contributor` 變體（接在原模型後面），其他隱藏列不列。
/// 目錄檔缺席或壞掉時照樣回清單：`is_default` 全 false、強度退回 [`FALLBACK_EFFORTS`]。
pub fn models(list_text: &str, catalog: &str, settings: &str) -> Vec<Value> {
    let rows = catalog_rows(catalog);
    let row = |id: &str| rows.iter().find(|r| r.get("model_id").and_then(Value::as_str) == Some(id));
    let settings: Value = serde_json::from_str(settings).unwrap_or(Value::Null);
    let ids = ids_from_text(list_text);
    let mut out = Vec::new();
    for id in &ids {
        out.push(model_row(id, row(id), &settings));
        let variant = format!("{id}{CONTRIBUTOR_SUFFIX}");
        if !ids.contains(&variant) {
            if let Some(r) = row(&variant) {
                out.push(model_row(&variant, Some(r), &settings));
            }
        }
    }
    out
}

/// 兩個窗都讀不出來＝不是讀數（呼叫端當探測失敗，不寫入）。
pub fn quota_from_usage(text: &str) -> Option<Quota> {
    let v: Value = text.lines().map(str::trim).filter(|l| l.starts_with('{')).find_map(|l| serde_json::from_str(l).ok())?;
    let allowance = v.get("allowance")?;
    let window = |name: &str| -> Option<Window> {
        let w = allowance.get(name)?;
        let used = w.get("usedPercent")?.as_f64()?;
        Some(Window { observed_at: None, used_pct: used.clamp(0.0, 100.0), resets_at: unix_to_rfc3339(w.get("resetsAtMs")) })
    };
    let (five, seven) = (window("window"), window("weekly"));
    if five.is_none() && seven.is_none() {
        return None;
    }
    Some(Quota {
        five_hour: five,
        seven_day: seven,
        fable: None,
        argon_weekly: None,
        claude_gpt_five_hour: None,
        claude_gpt_weekly: None,
        reset_credits: None,
        limit_hit: None,
        plan: allowance.get("tier").and_then(Value::as_str).map(String::from),
        updated_at: unix_to_rfc3339(allowance.get("asOfMs")).unwrap_or_else(crate::db::now),
        source: "muse-usage".into(),
        account: None,
        host: LOCAL_HOST.into(),
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    const LIST: &str = "muse: local session messaging disabled: session logging is required\nmuse-wonder-1.0\nmuse-spark-1.3\n\nmuse-spark-1.2\nmuse-spark-1.3\n";

    fn catalog() -> String {
        let tiers = |max: bool| -> Value {
            let mut t = vec!["high", "low", "medium", "minimal", "xhigh"];
            if max {
                t.insert(2, "max");
            }
            t.into_iter().map(|x| json!({"tier": x, "description": null})).collect()
        };
        let row = |id: &str, vis: &str, default: bool, max: bool| json!({"model_id": id, "display_label": id, "visibility": vis, "is_default": default, "context_limit": 1007997, "reasoning_effort_variants": tiers(max)});
        json!({"schema_version": 3, "provider_id": "meta", "rows": [
            {"model_id": "assetgen-nano-1.0", "display_label": "AssetGen Nano", "visibility": "hidden", "is_default": false, "reasoning_effort_variants": null},
            row("muse-wonder-1.0", "visible", true, true),
            row("muse-wonder-1.0-contributor", "hidden", false, true),
            row("muse-ember-1.1-contributor", "hidden", false, true),
            row("muse-spark-1.3", "visible", false, true),
            row("muse-spark-1.3-contributor", "hidden", false, true),
            {"model_id": "muse-image-1.0", "display_label": "Muse Image", "visibility": "hidden", "is_default": false},
            row("muse-spark-1.2", "visible", false, false),
            row("muse-spark-1.2-contributor", "hidden", false, false),
        ]})
        .to_string()
    }

    fn ids(m: &[Value]) -> Vec<&str> {
        m.iter().map(|x| x["id"].as_str().unwrap()).collect()
    }

    #[test]
    fn the_catalog_adds_contributor_variants_after_their_model_and_no_other_hidden_row() {
        let m = models(LIST, &catalog(), "");
        assert_eq!(
            ids(&m),
            ["muse-wonder-1.0", "muse-wonder-1.0-contributor", "muse-spark-1.3", "muse-spark-1.3-contributor", "muse-spark-1.2", "muse-spark-1.2-contributor"]
        );
    }

    #[test]
    fn the_catalog_fills_default_efforts_and_context() {
        let m = models(LIST, &format!("{}\n", catalog()), "");
        assert_eq!(m[0]["is_default"], true);
        assert_eq!(m[1]["is_default"], false);
        assert_eq!(m[2]["is_default"], false);
        assert_eq!(m[0]["efforts"], json!(["minimal", "low", "medium", "high", "xhigh", "max"]));
        assert_eq!(m[1]["efforts"], json!(["minimal", "low", "medium", "high", "xhigh", "max"]));
        assert_eq!(m[4]["efforts"], json!(["minimal", "low", "medium", "high", "xhigh"]));
        assert_eq!(m[5]["efforts"], json!(["minimal", "low", "medium", "high", "xhigh"]));
        assert_eq!(m[0]["context_window"], 1007997);
        assert_eq!(m[0]["default_effort"], "high");
        assert_eq!(m[0]["service_tiers"], json!([]));
        assert!(m[0].get("account_default_effort").is_none());
    }

    #[test]
    fn a_missing_or_broken_catalog_still_lists_the_cli_models() {
        for cat in ["", "{not json", r#"{"provider_id":"meta","rows":"nope"}"#, r#"{"provider_id":"other","rows":[{"model_id":"muse-wonder-1.0","is_default":true}]}"#] {
            let m = models(LIST, cat, "{broken");
            assert_eq!(ids(&m), ["muse-wonder-1.0", "muse-spark-1.3", "muse-spark-1.2"], "{cat}");
            for x in &m {
                assert_eq!(x["is_default"], false, "{cat}");
                assert_eq!(x["efforts"], json!(["minimal", "low", "medium", "high", "xhigh"]), "{cat}");
                assert!(x.get("context_window").is_none(), "{cat}");
            }
        }
    }

    #[test]
    fn the_per_model_remembered_effort_wins_over_the_global_one() {
        let settings = r#"{"reasoning_effort":"low","model_reasoning_efforts":{"muse-spark-1.3":"medium"}}"#;
        let m = models(LIST, &catalog(), settings);
        assert_eq!(m[0]["account_default_effort"], "low");
        assert_eq!(m[2]["account_default_effort"], "medium");
        assert_eq!(m[3]["account_default_effort"], "low");
    }

    #[test]
    fn a_muse_identity_without_its_own_config_home_is_the_default_account() {
        let other: std::collections::BTreeMap<String, String> = [("FOO".to_string(), "1".to_string())].into();
        let own: std::collections::BTreeMap<String, String> = [(CONFIG_HOME_VAR.to_string(), "~/.ids/mu1".to_string())].into();
        assert!(crate::quota::identity_shares_default("muse", &other));
        assert!(!crate::quota::identity_shares_default("muse", &own));
        assert_eq!(crate::pane_identity::config_dir_var("muse"), Some(CONFIG_HOME_VAR));
    }

    #[test]
    fn the_file_scripts_read_only_json_under_the_data_and_config_homes() {
        assert!(catalog_script().contains("\"${XDG_DATA_HOME:-$HOME/.local/share}\"/muse/model-catalog/*.json"));
        assert!(settings_script(None).contains("\"$HOME/.config/muse/settings.json\""));
        assert!(settings_script(Some("/ids/mu1")).contains("'/ids/mu1'/muse/settings.json"));
    }

    #[test]
    fn a_logged_out_cli_lists_no_models() {
        let text = "muse exec: not logged in: run `muse login` first\n";
        assert!(ids_from_text(text).is_empty());
        assert!(models(text, &catalog(), "").is_empty());
        assert!(not_logged_in(text));
        assert!(not_logged_in("error: missing meta credentials"));
        assert!(!not_logged_in("muse-wonder-1.0\n"));
    }

    #[test]
    fn usage_maps_window_to_five_hour_and_weekly_to_seven_day() {
        let text = r#"{"allowance":{"asOfMs":1797005202232,"source":"mint","tier":"Muse Code Everyday Usage","weekly":{"resetsAtMs":1797206400000,"usedPercent":1},"window":{"resetsAtMs":1797022653000,"usedPercent":5}},"hint":null,"reason":null,"schemaVersion":1}"#;
        let q = quota_from_usage(text).unwrap();
        let (five, seven) = (q.five_hour.unwrap(), q.seven_day.unwrap());
        assert_eq!(five.used_pct, 5.0);
        assert_eq!(five.resets_at.as_deref(), Some("2026-12-11T20:57:33.000Z"));
        assert_eq!(seven.used_pct, 1.0);
        assert_eq!(seven.resets_at.as_deref(), Some("2026-12-14T00:00:00.000Z"));
        assert_eq!(q.plan.as_deref(), Some("Muse Code Everyday Usage"));
        assert_eq!(q.updated_at, "2026-12-11T16:06:42.232Z");
        assert_eq!(q.source, "muse-usage");
    }

    #[test]
    fn usage_without_any_window_is_not_a_reading() {
        for text in [
            "muse usage: not logged in: run `muse login` first",
            r#"{"allowance":null,"hint":null,"reason":"no_allowance","schemaVersion":1}"#,
            r#"{"allowance":{"tier":"x"},"schemaVersion":1}"#,
            "",
        ] {
            assert!(quota_from_usage(text).is_none(), "{text}");
        }
        let week_only = quota_from_usage(r#"{"allowance":{"weekly":{"resetsAtMs":1797206400000,"usedPercent":150}}}"#).unwrap();
        assert!(week_only.five_hour.is_none());
        assert_eq!(week_only.seven_day.unwrap().used_pct, 100.0);
    }

    #[test]
    fn the_script_runs_from_home_with_the_identity_config_dir_and_no_auto_update() {
        let s = cli_script("/opt/bin/muse", Some("/home/u/.ids/mu1"), "usage --json");
        assert!(s.starts_with("cd \"$HOME\" && "), "{s}");
        assert!(s.contains("XDG_CONFIG_HOME='/home/u/.ids/mu1'; export XDG_CONFIG_HOME; MUSE_NO_AUTO_UPDATE=1 '/opt/bin/muse' usage --json"), "{s}");
        assert!(!cli_script("muse", None, "usage --json").contains("XDG_CONFIG_HOME"));
    }
}
