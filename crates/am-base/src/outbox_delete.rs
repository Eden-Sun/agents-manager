use axum::{
    http::StatusCode,
    response::{IntoResponse, Response},
};
use serde_json::json;

use crate::lc_error::LcError;
use crate::outbox_remote::OutboxRemoteEnv;

pub async fn delete_for(
    app: &impl OutboxRemoteEnv,
    id: &str,
    requested: &str,
) -> Result<Response, LcError> {
    #[cfg(windows)]
    {
        let _ = (app, id, requested);
        Err(LcError::Unprocessable(
            json!({"reason":"unsupported_on_windows"}),
        ))
    }
    #[cfg(unix)]
    {
        use std::ffi::OsStr;
        use std::path::Path;

        let data_dir = app.data_dir();
        let root =
            crate::outbox::dir_for(data_dir, id).ok_or_else(|| LcError::NotFound("bot".into()))?;
        let (_, relative) = crate::outbox::safe_outbox_path(&root, requested)
            .filter(|_| {
                !Path::new(requested).is_absolute()
                    && !requested
                        .split('/')
                        .any(|part| matches!(part, "" | "." | ".."))
            })
            .ok_or_else(invalid)?;
        if let Some((sha, ext)) = crate::agy_images::outbox_name(requested) {
            let pool = app.db_pool().clone();
            let base = data_dir.to_path_buf();
            let (id, sha, ext) = (id.to_owned(), sha.to_owned(), ext.to_owned());
            let attachment_id = tokio::spawn(async move {
                crate::agy_images::delete_outbox_file(&pool, base, &id, &sha, &ext).await
            })
            .await
            .map_err(|e| LcError::Upstream(e.to_string()))??;
            return Ok(axum::Json(json!({"attachment_id": attachment_id})).into_response());
        } else if let Some(remote) = crate::outbox_remote::target(app, id).await? {
            crate::outbox_remote::delete(remote, requested).await?;
        } else {
            let data_dir = data_dir.to_path_buf();
            let relative: Vec<_> = relative.into_iter().map(OsStr::to_os_string).collect();
            let id = id.to_owned();
            tokio::task::spawn_blocking(move || {
                let relative: Vec<_> = relative.iter().map(|part| part.as_os_str()).collect();
                delete_local(
                    &data_dir,
                    &[OsStr::new("outbox"), OsStr::new(&id)],
                    &relative,
                    true,
                )
            })
            .await
            .map_err(|e| LcError::Upstream(e.to_string()))?
            .map_err(delete_error)?;
        }
        Ok(StatusCode::NO_CONTENT.into_response())
    }
}

#[cfg(unix)]
pub(crate) fn gone() -> LcError {
    LcError::NotFoundValue(json!({"error":"not_found","reason":"outbox_file_gone"}))
}

#[cfg(unix)]
pub(crate) fn invalid() -> LcError {
    LcError::BadValue(json!({"error":"bad_request","reason":"outbox_untrusted"}))
}

#[cfg(unix)]
pub(crate) fn changed() -> LcError {
    LcError::conflict("outbox_file_changed", json!({}))
}

#[cfg(unix)]
mod local {
    use std::ffi::OsStr;
    use std::fs::File;
    use std::io::{self, Read};
    use std::os::unix::fs::MetadataExt as _;
    use std::path::Path;

    use crate::lc_error::LcError;
    use crate::trusted_open as fs;

    pub(crate) enum DeleteError {
        Gone,
        Invalid,
        Changed,
        Io(io::Error),
    }

    pub(crate) fn delete_error(error: DeleteError) -> LcError {
        match error {
            DeleteError::Gone => super::gone(),
            DeleteError::Invalid => super::invalid(),
            DeleteError::Changed => super::changed(),
            DeleteError::Io(e) => LcError::Upstream(e.to_string()),
        }
    }

    impl From<io::Error> for DeleteError {
        fn from(e: io::Error) -> Self {
            match e.kind() {
                io::ErrorKind::NotFound => Self::Gone,
                io::ErrorKind::InvalidInput | io::ErrorKind::NotADirectory => Self::Invalid,
                _ if e.raw_os_error() == Some(libc::ELOOP) => Self::Invalid,
                _ => Self::Io(e),
            }
        }
    }

    pub(crate) fn delete_local(
        base: &Path,
        prefix: &[&OsStr],
        relative: &[&OsStr],
        outbox: bool,
    ) -> Result<(), DeleteError> {
        delete_with(base, prefix, relative, outbox, || {})
    }

    fn delete_with(
        base: &Path,
        prefix: &[&OsStr],
        relative: &[&OsStr],
        outbox: bool,
        before_capture: impl FnOnce(),
    ) -> Result<(), DeleteError> {
        let (name, parents) = relative.split_last().ok_or(DeleteError::Invalid)?;
        let owner = std::fs::metadata(base)?.uid();
        let root = fs::open_bound_dir(base, prefix, Some(owner))?;
        let mut chain = vec![root];
        for part in parents {
            let dir = fs::open_dir_entry_in(chain.last().unwrap(), part)?;
            if dir.metadata()?.uid() != owner {
                return Err(DeleteError::Invalid);
            }
            chain.push(dir);
        }
        let parent = chain.last().unwrap();
        let mut file = fs::open_entry_in(parent, name).map_err(|e| {
            if e.kind() == io::ErrorKind::PermissionDenied {
                DeleteError::Invalid
            } else {
                e.into()
            }
        })?;
        if outbox {
            let mut head = [0; 64];
            let count = file.read(&mut head)?;
            if crate::outbox::content_is_withheld(&head[..count]) {
                return Err(DeleteError::Invalid);
            }
        }
        capture(parent, name, &file, before_capture)?;
        for (index, part) in parents.iter().enumerate().rev() {
            if fs::remove_empty_dir_in(&chain[index], part, &chain[index + 1]).is_err() {
                break;
            }
        }
        Ok(())
    }

    fn capture(
        parent: &File,
        name: &OsStr,
        file: &File,
        before_capture: impl FnOnce(),
    ) -> Result<(), DeleteError> {
        let expected = file.metadata()?;
        let tmp = format!(".am-outbox-delete-{}", crate::db::ulid());
        let tmp = OsStr::new(&tmp);
        let quarantine = fs::make_new_dir_in(parent, tmp, 0o700)?;
        let captured = OsStr::new("file");

        before_capture();
        let result = (|| {
            fs::rename_noreplace_between(parent, name, &quarantine, captured)?;
            let matches = fs::open_entry_in(&quarantine, captured)
                .and_then(|file| file.metadata())
                .is_ok_and(|m| (m.dev(), m.ino()) == (expected.dev(), expected.ino()));
            let result = if matches {
                fs::unlink_in(&quarantine, captured).map_err(Into::into)
            } else {
                Err(DeleteError::Changed)
            };
            if result.is_err() {
                fs::rename_noreplace_between(&quarantine, captured, parent, name)?;
            }
            result
        })();
        let _ = fs::remove_empty_dir_in(parent, tmp, &quarantine);
        result
    }

    #[cfg(test)]
    mod tests {
        use super::*;
        use std::os::unix::fs::symlink;

        #[test]
        fn macos_local_outbox_delete_rejects_links_and_never_unlinks_a_replacement() {
            let root = crate::test_dirs::scratch_dir("outbox-delete");
            let dir = root.join("outbox");
            std::fs::create_dir(&dir).unwrap();
            let name = &[OsStr::new("note.txt")];
            let prefix = &[OsStr::new("outbox")];
            let outside = root.join("outside");
            let file = dir.join("note.txt");
            std::fs::write(&outside, "keep").unwrap();
            symlink(&outside, &file).unwrap();
            assert!(matches!(
                delete_local(&root, prefix, name, true),
                Err(DeleteError::Invalid)
            ));
            std::fs::remove_file(&file).unwrap();
            std::fs::write(&file, "original").unwrap();
            assert!(matches!(
                delete_with(&root, prefix, name, true, || {
                    std::fs::rename(&file, dir.join("original")).unwrap();
                    std::fs::write(&file, "replacement").unwrap();
                }),
                Err(DeleteError::Changed)
            ));
            assert_eq!(std::fs::read_to_string(&file).unwrap(), "replacement");
            assert!(matches!(
                delete_with(&root, prefix, name, true, || {
                    std::fs::remove_file(&file).unwrap();
                    symlink(&outside, &file).unwrap();
                }),
                Err(DeleteError::Changed)
            ));
            assert!(file.is_symlink());
            assert_eq!(std::fs::read_to_string(&outside).unwrap(), "keep");
        }
    }
}

#[cfg(unix)]
pub(crate) use local::{DeleteError, delete_error, delete_local};
