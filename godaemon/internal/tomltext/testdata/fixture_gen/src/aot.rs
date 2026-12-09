use serde::Serialize;
use std::collections::BTreeMap;

#[derive(Serialize)]
pub struct Doc {
    pub title: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub identities: Vec<Ident>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub hosts: Vec<Host>,
}

#[derive(Serialize)]
pub struct Ident {
    pub name: String,
    pub kind: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub host: Option<String>,
    pub env: BTreeMap<String, String>,
    pub args: Vec<String>,
}

#[derive(Serialize)]
pub struct Host {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub daemon_url: Option<String>,
    pub name: String,
    pub ssh: String,
    #[serde(skip_serializing_if = "is_22")]
    pub ssh_port: u16,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub ssh_opts: Vec<String>,
    pub herdr_session: String,
    pub remote_path: String,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub shared_session: bool,
}

fn is_22(p: &u16) -> bool { *p == 22 }

pub fn sample(v: u8) -> Doc {
    let mut env = BTreeMap::new();
    env.insert("B".to_string(), "x y".to_string());
    env.insert("A".to_string(), "1".to_string());
    Doc {
        title: "t".into(),
        identities: match v {
            0 => vec![],
            1 => vec![Ident { name: "cc1".into(), kind: "claude".into(), host: None, env: BTreeMap::new(), args: vec![] }],
            _ => vec![
                Ident { name: "cc1".into(), kind: "claude".into(), host: Some("mac".into()), env, args: vec!["--x".into()] },
                Ident { name: "ag2".into(), kind: "agy".into(), host: None, env: BTreeMap::new(), args: vec![] },
            ],
        },
        hosts: match v {
            0 => vec![],
            _ => vec![
                Host { daemon_url: None, name: "mac".into(), ssh: "u@h".into(), ssh_port: 22, ssh_opts: vec![], herdr_session: "agents-manager".into(), remote_path: "".into(), shared_session: false },
                Host { daemon_url: Some("http://x".into()), name: "box".into(), ssh: "u@b".into(), ssh_port: 2200, ssh_opts: vec!["-p 1".into()], herdr_session: "s".into(), remote_path: "/opt".into(), shared_session: true },
            ],
        },
    }
}
