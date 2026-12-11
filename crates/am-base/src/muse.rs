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
pub const EFFORTS: [&str; 5] = ["minimal", "low", "medium", "high", "xhigh"];
pub const DEFAULT_EFFORT: &str = "high";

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

pub fn models_from_text(text: &str) -> Vec<Value> {
    let mut ids: Vec<&str> = Vec::new();
    for line in text.lines().map(str::trim) {
        if is_model_id(line) && !ids.contains(&line) {
            ids.push(line);
        }
    }
    ids.into_iter()
        .map(|id| {
            json!({
                "id": id,
                "display_name": id,
                "description": "",
                "is_default": false,
                "default_effort": DEFAULT_EFFORT,
                "efforts": EFFORTS,
                "service_tiers": [],
            })
        })
        .collect()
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

    #[test]
    fn the_model_list_keeps_ids_in_order_and_drops_notices() {
        let text = "muse: local session messaging disabled: session logging is required\nmuse-wonder-1.0\nmuse-ember-1.1\n\nmuse-spark-1.3\nmuse-ember-1.1\n";
        let m = models_from_text(text);
        let ids: Vec<&str> = m.iter().map(|x| x["id"].as_str().unwrap()).collect();
        assert_eq!(ids, ["muse-wonder-1.0", "muse-ember-1.1", "muse-spark-1.3"]);
        assert_eq!(m[0]["efforts"], json!(["minimal", "low", "medium", "high", "xhigh"]));
        assert_eq!(m[0]["default_effort"], "high");
        assert_eq!(m[0]["is_default"], false);
        assert_eq!(m[0]["service_tiers"], json!([]));
    }

    #[test]
    fn a_logged_out_cli_lists_no_models() {
        let text = "muse exec: not logged in: run `muse login` first\n";
        assert!(models_from_text(text).is_empty());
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
