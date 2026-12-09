use serde_json::{json, Value as J};
pub fn cases() -> Vec<J> {
    crate::strs::inputs()
        .into_iter()
        .map(|s| {
            let mut t = toml::Table::new();
            t.insert("v".into(), toml::Value::String(s.to_string()));
            let text = toml::to_string_pretty(&t).unwrap();
            let token = text.strip_prefix("v = ").unwrap().trim_end_matches('\n').to_string();
            json!({"input": s, "token": token})
        })
        .collect()
}
