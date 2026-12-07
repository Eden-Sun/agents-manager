use serde_json::{json, Value};
use std::path::{Path, PathBuf};

pub const PLUGIN_JS: &str = include_str!("../../assets/opencode-plugin.js");
pub const PLUGIN_FILE: &str = "opencode-plugin.js";
pub const PERMISSION: &str = r#"{"*":"allow","doom_loop":"allow","external_directory":"allow","read":"allow"}"#;

pub fn valid_session_id(s: &str) -> bool {
    s.starts_with("ses_") && s.len() <= 96 && s.chars().all(|c| c.is_ascii_alphanumeric() || c == '_')
}

pub fn install_plugin(bot_dir: &Path) -> anyhow::Result<PathBuf> {
    let path = bot_dir.join(PLUGIN_FILE);
    super::setup::write_private(&path, PLUGIN_JS.as_bytes())?;
    Ok(path)
}

pub fn env(bot_dir: &Path, user_config: &str, hook_argv: &[String], plugin: Option<&Path>) -> Vec<(String, Value)> {
    let xdg = bot_dir.join("opencode");
    let mut out = vec![
        ("XDG_CONFIG_HOME".to_string(), json!(xdg.join("config"))),
        ("XDG_DATA_HOME".to_string(), json!(xdg.join("data"))),
        ("XDG_STATE_HOME".to_string(), json!(xdg.join("state"))),
        ("XDG_CACHE_HOME".to_string(), json!(xdg.join("cache"))),
        ("OPENCODE_CONFIG".to_string(), json!(user_config)),
        ("OPENCODE_DISABLE_PROJECT_CONFIG".to_string(), json!("1")),
        ("OPENCODE_DISABLE_AUTOUPDATE".to_string(), json!("1")),
        ("OPENCODE_PERMISSION".to_string(), json!(PERMISSION)),
        ("AM_OPENCODE_HOOK".to_string(), json!(serde_json::to_string(hook_argv).unwrap_or_else(|_| "[]".into()))),
    ];
    if let Some(p) = plugin {
        let content = json!({"plugin": [format!("file://{}", p.to_string_lossy())], "share": "disabled", "autoupdate": false});
        out.push(("OPENCODE_CONFIG_CONTENT".to_string(), json!(content.to_string())));
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn session_ids_are_opencode_shaped() {
        assert!(valid_session_id("ses_dad7193e6ffeIocwRoEURA3zMC"));
        assert!(!valid_session_id("ses_../etc"));
        assert!(!valid_session_id("dad7193e"));
        assert!(!valid_session_id(""));
    }

    #[test]
    fn env_isolates_the_bot_and_points_at_its_plugin() {
        let dir = Path::new("/d/bots/b1");
        let argv = vec!["/bin/agm".to_string(), "hook".to_string()];
        let env: std::collections::BTreeMap<String, Value> = env(dir, "/u/opencode.json", &argv, Some(Path::new("/d/bots/b1/p.js")))
            .into_iter()
            .collect();
        assert_eq!(env["XDG_DATA_HOME"], json!("/d/bots/b1/opencode/data"));
        assert_eq!(env["OPENCODE_CONFIG"], json!("/u/opencode.json"));
        assert_eq!(env["OPENCODE_DISABLE_PROJECT_CONFIG"], json!("1"));
        let content: Value = serde_json::from_str(env["OPENCODE_CONFIG_CONTENT"].as_str().unwrap()).unwrap();
        assert_eq!(content["plugin"][0], json!("file:///d/bots/b1/p.js"));
        assert_eq!(serde_json::from_str::<Value>(env["AM_OPENCODE_HOOK"].as_str().unwrap()).unwrap(), json!(["/bin/agm", "hook"]));
    }

    #[test]
    fn no_plugin_means_no_plugin_config() {
        let env = env(Path::new("/d"), "/u/o.json", &[], None);
        assert!(!env.iter().any(|(k, _)| k == "OPENCODE_CONFIG_CONTENT"));
    }
}
