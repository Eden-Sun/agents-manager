use super::*;
use std::sync::Mutex as StdMutex;

const EN_PAGE: &str = "Console\nSettings\nBilling\n\nCredit balance\nRemaining balance for API usage\n\n$0.00\n$96.99 promotional credit available\n\nBuy credits\n\nPromotional credits\nRemaining balance    Applies to\n    Expires on    Date granted\n$96.99 of $100.00\nAgent SDK, API, Batch API, Playground, Managed Agents\n    11/15/2026    10/14/2026\n";

fn ok(o: ParseOutcome) -> ConsoleBalanceData {
    match o {
        ParseOutcome::Ok(d) => d,
        other => panic!("expected Ok, got {other:?}"),
    }
}

#[test]
fn parses_english_page() {
    let d = ok(parse_console_billing(EN_PAGE));
    assert_eq!(d.purchased_usd, 0.0);
    assert_eq!(d.promotional_usd, 96.99);
    assert!((d.total_usd() - 96.99).abs() < 1e-9);
    assert_eq!(d.promotions, vec![Promotion { remaining_usd: 96.99, total_usd: 100.0, expires_on: Some("2026-11-15".into()) }]);
}

#[test]
fn parses_purchased_plus_multiple_promotions() {
    let t = "Credit balance\n$1,234.50\n$30.00 promotional credit available\nPromotional credits\n$10.00 of $20.00\nAPI\n12/01/2026\n10/01/2026\n$20.00 of $50.00\nAPI\n01/31/2027 10/20/2026\n";
    let d = ok(parse_console_billing(t));
    assert_eq!(d.purchased_usd, 1234.5);
    assert_eq!(d.promotional_usd, 30.0);
    assert!((d.total_usd() - 1264.5).abs() < 1e-9);
    assert_eq!(d.promotions.len(), 2);
    assert_eq!(d.promotions[0].expires_on.as_deref(), Some("2026-12-01"));
    assert_eq!(d.promotions[1].remaining_usd, 20.0);
    assert_eq!(d.promotions[1].total_usd, 50.0);
    assert_eq!(d.promotions[1].expires_on.as_deref(), Some("2027-01-31"));
}

#[test]
fn parses_chinese_page() {
    let t = "額度餘額\n\n$12.34\n$96.99 促銷額度可用\n\n促銷額度\n剩餘餘額    適用於\n到期日    發放日期\n$96.99 / $100.00\nAgent SDK、API\n2026年11月15日    2026年10月14日\n";
    let d = ok(parse_console_billing(t));
    assert_eq!(d.purchased_usd, 12.34);
    assert_eq!(d.promotional_usd, 96.99);
    assert_eq!(d.promotions, vec![Promotion { remaining_usd: 96.99, total_usd: 100.0, expires_on: Some("2026-11-15".into()) }]);
}

#[test]
fn chinese_iso_dates_and_swapped_columns() {
    let t = "信用額度餘額\n$0.00\n$5.00 優惠額度可用\n$5.00 共 $10.00\n2026-10-14   2026-11-15\n";
    let d = ok(parse_console_billing(t));
    assert_eq!(d.promotions[0].expires_on.as_deref(), Some("2026-11-15"));
}

#[test]
fn promotional_falls_back_to_sum_when_summary_line_missing() {
    let t = "Credit balance\n$3.00\n$1.50 of $2.00\n11/15/2026 10/14/2026\n$2.50 of $5.00\n12/15/2026 10/14/2026\n";
    let d = ok(parse_console_billing(t));
    assert_eq!(d.promotional_usd, 4.0);
}

#[test]
fn no_promotions_is_zero() {
    let d = ok(parse_console_billing("Credit balance\n$7.25\nBuy credits\n"));
    assert_eq!(d.purchased_usd, 7.25);
    assert_eq!(d.promotional_usd, 0.0);
    assert!(d.promotions.is_empty());
}

#[test]
fn english_month_dates() {
    assert_eq!(find_dates("Nov 15, 2026  October 14 2026"), vec![NaiveDate::from_ymd_opt(2026, 11, 15).unwrap(), NaiveDate::from_ymd_opt(2026, 10, 14).unwrap()]);
    assert_eq!(find_dates("25/12/2026"), vec![NaiveDate::from_ymd_opt(2026, 12, 25).unwrap()]);
    assert!(find_dates("$96.99 of $100.00").is_empty());
}

#[test]
fn logged_out_pages() {
    assert_eq!(parse_console_billing("Welcome back\nContinue with Google\nContinue with email\n"), ParseOutcome::LoggedOut);
    assert_eq!(parse_console_billing("歡迎回來\n使用 Google 繼續\n使用電子郵件繼續\n"), ParseOutcome::LoggedOut);
}

#[test]
fn unrecognised_page_is_parse_failed() {
    assert_eq!(parse_console_billing("Something completely different\n$5.00\n"), ParseOutcome::ParseFailed);
    assert_eq!(parse_console_billing(""), ParseOutcome::ParseFailed);
    assert_eq!(parse_console_billing("Credit balance\nloading...\n"), ParseOutcome::ParseFailed);
}

#[test]
fn console_json_shapes() {
    assert_eq!(console_json(None, false), json!({"status": "not_configured"}));
    assert_eq!(console_json(None, true)["status"], "error");
    let snap = ConsoleSnapshot { status: Status::Ok, data: Some(ok(parse_console_billing(EN_PAGE))), fetched_at: "2026-11-04T10:00:00.000Z".into(), error: None };
    let v = console_json(Some(&snap), true);
    assert_eq!(v["status"], "ok");
    assert_eq!(v["purchased_usd"], 0.0);
    assert_eq!(v["promotional_usd"], 96.99);
    assert_eq!(v["total_usd"], 96.99);
    assert_eq!(v["promotions"][0]["expires_on"], "2026-11-15");
    assert_eq!(v["fetched_at"], "2026-11-04T10:00:00.000Z");
    let out = ConsoleSnapshot { status: Status::LoggedOut, data: None, fetched_at: "t".into(), error: None };
    let v = console_json(Some(&out), true);
    assert_eq!(v["status"], "logged_out");
    assert!(v.get("total_usd").is_none());
}

struct FakeRunner {
    calls: StdMutex<Vec<Vec<String>>>,
    text: Result<String, String>,
    open_err: Option<String>,
    /// 依序消耗：每次 open 先從這裡取一個錯誤回；空了才看 `open_err`。
    open_errs_once: StdMutex<Vec<String>>,
    saved: Option<String>,
}

impl FakeRunner {
    fn new(text: Result<String, String>) -> Self {
        Self { calls: StdMutex::new(Vec::new()), text, open_err: None, open_errs_once: StdMutex::new(Vec::new()), saved: Some(r#"{"cookies":[{"name":"fresh"}]}"#.into()) }
    }
    fn count(&self, word: &str) -> usize {
        self.calls.lock().unwrap().iter().filter(|c| c.iter().any(|a| a == word)).count()
    }
}

impl BrowserRunner for FakeRunner {
    fn run(&self, a: Vec<String>, _t: Duration) -> impl Future<Output = Result<String, String>> + Send {
        self.calls.lock().unwrap().push(a.clone());
        let res = if a.iter().any(|x| x == "open") {
            let once = { let mut q = self.open_errs_once.lock().unwrap(); if q.is_empty() { None } else { Some(q.remove(0)) } };
            match once {
                Some(e) => Err(e),
                None => self.open_err.clone().map_or(Ok(String::new()), Err),
            }
        } else if a.iter().any(|x| x == "text") {
            self.text.clone()
        } else if a.iter().any(|x| x == "save") {
            match &self.saved {
                Some(s) => std::fs::write(a.last().unwrap(), s).map(|_| String::new()).map_err(|e| e.to_string()),
                None => Err("save failed".into()),
            }
        } else {
            Ok(String::new())
        };
        async move { res }
    }
}

fn state_dir(initial: &str) -> ((), PathBuf) {
    let dir = crate::testing::scratch_dir("console-balance");
    let p = dir.join("state.json");
    std::fs::write(&p, initial).unwrap();
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(&p, std::fs::Permissions::from_mode(0o600)).unwrap();
    }
    ((), p)
}

#[tokio::test(start_paused = true)]
async fn fetch_ok_closes_and_writes_state_back() {
    use std::os::unix::fs::PermissionsExt;
    let (_d, p) = state_dir(r#"{"cookies":[{"name":"old"}]}"#);
    let r = FakeRunner::new(Ok(EN_PAGE.into()));
    let snap = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::Ok);
    assert_eq!(snap.data.unwrap().total_usd(), 96.99);
    assert_eq!(r.count("close"), 2, "先收殘留 session、讀完再收一次");
    assert!(std::fs::read_to_string(&p).unwrap().contains("fresh"));
    assert_eq!(std::fs::metadata(&p).unwrap().permissions().mode() & 0o777, 0o600);
    let leftovers: Vec<_> = std::fs::read_dir(p.parent().unwrap()).unwrap().map(|e| e.unwrap().file_name().to_string_lossy().into_owned()).collect();
    assert_eq!(leftovers, vec!["state.json".to_string()], "暫存檔要清掉");
}

#[tokio::test(start_paused = true)]
async fn logged_out_does_not_touch_state_but_closes() {
    let (_d, p) = state_dir(r#"{"cookies":[{"name":"old"}]}"#);
    let r = FakeRunner::new(Ok("Continue with Google".into()));
    let snap = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::LoggedOut);
    assert_eq!(r.count("save"), 0);
    assert!(std::fs::read_to_string(&p).unwrap().contains("old"));
    assert_eq!(r.count("close"), 2);
}

#[tokio::test(start_paused = true)]
async fn open_failure_still_closes() {
    let (_d, p) = state_dir("{}");
    let mut r = FakeRunner::new(Ok(String::new()));
    r.open_err = Some("agent-browser exited 1".into());
    let snap = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::Error);
    assert_eq!(snap.error.as_deref(), Some("agent-browser exited 1"));
    assert_eq!(r.count("close"), 2);
}

const CONNECT_ERR: &str = "agent-browser connection failed (exit 1)";

#[tokio::test(start_paused = true)]
async fn open_retries_on_failed_to_connect_then_succeeds() {
    let (_d, p) = state_dir(r#"{"cookies":[{"name":"old"}]}"#);
    let r = FakeRunner::new(Ok(EN_PAGE.into()));
    r.open_errs_once.lock().unwrap().push(CONNECT_ERR.into());
    let snap = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::Ok);
    assert_eq!(r.count("open"), 2);
    assert_eq!(r.count("close"), 2);
}

#[tokio::test(start_paused = true)]
async fn open_connect_failures_exhaust_retries_and_still_close() {
    let (_d, p) = state_dir("{}");
    let mut r = FakeRunner::new(Ok(EN_PAGE.into()));
    r.open_err = Some(CONNECT_ERR.into());
    let snap = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::Error);
    assert_eq!(snap.error.as_deref(), Some(CONNECT_ERR));
    assert_eq!(r.count("open"), 1 + OPEN_RETRIES);
    assert_eq!(r.count("close"), 2);
}

#[tokio::test(start_paused = true)]
async fn open_non_connect_failure_is_not_retried() {
    let (_d, p) = state_dir("{}");
    let mut r = FakeRunner::new(Ok(String::new()));
    r.open_err = Some("agent-browser exited 1".into());
    let _ = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(r.count("open"), 1);
}

#[tokio::test(start_paused = true)]
async fn get_text_failure_still_closes() {
    let (_d, p) = state_dir("{}");
    let r = FakeRunner::new(Err("get failed".into()));
    let snap = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::Error);
    assert_eq!(r.count("close"), 2);
}

#[tokio::test(start_paused = true)]
async fn unparseable_page_polls_then_parse_failed() {
    let (_d, p) = state_dir("{}");
    let r = FakeRunner::new(Ok("nothing useful".into()));
    let snap = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::ParseFailed);
    assert_eq!(r.count("text"), MAX_POLLS);
    assert_eq!(r.count("close"), 2);
}

#[tokio::test(start_paused = true)]
async fn bad_saved_state_keeps_original_file() {
    let (_d, p) = state_dir(r#"{"cookies":[{"name":"old"}]}"#);
    let mut r = FakeRunner::new(Ok(EN_PAGE.into()));
    r.saved = Some(r#"{"cookies":[]}"#.into());
    let snap = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::Ok, "寫回失敗不影響讀到的餘額");
    assert!(std::fs::read_to_string(&p).unwrap().contains("old"));
    assert_eq!(std::fs::read_dir(p.parent().unwrap()).unwrap().count(), 1);
    r.saved = None;
    let snap = fetch_once(&r, &p, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::Ok);
    assert!(std::fs::read_to_string(&p).unwrap().contains("old"));
}

#[test]
fn child_path_puts_chain_dirs_first() {
    let orig = std::env::join_paths(["/usr/bin", "/bin"]).unwrap();
    let chain = vec![PathBuf::from("/a/bin"), PathBuf::from("/opt/node/bin")];
    let p = child_path(&chain, Some(&orig)).unwrap();
    let v: Vec<PathBuf> = std::env::split_paths(&p).collect();
    assert_eq!(v, vec![PathBuf::from("/a/bin"), PathBuf::from("/opt/node/bin"), PathBuf::from("/usr/bin"), PathBuf::from("/bin")]);
}

#[test]
fn child_path_dedups_and_handles_missing() {
    let orig = std::env::join_paths(["/usr/bin", "/opt/node/bin"]).unwrap();
    let chain = vec![PathBuf::from("/opt/node/bin"), PathBuf::from("/opt/node/bin")];
    let p = child_path(&chain, Some(&orig)).unwrap();
    let v: Vec<PathBuf> = std::env::split_paths(&p).collect();
    assert_eq!(v, vec![PathBuf::from("/opt/node/bin"), PathBuf::from("/usr/bin")]);
    assert_eq!(std::env::split_paths(&child_path(&[PathBuf::from("/x")], None).unwrap()).count(), 1);
    assert!(child_path(&[], Some(&orig)).is_none());
}

#[cfg(unix)]
#[test]
fn exe_chain_dirs_follows_two_hop_symlink_chain() {
    use std::os::unix::fs::symlink;
    let root = crate::testing::scratch_dir("agm-chain");
    let (local, node_bin, pkg) = (root.join("local/bin"), root.join("node/bin"), root.join("node/lib/pkg/bin"));
    for d in [&local, &node_bin, &pkg] {
        std::fs::create_dir_all(d).unwrap();
    }
    std::fs::write(pkg.join("real"), "").unwrap();
    symlink("../lib/pkg/bin/real", node_bin.join("agent-browser")).unwrap();
    symlink(node_bin.join("agent-browser"), local.join("agent-browser")).unwrap();
    let dirs = exe_chain_dirs(&local.join("agent-browser"));
    assert_eq!(dirs, vec![local.clone(), node_bin.clone(), node_bin.join("../lib/pkg/bin")]);
    assert!(dirs.contains(&node_bin), "中間層（node 所在）必須在 PATH 內");
    assert_eq!(exe_chain_dirs(&pkg.join("real")), vec![pkg.clone()]);
    assert!(exe_chain_dirs(Path::new("agent-browser")).is_empty());
}

struct LateStateRunner {
    tmp: StdMutex<Option<PathBuf>>,
    closes: StdMutex<usize>,
    hang: bool,
    saving: tokio::sync::Notify,
}

impl BrowserRunner for LateStateRunner {
    fn run(&self, a: Vec<String>, timeout: Duration) -> impl Future<Output = Result<String, String>> + Send {
        let mut wait = None;
        let result = if a.iter().any(|v| v == "save") {
            *self.tmp.lock().unwrap() = Some(PathBuf::from(a.last().unwrap()));
            self.saving.notify_one();
            if self.hang {
                wait = Some(timeout);
            }
            Err("timeout".to_string())
        } else if a.iter().any(|v| v == "close") {
            let mut closes = self.closes.lock().unwrap();
            *closes += 1;
            if *closes == 2 {
                if self.hang {
                    wait = Some(timeout);
                } else {
                    std::fs::write(self.tmp.lock().unwrap().as_ref().unwrap(), "fake late state").unwrap();
                }
            }
            Ok(String::new())
        } else if a.iter().any(|v| v == "text") {
            Ok(EN_PAGE.to_string())
        } else {
            Ok(String::new())
        };
        async move {
            if let Some(wait) = wait {
                tokio::time::sleep(wait).await;
                return Err("agent-browser timed out".into());
            }
            result
        }
    }
}

#[tokio::test(start_paused = true)]
async fn late_state_write_is_removed_after_closing() {
    let (_d, path) = state_dir("fake original state");
    let runner = late_runner(false);
    let _ = fetch_once(&runner, &path, &CancellationToken::new()).await;
    assert_eq!(std::fs::read_to_string(&path).unwrap(), "fake original state");
    assert!(!runner.tmp.lock().unwrap().as_ref().unwrap().exists());
    assert_eq!(std::fs::read_dir(path.parent().unwrap()).unwrap().count(), 1);
}

#[test]
fn stale_state_cleanup_only_removes_matching_regular_files() {
    let (_d, path) = state_dir("fake original state");
    let dir = path.parent().unwrap();
    let stale = dir.join(format!(".state.json.tmp{}0", std::process::id()));
    let own = dir.join(format!(".state.json.tmp{}", std::process::id()));
    let other = dir.join(".state.json.tmp-not-a-number");
    let link = dir.join(".state.json.tmp123456789123456789");
    std::fs::write(&stale, "fake").unwrap();
    std::fs::write(&own, "fake").unwrap();
    std::fs::write(&other, "fake").unwrap();
    #[cfg(unix)]
    std::os::unix::fs::symlink(&path, &link).unwrap();
    mark_age(&stale, 11);
    mark_age(&own, 9);
    mark_age(&other, 11);
    clean_stale_state_files(&path);
    assert!(!stale.exists());
    assert!(own.exists() && other.exists());
    #[cfg(unix)]
    assert!(std::fs::symlink_metadata(link).unwrap().file_type().is_symlink());
    assert_eq!(std::fs::read_to_string(path).unwrap(), "fake original state");
}

fn late_runner(hang: bool) -> LateStateRunner {
    LateStateRunner {
        tmp: StdMutex::new(None),
        closes: StdMutex::new(0),
        hang,
        saving: tokio::sync::Notify::new(),
    }
}

fn mark_age(path: &Path, minutes: u64) {
    let modified = SystemTime::now() - Duration::from_secs(minutes * 60);
    std::fs::File::open(path)
        .unwrap()
        .set_times(std::fs::FileTimes::new().set_modified(modified))
        .unwrap();
}

#[tokio::test(start_paused = true)]
async fn state_save_and_close_timeout_prevent_a_late_write() {
    let (_d, path) = state_dir("fake original state");
    let runner = late_runner(true);
    let start = Instant::now();
    let snap = fetch_once(&runner, &path, &CancellationToken::new()).await;
    assert_eq!(snap.status, Status::Ok);
    assert!(start.elapsed() >= TOTAL_BUDGET + CLOSE_BUDGET);
    assert!(start.elapsed() < TOTAL_BUDGET + CLOSE_BUDGET + Duration::from_secs(1));
    assert_eq!(*runner.closes.lock().unwrap(), 2);
    assert_late_write_fails(&runner, &path);
}

#[tokio::test(start_paused = true)]
async fn shutdown_during_save_cancels_before_the_bounded_final_close() {
    use std::os::unix::fs::PermissionsExt;
    let (_d, path) = state_dir("fake original state");
    let runner = late_runner(true);
    let shutdown = CancellationToken::new();
    let (snap, shutdown_at) = tokio::join!(
        fetch_once(&runner, &path, &shutdown),
        async {
            runner.saving.notified().await;
            let tmp = runner.tmp.lock().unwrap().clone().unwrap();
            let dir = tmp.parent().unwrap();
            assert_eq!(dir.parent(), path.parent());
            assert_eq!(std::fs::metadata(dir).unwrap().permissions().mode() & 0o777, 0o700);
            shutdown.cancel();
            Instant::now()
        }
    );
    assert_eq!(snap.error.as_deref(), Some("agent-browser canceled"));
    assert!(shutdown_at.elapsed() >= CLOSE_BUDGET);
    assert!(shutdown_at.elapsed() < Duration::from_secs(30));
    assert_eq!(*runner.closes.lock().unwrap(), 2);
    assert_late_write_fails(&runner, &path);
}

fn assert_late_write_fails(runner: &LateStateRunner, path: &Path) {
    let tmp = runner.tmp.lock().unwrap().clone().unwrap();
    let err = std::fs::write(tmp, "fake late state").unwrap_err();
    assert_eq!(err.kind(), io::ErrorKind::NotFound);
    assert_eq!(std::fs::read(path).unwrap(), b"fake original state");
    assert_eq!(std::fs::read_dir(path.parent().unwrap()).unwrap().count(), 1);
}

#[cfg(unix)]
#[test]
fn disabled_or_missing_state_sweeps_only_old_matching_entries() {
    use std::os::unix::ffi::OsStrExt;
    let root = crate::testing::scratch_dir("console-balance-start");
    let path = root.join("fake-state");
    let old_file = root.join(".fake-state.tmp123");
    let recent_file = root.join(".fake-state.tmp456");
    let old_dir = root.join(format!(".fake-state.tmp-{}", "a".repeat(32)));
    let recent_dir = root.join(format!(".fake-state.tmp-{}", "b".repeat(32)));
    let other_dir = root.join(format!(".fake-state.tmp-{}", "c".repeat(33)));
    let link = root.join(format!(".fake-state.tmp-{}", "d".repeat(32)));
    for p in [&old_file, &recent_file] {
        std::fs::write(p, "fake state").unwrap();
    }
    for p in [&old_dir, &recent_dir, &other_dir] {
        std::fs::create_dir(p).unwrap();
        std::fs::write(p.join("fake-file"), "fake state").unwrap();
    }
    std::os::unix::fs::symlink(&other_dir, &link).unwrap();
    let link_c = std::ffi::CString::new(link.as_os_str().as_bytes()).unwrap();
    let time = (SystemTime::now() - std::time::UNIX_EPOCH).unwrap().as_secs() as libc::time_t - 660;
    let times = [libc::timespec { tv_sec: time, tv_nsec: 0 }; 2];
    assert_eq!(unsafe { libc::utimensat(libc::AT_FDCWD, link_c.as_ptr(), times.as_ptr(), libc::AT_SYMLINK_NOFOLLOW) }, 0);
    for p in [&old_file, &old_dir, &other_dir] {
        mark_age(p, 11);
    }
    for p in [&recent_file, &recent_dir] {
        mark_age(p, 9);
    }

    std::fs::write(&path, "fake disabled state").unwrap();
    assert!(configured_state_path(path.to_str().unwrap(), false, true).is_none());
    assert!(!old_file.exists() && !old_dir.exists());
    assert!(link.symlink_metadata().unwrap().file_type().is_symlink());
    assert!(recent_file.exists() && recent_dir.exists() && other_dir.exists());

    std::fs::write(&old_file, "fake state").unwrap();
    mark_age(&old_file, 11);
    std::fs::remove_file(&path).unwrap();
    assert!(configured_state_path(path.to_str().unwrap(), true, true).is_none());
    assert!(!old_file.exists());
}

#[cfg(unix)]
#[tokio::test]
async fn browser_stderr_keeps_fake_state_out_of_log_and_response() {
    use std::os::unix::fs::PermissionsExt;
    let (_d, path) = state_dir("fake original state");
    let exe = path.with_file_name("fake-agent-browser");
    std::fs::write(&exe, r#"#!/bin/sh
printf '%s\n' 'fake-login-fragment' "$4" >&2
exit 7
"#).unwrap();
    std::fs::set_permissions(&exe, std::fs::Permissions::from_mode(0o700)).unwrap();
    let sink = crate::api_bot::LogSink::default();
    let subscriber = tracing_subscriber::fmt().with_writer(sink.clone()).with_ansi(false).finish();
    let _guard = tracing::subscriber::set_default(subscriber);
    let snap = fetch_once(&RealRunner { exe }, &path, &CancellationToken::new()).await;
    let json = console_json(Some(&snap), true);
    let log = String::from_utf8(sink.0.lock().unwrap().clone()).unwrap();
    assert_eq!(json["error"], "agent-browser exited 7");
    assert!(log.contains("agent-browser exited 7"));
    for out in [&json.to_string(), &log] {
        assert!(!out.contains("fake-login-fragment"));
        assert!(!out.contains(path.to_str().unwrap()));
    }
}

#[cfg(unix)]
#[test]
fn a_symlink_is_never_published_as_state() {
    let (_d, path) = state_dir("fake original state");
    let ref_file = path.with_file_name("fake-linked-state");
    std::fs::write(&ref_file, "fake replacement state").unwrap();
    let dir = StateDir::new(&path).unwrap();
    std::os::unix::fs::symlink(&ref_file, dir.file()).unwrap();
    assert_eq!(replace_state_file(&dir.file(), &path).unwrap_err(), "state_temp_type");
    assert_eq!(std::fs::read(&path).unwrap(), b"fake original state");
}

#[test]
fn state_directories_are_unique_and_share_the_state_parent() {
    let (_d, path) = state_dir("fake original state");
    let a = StateDir::new(&path).unwrap();
    let b = StateDir::new(&path).unwrap();
    assert_ne!(a.file(), b.file());
    assert_eq!(a.file().parent().unwrap().parent(), path.parent());
    drop(a);
    assert!(b.file().parent().unwrap().is_dir());
}

#[test]
fn bare_state_name_is_made_absolute() {
    let file = "fake-console-test-state";
    assert_eq!(absolute_state_path(file), Some(std::env::current_dir().unwrap().join(file)));
}
