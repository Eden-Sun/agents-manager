use std::path::{Path, PathBuf};
use tokio::net::UnixStream;

pub(crate) async fn connect_herdr(path: &Path) -> std::io::Result<UnixStream> {
    UnixStream::connect(path).await
}

pub(crate) fn herdr_session_socket(session: &str) -> PathBuf {
    let base = dirs::home_dir().unwrap_or_else(|| PathBuf::from("."));
    if session == "default" {
        base.join(".config/herdr/herdr.sock")
    } else {
        base.join(".config/herdr/sessions").join(session).join("herdr.sock")
    }
}
