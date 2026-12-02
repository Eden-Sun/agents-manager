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


pub(crate) fn create_private_dir(dir: &Path) -> std::io::Result<()> {
    use std::os::unix::fs::{DirBuilderExt as _, PermissionsExt as _};

    std::fs::DirBuilder::new().recursive(true).mode(0o700).create(dir)?;
    let loose = std::fs::metadata(dir).map(|m| m.permissions().mode() & 0o077 != 0).unwrap_or(false);
    if loose {
        std::fs::set_permissions(dir, std::fs::Permissions::from_mode(0o700))?;
    }
    Ok(())
}

pub(crate) fn create_private_truncate(path: &Path) -> std::io::Result<std::fs::File> {
    use std::os::unix::fs::OpenOptionsExt as _;

    std::fs::OpenOptions::new().write(true).create(true).truncate(true)
        .mode(0o600).custom_flags(libc::O_NOFOLLOW).open(path)
}

pub(crate) fn append_private(path: &Path) -> std::io::Result<std::fs::File> {
    use std::os::unix::fs::OpenOptionsExt as _;

    std::fs::OpenOptions::new().create(true).append(true)
        .mode(0o600).custom_flags(libc::O_NOFOLLOW).open(path)
}

pub(crate) fn write_atomic(path: &Path, data: &[u8], mode: crate::atomic_file::Mode) -> std::io::Result<()> {
    use std::io::Write as _;
    use std::os::unix::fs::{OpenOptionsExt as _, PermissionsExt as _};
    use std::sync::atomic::{AtomicU64, Ordering};
    use crate::atomic_file::Mode;

    static SEQ: AtomicU64 = AtomicU64::new(0);
    let dir = path
        .parent()
        .filter(|d| !d.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    let name = path
        .file_name()
        .and_then(|s| s.to_str())
        .ok_or_else(|| std::io::Error::new(std::io::ErrorKind::InvalidInput, format!("{} 沒有檔名", path.display())))?;
    let tmp = dir.join(format!(".{name}.am-tmp.{}.{}", std::process::id(), SEQ.fetch_add(1, Ordering::Relaxed)));
    let written = (|| {
        let mut f = std::fs::OpenOptions::new().write(true).create_new(true).mode(0o600).open(&tmp)?;
        f.write_all(data)?;
        match mode {
            Mode::Exact(m) => f.set_permissions(std::fs::Permissions::from_mode(m))?,
            Mode::Preserve => {
                if let Ok(md) = std::fs::metadata(path) {
                    f.set_permissions(md.permissions())?;
                }
            }
        }
        f.sync_all()?;
        drop(f);
        std::fs::rename(&tmp, path)
    })();
    if let Err(e) = written {
        let _ = std::fs::remove_file(&tmp);
        return Err(e);
    }
    if let Ok(d) = std::fs::File::open(dir) {
        let _ = d.sync_all();
    }
    Ok(())
}

pub(crate) fn default_data_dir() -> PathBuf {
    crate::home::dir().unwrap_or_else(|| PathBuf::from(".")).join(".config/agents-manager")
}
