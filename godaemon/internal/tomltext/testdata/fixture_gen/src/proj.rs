use serde::Serialize;
use std::collections::BTreeMap;

fn is_true(v: &bool) -> bool { *v }

#[derive(Serialize)]
pub struct Doc {
    pub title: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub projects: Vec<ProjectCfg>,
}

#[derive(Serialize)]
pub struct DeputyCfg {
    pub bot_id: String,
    pub after_sec: u32,
}

#[derive(Serialize)]
pub struct ProjectCfg {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    pub path: String,
    pub label: String,
    pub mode: String,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub role_policy: BTreeMap<String, serde_json::Value>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub deputy: Option<DeputyCfg>,
    #[serde(skip_serializing_if = "is_true")]
    pub specialist_dispatch: bool,
    pub host: String,
    pub bots: Vec<BotCfg>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub handed_off_to: Option<String>,
}

#[derive(Serialize, Default)]
pub struct BotCfg {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    pub name: String,
    pub kind: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub role: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub track: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub runtime_override: Option<serde_json::Value>,
    pub manager_use: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub auto_low_priority: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub model: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub effort: Option<String>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub fast: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub persona: Option<String>,
    pub args: Vec<String>,
    pub autostart: bool,
    pub inject_hooks: bool,
    pub auto_approve: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub identity: Option<String>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub env: BTreeMap<String, String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub herdr_session: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub create_request_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub create_fingerprint: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub fork_from: Option<String>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub web_search: bool,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub web_fetch: bool,
}

fn plain(id: &str, name: &str) -> BotCfg {
    BotCfg { id: Some(id.into()), name: name.into(), kind: "claude".into(), manager_use: true, inject_hooks: true, auto_approve: true, ..Default::default() }
}

pub fn sample(v: u8) -> Doc {
    let mut env = BTreeMap::new();
    env.insert("B".to_string(), "x y".to_string());
    env.insert("A".to_string(), "1".to_string());
    let mut rp = BTreeMap::new();
    rp.insert("manager".to_string(), serde_json::json!({"keep_warm": true, "context_tokens": 200000}));
    rp.insert("advisor".to_string(), serde_json::json!({"keep_warm": false}));
    let full = BotCfg {
        id: Some("b2".into()),
        name: "w-2".into(),
        kind: "codex".into(),
        role: Some("executor".into()),
        track: Some("ui".into()),
        runtime_override: Some(serde_json::json!({"keep_warm_after_min": 30, "hot_compact_min_pct": 50})),
        manager_use: false,
        auto_low_priority: Some(true),
        model: Some("gpt-5".into()),
        effort: Some("high".into()),
        fast: true,
        persona: Some("p \"q\"".into()),
        args: vec!["--a".into(), "b".into()],
        autostart: true,
        inject_hooks: false,
        auto_approve: false,
        identity: Some("co1".into()),
        env,
        herdr_session: Some("default".into()),
        create_request_id: Some("r1".into()),
        create_fingerprint: Some("f1".into()),
        fork_from: Some("b1".into()),
        web_search: true,
        web_fetch: true,
    };
    Doc {
        title: "t".into(),
        projects: match v {
            0 => vec![ProjectCfg { id: Some("p1".into()), path: "/x".into(), label: "x".into(), mode: "parent_child".into(), role_policy: BTreeMap::new(), deputy: None, specialist_dispatch: true, host: "local".into(), bots: vec![], handed_off_to: None }],
            1 => vec![ProjectCfg { id: Some("p1".into()), path: "/x".into(), label: "x".into(), mode: "parent_child".into(), role_policy: BTreeMap::new(), deputy: None, specialist_dispatch: true, host: "local".into(), bots: vec![plain("b1", "w-1")], handed_off_to: None }],
            _ => vec![
                ProjectCfg { id: Some("p1".into()), path: "/x".into(), label: "x".into(), mode: "expert".into(), role_policy: rp, deputy: Some(DeputyCfg { bot_id: "b2".into(), after_sec: 180 }), specialist_dispatch: false, host: "mac".into(), bots: vec![plain("b1", "w-1"), full], handed_off_to: Some("box".into()) },
                ProjectCfg { id: None, path: "/y".into(), label: "y".into(), mode: "parent_child".into(), role_policy: BTreeMap::new(), deputy: None, specialist_dispatch: true, host: "local".into(), bots: vec![plain("b3", "w-3")], handed_off_to: None },
            ],
        },
    }
}
