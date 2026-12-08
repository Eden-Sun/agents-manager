
    use super::*;

    /// 從 HTTP handler 一路走到 ssh：遠端 bot 的清單與下載都是那台上的 outbox，二進位內容原樣回來。
    #[tokio::test]
    async fn a_remote_bots_outbox_is_listed_and_downloaded_over_ssh() {
        use axum::extract::{Path as UrlPath, Query, State};
        let host = "outbox-box";
        let env = crate::testing::env().await;
        let cfg = crate::config::HostCfg { name: host.into(), ssh: host.into(), herdr_session: "agents-manager".into(), ..Default::default() };
        let conn = env.app.hosts.insert_remote_for_test(cfg).await;
        *conn.remote_home.lock().await = Some("/Users/x".into());
        conn.connected.store(true, std::sync::atomic::Ordering::SeqCst);
        sqlx::query("UPDATE projects SET host = ? WHERE id = ?").bind(host).bind(&env.project_id).execute(&env.app.db).await.unwrap();
        let bot = crate::testing::claude_bot(&env.app, &env.project_id, "far").await;
        let dir = format!("/Users/x/.config/agents-manager/outbox/{}", bot.id);
        let png: Vec<u8> = vec![0x89, b'P', b'N', b'G', 0, 0xff, 0x10];
        let want_dir = format!("D={}", sh_quote(&dir));
        let want_io = want_dir.clone();
        let streamed = png.clone();
        crate::hosts::set_ssh_fake(host, move |script| {
            assert!(script.contains(&want_dir), "{script}");
            Ok("AM_OUTBOX_OK\n7 2000\t89504e4700ff10\tshot.png\nAM_OUTBOX_DONE\n".into())
        });
        crate::hosts::set_ssh_fake_io(host, move |script, _| {
            assert!(script.contains(&want_io), "{script}");
            let mut out = format!("AM_OUTBOX_FILE {}\n", streamed.len()).into_bytes();
            out.extend_from_slice(&streamed);
            Ok(out)
        });
        let resp = crate::app_ports_p10::list(State(env.app.clone()), UrlPath(bot.id.clone())).await.unwrap();
        let bytes = axum::body::to_bytes(resp.into_body(), usize::MAX).await.unwrap();
        let v: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
        assert_eq!(v["host"], json!(host));
        assert_eq!(v["files"][0]["name"], json!("shot.png"));
        let q = Query([("path".to_string(), "shot.png".to_string())].into_iter().collect());
        let resp = crate::app_ports_p10::file(State(env.app.clone()), UrlPath(bot.id.clone()), q).await.unwrap();
        assert_eq!(resp.status(), StatusCode::OK);
        assert_eq!(resp.headers()[header::CONTENT_TYPE], "image/png");
        assert_eq!(axum::body::to_bytes(resp.into_body(), usize::MAX).await.unwrap().to_vec(), png);
        let q = Query([("path".to_string(), "../etc/passwd".to_string())].into_iter().collect());
        assert!(matches!(crate::app_ports_p10::file(State(env.app.clone()), UrlPath(bot.id.clone()), q).await, Err(LcError::NotFound(_))));
    }

    #[tokio::test]
    async fn macos_local_remote_outbox_delete_uses_stdin_and_reports_offline() {
        use axum::extract::{Path as UrlPath, Query, State};
        use std::io::Write as _;
        use std::process::{Command, Stdio};
        let host = "outbox-delete-box";
        let env = crate::testing::env().await;
        let home = env.dir.canonicalize().unwrap();
        let cfg = crate::config::HostCfg { name: host.into(), ssh: host.into(), ..Default::default() };
        let conn = env.app.hosts.insert_remote_for_test(cfg).await;
        *conn.remote_home.lock().await = Some(home.to_str().unwrap().into());
        sqlx::query("UPDATE projects SET host = ? WHERE id = ?").bind(host).bind(&env.project_id).execute(&env.app.db).await.unwrap();
        let bot = crate::testing::claude_bot(&env.app, &env.project_id, "file delete").await;
        let dir = remote_dir(home.to_str().unwrap(), env.app.instance().as_deref(), &bot.id).unwrap();
        let dir = std::path::PathBuf::from(dir);
        let nested = dir.join("reports");
        std::fs::create_dir_all(&nested).unwrap();
        let name = "reports/one ' ; literal.txt";
        std::fs::write(dir.join(name), "ready").unwrap();
        let elsewhere = home.join("outside");
        std::fs::write(&elsewhere, "keep").unwrap();
        std::os::unix::fs::symlink(&elsewhere, nested.join("link")).unwrap();
        crate::hosts::set_ssh_fake_io(host, move |script, payload| {
            assert!(!script.contains(name), "{script}");
            let mut child = Command::new("/bin/sh").args(["-c", script])
                .stdin(Stdio::piped()).stdout(Stdio::piped()).stderr(Stdio::piped()).spawn()?;
            child.stdin.take().unwrap().write_all(payload)?;
            let output = child.wait_with_output()?;
            anyhow::ensure!(output.status.success(), "{}", String::from_utf8_lossy(&output.stderr));
            Ok(output.stdout)
        });
        let delete = |path: &str| crate::app_ports_p10::delete_file(
            State(env.app.clone()),
            UrlPath(bot.id.clone()),
            Query([("path".into(), path.into())].into()),
        );
        let Err(LcError::Conflict(error)) = delete(name).await else { panic!("offline must be explicit") };
        assert_eq!(error["reason"], "outbox_remote_unreachable");
        conn.connected.store(true, std::sync::atomic::Ordering::SeqCst);
        assert!(matches!(delete("reports/link").await, Err(LcError::BadValue(_))));
        assert_eq!(std::fs::read_to_string(&elsewhere).unwrap(), "keep");
        std::fs::remove_file(nested.join("link")).unwrap();
        assert_eq!(delete(name).await.unwrap().status(), StatusCode::NO_CONTENT);
        assert!(dir.is_dir() && !nested.exists());
        let Err(LcError::NotFoundValue(error)) = delete(name).await else { panic!("must report gone") };
        assert_eq!(error["reason"], "outbox_file_gone");
    }

    /// 主機睡著／tailscale 斷線：這台已知連不上時，網頁開「檔案暫存」不能再去等一趟 ssh（列表 30 秒、下載 180 秒才逾時），
    /// 也不能每次開都多養一條卡住的 ssh 行程；直接回「連不上那台」，一個 ssh 都不打。
    #[tokio::test]
    async fn a_known_down_host_answers_unreachable_without_dialing_ssh() {
        use axum::extract::{Path as UrlPath, Query, State};
        let host = "outbox-asleep";
        let env = crate::testing::env().await;
        let cfg = crate::config::HostCfg { name: host.into(), ssh: host.into(), herdr_session: "agents-manager".into(), ..Default::default() };
        let conn = env.app.hosts.insert_remote_for_test(cfg).await;
        *conn.remote_home.lock().await = Some("/Users/x".into());
        assert!(!conn.is_connected());
        sqlx::query("UPDATE projects SET host = ? WHERE id = ?").bind(host).bind(&env.project_id).execute(&env.app.db).await.unwrap();
        let bot = crate::testing::claude_bot(&env.app, &env.project_id, "asleep").await;
        let calls = Arc::new(std::sync::atomic::AtomicUsize::new(0));
        let seen = calls.clone();
        crate::hosts::set_ssh_fake(host, move |_| {
            seen.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
            Ok("AM_OUTBOX_OK\n".into())
        });
        crate::hosts::set_ssh_delay(host, Duration::from_secs(60));

        let started = std::time::Instant::now();
        let resp = crate::app_ports_p10::list(State(env.app.clone()), UrlPath(bot.id.clone())).await.unwrap();
        let bytes = axum::body::to_bytes(resp.into_body(), usize::MAX).await.unwrap();
        let v: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
        assert_eq!(v["reason"], json!("outbox_remote_unreachable"), "{v}");
        assert_eq!(v["host"], json!(host));
        let q = Query([("path".to_string(), "shot.png".to_string())].into_iter().collect());
        match crate::app_ports_p10::file(State(env.app.clone()), UrlPath(bot.id.clone()), q).await {
            Err(LcError::Conflict(d)) => assert_eq!(d["reason"], json!("outbox_remote_unreachable")),
            other => panic!("下載要回 409 outbox_remote_unreachable：{:?}", other.map(|r| r.status())),
        }
        assert!(started.elapsed() < Duration::from_secs(20), "連不上的主機不能讓請求等：{:?}", started.elapsed());
        assert_eq!(calls.load(std::sync::atomic::Ordering::SeqCst), 0, "不該打任何 ssh");
    }

    /// The target can be selected while connected and go down before the SSH command starts.
    /// Recheck the state at the actual list/download boundary instead of dialing a host already
    /// known to be offline.
    #[tokio::test]
    async fn a_target_that_went_down_before_io_never_starts_ssh() {
        let host = "outbox-raced-down";
        let env = crate::testing::env().await;
        let cfg = crate::config::HostCfg { name: host.into(), ssh: host.into(), herdr_session: "agents-manager".into(), ..Default::default() };
        let conn = env.app.hosts.insert_remote_for_test(cfg).await;
        conn.connected.store(true, std::sync::atomic::Ordering::SeqCst);
        let calls = Arc::new(std::sync::atomic::AtomicUsize::new(0));
        let seen = calls.clone();
        crate::hosts::set_ssh_fake(host, move |_| {
            seen.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
            Ok("AM_OUTBOX_OK\n".into())
        });

        conn.connected.store(false, std::sync::atomic::Ordering::SeqCst);
        let list = list(target_for_test(conn.clone(), "/remote/outbox/bot"), 0).await.unwrap();
        let body = axum::body::to_bytes(list.into_body(), usize::MAX).await.unwrap();
        let body: serde_json::Value = serde_json::from_slice(&body).unwrap();
        assert_eq!(body["reason"], json!("outbox_remote_unreachable"), "{body}");

        match file(target_for_test(conn, "/remote/outbox/bot"), "report.txt", false).await {
            Err(LcError::Conflict(detail)) => assert_eq!(detail["reason"], json!("outbox_remote_unreachable"), "{detail}"),
            other => panic!("已知離線的下載應回 409：{other:?}"),
        }
        assert_eq!(calls.load(std::sync::atomic::Ordering::SeqCst), 0, "host became known-down before I/O; no ssh is allowed");
    }

    #[test]
    fn the_remote_dir_sits_under_the_instance_root_and_only_takes_ulids() {
        assert_eq!(remote_dir("/Users/m", None, "01ABC").as_deref(), Some("/Users/m/.config/agents-manager/outbox/01ABC"));
        assert_eq!(remote_dir("/Users/m/", None, "01ABC").as_deref(), Some("/Users/m/.config/agents-manager/outbox/01ABC"));
        assert_eq!(remote_dir("relative-home", None, "01ABC"), None, "remote home must be absolute");
        assert_eq!(remote_dir("/Users/m\nlink", None, "01ABC"), None, "control characters cannot be part of a remote home path");
        assert_eq!(remote_dir("/Users/m", Some("iso"), "01ABC").as_deref(), Some("/Users/m/.config/agents-manager/instances/iso/outbox/01ABC"));
        assert_eq!(remote_dir("/Users/m", None, "../x"), None);
        assert_eq!(remote_dir("", None, "01ABC"), None);
    }

    #[test]
    fn the_listing_drops_hidden_and_sorts_newest_first() {
        let pem = "-----BEGIN PRIVATE KEY-----".bytes().map(|b| format!("{b:02x}")).collect::<String>();
        let sqlite = "SQLite format 3\0".bytes().map(|b| format!("{b:02x}")).collect::<String>();
        let out = format!(
            "AM_OUTBOX_OK\n10 1000\t68656c6c6f\treport.md\n20 2000\t00\tshot.png\n5 3000\t{pem}\tlooks-innocent.txt\n5 3000\t{sqlite}\tdata.bin\n7 3000\t00\tid_rsa\n9 3000\t00\tprod.sqlite3\n4 3000\t00\t.hidden\nbroken line\nAM_OUTBOX_DONE\n"
        );
        let files = parse_list(&out, 2500).unwrap();
        let names: Vec<&str> = files.iter().map(|f| f["name"].as_str().unwrap()).collect();
        assert_eq!(names, ["data.bin", "id_rsa", "looks-innocent.txt", "prod.sqlite3", "shot.png", "report.md"]);
        assert_eq!(files[4]["remaining_secs"], json!(2000 + TTL_SECS - 2500));
        assert_eq!(files[5]["expires_at"], json!(1000 + TTL_SECS));
        assert!(parse_list("AM_OUTBOX_UNTRUSTED\n", 0).is_none());
        assert!(parse_list("", 0).is_none(), "沒有確認字就不當成成功");
        assert_eq!(parse_list("AM_OUTBOX_OK\nAM_OUTBOX_DONE\n", 0).unwrap().len(), 0);
        assert!(parse_list("AM_OUTBOX_OK\n", 0).is_none(), "missing completion marker means a partial listing");
    }

    #[test]
    fn remote_list_script_does_not_claim_success_for_an_unreadable_outbox() {
        use std::os::unix::fs::PermissionsExt as _;

        let base = sandbox("unreadable-list");
        let dir = base.join("outbox");
        std::fs::write(dir.join("report.txt"), b"report").unwrap();
        std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o000)).unwrap();

        let stdout = run_list(&dir);
        std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700)).unwrap();
        assert!(
            parse_list(&stdout, 1_000).is_none(),
            "an unreadable outbox must not be reported as a verified empty list: {stdout:?}"
        );
        let missing = base.join("not-created");
        let missing_raw = run_list_raw(&missing);
        let missing_list = parse_list(&missing_raw, 1_000)
            .unwrap_or_else(|| panic!("missing path must parse: stdout={missing_raw:?} exists={}", missing.exists()));
        assert_eq!(missing_list.len(), 0, "a verifiably missing path remains an empty list");
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn remote_list_does_not_report_an_unsearchable_ancestor_as_an_empty_directory() {
        use std::os::unix::fs::PermissionsExt as _;

        let base = sandbox("unsearchable-parent");
        let locked = base.join("locked");
        let dir = locked.join("outbox");
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("report.txt"), b"report").unwrap();
        std::fs::set_permissions(&locked, std::fs::Permissions::from_mode(0o000)).unwrap();

        let stdout = run_list_raw(&dir);
        std::fs::set_permissions(&locked, std::fs::Permissions::from_mode(0o700)).unwrap();
        assert!(
            parse_list(&stdout, 1_000).is_none(),
            "an inaccessible ancestor is untrusted, not a verified missing directory: {stdout:?}"
        );
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// 遠端清單的記錄名字是 outbox 裡的相對路徑（可含子資料夾）：合法的巢狀路徑收下，
    /// 但跳出 outbox（`..`、絕對路徑）、隱藏／被擋的段、空段與超過深度上限的一律丟掉。
    #[test]
    fn remote_list_parser_rejects_forged_path_records() {
        let rec = |name: &str| format!("AM_OUTBOX_OK\n10 1000 1000\t00\t{name}\nAM_OUTBOX_DONE\n");
        let files = parse_list(&rec("private/report.md"), 1_000).unwrap();
        assert_eq!(files.len(), 1, "a nested relative path is a legitimate outbox entry: {files:?}");
        assert_eq!(files[0]["name"], "private/report.md");
        let too_deep = vec!["d"; crate::outbox::WALK_MAX_DEPTH + 1].join("/") + "/f.txt";
        for bad in ["../report.md", "a/../report.md", "/etc/passwd", "a//b.md", "a/.hidden/b.md", ".env", "a/", too_deep.as_str()] {
            let files = parse_list(&rec(bad), 1_000).unwrap();
            assert!(files.is_empty(), "{bad:?} must not be accepted as an outbox entry: {files:?}");
        }
    }

    #[test]
    fn remote_list_script_cannot_turn_a_control_filename_into_extra_records() {
        let base = sandbox("control-name");
        let dir = base.join("outbox");
        let forged_name = "noise.txt\n10 1000 1000\t00\tspoofed.txt";
        std::fs::write(dir.join(forged_name), b"x").unwrap();

        let stdout = run_list(&dir);
        let files = parse_list(&stdout, 1_000).unwrap();
        assert!(files.iter().all(|f| f["name"] != "spoofed.txt"), "control bytes must not forge records: {stdout:?}");
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// 第三欄是 ctime（搬進來的時間）：到期從 mtime 與 ctime 較晚的那個起算，`modified` 還是 mtime。
    #[test]
    fn a_remote_file_expires_from_the_later_of_mtime_and_ctime() {
        let out = "AM_OUTBOX_OK\n10 1000 3000\t00\tmoved-in.pdf\n10 2000 1500\t00\tclock-skew.txt\nAM_OUTBOX_DONE\n";
        let files = parse_list(out, 3100).unwrap();
        let by = |n: &str| files.iter().find(|f| f["name"] == n).unwrap().clone();
        assert_eq!(by("moved-in.pdf")["modified"], json!(1000));
        assert_eq!(by("moved-in.pdf")["expires_at"], json!(3000 + TTL_SECS));
        assert_eq!(by("clock-skew.txt")["expires_at"], json!(2000 + TTL_SECS), "mtime 比 ctime 晚（時鐘不準）就看 mtime");
    }

    #[test]
    fn downloads_take_one_plain_name_inside_the_outbox() {
        let d = "/Users/m/.config/agents-manager/outbox/01ABC";
        assert_eq!(safe_name(d, "report.md"), Some("report.md"));
        assert_eq!(safe_name(d, &format!("{d}/report.md")), Some("report.md"));
        assert_eq!(safe_name(d, "sub/x.txt"), Some("sub/x.txt"));
        assert_eq!(safe_name(d, &format!("{d}/sub/x.txt")), Some("sub/x.txt"));
        assert_eq!(safe_name(d, "key.pem"), Some("key.pem"));
        assert_eq!(safe_name(d, "prod.sqlite3"), Some("prod.sqlite3"));
        assert_eq!(safe_name(d, "sub/id_rsa"), Some("sub/id_rsa"));
        for bad in ["../x", "sub/../x", "sub/.hidden", ".env", "", "/etc/passwd", "a\nb"] {
            assert_eq!(safe_name(d, bad), None, "{bad:?}");
        }
    }

    #[test]
    fn the_scripts_quote_their_paths_and_say_when_they_are_done() {
        let s = list_script("/U/m x/outbox/01A");
        assert!(s.contains("D='/U/m x/outbox/01A'") && s.contains("-mmin +60") && s.contains("-cmin +60") && s.contains("printf '%s\\t%s\\t%s\\n'"), "{s}");
        let f = file_script("/U/o", "it's.md");
        assert!(f.contains(r#"F=./'it'\''s.md'"#) && f.contains("am_enter_dir") && f.contains(&format!("-gt {MAX_BYTES}")) && f.contains("3< \"$F\""), "{f}");
    }

    #[test]
    fn the_download_script_announces_its_size_then_streams_the_raw_bytes() {
        let f = file_script("/U/o", "x");
        assert!(f.contains("AM_OUTBOX_FILE %s") && f.contains("head -c \"$sz\" <&3") && !f.contains("base64"), "{f}");
    }

    /// 在本機用 `sh` 跑遠端的下載腳本（`gap` 在檢查與讀檔之間換檔，模擬遠端 bot 的競態），回腳本輸出。
    fn run_download_raw(dir: &std::path::Path, name: &str, gap: &str) -> String {
        let script = file_script_gap(&dir.to_string_lossy(), name, gap);
        let out = std::process::Command::new("/bin/sh").arg("-c").arg(script).output().unwrap();
        String::from_utf8_lossy(&out.stdout).into_owned()
    }

    fn run_download(dir: &std::path::Path, name: &str, gap: &str) -> String {
        let physical = std::fs::canonicalize(dir).unwrap();
        run_download_raw(&physical, name, gap)
    }

    fn run_list_raw(dir: &std::path::Path) -> String {
        let output = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(list_script(&dir.to_string_lossy()))
            .output()
            .unwrap();
        String::from_utf8_lossy(&output.stdout).into_owned()
    }

    fn run_list(dir: &std::path::Path) -> String {
        let physical = std::fs::canonicalize(dir).unwrap();
        run_list_raw(&physical)
    }

    /// Simulate BSD `stat`: `stat -c` is rejected and `/dev/fd/3` reports metadata on the opened
    /// descriptor. The fake can give the pathname and descriptor different devices while keeping
    /// or changing the inode, matching macOS devfs behavior without requiring a second filesystem.
    fn run_download_with_bsd_stat(
        dir: &std::path::Path,
        name: &str,
        gap: &str,
        path_inode: u64,
        fd_inode: u64,
    ) -> (String, std::path::PathBuf) {
        run_download_with_bsd_stat_devices(dir, name, gap, 1, path_inode, 1, fd_inode, 1)
    }

    fn bsd_stat_tools(
        path_device: u64,
        path_inode: u64,
        fd_device: u64,
        fd_inode: u64,
        nlink: u64,
    ) -> (std::path::PathBuf, String) {
        let bin = crate::testing::track(std::env::temp_dir().join(format!("am-outbox-bsd-stat-{}", crate::db::ulid())));
        std::fs::create_dir_all(&bin).unwrap();
        let stat = bin.join("stat");
        crate::test_dirs::write_exec(&stat, format!(
                r#"#!/bin/sh
if [ "$1" = "-c" ]; then exit 1; fi
if [ "$1" = "-L" ] && [ "$2" = "-f" ]; then
  case "$3" in
    '%z') wc -c < "$4" | tr -d ' ' ;;
    '%i %z %m %c')
      case "$4" in /dev/fd/3) printf '{fd_inode} 5 100 100\n' ;; *) printf '{path_inode} 5 100 100\n' ;; esac
      ;;
    '%d %i %z %m %c')
      case "$4" in /dev/fd/3) printf '{fd_device} {fd_inode} 5 100 100\n' ;; *) printf '{path_device} {path_inode} 5 100 100\n' ;; esac
      ;;
    '%z %m %c') echo '5 100 100' ;;
    '%l') printf '%s\n' '%l' >> "$AM_TEST_STAT_LOG"; echo {nlink} ;;
    *) exit 1 ;;
  esac
  exit 0
fi
exec /usr/bin/stat "$@"
"#,
                path_inode = path_inode,
                fd_inode = fd_inode,
                path_device = path_device,
                fd_device = fd_device,
                nlink = nlink,
            ));

        let lsof = bin.join("lsof");
        crate::test_dirs::write_exec(&lsof, format!(
                r#"#!/bin/sh
pid=
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-p" ]; then pid=$2; shift 2; else shift; fi
done
if [ -d /proc ] && [ ! -e "/proc/$pid/fd/3" ]; then exit 1; fi
printf 'p%s\nf3r\nD0x{fd_device:x}\ni{fd_inode}\nn%s\nf4r\nD0x{path_device:x}\ni{path_inode}\nn%s\n' "$pid" "$AM_TEST_FD3_NAME" "$AM_TEST_FD4_NAME"
"#,
                path_device = path_device,
                path_inode = path_inode,
                fd_device = fd_device,
                fd_inode = fd_inode,
            ));
        let path = format!("{}:{}", bin.display(), std::env::var("PATH").unwrap_or_default());
        (bin, path)
    }

    fn install_lsof(bin: &std::path::Path, script: &str) {
        let lsof = bin.join("lsof");
        crate::test_dirs::write_exec(&lsof, script);
    }

    fn run_download_with_bsd_stat_devices(
        dir: &std::path::Path,
        name: &str,
        gap: &str,
        path_device: u64,
        path_inode: u64,
        fd_device: u64,
        fd_inode: u64,
        nlink: u64,
    ) -> (String, std::path::PathBuf) {
        let (bin, path) = bsd_stat_tools(path_device, path_inode, fd_device, fd_inode, nlink);
        let lsof_path = bin.join("lsof");
        let physical = std::fs::canonicalize(dir).unwrap();
        let script = file_script_gap_with_lsof(&physical.to_string_lossy(), name, gap, &lsof_path.to_string_lossy());
        let expected_name = format!("{}/{}", physical.display(), name);
        let stat_log = bin.join("stat.log");
        let out = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(script)
            .env("PATH", path)
            .env("AM_TEST_STAT_LOG", &stat_log)
            .env("AM_TEST_FD3_NAME", &expected_name)
            .env("AM_TEST_FD4_NAME", &expected_name)
            .output()
            .unwrap();
        (String::from_utf8_lossy(&out.stdout).into_owned(), bin)
    }

    fn run_list_with_bsd_stat_devices(
        dir: &std::path::Path,
        before_open: &str,
        after_open: &str,
        path_device: u64,
        path_inode: u64,
        fd_device: u64,
        fd_inode: u64,
        nlink: u64,
    ) -> (String, std::path::PathBuf) {
        let (bin, path) = bsd_stat_tools(path_device, path_inode, fd_device, fd_inode, nlink);
        let lsof_path = bin.join("lsof");
        let physical = std::fs::canonicalize(dir).unwrap();
        let script = list_script_race_with_lsof(&physical.to_string_lossy(), before_open, after_open, &lsof_path.to_string_lossy());
        let expected_name = format!("{}/report.txt", physical.display());
        let stat_log = bin.join("stat.log");
        let out = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(script)
            .env("PATH", path)
            .env("AM_TEST_STAT_LOG", &stat_log)
            .env("AM_TEST_FD3_NAME", &expected_name)
            .env("AM_TEST_FD4_NAME", &expected_name)
            .output()
            .unwrap();
        (String::from_utf8_lossy(&out.stdout).into_owned(), bin)
    }

    fn run_link_count_probe(gnu: bool, nlink: u64) -> (String, std::path::PathBuf) {
        let bin = crate::testing::track(std::env::temp_dir().join(format!("am-outbox-link-probe-{}", crate::db::ulid())));
        std::fs::create_dir_all(&bin).unwrap();
        let stat = bin.join("stat");
        let stat_body = if gnu {
            format!(
                r#"#!/bin/sh
if [ "$1" = "-L" ]; then shift; fi
if [ "$1" = "-c" ] && [ "$2" = "%h" ]; then printf '%s\n' '%h' >> "$AM_TEST_STAT_LOG"; echo {nlink}; exit 0; fi
exit 1
"#
            )
        } else {
            format!(
                r#"#!/bin/sh
if [ "$1" = "-L" ] && [ "$2" = "-f" ] && [ "$3" = "%l" ]; then printf '%s\n' '%l' >> "$AM_TEST_STAT_LOG"; echo {nlink}; exit 0; fi
exit 1
"#
            )
        };
        crate::test_dirs::write_exec(&stat, stat_body);
        let path = format!("{}:{}", bin.display(), std::env::var("PATH").unwrap_or_default());
        let stat_log = bin.join("stat.log");
        let script = format!(
            "G={};\n{}\nexec 3</dev/null\nif am_singlelink; then echo single; else echo linked; fi\n",
            if gnu { "1" } else { "" },
            file_identity_helpers("/usr/sbin/lsof"),
        );
        let out = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(script)
            .env("PATH", path)
            .env("AM_TEST_STAT_LOG", stat_log)
            .output()
            .unwrap();
        (String::from_utf8_lossy(&out.stdout).into_owned(), bin)
    }

    fn served_bytes(out: &[u8]) -> Option<Vec<u8>> {
        let nl = out.iter().position(|&b| b == b'\n')?;
        let n: usize = std::str::from_utf8(&out[..nl]).ok()?.strip_prefix("AM_OUTBOX_FILE ")?.parse().ok()?;
        let body = &out[nl + 1..];
        (body.len() == n).then(|| body.to_vec())
    }

    fn served(out: &str) -> Option<Vec<u8>> {
        served_bytes(out.as_bytes())
    }

    fn sandbox(tag: &str) -> std::path::PathBuf {
        let base = crate::testing::track(
            std::env::temp_dir()
                .canonicalize()
                .unwrap()
                .join(format!("am-outbox-remote-{tag}-{}", crate::db::ulid())),
        );
        std::fs::create_dir_all(base.join("outbox")).unwrap();
        std::fs::write(base.join("secret.txt"), b"TOP SECRET").unwrap();
        base
    }

    /// The listing loop runs in a pipeline subshell; BSD lsof must inspect that shell's fds.
    #[test]
    fn macos_local_remote_listing_includes_regular_nested_files() {
        let base = sandbox("listing-pipeline");
        let d = base.join("outbox");
        std::fs::create_dir(d.join("DM_Console")).unwrap();
        std::fs::write(d.join("DM_Console/report.txt"), b"hello").unwrap();
        let listed = parse_list(&run_list(&d), 1_000).unwrap();
        assert!(listed.iter().any(|f| f["name"] == "DM_Console/report.txt" && f["size"] == 5), "regular nested file missing: {listed:?}");
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// 正常下載：一般檔案原樣回來；符號連結、目錄、不存在都是 MISSING。
    #[test]
    fn macos_local_remote_download_serves_a_regular_file_only() {
        let base = sandbox("plain");
        let d = base.join("outbox");
        std::fs::write(d.join("report.txt"), b"hello").unwrap();
        std::os::unix::fs::symlink(base.join("secret.txt"), d.join("link.txt")).unwrap();
        std::fs::create_dir(d.join("sub")).unwrap();
        assert_eq!(served(&run_download(&d, "report.txt", "")).as_deref(), Some(&b"hello"[..]));
        for bad in ["link.txt", "sub", "missing.txt"] {
            assert_eq!(run_download(&d, bad, "").trim(), "AM_OUTBOX_MISSING", "{bad}");
        }
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn macos_local_remote_outbox_hard_links_are_neither_listed_nor_downloaded() {
        let base = sandbox("hardlink");
        let d = base.join("outbox");
        std::fs::write(base.join("secret.txt"), b"private bytes").unwrap();
        std::fs::hard_link(base.join("secret.txt"), d.join("report.txt")).unwrap();
        let listed = parse_list(&run_list(&d), 1_000).unwrap();
        assert!(!listed.iter().any(|f| f["name"] == "report.txt"), "hard link was listed: {listed:?}");
        assert_eq!(run_download(&d, "report.txt", "").trim(), "AM_OUTBOX_MISSING");
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn macos_local_remote_download_rejects_a_symlink_restored_between_path_checks() {
        let base = sandbox("check-race");
        let d = base.join("outbox");
        let secret = base.join("secret.txt");
        std::fs::write(&secret, b"TOP SECRET").unwrap();
        std::os::unix::fs::symlink(&secret, d.join("report.txt")).unwrap();
        let physical = std::fs::canonicalize(&d).unwrap();
        let opened_from_outside = "rm -f \"$F\"; printf decoy > \"$F\"";
        let restored_symlink = format!("rm -f \"$F\"; ln -s {} \"$F\"", sh_quote(&secret.to_string_lossy()));
        let script = file_script_race_with_lsof(&physical.to_string_lossy(), "report.txt", opened_from_outside, &restored_symlink, "/usr/sbin/lsof");
        let result = std::process::Command::new("/bin/sh").arg("-c").arg(script).output().unwrap();
        let out = String::from_utf8_lossy(&result.stdout).into_owned();
        assert_eq!(served(&out), None, "a symlink restored after the path checks leaked its already-open target: {out}");
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn remote_outbox_rejects_symlinked_parent_components_for_list_and_download() {
        let base = sandbox("parent-link");
        let outside = base.join("outside");
        let outside_bot = outside.join("BOT01");
        std::fs::create_dir_all(&outside_bot).unwrap();
        std::fs::write(outside_bot.join("report.txt"), b"outside secret").unwrap();
        let linked_parent = base.join("outbox-parent-link");
        std::os::unix::fs::symlink(&outside, &linked_parent).unwrap();
        let dir = linked_parent.join("BOT01");
        assert!(!std::fs::symlink_metadata(&dir).unwrap().file_type().is_symlink(), "the final component itself is a regular directory");

        let download = run_download_raw(&dir, "report.txt", "");
        let listing = run_list_raw(&dir);
        let leaked = parse_list(&listing, 1_000).is_some_and(|files| files.iter().any(|f| f["name"] == "report.txt"));
        assert_eq!(download.trim(), "AM_OUTBOX_MISSING", "download followed an ancestor symlink: {download:?}");
        assert!(!leaked, "listing followed an ancestor symlink: {listing:?}");
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// A listing also performs the remote TTL sweep, so a parent symlink must be rejected before
    /// `find` can remove a stale file outside the trusted outbox tree.
    #[cfg(unix)]
    #[test]
    fn macos_local_remote_listing_does_not_gc_through_a_symlinked_outbox_parent() {
        use std::os::unix::fs::{symlink, PermissionsExt};

        let base = sandbox("gc-symlink-parent");
        let home = base.join("home");
        let real_config = base.join("external-config");
        let outbox = real_config.join("agents-manager/outbox/01BOT");
        std::fs::create_dir_all(&outbox).unwrap();
        let stale = outbox.join("stale.txt");
        std::fs::write(&stale, b"keep outside").unwrap();
        std::process::Command::new("touch").args(["-t", "200001010000"]).arg(&stale).status().unwrap();
        std::fs::create_dir_all(&home).unwrap();
        symlink(&real_config, home.join(".config")).unwrap();

        let linked_outbox = home.join(".config/agents-manager/outbox/01BOT");
        let bin = base.join("bin");
        std::fs::create_dir_all(&bin).unwrap();
        let find = bin.join("find");
        crate::test_dirs::write_exec(&find, "#!/bin/sh\nexec /usr/bin/find \"$1\" -maxdepth 1 -type f -mmin +0 -exec rm -f {} +\n");
        let path = format!("{}:{}", bin.display(), std::env::var("PATH").unwrap_or_default());
        let out = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(list_script_race_with_lsof(&linked_outbox.to_string_lossy(), "", "", "/usr/sbin/lsof"))
            .env("PATH", path)
            .output()
            .unwrap();
        let stdout = String::from_utf8_lossy(&out.stdout);
        assert!(stale.exists(), "the remote listing GC must not delete through a parent symlink");
        assert!(stdout.starts_with("AM_OUTBOX_UNTRUSTED"), "symlinked parent must fail closed: {stdout}");
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// #768：檢查之後、讀檔之前，bot 把檔案換成指到界線外的符號連結。以前 `base64 < "$F"` 照著連結讀出來。
    #[test]
    fn macos_local_a_symlink_swapped_in_after_the_check_is_never_served() {
        let base = sandbox("swap-after");
        let d = base.join("outbox");
        std::fs::write(d.join("report.txt"), b"hello").unwrap();
        let gap = format!("rm -f \"$F\"; ln -s '{}' \"$F\"", base.join("secret.txt").display());
        let out = run_download(&d, "report.txt", &gap);
        assert!(!out.contains("TOP SECRET") && served(&out).as_deref() != Some(&b"TOP SECRET"[..]), "{out}");
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// 反過來：開檔的那一刻 `$F` 還是指到界線外的符號連結，開完之後被換回一般檔案（檢查看到的是一般檔案）。
    /// 腳本讀的是開檔當下那個 inode，不是檢查看到的那個。
    #[test]
    fn macos_local_a_file_swapped_back_after_opening_the_link_is_never_served() {
        let base = sandbox("swap-back");
        let d = base.join("outbox");
        std::os::unix::fs::symlink(base.join("secret.txt"), d.join("report.txt")).unwrap();
        let gap = "rm -f \"$F\"; echo decoy > \"$F\"";
        let out = run_download(&d, "report.txt", gap);
        assert!(!out.contains("TOP SECRET") && served(&out).as_deref() != Some(&b"TOP SECRET"[..]), "{out}");
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// 目錄本身被換成符號連結（指到別的目錄、裡面剛好有同名檔）也不行。
    #[test]
    fn macos_local_an_outbox_dir_swapped_for_a_symlink_is_never_served() {
        let base = sandbox("dir-link");
        let real = base.join("elsewhere");
        std::fs::create_dir(&real).unwrap();
        std::fs::write(real.join("report.txt"), b"TOP SECRET").unwrap();
        let d = base.join("outbox-link");
        std::os::unix::fs::symlink(&real, &d).unwrap();
        let out = run_download_raw(&d, "report.txt", "");
        assert_eq!(out.trim(), "AM_OUTBOX_MISSING", "{out}");
        let d2 = base.join("outbox");
        std::fs::write(d2.join("report.txt"), b"hello").unwrap();
        let gap = format!("mv \"$D\" \"$D.real\"; ln -s '{}' \"$D\"", real.display());
        let out = run_download(&d2, "report.txt", &gap);
        assert!(!out.contains("TOP SECRET") && served(&out).as_deref() != Some(&b"TOP SECRET"[..]), "{out}");
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// macOS `stat` on `/dev/fd/3` reports the devfs device, so identity uses `lsof` fstat of fd 3 and a
    /// reopened fd 4. Matching device and inode still serves the file.
    #[test]
    fn macos_local_bsd_stat_accepts_the_same_inode_across_devfs_devices() {
        let base = sandbox("bsd-stat-same-inode");
        let d = base.join("outbox");
        std::fs::write(d.join("report.txt"), b"hello").unwrap();
        let (out, shim) = run_download_with_bsd_stat(&d, "report.txt", "", 42, 42);
        assert_eq!(served(&out).as_deref(), Some(&b"hello"[..]), "matching inode must survive a devfs device mismatch: {out}");
        std::fs::remove_dir_all(&shim).unwrap();
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// A file replaced after opening has a different inode even if both stats see a different
    /// device for `/dev/fd/3`; removing the device comparison must still reject the stale fd.
    #[test]
    fn macos_local_bsd_stat_rejects_a_replaced_inode_across_devfs_devices() {
        let base = sandbox("bsd-stat-replaced-inode");
        let d = base.join("outbox");
        std::os::unix::fs::symlink(base.join("secret.txt"), d.join("report.txt")).unwrap();
        let gap = "rm -f \"$F\"; printf decoy > \"$F\"";
        let (out, shim) = run_download_with_bsd_stat(&d, "report.txt", gap, 43, 42);
        assert!(!out.contains("TOP SECRET") && served(&out).as_deref() != Some(&b"TOP SECRET"[..]), "secret descriptor was accepted: {out}");
        std::fs::remove_dir_all(&shim).unwrap();
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// 同一 inode 號與 metadata 不代表同一檔案：不同 filesystem 可重用 inode，不能因此把已開啟的外部檔案當成 outbox 項目。
    #[test]
    fn macos_local_bsd_stat_download_rejects_a_cross_device_inode_collision() {
        let base = sandbox("bsd-cross-device-download");
        let d = base.join("outbox");
        std::os::unix::fs::symlink(base.join("secret.txt"), d.join("report.txt")).unwrap();
        let gap = "rm -f \"$F\"; printf decoy > \"$F\"";
        let (out, shim) = run_download_with_bsd_stat_devices(&d, "report.txt", gap, 2, 42, 1, 42, 1);
        assert_eq!(out.trim(), "AM_OUTBOX_MISSING", "same inode/size/times on different devices must not pass: {out}");
        std::fs::remove_dir_all(&shim).unwrap();
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn macos_local_bsd_stat_listing_rejects_a_cross_device_inode_collision() {
        let base = sandbox("bsd-cross-device-list");
        let d = base.join("outbox");
        std::fs::write(d.join("report.txt"), b"decoy").unwrap();
        let before_open = format!("mv \"$F\" \"$F.saved\"; ln -s '{}' \"$F\"", base.join("secret.txt").display());
        let after_open = "rm -f \"$F\"; mv \"$F.saved\" \"$F\"";
        let (out, shim) = run_list_with_bsd_stat_devices(&d, &before_open, after_open, 2, 42, 1, 42, 1);
        let listed = parse_list(&out, 1_000).unwrap();
        assert!(!listed.iter().any(|f| f["name"] == "report.txt"), "listing must reject a cross-device identity collision: {listed:?}");
        std::fs::remove_dir_all(&shim).unwrap();
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn macos_local_both_gnu_h_and_bsd_l_link_count_probes_reject_hard_links() {
        for (gnu, expected_probe) in [(true, "%h"), (false, "%l")] {
            let (out, temp) = run_link_count_probe(gnu, 2);
            assert_eq!(out.trim(), "linked", "GNU stat={gnu}: {out}");
            assert_eq!(std::fs::read_to_string(temp.join("stat.log")).unwrap().trim(), expected_probe);
            std::fs::remove_dir_all(&temp).unwrap();
        }
    }

    /// BSD 腳本的 `%l` 必須真的接在列檔與下載上：nlink 2 跟 device 相同也不能放行。
    #[test]
    fn macos_local_bsd_stat_listing_and_download_reject_extra_hard_links() {
        let base = sandbox("bsd-nlink");
        let d = base.join("outbox");
        std::fs::write(d.join("report.txt"), b"hello").unwrap();
        let (out, shim) = run_download_with_bsd_stat_devices(&d, "report.txt", "", 1, 42, 1, 42, 2);
        assert_eq!(out.trim(), "AM_OUTBOX_MISSING", "download accepted nlink 2: {out}");
        std::fs::remove_dir_all(&shim).unwrap();
        let (listed_out, shim_list) = run_list_with_bsd_stat_devices(&d, "", "", 1, 42, 1, 42, 2);
        let listed = parse_list(&listed_out, 1_000).unwrap();
        assert!(!listed.iter().any(|f| f["name"] == "report.txt"), "listing accepted nlink 2: {listed:?}");
        std::fs::remove_dir_all(&shim_list).unwrap();
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// 不完整／失敗的 lsof 即使先吐出看似相同的 fd identity，也不能因 awk 的成功狀態而放行。
    #[test]
    fn macos_local_bsd_stat_rejects_an_open_fd_named_outside_the_outbox() {
        let base = sandbox("bsd-fd-name");
        let d = base.join("outbox");
        std::fs::write(d.join("report.txt"), b"hello").unwrap();
        let (bin, path) = bsd_stat_tools(1, 42, 1, 42, 1);
        let lsof_path = bin.join("lsof");
        let physical = std::fs::canonicalize(&d).unwrap();
        let script = file_script_gap_with_lsof(&physical.to_string_lossy(), "report.txt", "", &lsof_path.to_string_lossy());
        let out = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(script)
            .env("PATH", path)
            .env("AM_TEST_STAT_LOG", bin.join("stat.log"))
            .env("AM_TEST_FD3_NAME", "/outside/private-key")
            .env("AM_TEST_FD4_NAME", "/outside/private-key")
            .output()
            .unwrap();
        assert_eq!(String::from_utf8_lossy(&out.stdout).trim(), "AM_OUTBOX_MISSING", "fd path outside the outbox was accepted");
        std::fs::remove_dir_all(&bin).unwrap();
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn macos_local_lsof_partial_output_then_slow_failure_is_rejected_by_listing_and_download() {
        let base = sandbox("lsof-partial-failure");
        let d = base.join("outbox");
        std::fs::write(d.join("report.txt"), b"hello").unwrap();
        let lsof = "#!/bin/sh\nprintf 'f3r\\nD0x1\\ni42\\nn%s\\nf4r\\nD0x1\\ni42\\nn%s\\n' \"$AM_TEST_FD3_NAME\" \"$AM_TEST_FD4_NAME\"\nsleep 0.05\nexit 7\n";

        let (download_bin, path) = bsd_stat_tools(1, 42, 1, 42, 1);
        install_lsof(&download_bin, lsof);
        let physical = std::fs::canonicalize(&d).unwrap();
        let expected_name = format!("{}/report.txt", physical.display());
        let download_script = file_script_gap_with_lsof(&physical.to_string_lossy(), "report.txt", "", &download_bin.join("lsof").to_string_lossy());
        let download = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(download_script)
            .env("PATH", &path)
            .env("AM_TEST_STAT_LOG", download_bin.join("stat.log"))
            .env("AM_TEST_FD3_NAME", &expected_name)
            .env("AM_TEST_FD4_NAME", &expected_name)
            .output()
            .unwrap();
        assert_eq!(String::from_utf8_lossy(&download.stdout).trim(), "AM_OUTBOX_MISSING", "failed lsof output must not authorize download");

        let (list_bin, path) = bsd_stat_tools(1, 42, 1, 42, 1);
        install_lsof(&list_bin, lsof);
        let list_script = list_script_race_with_lsof(&physical.to_string_lossy(), "", "", &list_bin.join("lsof").to_string_lossy());
        let listed = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(list_script)
            .env("PATH", path)
            .env("AM_TEST_STAT_LOG", list_bin.join("stat.log"))
            .env("AM_TEST_FD3_NAME", &expected_name)
            .env("AM_TEST_FD4_NAME", &expected_name)
            .output()
            .unwrap();
        let files = parse_list(&String::from_utf8_lossy(&listed.stdout), 1_000).unwrap();
        assert!(!files.iter().any(|f| f["name"] == "report.txt"), "failed lsof output must not authorize listing: {files:?}");

        std::fs::remove_dir_all(&download_bin).unwrap();
        std::fs::remove_dir_all(&list_bin).unwrap();
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn macos_local_lsof_unknown_device_format_is_rejected_by_listing_and_download() {
        let base = sandbox("lsof-unknown-device");
        let d = base.join("outbox");
        std::fs::write(d.join("report.txt"), b"hello").unwrap();
        let lsof = "#!/bin/sh\nprintf 'f3r\\nD?\\ni42\\nn%s\\nf4r\\nD?\\ni42\\nn%s\\n' \"$AM_TEST_FD3_NAME\" \"$AM_TEST_FD4_NAME\"\n";

        let (download_bin, path) = bsd_stat_tools(1, 42, 1, 42, 1);
        install_lsof(&download_bin, lsof);
        let physical = std::fs::canonicalize(&d).unwrap();
        let expected_name = format!("{}/report.txt", physical.display());
        let download_script = file_script_gap_with_lsof(&physical.to_string_lossy(), "report.txt", "", &download_bin.join("lsof").to_string_lossy());
        let download = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(download_script)
            .env("PATH", &path)
            .env("AM_TEST_STAT_LOG", download_bin.join("stat.log"))
            .env("AM_TEST_FD3_NAME", &expected_name)
            .env("AM_TEST_FD4_NAME", &expected_name)
            .output()
            .unwrap();
        assert_eq!(String::from_utf8_lossy(&download.stdout).trim(), "AM_OUTBOX_MISSING", "unknown device IDs cannot prove identity");

        let (list_bin, path) = bsd_stat_tools(1, 42, 1, 42, 1);
        install_lsof(&list_bin, lsof);
        let list_script = list_script_race_with_lsof(&physical.to_string_lossy(), "", "", &list_bin.join("lsof").to_string_lossy());
        let listed = std::process::Command::new("/bin/sh")
            .arg("-c")
            .arg(list_script)
            .env("PATH", path)
            .env("AM_TEST_STAT_LOG", list_bin.join("stat.log"))
            .env("AM_TEST_FD3_NAME", &expected_name)
            .env("AM_TEST_FD4_NAME", &expected_name)
            .output()
            .unwrap();
        let files = parse_list(&String::from_utf8_lossy(&listed.stdout), 1_000).unwrap();
        assert!(!files.iter().any(|f| f["name"] == "report.txt"), "unknown device IDs cannot prove identity: {files:?}");

        std::fs::remove_dir_all(&download_bin).unwrap();
        std::fs::remove_dir_all(&list_bin).unwrap();
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn macos_local_missing_lsof_fails_closed() {
        let base = sandbox("lsof-missing");
        let d = base.join("outbox");
        std::fs::write(d.join("report.txt"), b"hello").unwrap();
        let physical = std::fs::canonicalize(&d).unwrap();
        let helpers = file_identity_helpers_with_paths("/missing/primary-lsof", "/missing/fallback-lsof");
        let script = format!(
            "D={};\n{}\nam_enter_dir || exit 1\nF=./report.txt; G=;\n{}\nexec 3< \"$F\"\nif am_same; then echo same; else echo unverified; fi\n",
            sh_quote(&physical.to_string_lossy()),
            directory_identity_helpers(),
            helpers,
        );
        let out = std::process::Command::new("/bin/sh").arg("-c").arg(script).output().unwrap();
        assert_eq!(String::from_utf8_lossy(&out.stdout).trim(), "unverified");
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// macOS 的 lsof 在 LC_ALL=C 下把中文檔名印成 `\xNN`（2026-11-04 mac_builder 分享頁看不到 `欣亞_….xlsx`）：照樣認得是同一個檔。
    #[test]
    fn macos_lsof_escaped_non_ascii_names_still_match() {
        use std::os::unix::fs::MetadataExt;
        let base = sandbox("lsof-escaped");
        let d = base.join("outbox");
        let name = "欣亞_T.xlsx";
        std::fs::write(d.join(name), b"PK").unwrap();
        let physical = std::fs::canonicalize(&d).unwrap();
        let meta = std::fs::metadata(d.join(name)).unwrap();
        let escaped: String = format!("{}/{name}", physical.to_string_lossy())
            .bytes()
            .map(|b| if b >= 0x80 { format!("\\x{b:02x}") } else { (b as char).to_string() })
            .collect();
        let bin = base.join("bin");
        std::fs::create_dir_all(&bin).unwrap();
        let fake = bin.join("lsof");
        let rec = format!("D0x{dev:x}\ni{ino}\nn{escaped}", dev = meta.dev(), ino = meta.ino());
        crate::test_dirs::write_exec(&fake, format!("#!/bin/sh\nprintf '%s\\n' p1 f3 '{rec}' f4 '{rec}'\n", rec = rec.replace('\n', "' '")));
        let helpers = file_identity_helpers_with_paths(&fake.to_string_lossy(), "/missing/fallback-lsof");
        let script = format!(
            "LC_ALL=C; export LC_ALL\nD={};\n{}\nam_enter_dir || exit 1\nF=./{name}; G=;\n{}\nexec 3< \"$F\"\nif am_same; then echo same; else echo unverified; fi\n",
            sh_quote(&physical.to_string_lossy()),
            directory_identity_helpers(),
            helpers,
        );
        let out = std::process::Command::new("/bin/sh").arg("-c").arg(script).output().unwrap();
        assert_eq!(String::from_utf8_lossy(&out.stdout).trim(), "same", "stderr: {}", String::from_utf8_lossy(&out.stderr));
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// 分享用 bot（#955、#850）的遠端 outbox 走保留政策：列表腳本**不刪任何檔**，其餘的列舉與擋法跟一般的一模一樣。
    #[test]
    fn the_share_bots_listing_script_never_deletes_while_the_normal_one_still_does() {
        let normal = list_script("/U/m/outbox/01A");
        let keep = list_script_keep("/U/m/outbox/01A");
        assert!(normal.contains("-exec rm -f") && normal.contains("-mmin +60"), "一般遠端 bot 照舊刪：{normal}");
        assert!(!keep.contains("rm -f") && !keep.contains("-mmin") && !keep.contains("-cmin"), "分享 bot 的列表不刪檔：{keep}");
        for must in ["am_enter_dir", "am_singlelink", "am_same", "head -c 64", "[[:cntrl:]]", "AM_OUTBOX_DONE"] {
            assert!(keep.contains(must), "{must} 兩條路徑共用：{keep}");
        }
    }

    #[test]
    fn a_kept_listing_has_no_expiry_but_otherwise_the_same_entries() {
        let out = "AM_OUTBOX_OK\n10 1000 1500\t68656c6c6f\treport.md\n20 2000 2000\t00\tshot.png\nAM_OUTBOX_DONE\n";
        let normal = parse_list(out, 2500).unwrap();
        let kept = parse_list_keep(out, 2500).unwrap();
        assert_eq!(normal.len(), kept.len());
        for (n, k) in normal.iter().zip(&kept) {
            assert_eq!((&n["name"], &n["size"], &n["modified"]), (&k["name"], &k["size"], &k["modified"]));
            assert!(n["expires_at"].is_u64() && n["remaining_secs"].is_u64());
            assert!(k["expires_at"].is_null() && k["remaining_secs"].is_null(), "沒有 1 小時倒數：{k}");
        }
        assert!(parse_list_keep("AM_OUTBOX_UNTRUSTED\n", 0).is_none(), "不可信照樣作廢");
    }

    /// 從 HTTP handler 一路走到 ssh：遠端分享 bot 的列表不跑清理、回 `kept:true`；讀不到是不是分享 bot 也不刪；一般 bot 照舊。
    #[tokio::test]
    async fn a_remote_share_bots_outbox_listing_is_kept_and_never_garbage_collected() {
        use axum::extract::{Path as UrlPath, State};
        let host = "outbox-share-keep";
        let env = crate::testing::env().await;
        let cfg = crate::config::HostCfg { name: host.into(), ssh: host.into(), herdr_session: "agents-manager".into(), ..Default::default() };
        let conn = env.app.hosts.insert_remote_for_test(cfg).await;
        *conn.remote_home.lock().await = Some("/Users/x".into());
        conn.connected.store(true, std::sync::atomic::Ordering::SeqCst);
        sqlx::query("UPDATE projects SET host = ? WHERE id = ?").bind(host).bind(&env.project_id).execute(&env.app.db).await.unwrap();
        let shared = crate::testing::claude_bot(&env.app, &env.project_id, "shared").await;
        let plain = crate::testing::claude_bot(&env.app, &env.project_id, "plain").await;
        crate::share::store::insert_share_bot(&env.app.db, &shared.id, "restricted", "/Users/x/shared-bots/shared").await.unwrap();
        let scripts = Arc::new(std::sync::Mutex::new(Vec::<String>::new()));
        let seen = scripts.clone();
        crate::hosts::set_ssh_fake(host, move |script| {
            seen.lock().unwrap().push(script.to_string());
            Ok("AM_OUTBOX_OK\n7 2000 2100\t00\tshot.png\nAM_OUTBOX_DONE\n".into())
        });
        let listed = |id: String| {
            let app = env.app.clone();
            async move {
                let resp = crate::app_ports_p10::list(State(app), UrlPath(id)).await.unwrap();
                let bytes = axum::body::to_bytes(resp.into_body(), usize::MAX).await.unwrap();
                serde_json::from_slice::<serde_json::Value>(&bytes).unwrap()
            }
        };

        let v = listed(shared.id.clone()).await;
        assert_eq!((&v["kept"], &v["keep_days"], &v["ttl_secs"]), (&json!(true), &json!(crate::outbox::SHARE_KEEP_DAYS), &json!(null)), "{v}");
        assert!(v["files"][0]["expires_at"].is_null() && v["files"][0]["remaining_secs"].is_null(), "{v}");
        assert_eq!(v["files"][0]["name"], json!("shot.png"));
        assert!(!scripts.lock().unwrap().last().unwrap().contains("rm -f"), "分享 bot 的列表腳本不刪檔");

        let v = listed(plain.id.clone()).await;
        assert_eq!(v["ttl_secs"], json!(TTL_SECS), "{v}");
        assert!(v.get("kept").is_none() && v["files"][0]["expires_at"].is_u64(), "一般遠端 bot 照舊：{v}");
        assert!(scripts.lock().unwrap().last().unwrap().contains("-exec rm -f"), "一般遠端 bot 照舊刪超過 1 小時的");

        sqlx::query("ALTER TABLE shared_bots RENAME TO shared_bots_unreadable").execute(&env.app.db).await.unwrap();
        let v = listed(plain.id.clone()).await;
        assert_eq!(v["kept"], json!(true), "{v}");
        assert!(!scripts.lock().unwrap().last().unwrap().contains("rm -f"), "is_share_bot 讀不到：不刪");
    }

    #[test]
    fn remote_outbox_nested_subdirectories_list_and_download() {
        let base = sandbox("nested-remote");
        let d = base.join("outbox");
        let outside = base.join("outside");
        std::fs::create_dir_all(&outside).unwrap();
        std::fs::write(outside.join("secret.txt"), b"secret").unwrap();

        std::fs::create_dir_all(d.join("sub/nested")).unwrap();
        std::fs::write(d.join("top.txt"), b"top").unwrap();
        std::fs::write(d.join("sub/report.pdf"), b"%PDF-1.4").unwrap();
        std::fs::write(d.join("sub/nested/data.csv"), b"1,2,3").unwrap();
        std::os::unix::fs::symlink(&outside, d.join("sym_dir")).unwrap();
        std::fs::write(d.join("sub/id_rsa"), b"key").unwrap();

        let raw_list = run_list(&d);
        let listed = parse_list(&raw_list, 1_000).unwrap();
        let names: Vec<String> = listed.iter().map(|f| f["name"].as_str().unwrap().to_string()).collect();

        assert!(names.contains(&"top.txt".to_string()), "top.txt listed: {names:?}");
        assert!(names.contains(&"sub/report.pdf".to_string()), "sub/report.pdf listed: {names:?}");
        assert!(names.contains(&"sub/nested/data.csv".to_string()), "sub/nested/data.csv listed: {names:?}");
        assert!(!names.iter().any(|n| n.starts_with("sym_dir")), "symlink dir not listed: {names:?}");
        assert!(names.contains(&"sub/id_rsa".to_string()), "sub/id_rsa listed: {names:?}");

        let out = run_download(&d, "sub/report.pdf", "");
        assert_eq!(served(&out), Some(b"%PDF-1.4".to_vec()));
        let out_csv = run_download(&d, "sub/nested/data.csv", "");
        assert_eq!(served(&out_csv), Some(b"1,2,3".to_vec()));

        let out_sym = run_download(&d, "sym_dir/secret.txt", "");
        assert_eq!(out_sym.trim(), "AM_OUTBOX_MISSING");

        std::fs::remove_dir_all(&base).unwrap();
    }

    #[tokio::test]
    async fn the_opening_line_is_read_strictly_and_the_head_is_sized_by_the_announced_length() {
        async fn opening(bytes: &[u8]) -> Option<Opening> {
            read_opening(&mut crate::hosts::SshStream::from_reader(std::io::Cursor::new(bytes.to_vec()))).await
        }
        assert!(matches!(opening(b"AM_OUTBOX_MISSING\n").await, Some(Opening::Missing)));
        assert!(matches!(opening(b"AM_OUTBOX_TOO_LARGE 99\n").await, Some(Opening::TooLarge(99))));
        for bad in [
            &b"AM_OUTBOX_TOO_LARGE x\n"[..],
            b"AM_OUTBOX_FILE -1\n",
            b"AM_OUTBOX_FILE +5\n",
            b"AM_OUTBOX_FILE 1e3\n",
            b"AM_OUTBOX_FILE 99999999999999999999\n",
            b"garbage\n",
            b"AM_OUTBOX_FILE 5\nhel",
            b"AM_OUTBOX_FILE 5\n",
        ] {
            assert!(opening(bad).await.is_none(), "{:?}", String::from_utf8_lossy(bad));
        }
        assert!(opening(format!("AM_OUTBOX_FILE {}\n", MAX_BYTES + 1).as_bytes()).await.is_none(), "over the cap");
        assert!(opening(&[b'x'; 80]).await.is_none(), "a header line that never ends is refused");
        for n in [0usize, 1, 63, 64, 65] {
            let bytes: Vec<u8> = (0..n).map(|i| (i % 251) as u8).collect();
            let mut out = format!("AM_OUTBOX_FILE {n}\n").into_bytes();
            out.extend_from_slice(&bytes);
            match opening(&out).await {
                Some(Opening::File { len, head }) => {
                    assert_eq!(len, n as u64);
                    assert_eq!(head, bytes[..n.min(64)], "{n}");
                }
                _ => panic!("{n} did not open"),
            }
        }
    }

    async fn host_with_reply(tag: &str, reply: Vec<u8>) -> (crate::testing::Env, Target) {
        let env = crate::testing::env().await;
        let host = format!("stream-{tag}");
        let cfg = crate::config::HostCfg { name: host.clone(), ssh: host.clone(), ..Default::default() };
        let conn = env.app.hosts.insert_remote_for_test(cfg).await;
        conn.connected.store(true, std::sync::atomic::Ordering::SeqCst);
        crate::hosts::set_ssh_fake_io(&host, move |_, _| Ok(reply.clone()));
        (env, target_for_test(conn, "/U/o"))
    }

    fn reply_for(len: usize, body: &[u8]) -> Vec<u8> {
        let mut out = format!("AM_OUTBOX_FILE {len}\n").into_bytes();
        out.extend_from_slice(body);
        out
    }

    fn binary(n: usize) -> Vec<u8> {
        (0..n).map(|i| (i.wrapping_mul(2_654_435_761) >> 11) as u8).collect()
    }

    fn is_unreachable(e: &LcError) -> bool {
        matches!(e, LcError::Conflict(v) if v["reason"] == "outbox_remote_unreachable")
    }

    /// 遠端下載：二進位（含 NUL、0xff、換行）逐字相同，Content-Length 就是宣告的長度。
    #[tokio::test]
    async fn a_remote_download_streams_binary_content_byte_for_byte() {
        let data = binary(300_000);
        let (_env, t) = host_with_reply("binary", reply_for(data.len(), &data)).await;
        let resp = file(t, "f.bin", false).await.unwrap();
        assert_eq!(resp.status(), StatusCode::OK);
        assert_eq!(resp.headers()[header::CONTENT_LENGTH], data.len().to_string());
        let got = axum::body::to_bytes(resp.into_body(), usize::MAX).await.unwrap();
        assert!(got.as_ref() == data.as_slice(), "remote body differs from the file");
    }

    #[tokio::test]
    async fn remote_sizes_at_the_head_boundary_are_exact_including_empty() {
        for n in [0usize, 1, 63, 64, 65] {
            let data = binary(n);
            let (_env, t) = host_with_reply(&format!("edge{n}"), reply_for(n, &data)).await;
            let resp = file(t, "f.bin", false).await.unwrap();
            let got = axum::body::to_bytes(resp.into_body(), usize::MAX).await.unwrap();
            assert_eq!(got.as_ref(), data.as_slice(), "{n} bytes");
        }
    }

    #[tokio::test]
    async fn a_remote_that_sends_fewer_bytes_than_announced_fails_the_body() {
        let (_env, t) = host_with_reply("short", reply_for(100, &binary(80))).await;
        let resp = file(t, "f.bin", false).await.unwrap();
        assert_eq!(resp.headers()[header::CONTENT_LENGTH], "100");
        assert!(axum::body::to_bytes(resp.into_body(), usize::MAX).await.is_err(), "a short file must not look complete");
    }

    #[tokio::test]
    async fn bad_remote_openings_are_refused_before_any_200() {
        let (_e, t) = host_with_reply("too-large", b"AM_OUTBOX_TOO_LARGE 70000000\n".to_vec()).await;
        assert!(matches!(file(t, "f.bin", false).await, Err(LcError::Conflict(v)) if v["reason"] == "file_too_large"));
        for (tag, reply) in [
            ("over", format!("AM_OUTBOX_FILE {}\n", MAX_BYTES + 1).into_bytes()),
            ("nondigit", b"AM_OUTBOX_FILE 1e3\n".to_vec()),
            ("extra", b"AM_OUTBOX_FILE 5 extra\nhello".to_vec()),
            ("endless", vec![b'A'; 200]),
            ("empty", Vec::new()),
        ] {
            let (_e, t) = host_with_reply(tag, reply).await;
            let err = file(t, "f.bin", false).await.unwrap_err();
            assert!(is_unreachable(&err), "{tag}: {err:?}");
        }
    }

    #[tokio::test]
    async fn a_remote_missing_file_is_not_found_and_sqlite_head_is_served() {
        let (_e, t) = host_with_reply("missing", b"AM_OUTBOX_MISSING\n".to_vec()).await;
        assert!(matches!(file(t, "f.bin", false).await, Err(LcError::NotFound(_))));
        let mut secret = b"SQLite format 3\0".to_vec();
        secret.extend_from_slice(&[0u8; 48]);
        let (_e, t) = host_with_reply("withheld", reply_for(secret.len(), &secret)).await;
        assert_eq!(file(t, "f.bin", false).await.unwrap().status(), StatusCode::OK);
    }

    /// 回應拿著的時候名額一直被佔住；client 不要了（drop body）名額就還回去。
    #[tokio::test]
    async fn the_download_slot_is_held_while_streaming_and_released_when_the_client_goes() {
        let (_e, t) = host_with_reply("slot", reply_for(10, &binary(10))).await;
        let host = "stream-slot";
        let before = file_slot(host).available_permits();
        let resp = file(t, "f.bin", false).await.unwrap();
        assert_eq!(file_slot(host).available_permits(), before - 1, "streaming must hold one slot");
        drop(resp);
        assert_eq!(file_slot(host).available_permits(), before, "dropping the client must release it");
    }

    /// 首行與檔頭 30 秒內到不了：回 200 之前就失敗，不會讓 client 一直等。
    #[tokio::test]
    async fn a_remote_that_never_opens_is_cut_off_before_any_200() {
        let (_e, t) = host_with_reply("stalled-head", reply_for(10, &binary(10))).await;
        crate::hosts::set_ssh_stream_chunk_delay("stream-stalled-head", 1, Duration::from_secs(31));
        tokio::time::pause();
        let err = file(t, "f.bin", false).await.unwrap_err();
        assert!(is_unreachable(&err), "{err:?}");
    }
