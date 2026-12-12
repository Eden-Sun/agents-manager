use super::{file_identity, CopyIdentities, FileIdentity};
use std::ffi::{CString, OsStr, OsString};
use std::fs::File;
use std::io;
use std::os::fd::AsRawFd as _;
use std::os::unix::{ffi::OsStrExt as _, fs::{MetadataExt as _, PermissionsExt as _}};
use std::path::{Path, PathBuf};

fn invalid(why: &str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, why)
}

fn parent(path: &Path) -> io::Result<File> {
    let cwd = path.parent().ok_or_else(|| invalid("missing project directory"))?;
    let projects = cwd.parent().filter(|p| p.file_name() == Some(OsStr::new("projects")))
        .ok_or_else(|| invalid("invalid projects directory"))?;
    let base = projects.parent().ok_or_else(|| invalid("missing account directory"))?;
    let key = cwd.file_name().ok_or_else(|| invalid("missing project key"))?;
    crate::trusted_open::open_bound_dir(base, &[OsStr::new("projects"), key], None)
}

fn open_entry(parent: &File, name: &OsStr, directory: bool) -> io::Result<File> {
    if directory {
        crate::trusted_open::open_dir_entry_in(parent, name)
    } else {
        crate::trusted_open::open_entry_in(parent, name)
    }
}

fn entry(parent: &File, name: &OsStr, directory: bool) -> io::Result<Option<File>> {
    match open_entry(parent, name, directory) {
        Ok(file) => Ok(Some(file)),
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(e) => Err(e),
    }
}

fn rename_preserved(parent: &File, name: &OsStr, preserved: &OsStr) -> io::Result<()> {
    let from = CString::new(name.as_bytes())?;
    let to = CString::new(preserved.as_bytes())?;
    let fd = parent.as_raw_fd();
    #[cfg(target_os = "linux")]
    let result = unsafe { libc::renameat2(fd, from.as_ptr(), fd, to.as_ptr(), libc::RENAME_NOREPLACE) };
    #[cfg(target_os = "macos")]
    let result = unsafe { libc::renameatx_np(fd, from.as_ptr(), fd, to.as_ptr(), libc::RENAME_EXCL) };
    if result != 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

fn preserved_prefix(name: &OsStr) -> OsString {
    let mut prefix = name.to_os_string();
    prefix.push(".preserved-");
    prefix
}

fn preserve_entry(
    parent: &File,
    path: &Path,
    directory: bool,
    identity: FileIdentity,
    mut next: impl FnMut() -> String,
) -> io::Result<PathBuf> {
    let name = path.file_name().ok_or_else(|| invalid("missing staged name"))?;
    let prefix = preserved_prefix(name);
    for _ in 0..32 {
        if file_identity(&open_entry(parent, name, directory)?)? != identity {
            return Err(invalid("staged entry was replaced"));
        }
        let id = next();
        let mut preserved = prefix.clone();
        preserved.push(&id);
        if id.len() != 26 || !crate::transcript_read::is_preserved_name(&preserved) {
            return Err(invalid("invalid preservation name"));
        }
        match rename_preserved(parent, name, &preserved) {
            Ok(()) => {
                let path = path.with_file_name(&preserved);
                let privacy = (|| -> io::Result<()> {
                    let file = open_entry(parent, &preserved, directory)?;
                    let metadata = file.metadata()?;
                    if file_identity(&file)? != identity || (!directory && (!metadata.is_file() || metadata.nlink() != 1)) {
                        return Err(invalid("unsafe preserved entry"));
                    }
                    file.set_permissions(std::fs::Permissions::from_mode(if directory { 0o700 } else { 0o600 }))
                })();
                if let Err(e) = privacy {
                    tracing::warn!(path = %path.display(), error = %e, "preserved entry permissions were not changed");
                }
                tracing::warn!(preserved_as = %path.display(), "promote rollback preserved a staged copy");
                return Ok(path);
            }
            Err(e) if e.kind() == io::ErrorKind::AlreadyExists => continue,
            Err(e) => return Err(e),
        }
    }
    Err(io::Error::new(io::ErrorKind::AlreadyExists, "no available preservation name"))
}

fn find_preserved(
    parent: &File,
    path: &Path,
    directory: bool,
    expected: Option<FileIdentity>,
    preserved: &mut Vec<PathBuf>,
) -> io::Result<()> {
    let Some(expected) = expected else { return Ok(()) };
    let name = path.file_name().ok_or_else(|| invalid("missing staged name"))?;
    let prefix = preserved_prefix(name);
    for entry in crate::trusted_open::read_dir_bound(parent)? {
        let Some(suffix) = entry.name.as_bytes().strip_prefix(prefix.as_bytes()) else { continue };
        if suffix.len() != 26 || !crate::transcript_read::is_preserved_name(&entry.name) {
            continue;
        }
        if open_entry(parent, &entry.name, directory).and_then(|f| file_identity(&f)).ok() == Some(expected) {
            preserved.push(path.with_file_name(entry.name));
        }
    }
    Ok(())
}

pub(super) fn preserve_created(
    created: &[PathBuf],
    dest: &Path,
    source: &Path,
    expected: CopyIdentities,
    preserved: &mut Vec<PathBuf>,
) -> io::Result<()> {
    preserve_created_with(created, dest, source, expected, preserved, crate::db::ulid, |_| {}).inspect_err(|e| {
        tracing::warn!(path = %dest.display(), error = %e, "promote rollback left an unsafe or unavailable staged entry in place");
    })
}

fn preserve_created_with(
    created: &[PathBuf],
    dest: &Path,
    source: &Path,
    expected: CopyIdentities,
    preserved: &mut Vec<PathBuf>,
    mut next: impl FnMut() -> String,
    mut after_check: impl FnMut(&Path),
) -> io::Result<()> {
    let src_name = source.file_name().ok_or_else(|| invalid("missing source transcript"))?;
    if created.is_empty() {
        return Ok(());
    }
    if source == dest {
        return Err(invalid("staged transcript is the source"));
    }
    let dest_name = dest.file_name().ok_or_else(|| invalid("missing staged transcript"))?;
    let stem = dest.file_stem().ok_or_else(|| invalid("missing staged transcript stem"))?;
    let companion = dest.with_file_name(stem);
    if source.file_stem() != Some(stem) || created.iter().any(|path| path.as_path() != dest && path != &companion) {
        return Err(invalid("created path is outside the staged entries"));
    }
    let dest_parent = parent(dest)?;
    let source_parent = match parent(source) {
        Ok(dir) => Some(dir),
        Err(e) if e.kind() == io::ErrorKind::NotFound => None,
        Err(e) => return Err(e),
    };
    for path in created.iter().rev() {
        let name = path.file_name().ok_or_else(|| invalid("missing staged name"))?;
        let directory = name != dest_name;
        let expected_copy = if directory { expected.companion } else { expected.dest };
        let Some(copy) = entry(&dest_parent, name, directory)? else {
            find_preserved(&dest_parent, path, directory, expected_copy, preserved)?;
            continue;
        };
        let id = file_identity(&copy)?;
        if expected_copy.is_some_and(|expected| expected != id) {
            return Err(invalid("staged entry does not match the intent"));
        }
        let original = match &source_parent {
            Some(dir) => entry(dir, if directory { stem } else { src_name }, directory)?,
            None => None,
        };
        if let Some(original) = original {
            let original = file_identity(&original)?;
            if id == original || (!directory && expected.source.is_some_and(|e| e != original)) {
                return Err(invalid("source is the staged entry or does not match the intent"));
            }
        } else if expected_copy.is_none() || (!directory && expected.source.is_none_or(|source| source == id)) {
            return Err(invalid("cannot verify that the staged entry is separate from the source"));
        }
        after_check(path);
        if file_identity(&parent(dest)?)? != file_identity(&dest_parent)? {
            return Err(invalid("staged parent was replaced"));
        }
        preserved.push(preserve_entry(&dest_parent, path, directory, id, &mut next)?);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Write as _;

    struct Fixture { source: PathBuf, dest: PathBuf }

    impl Fixture {
        fn new() -> Self {
            let root = crate::testing::track(std::env::temp_dir().join(format!("promote-preserve-{}", crate::db::ulid())));
            let source = root.join("source/projects/child/session.jsonl");
            let dest = root.join("dest/projects/project/session.jsonl");
            std::fs::create_dir_all(source.parent().unwrap()).unwrap();
            std::fs::create_dir_all(dest.parent().unwrap()).unwrap();
            std::fs::write(&source, b"one\ntwo\n").unwrap();
            std::fs::write(&dest, b"one\ntwo\n").unwrap();
            Self { source, dest }
        }
        fn identities(&self) -> CopyIdentities {
            let identity = |path: &Path| File::open(path).ok().and_then(|f| file_identity(&f).ok());
            CopyIdentities {
                source: identity(&self.source), dest: identity(&self.dest), companion: identity(&self.dest.with_extension("")),
            }
        }
        fn keep(&self, paths: &[PathBuf], expected: CopyIdentities) -> io::Result<Vec<PathBuf>> {
            let mut preserved = Vec::new();
            preserve_created(paths, &self.dest, &self.source, expected, &mut preserved)?;
            Ok(preserved)
        }
    }

    #[test]
    fn content_appended_after_the_ownership_check_is_preserved() {
        let f = Fixture::new();
        let mut preserved = Vec::new();
        preserve_created_with(std::slice::from_ref(&f.dest), &f.dest, &f.source, f.identities(), &mut preserved, crate::db::ulid, |path| {
            std::fs::OpenOptions::new().append(true).open(path).unwrap().write_all(b"new\n").unwrap();
        }).unwrap();
        assert_eq!(std::fs::read(&preserved[0]).unwrap(), b"one\ntwo\nnew\n");
        assert_eq!(std::fs::read(&f.source).unwrap(), b"one\ntwo\n");
        assert!(!f.dest.exists());
    }

    #[test]
    fn nested_jsonl_added_after_the_ownership_check_is_preserved() {
        let f = Fixture::new();
        let dest = f.dest.with_extension("");
        std::fs::create_dir_all(dest.join("nested")).unwrap();
        std::fs::create_dir(f.source.with_extension("")).unwrap();
        let mut preserved = Vec::new();
        preserve_created_with(std::slice::from_ref(&dest), &f.dest, &f.source, f.identities(), &mut preserved, crate::db::ulid, |path| {
            std::fs::write(path.join("nested/new.jsonl"), b"new").unwrap();
        }).unwrap();
        assert_eq!(std::fs::read(preserved[0].join("nested/new.jsonl")).unwrap(), b"new");
        assert!(!dest.exists());
    }

    #[test]
    fn a_hard_link_is_left_in_place_without_changing_permissions() {
        let f = Fixture::new();
        let other = f.source.with_file_name("other");
        std::fs::set_permissions(&f.dest, std::fs::Permissions::from_mode(0o644)).unwrap();
        std::fs::hard_link(&f.dest, &other).unwrap();
        assert!(f.keep(std::slice::from_ref(&f.dest), f.identities()).is_err());
        assert_eq!(std::fs::metadata(&other).unwrap().mode() & 0o777, 0o644);
        assert!(f.dest.exists());
    }

    #[test]
    fn a_collision_uses_the_next_ulid_and_a_retry_reuses_the_preservation() {
        let f = Fixture::new();
        let expected = f.identities();
        let collision = crate::db::ulid();
        let existing = f.dest.with_file_name(format!("session.jsonl.preserved-{collision}"));
        std::fs::write(&existing, b"existing").unwrap();
        let mut ids = [collision, crate::db::ulid()].into_iter();
        let mut preserved = Vec::new();
        preserve_created_with(std::slice::from_ref(&f.dest), &f.dest, &f.source, expected, &mut preserved, || ids.next().unwrap(), |_| {}).unwrap();
        assert_eq!(std::fs::read(existing).unwrap(), b"existing");
        assert_eq!(std::fs::read(&preserved[0]).unwrap(), b"one\ntwo\n");
        assert_eq!(f.keep(std::slice::from_ref(&f.dest), expected).unwrap(), preserved);
        assert!(!f.dest.exists());
    }

    #[test]
    fn preservation_name_exhaustion_keeps_the_original_path() {
        let f = Fixture::new();
        let id = crate::db::ulid();
        std::fs::write(f.dest.with_file_name(format!("session.jsonl.preserved-{id}")), b"existing").unwrap();
        let mut preserved = Vec::new();
        let err = preserve_created_with(std::slice::from_ref(&f.dest), &f.dest, &f.source, f.identities(), &mut preserved, || id.clone(), |_| {}).unwrap_err();
        assert_eq!(err.kind(), io::ErrorKind::AlreadyExists);
        assert!(preserved.is_empty());
        assert_eq!(std::fs::read(&f.dest).unwrap(), b"one\ntwo\n");
    }

    #[test]
    fn an_outside_path_an_empty_source_and_the_source_itself_are_refused() {
        let f = Fixture::new();
        let mut preserved = Vec::new();
        assert!(f.keep(&[f.source.clone(), f.dest.clone()], f.identities()).is_err());
        for source in [Path::new(""), &f.dest] {
            assert!(preserve_created(std::slice::from_ref(&f.dest), &f.dest, source, f.identities(), &mut preserved).is_err());
        }
        assert!(preserved.is_empty() && f.source.exists() && f.dest.exists());
    }
}
