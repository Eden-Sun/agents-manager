#![cfg(windows)]

use am_base::{atomic_file, db, herdr::HerdrClient, local_sh, private_files, test_dirs};
use serde_json::{json, Value};
use std::io::ErrorKind;
use std::path::PathBuf;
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

#[test]
fn private_files_fail_before_creating_or_truncating_anything() {
    let dir = test_dirs::scratch_dir("windows-private-files");
    let missing_dir = dir.join("private");
    let missing_file = dir.join("new.txt");
    let existing = dir.join("existing.txt");
    std::fs::write(&existing, b"sentinel").unwrap();
    let errors = [
        private_files::create_private_dir(&missing_dir).unwrap_err(),
        private_files::create_private_truncate(&missing_file).unwrap_err(),
        private_files::append_private(&missing_file).unwrap_err(),
        private_files::create_private_truncate(&existing).unwrap_err(),
        atomic_file::write(&existing, b"replacement", atomic_file::Mode::Preserve).unwrap_err(),
    ];
    assert!(errors.iter().all(|error| error.kind() == ErrorKind::Unsupported));
    assert!(!missing_dir.exists());
    assert!(!missing_file.exists());
    assert_eq!(std::fs::read(existing).unwrap(), b"sentinel");
}

#[tokio::test]
async fn local_posix_shell_is_unsupported_on_windows() {
    let error = local_sh::output("exit 0").await.unwrap_err();
    assert_eq!(error.kind(), ErrorKind::Unsupported);
    assert!(error.to_string().starts_with("unsupported_on_windows"));
}
