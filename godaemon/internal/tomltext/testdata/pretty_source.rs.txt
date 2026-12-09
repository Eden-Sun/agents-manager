use serde::Serialize;

#[derive(Serialize)]
pub struct Doc {
    pub title: String,
    pub count: i64,
    pub ratio: f64,
    pub whole: f64,
    pub on: bool,
    pub tags: Vec<String>,
    pub empty: Vec<String>,
    pub nums: Vec<i64>,
    pub grid: Vec<Vec<i64>>,
    pub nested_tags: Vec<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub opt: Option<String>,
    pub server: Server,
    pub hosts: Vec<Host>,
    pub none_hosts: Vec<Host>,
    pub outer: Outer,
    pub quoted: String,
}

#[derive(Serialize)]
pub struct Server {
    pub listen: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub external: Option<bool>,
    pub flags: Vec<bool>,
}

#[derive(Serialize)]
pub struct Host {
    pub name: String,
    pub port: u16,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub opts: Vec<String>,
}

#[derive(Serialize)]
pub struct Outer {
    pub inner: Inner,
}

#[derive(Serialize)]
pub struct Inner {
    pub x: f64,
}

pub fn sample(variant: u8) -> Doc {
    Doc {
        title: "hi \"there\"\nnext".into(),
        count: -3,
        ratio: 0.25,
        whole: 4.0,
        on: true,
        tags: vec!["a".into(), "b'c".into()],
        empty: vec![],
        nums: vec![1, 2, 3],
        grid: vec![vec![1], vec![]],
        nested_tags: vec![true, false],
        opt: if variant == 1 { Some("set".into()) } else { None },
        server: Server { listen: "127.0.0.1:7788".into(), external: if variant == 1 { Some(false) } else { None }, flags: vec![] },
        hosts: vec![Host { name: "h1".into(), port: 22, opts: vec![] }, Host { name: "h2".into(), port: 2200, opts: vec!["-o".into(), "X=1".into()] }],
        none_hosts: vec![],
        outer: Outer { inner: Inner { x: 1e20 } },
        quoted: "it's".into(),
    }
}
