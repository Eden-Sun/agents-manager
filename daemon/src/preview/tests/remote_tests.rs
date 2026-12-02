//! 遠端主機預覽辨識（P1a）：假的 SSH 輸出與 [`FakeEnv`]，不碰真 SSH。
use super::*;
use crate::preview::remote::{parse_repo, parse_scan, port_script, repo_script, same_dirs, scan_script, RemoteEnv, RemoteShell};

const BASE: &str = "/Users/me/proj";

fn split(parts: &[&str]) -> String {
    parts.join("__AGM_PREVIEW_SPLIT__\n")
}

fn mac_scan() -> String {
    split(&[
        "  101 node /Users/me/proj/web/node_modules/.bin/vite --host 127.0.0.1\n  202 /usr/sbin/sshd -D\n  303 python3 -m http.server 9000\n",
        "p101\nn127.0.0.1:5173\np202\nn*:22\np303\nn*:9000\n",
        "p101\nfcwd\nn/Users/me/proj/web\np202\nfcwd\nn/\np303\nfcwd\nn/Users/me/other\n",
    ])
}

#[test]
fn a_remote_scan_lists_dev_servers_with_their_remote_cwd() {
    let roots = vec![BASE.to_string()];
    let got = parse_scan(&mac_scan(), &roots).unwrap();
    assert_eq!(got, vec![ViteProc { pid: 101, port: 5173, cwd: "/Users/me/proj/web".into(), kind: "vite".into() }]);
    assert_eq!(parse_scan(&split(&["", "", ""]), &roots), Some(Vec::new()), "沒有 listen＝沒有，不是問不到");
    assert_eq!(parse_scan("  101 node vite\n", &roots), None, "腳本沒跑完（少分隔線）＝問不到");
    assert!(scan_script().contains("-d cwd") && !scan_script().contains("/proc"), "macOS 沒有 /proc，cwd 走 lsof");
}

#[test]
fn a_remote_repo_key_keeps_the_remote_absolute_path() {
    let k = parse_repo(&split(&["/Users/me/proj/.git\n", "git@github.com:me/proj.git\n"])).unwrap();
    assert_eq!(k, RepoKey { common: "/Users/me/proj/.git".into(), origin: Some("git@github.com:me/proj.git".into()) });
    assert_eq!(parse_repo(&split(&["", ""])), None, "不是 git repo");
    assert_eq!(parse_repo(""), None);
    assert!(repo_script("/Users/me/a b").contains("'/Users/me/a b'"), "路徑要 quote");
}

#[test]
fn same_dir_on_a_remote_host_is_anything_under_the_bot_cwd() {
    let p = |pid, cwd: &str| ViteProc { pid, port: 5173, cwd: cwd.into(), kind: "vite".into() };
    let got = same_dirs(BASE, &[p(1, "/Users/me/proj/web"), p(2, "/Users/me/projx"), p(3, "/Users/me/other")]);
    assert_eq!(got, vec![PathBuf::from(BASE), PathBuf::from("/Users/me/proj/web")]);
}

struct FakeShell(StdMutex<HashMap<String, Option<String>>>);

impl RemoteShell for FakeShell {
    fn run<'a>(&'a self, script: &'a str) -> BoxFuture<'a, Option<String>> {
        let out = self.0.lock().unwrap().get(script).cloned().flatten();
        Box::pin(async move { out })
    }
}

#[tokio::test]
async fn the_remote_env_answers_through_the_shell_and_never_spawns_or_closes() {
    let mut m = HashMap::new();
    m.insert(scan_script(), Some(mac_scan()));
    m.insert(port_script(5173), Some("101\n".into()));
    m.insert(port_script(5174), Some(String::new()));
    m.insert(repo_script(BASE), Some(split(&["/Users/me/proj/.git", ""])));
    let env = RemoteEnv { shell: Arc::new(FakeShell(StdMutex::new(m))) };
    assert_eq!(env.scan_servers(&[BASE.to_string()]).await.unwrap().len(), 1);
    assert!(env.port_listening(5173).await);
    assert!(!env.port_listening(5174).await);
    assert_eq!(env.port_state(5174).await, Some(false), "SSH 問到了、沒人在聽");
    assert_eq!(env.port_state(5175).await, None, "SSH 問不到＝不知道，不是沒人在聽");
    assert_eq!(env.repo_key(BASE).await.unwrap().common, "/Users/me/proj/.git");
    assert!(env.spawn("p", BASE, "bunx vite").await.is_err());
    assert!(!env.close_pane("p").await, "遠端沒有我們的 pane，什麼都不關");
}

async fn remote_bot(r: &Rig) -> String {
    remote_bot_with(r, true).await
}

async fn remote_bot_with(r: &Rig, enabled: bool) -> String {
    if enabled {
        crate::preview::enable_remote_attach();
    }
    let pid = db::ulid();
    sqlx::query("INSERT INTO projects (id, path, label, host, created_at) VALUES (?,?,?,'m4p',?)")
        .bind(&pid)
        .bind(BASE)
        .bind("remote-proj")
        .bind(db::now())
        .execute(&r.e.app.db)
        .await
        .unwrap();
    testing::claude_bot(&r.e.app, &pid, "remo").await.id
}

fn reason(e: LcError) -> String {
    match e {
        LcError::Conflict(v) => v["reason"].as_str().unwrap_or("").to_string(),
        other => panic!("{other:?}"),
    }
}

#[tokio::test]
async fn a_remote_bot_auto_attaches_a_dev_server_under_its_cwd_and_lists_the_rest() {
    let r = rig().await;
    let bot = remote_bot(&r).await;
    r.fake.vite(101, 5173, "/Users/me/proj/web");
    r.fake.vite(303, 5174, "/Users/me/other");
    let listed = get(&r.e.app, &bot).await.unwrap();
    assert_eq!((listed["remote"].as_bool(), listed["spawn_supported"].as_bool(), listed["host"].as_str()), (Some(true), Some(false), Some("m4p")));
    let others = listed["others"].as_array().unwrap();
    assert_eq!(others[0]["relation"], "same_dir");
    assert_eq!(others[0]["port"], 5173);
    assert_eq!(others[1]["relation"], "other");

    let body = start(&r.e.app, &bot, StartReq::default()).await.unwrap();
    assert_eq!((status(&body), body["source"].as_str(), body["port"].as_i64(), body["host"].as_str()), ("running", Some("attached"), Some(5173), Some("m4p")));
    assert!(r.fake.spawns().is_empty());
}

#[tokio::test]
async fn a_remote_bot_never_spawns() {
    let r = rig().await;
    let bot = remote_bot(&r).await;
    let spawn = StartReq { mode: Some("spawn".into()), ..StartReq::default() };
    assert_eq!(reason(start(&r.e.app, &bot, spawn).await.unwrap_err()), "remote_spawn_unsupported");
    assert_eq!(reason(start(&r.e.app, &bot, StartReq::default()).await.unwrap_err()), "remote_spawn_unsupported", "沒有可接的就不起新的");
    r.fake.vite(303, 5174, "/Users/me/other");
    let attach = StartReq { mode: Some("attach".into()), port: Some(5174), pid: Some(303), ..StartReq::default() };
    assert_eq!(status(&start(&r.e.app, &bot, attach).await.unwrap()), "running", "明確挑清單上的可以接");
    assert!(r.fake.spawns().is_empty());
    assert!(row(&r.e.app.db, &bot).await.unwrap().unwrap().pane_id.is_none());
}

#[tokio::test]
async fn a_remote_port_that_changes_owner_turns_off_and_stopping_kills_nothing() {
    let r = rig().await;
    let bot = remote_bot(&r).await;
    r.fake.vite(101, 5173, "/Users/me/proj/web");
    start(&r.e.app, &bot, StartReq::default()).await.unwrap();
    r.fake.vite_exits(5173);
    r.fake.vite(999, 5173, "/Users/me/other");
    assert_eq!(status(&observe_now(&r.e.app, &bot).await.unwrap()), "off", "port 換主不默默跟過去");

    r.fake.vite_exits(5173);
    r.fake.vite(101, 5173, "/Users/me/proj/web");
    start(&r.e.app, &bot, StartReq::default()).await.unwrap();
    assert_eq!(status(&stop(&r.e.app, &bot).await.unwrap()), "off");
    assert!(r.fake.closed.lock().unwrap().is_empty(), "斷開只斷開，不關任何 pane");
    assert!(r.fake.listening.lock().unwrap().contains(&5173), "遠端 dev server 仍活著");
}

#[tokio::test]
async fn a_remote_preview_turns_off_when_ssh_confirms_nobody_listens() {
    let r = rig().await;
    let bot = remote_bot(&r).await;
    r.fake.vite(101, 5173, "/Users/me/proj/web");
    start(&r.e.app, &bot, StartReq::default()).await.unwrap();
    r.fake.unlisten(5173);
    assert_eq!(status(&observe_now(&r.e.app, &bot).await.unwrap()), "off");
}

#[tokio::test]
async fn an_unreachable_remote_host_keeps_the_preview_until_the_grace_runs_out() {
    use std::sync::atomic::Ordering::SeqCst;
    let r = rig().await;
    let bot = remote_bot(&r).await;
    r.fake.vite(101, 5173, "/Users/me/proj/web");
    start(&r.e.app, &bot, StartReq::default()).await.unwrap();

    r.fake.port_unknown.store(true, SeqCst);
    r.fake.scan_fails.store(true, SeqCst);
    assert_eq!(status(&observe_now(&r.e.app, &bot).await.unwrap()), "running", "問不到＝沒變");
    backdate_unreachable(&bot, REMOTE_UNREACHABLE_GRACE / 2);
    assert_eq!(status(&observe_now(&r.e.app, &bot).await.unwrap()), "running", "還在寬限內");

    r.fake.port_unknown.store(false, SeqCst);
    r.fake.scan_fails.store(false, SeqCst);
    assert_eq!(status(&observe_now(&r.e.app, &bot).await.unwrap()), "running", "問到一次就重新計時");
    r.fake.port_unknown.store(true, SeqCst);
    r.fake.scan_fails.store(true, SeqCst);
    assert_eq!(status(&observe_now(&r.e.app, &bot).await.unwrap()), "running");
    backdate_unreachable(&bot, REMOTE_UNREACHABLE_GRACE / 2);
    assert_eq!(status(&observe_now(&r.e.app, &bot).await.unwrap()), "running", "前一段已經被問到的那次清掉");

    backdate_unreachable(&bot, REMOTE_UNREACHABLE_GRACE);
    let off = observe_now(&r.e.app, &bot).await.unwrap();
    assert_eq!(status(&off), "off");
    assert!(off["error"].as_str().unwrap().contains("m4p"), "{off}");
    assert!(r.fake.closed.lock().unwrap().is_empty() && r.fake.listening.lock().unwrap().contains(&5173), "只斷開，不碰遠端行程");
    let again = start(&r.e.app, &bot, StartReq::default()).await;
    assert!(again.is_err(), "還問不到時不會接上");
}

#[tokio::test]
async fn a_remote_bot_is_refused_while_the_proxy_is_not_ready() {
    let r = rig().await;
    let bot = remote_bot_with(&r, false).await;
    r.fake.vite(101, 5173, "/Users/me/proj/web");
    assert!(!crate::preview::remote_attach_enabled());
    assert_eq!(reason(start(&r.e.app, &bot, StartReq::default()).await.unwrap_err()), "remote_host");
    let listed = get(&r.e.app, &bot).await.unwrap();
    assert_eq!(listed["others"], json!([]), "沒就緒時 GET 不經 SSH 掃描");
    assert!(row(&r.e.app.db, &bot).await.unwrap().is_none());
}
