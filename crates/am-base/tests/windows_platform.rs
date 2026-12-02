#![cfg(windows)]

use am_base::{atomic_file, db, herdr::HerdrClient, local_sh, private_files, test_dirs, windows_proc};
use am_config::windows_fs;
use serde_json::{json, Value};
use std::io::{ErrorKind, Write};
use std::path::{Path, PathBuf};
use std::time::Duration;
use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
use tokio::net::windows::named_pipe::ServerOptions;

#[tokio::test]
async fn herdr_rpc_and_subscription_use_the_windows_pipe() {
    for method in ["ping", "events.subscribe"] {
        let path = format!(r"C:\AgentsManagerTest\{}\herdr.sock", db::ulid());
        let address = format!(r"\\.\pipe\{path}");
        let client_path = if method == "ping" { path } else { address.clone() };
        let pipe = ServerOptions::new()
            .first_pipe_instance(true)
            .create(&address)
            .unwrap_or_else(|error| panic!("{method}: failed to create fixture pipe: {error}"));
        let client = HerdrClient::new(PathBuf::from(client_path));
        let (received, keep_pipe_open) = tokio::sync::oneshot::channel();
        let serve = async {
            pipe.connect().await.unwrap();
            let mut reader = BufReader::new(pipe);
            let mut line = String::new();
            reader.read_line(&mut line).await.unwrap();
            assert!(line.ends_with('\n'));
            let request: Value = serde_json::from_str(&line).unwrap();
            assert_eq!(request["method"], method);
            let ack = json!({"id": request["id"], "result": {"type": "ok"}});
            let response = format!("{ack}\n{{\"event\":\"fixture\",\"data\":{{}}}}\n");
            reader.get_mut().write_all(response.as_bytes()).await.unwrap();
            keep_pipe_open.await.unwrap();
        };
        let call = async {
            if method == "ping" {
                assert_eq!(client.call(method, json!({})).await.unwrap()["type"], "ok");
            } else {
                let mut events = client.subscribe(Vec::new()).await.unwrap();
                assert_eq!(events.recv().await.unwrap().event, "fixture");
            }
            received.send(()).unwrap();
        };
        tokio::time::timeout(Duration::from_secs(3), async { tokio::join!(serve, call) }).await.expect("named-pipe fixture timed out");
    }
}

fn icacls(path: &Path, args: &[&str]) -> String {
    let out = std::process::Command::new("icacls").arg(path).args(args).output().unwrap();
    assert!(out.status.success(), "icacls {args:?}: {}", String::from_utf8_lossy(&out.stdout));
    String::from_utf8_lossy(&out.stdout).into_owned()
}

/// `*S-1-1-0` is Everyone, whatever the display language.
fn open_to_everyone(path: &Path) {
    icacls(path, &["/grant", "*S-1-1-0:R"]);
}

fn entries(path: &Path) -> usize {
    icacls(path, &[]).lines().filter(|line| line.contains(":(") ).count()
}

#[test]
fn private_files_are_owner_only_when_created_and_restricted_when_found_too_open() {
    let dir = test_dirs::scratch_dir("windows-private-files").join("nested").join("private");
    private_files::create_private_dir(&dir).unwrap();
    private_files::create_private_dir(&dir).unwrap();
    assert_eq!(entries(&dir), 1);

    let log = dir.join("log.txt");
    private_files::append_private(&log).unwrap().write_all(b"one").unwrap();
    open_to_everyone(&log);
    assert!(entries(&log) > 1);
    private_files::append_private(&log).unwrap().write_all(b"two").unwrap();
    assert_eq!(entries(&log), 1);
    assert_eq!(std::fs::read(&log).unwrap(), b"onetwo");
    private_files::create_private_truncate(&log).unwrap().write_all(b"3").unwrap();
    assert_eq!(std::fs::read(&log).unwrap(), b"3");

    open_to_everyone(&log);
    atomic_file::write(&log, b"replacement", atomic_file::Mode::Preserve).unwrap();
    assert_eq!(entries(&log), 1);
    assert_eq!(std::fs::read(&log).unwrap(), b"replacement");
    open_to_everyone(&log);
    assert_eq!(windows_fs::read_private(&log).unwrap(), "replacement");
    assert_eq!(entries(&log), 1);
    assert_eq!(std::fs::read_dir(&dir).unwrap().count(), 1, "no temporary file is left behind");

    std::fs::hard_link(&log, dir.join("second-name.txt")).unwrap();
    assert_eq!(windows_fs::read_private(&log).unwrap_err().kind(), ErrorKind::PermissionDenied);
}

#[test]
fn a_shared_data_directory_is_refused_without_changing_it() {
    let dir = test_dirs::scratch_dir("windows-data-dir");
    let data = dir.join("data");
    windows_fs::create_data_dir(&data).unwrap();
    windows_fs::create_data_dir(&data).unwrap();
    open_to_everyone(&data);
    let before = entries(&data);
    assert_eq!(windows_fs::create_data_dir(&data).unwrap_err().kind(), ErrorKind::PermissionDenied);
    assert_eq!(entries(&data), before);
}

/// SQLite creates its own files, so they get what the directory passes on.
#[test]
fn a_data_directory_that_passes_access_on_to_its_files_is_refused() {
    let dir = test_dirs::scratch_dir("windows-data-dir-inherit");
    for (name, grant) in [("files", "*S-1-1-0:(OI)(IO)R"), ("directories", "*S-1-1-0:(CI)(IO)R"), ("creator-group", "*S-1-3-1:(OI)(CI)(IO)R")] {
        let data = dir.join(name);
        windows_fs::create_data_dir(&data).unwrap();
        icacls(&data, &["/grant", grant]);
        let before = entries(&data);
        assert_eq!(windows_fs::create_data_dir(&data).unwrap_err().kind(), ErrorKind::PermissionDenied, "{name}");
        assert_eq!(entries(&data), before, "{name}");
        private_files::create_private_dir(&data).unwrap();
        assert_eq!(entries(&data), 1, "{name}");
        windows_fs::create_data_dir(&data).unwrap();
    }
}

/// What a directory in a user profile looks like, plus the CREATOR OWNER entry that many Windows directories have.
#[test]
fn a_data_directory_that_only_passes_access_on_to_trusted_accounts_is_accepted() {
    let data = test_dirs::scratch_dir("windows-data-dir-profile").join("data");
    windows_fs::create_data_dir(&data).unwrap();
    icacls(&data, &["/grant", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F", "*S-1-3-0:(OI)(CI)(IO)F"]);
    let before = entries(&data);
    assert!(before > 1);
    windows_fs::create_data_dir(&data).unwrap();
    assert_eq!(entries(&data), before);
}

#[test]
fn the_instance_lock_is_exclusive_until_it_is_dropped() {
    let path = test_dirs::scratch_dir("windows-lock").join("daemon.lock");
    let mut first = windows_fs::open_instance_lock(&path).unwrap();
    first.write_all(b"pid 1").unwrap();
    assert_eq!(windows_fs::open_instance_lock(&path).unwrap_err().raw_os_error(), Some(32));
    assert_eq!(std::fs::read_to_string(&path).unwrap(), "pid 1", "the holder stays readable");
    drop(first);
    windows_fs::open_instance_lock(&path).unwrap();
}

#[test]
fn canonical_paths_have_no_verbatim_prefix() {
    let dir = am_config::canonicalize(test_dirs::scratch_dir("windows-canonical")).unwrap();
    assert!(!dir.to_string_lossy().starts_with(r"\\?\"), "{}", dir.display());
    assert_eq!(windows_fs::strip_verbatim(PathBuf::from(r"\\?\UNC\server\share\x")), PathBuf::from(r"\\server\share\x"));
}

#[test]
fn the_process_table_finds_this_process_and_only_its_own_listeners() {
    let me = std::process::id() as i32;
    let dump = windows_proc::dump().unwrap();
    assert!(dump.lines().any(|line| line.starts_with(&format!("{me} "))), "{dump}");
    let v4 = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let v6 = std::net::TcpListener::bind("[::1]:0").unwrap();
    let mine = windows_proc::listen_fpn(Some(&[me])).unwrap();
    for address in [v4.local_addr().unwrap(), v6.local_addr().unwrap()] {
        assert!(mine.contains(&format!("p{me}\nn{address}\n")), "{address} in {mine}");
    }
    assert_eq!(windows_proc::listen_fpn(Some(&[])).unwrap(), "");
    assert!(windows_proc::listen_fpn(None).unwrap().len() >= mine.len());
}

/// Needs `AM_TEST_HERDR=1` and a real `herdr.exe` on the PATH (Windows Preview workflow).
#[tokio::test]
async fn a_real_herdr_lists_creates_types_and_reads() {
    if std::env::var_os("AM_TEST_HERDR").is_none() {
        return;
    }
    let dir = test_dirs::scratch_dir("windows-herdr");
    let session = format!("am-test-{}", std::process::id());
    let client = HerdrClient::new(HerdrClient::session_socket(&session));
    am_base::herdr_unit::start_server(&session, &dir, None, "herdr").unwrap();
    let mut up = false;
    for _ in 0..100 {
        up = client.ping().await.is_ok();
        if up {
            break;
        }
        tokio::time::sleep(Duration::from_millis(200)).await;
    }
    assert!(up, "{:?}\n{}", client.ping().await.err(), std::fs::read_to_string(dir.join("herdr-server.log")).unwrap_or_default());
    let (workspace, _) = client.workspace_create(&dir.to_string_lossy(), "fixture", json!({"AM_FIXTURE": "pane-env"})).await.unwrap();
    let panes = client.pane_list(Some(&workspace.workspace_id)).await.unwrap();
    let pane = &panes.first().expect("the workspace has a pane").pane_id;
    let mut screen = String::new();
    for _ in 0..40 {
        client.pane_send_text(pane, "cmd /c echo got-%AM_FIXTURE%").await.unwrap();
        client.pane_send_keys(pane, &["enter"]).await.unwrap();
        tokio::time::sleep(Duration::from_millis(500)).await;
        screen = client.pane_read(pane, "recent", 200).await.unwrap().text;
        if screen.contains("got-pane-env") {
            break;
        }
    }
    let _ = client.workspace_close(&workspace.workspace_id).await;
    let _ = std::process::Command::new("herdr").args(["session", "stop", &session]).output();
    assert!(screen.contains("got-pane-env"), "{screen}");
}

#[tokio::test]
async fn local_posix_shell_is_unsupported_on_windows() {
    let error = local_sh::output("exit 0").await.unwrap_err();
    assert_eq!(error.kind(), ErrorKind::Unsupported);
    assert!(error.to_string().starts_with("unsupported_on_windows"));
}

#[test]
fn transcript_reads_unicode_from_a_single_link_at_the_expected_drive_path() {
    let dir = am_config::canonicalize(test_dirs::scratch_dir("windows-transcript")).unwrap().join("projects");
    std::fs::create_dir(&dir).unwrap();
    let log = dir.join("中文 session.jsonl");
    std::fs::write(&log, "第一行\n第二行").unwrap();
    assert_eq!(am_base::transcript_read::read_tail(&log, 128).as_deref(), Some("第一行\n第二行"));
    std::fs::hard_link(&log, dir.join("second.jsonl")).unwrap();
    assert!(am_base::transcript_read::open_regular(&log).is_err());
}
