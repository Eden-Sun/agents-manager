use super::{file_identity, file_version, FileIdentity, FileVersion};
use std::ffi::{CString, OsStr, OsString};
use std::fs::File;
use std::io;
use std::os::fd::AsRawFd as _;
use std::os::unix::{ffi::OsStrExt as _, fs::PermissionsExt as _};
use std::path::{Path, PathBuf};

fn parent(path: &Path) -> io::Result<File> {
    let cwd = path.parent().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "missing parent"))?;
    let projects = cwd.parent().filter(|p| p.file_name() == Some(OsStr::new("projects")))
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "invalid projects directory"))?;
    let base = projects.parent().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "missing account directory"))?;
    let key = cwd.file_name().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "missing project key"))?;
    crate::trusted_open::open_bound_dir(base, &[OsStr::new("projects"), key], None)
}

fn invalid(why: &str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, why)
}

fn open_entry(parent: &File, name: &OsStr, directory: bool) -> io::Result<File> {
    if directory {
        crate::trusted_open::open_dir_entry_in(parent, name)
    } else {
        crate::trusted_open::open_entry_in(parent, name)
    }
}

#[derive(PartialEq, Eq)]
struct Verified {
    dest: FileVersion,
    source: FileVersion,
    children: Option<Vec<(OsString, Verified)>>,
}

fn compare(dest: &File, source: &File, directory: bool, allow_prefix: bool) -> io::Result<Verified> {
    let (before_dest, before_source) = (file_version(dest)?, file_version(source)?);
    if before_dest.identity == before_source.identity {
        return Err(invalid("staged entry is the source"));
    }
    let children = if directory {
        let mut children = Vec::new();
        for entry in crate::trusted_open::read_dir_bound(dest)? {
            if !entry.is_dir && !entry.is_file {
                return Err(invalid("unsafe companion entry"));
            }
            let d = open_entry(dest, &entry.name, entry.is_dir)?;
            let s = open_entry(source, &entry.name, entry.is_dir)?;
            children.push((entry.name, compare(&d, &s, entry.is_dir, false)?));
        }
        children.sort_unstable_by(|a, b| a.0.cmp(&b.0));
        Some(children)
    } else {
        if (!allow_prefix && before_dest.len != before_source.len)
            || !crate::lifecycle::transcript_stage::is_prefix_of(dest, source)?
        {
            return Err(invalid("staged entry has different contents"));
        }
        None
    };
    if before_dest != file_version(dest)? || before_source != file_version(source)? {
        return Err(invalid("staged entry changed during comparison"));
    }
    Ok(Verified { dest: before_dest, source: before_source, children })
}

fn same_after_rename(before: FileVersion, after: FileVersion) -> bool {
    FileVersion { ctime: after.ctime, ctime_nsec: after.ctime_nsec, ..before } == after
}

fn remove_verified(
    parent: &File,
    name: &OsStr,
    source_parent: &File,
    source_name: &OsStr,
    verified: &Verified,
) -> io::Result<()> {
    let directory = verified.children.is_some();
    let dest = open_entry(parent, name, directory)?;
    let source = open_entry(source_parent, source_name, directory)?;
    if file_version(&dest)? != verified.dest || file_version(&source)? != verified.source {
        return Err(invalid("verified entry changed before removal"));
    }
    let Some(children) = &verified.children else {
        return crate::trusted_open::unlink_in(parent, name);
    };
    for (child_name, child) in children {
        remove_verified(&dest, child_name, &source, child_name, child)?;
    }
    if file_identity(&open_entry(parent, name, true)?)? != verified.dest.identity {
        return Err(invalid("verified directory was replaced"));
    }
    let name = CString::new(name.as_bytes())?;
    if unsafe { libc::unlinkat(parent.as_raw_fd(), name.as_ptr(), libc::AT_REMOVEDIR) } != 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

fn private_tree(dir: &File) -> io::Result<()> {
    dir.set_permissions(std::fs::Permissions::from_mode(0o700))?;
    for entry in crate::trusted_open::read_dir_bound(dir)? {
        if entry.is_dir {
            private_tree(&crate::trusted_open::open_dir_entry_in(dir, &entry.name)?)?;
        } else if entry.is_file {
            crate::trusted_open::open_entry_in(dir, &entry.name)?.set_permissions(std::fs::Permissions::from_mode(0o600))?;
        } else {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "unsafe entry"));
        }
    }
    Ok(())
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

fn isolate(
    parent: &File,
    name: &OsStr,
    is_dir: bool,
    identity: FileIdentity,
    next: &mut impl FnMut() -> String,
) -> io::Result<OsString> {
    for _ in 0..32 {
        if file_identity(&open_entry(parent, name, is_dir)?)? != identity {
            return Err(invalid("staged copy was replaced"));
        }
        let mut new_name = OsString::from(name);
        new_name.push(".preserved-");
        new_name.push(next());
        if Path::new(&new_name).file_name() != Some(new_name.as_os_str()) {
            return Err(invalid("invalid preservation name"));
        }
        match rename_preserved(parent, name, &new_name) {
            Ok(()) => return Ok(new_name),
            Err(e) if e.kind() == io::ErrorKind::AlreadyExists => continue,
            Err(e) => return Err(e),
        }
    }
    Err(io::Error::new(io::ErrorKind::AlreadyExists, "no available preservation name"))
}

fn source_file(parent: &File, name: &OsStr, expected: Option<FileIdentity>) -> io::Result<Option<File>> {
    let file = match open_entry(parent, name, false) {
        Ok(file) => file,
        Err(_) => return Ok(None),
    };
    let version = file_version(&file)?;
    if version.len == 0 {
        return Err(invalid("source transcript is empty"));
    }
    if expected.is_some_and(|identity| identity != version.identity) {
        return Err(invalid("source transcript does not match the intent"));
    }
    Ok(Some(file))
}

pub(super) fn undo_created(
    created: &[PathBuf],
    dest: &Path,
    source: &Path,
    expected: (Option<FileIdentity>, Option<FileIdentity>),
    next: impl FnMut() -> String,
) -> io::Result<()> {
    undo_created_with(created, dest, source, expected, next, |_| {})
}

fn undo_created_with(
    created: &[PathBuf],
    dest: &Path,
    source: &Path,
    (expected_source, expected_dest): (Option<FileIdentity>, Option<FileIdentity>),
    mut next: impl FnMut() -> String,
    mut after_compare: impl FnMut(&Path),
) -> io::Result<()> {
    let source_name = source.file_name().ok_or_else(|| invalid("missing source transcript"))?;
    if created.is_empty() {
        return Ok(());
    }
    if source == dest {
        return Err(invalid("staged transcript is the source"));
    }
    let source_stem = source.file_stem().ok_or_else(|| invalid("missing source transcript stem"))?;
    let dest_name = dest.file_name().ok_or_else(|| invalid("missing staged transcript"))?;
    let dest_stem = dest.file_stem().ok_or_else(|| invalid("missing staged transcript stem"))?;
    let companion = dest.with_file_name(dest_stem);
    if created.iter().any(|path| path.as_path() != dest && path != &companion) {
        return Err(invalid("created path is outside the staged entries"));
    }
    let dest_parent = parent(dest)?;
    let source_parent = parent(source).ok();
    let source_main = match &source_parent {
        Some(dir) => source_file(dir, source_name, expected_source)?,
        None => None,
    };
    let source_identity = source_main.as_ref().map(file_identity).transpose()?;
    let main = match open_entry(&dest_parent, dest_name, false) {
        Ok(file) => {
            let identity = file_identity(&file)?;
            if Some(identity) == source_identity {
                return Err(invalid("staged transcript is the source"));
            }
            if expected_dest.is_some_and(|expected| expected != identity) {
                return Err(invalid("staged transcript does not match the intent"));
            }
            Some(file)
        }
        Err(e) if e.kind() == io::ErrorKind::NotFound => None,
        Err(e) => return Err(e),
    };
    for path in created.iter().rev() {
        let name = path.file_name().ok_or_else(|| invalid("missing staged entry"))?;
        let directory = name != dest_name;
        let src_name = if directory { source_stem } else { source_name };
        let target = if directory {
            match open_entry(&dest_parent, name, true) {
                Ok(file) => file,
                Err(e) if e.kind() == io::ErrorKind::NotFound => continue,
                Err(e) => return Err(e),
            }
        } else {
            let Some(file) = &main else { continue };
            file.try_clone()?
        };
        let identity = file_identity(&target)?;
        let verified = if expected_source.is_some() && expected_dest.is_some() {
            source_parent.as_ref().zip(source_main.as_ref()).and_then(|(dir, main)| {
                let original = if directory { open_entry(dir, src_name, true).ok()? } else { main.try_clone().ok()? };
                compare(&target, &original, directory, !directory).ok()
            })
        } else {
            None
        };
        after_compare(path);
        if file_identity(&parent(dest)?)? != file_identity(&dest_parent)? {
            return Err(invalid("staged parent was replaced"));
        }
        let verified = verified.filter(|snapshot| file_version(&target).ok() == Some(snapshot.dest));
        let kept = isolate(&dest_parent, name, directory, identity, &mut next)?;
        let isolated = open_entry(&dest_parent, &kept, directory)?;
        if file_identity(&isolated)? != identity {
            return Err(invalid("isolated entry does not match the staged copy"));
        }
        let removed = (|| -> io::Result<()> {
            let mut before = verified.ok_or_else(|| invalid("staged entry could not be verified"))?;
            let src_parent = parent(source)?;
            let source_now = source_file(&src_parent, source_name, source_identity)?
                .ok_or_else(|| invalid("source transcript is no longer readable"))?;
            let src = if directory { open_entry(&src_parent, src_name, true)? } else { source_now };
            let after = compare(&isolated, &src, directory, !directory)?;
            if !same_after_rename(before.dest, after.dest) {
                return Err(invalid("staged entry changed while being isolated"));
            }
            before.dest = after.dest;
            if before != after {
                return Err(invalid("source or staged entry changed after comparison"));
            }
            remove_verified(&dest_parent, &kept, &src_parent, src_name, &before)
        })();
        if let Err(e) = removed {
            let privacy = if directory { private_tree(&isolated) } else { isolated.set_permissions(std::fs::Permissions::from_mode(0o600)) };
            tracing::warn!(path = %path.display(), preserved_as = %path.with_file_name(&kept).display(), reason = %e, "promote rollback preserved a staged copy");
            if let Err(e) = privacy {
                tracing::warn!(path = %path.with_file_name(&kept).display(), error = %e, "could not make the preserved copy private");
            }
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::{symlink, PermissionsExt as _};

    struct Fixture { root: PathBuf, source: PathBuf, dest: PathBuf }

    impl Fixture {
        fn new() -> Self {
            let root = crate::testing::track(std::env::temp_dir().join(format!("promote-undo-{}", crate::db::ulid())));
            let source = root.join("source/projects/child/session.jsonl");
            let dest = root.join("dest/projects/project/session.jsonl");
            std::fs::create_dir_all(source.parent().unwrap()).unwrap();
            std::fs::create_dir_all(dest.parent().unwrap()).unwrap();
            std::fs::write(&source, b"one\ntwo\n").unwrap();
            Self { root, source, dest }
        }
        fn identities(&self) -> (Option<FileIdentity>, Option<FileIdentity>) {
            let identity = |path: &Path| File::open(path).ok().and_then(|f| file_identity(&f).ok());
            (identity(&self.source), identity(&self.dest))
        }
        fn undo(&self, paths: &[PathBuf]) -> io::Result<()> {
            let mut n = 0;
            undo_created(paths, &self.dest, &self.source, self.identities(), || { n += 1; format!("test-{n}") })
        }
        fn kept(&self, original: &Path, suffix: &str) -> PathBuf {
            original.with_file_name(format!("{}.preserved-{suffix}", original.file_name().unwrap().to_string_lossy()))
        }
        fn source_dir(&self) -> PathBuf { self.source.with_extension("") }
        fn dest_dir(&self) -> PathBuf { self.dest.with_extension("") }
    }

    impl Drop for Fixture {
        fn drop(&mut self) { let _ = std::fs::remove_dir_all(&self.root); }
    }

    #[test]
    fn equal_and_prefix_copies_are_removed() {
        for bytes in [b"one\n".as_slice(), b"one\ntwo\n".as_slice()] {
            let f = Fixture::new();
            std::fs::write(&f.dest, bytes).unwrap();
            f.undo(std::slice::from_ref(&f.dest)).unwrap();
            assert!(!f.dest.exists());
            assert_eq!(std::fs::read(&f.source).unwrap(), b"one\ntwo\n");
        }
    }

    #[test]
    fn longer_copy_is_preserved_privately_and_retry_is_idempotent() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\ntwo\nnew\n").unwrap();
        std::fs::set_permissions(&f.dest, std::fs::Permissions::from_mode(0o644)).unwrap();
        f.undo(std::slice::from_ref(&f.dest)).unwrap();
        let kept = f.kept(&f.dest, "test-1");
        assert!(!f.dest.exists());
        assert_eq!(std::fs::read(&kept).unwrap(), b"one\ntwo\nnew\n");
        assert_eq!(std::fs::metadata(&kept).unwrap().permissions().mode() & 0o777, 0o600);
        f.undo(std::slice::from_ref(&f.dest)).unwrap();
        assert_eq!(std::fs::read(&kept).unwrap(), b"one\ntwo\nnew\n");
    }

    #[test]
    fn companion_tree_is_removed_only_when_unchanged() {
        for case in ["same", "extra", "changed", "shorter"] {
            let f = Fixture::new();
            std::fs::write(&f.dest, b"one\n").unwrap();
            std::fs::create_dir_all(f.source_dir()).unwrap();
            std::fs::create_dir_all(f.dest_dir()).unwrap();
            std::fs::write(f.source_dir().join("a"), b"original").unwrap();
            std::fs::write(f.dest_dir().join("a"), if case == "changed" { b"changed!".as_slice() } else if case == "shorter" { b"ori".as_slice() } else { b"original".as_slice() }).unwrap();
            if case == "extra" { std::fs::write(f.dest_dir().join("new"), b"new").unwrap(); }
            f.undo(&[f.dest_dir()]).unwrap();
            assert!(!f.dest_dir().exists());
            let kept = f.kept(&f.dest_dir(), "test-1");
            if case == "same" { assert!(!kept.exists()); }
            else {
                assert!(kept.is_dir());
                assert_eq!(std::fs::metadata(kept.join("a")).unwrap().permissions().mode() & 0o777, 0o600);
                if case == "extra" { assert_eq!(std::fs::read(kept.join("new")).unwrap(), b"new"); }
                else if case == "changed" { assert_eq!(std::fs::read(kept.join("a")).unwrap(), b"changed!"); }
                else { assert_eq!(std::fs::read(kept.join("a")).unwrap(), b"ori"); }
            }
        }
    }

    #[test]
    fn unreadable_source_preserves_the_copy() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\n").unwrap();
        std::fs::remove_file(&f.source).unwrap();
        f.undo(std::slice::from_ref(&f.dest)).unwrap();
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\n");
    }

    #[test]
    fn an_existing_preservation_name_is_never_overwritten() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"new data").unwrap();
        std::fs::write(f.kept(&f.dest, "test-1"), b"existing").unwrap();
        f.undo(std::slice::from_ref(&f.dest)).unwrap();
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"existing");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-2")).unwrap(), b"new data");
    }

    #[test]
    fn a_symlink_replacement_is_never_followed() {
        let f = Fixture::new();
        let outside = f.root.join("outside");
        std::fs::write(&outside, b"outside").unwrap();
        symlink(&outside, &f.dest).unwrap();
        assert!(f.undo(std::slice::from_ref(&f.dest)).is_err());
        assert_eq!(std::fs::read(&outside).unwrap(), b"outside");
        assert!(std::fs::symlink_metadata(&f.dest).unwrap().file_type().is_symlink());
    }

    #[test]
    fn content_appended_after_comparison_is_preserved() {
        use std::io::Write as _;
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\n").unwrap();
        undo_created_with(std::slice::from_ref(&f.dest), &f.dest, &f.source, f.identities(), || "test-1".into(), |path| {
            let mut file = std::fs::OpenOptions::new().append(true).open(path).unwrap();
            file.write_all(b"two\n").unwrap();
        }).unwrap();
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\ntwo\n");
    }

    #[test]
    fn a_symlink_installed_after_comparison_is_not_removed_or_followed() {
        let f = Fixture::new();
        let external = f.root.join("external");
        std::fs::write(&external, b"outside").unwrap();
        std::fs::write(&f.dest, b"one\n").unwrap();
        assert!(undo_created_with(std::slice::from_ref(&f.dest), &f.dest, &f.source, f.identities(), || "unused".into(), |path| {
            std::fs::remove_file(path).unwrap();
            symlink(&external, path).unwrap();
        }).is_err());
        assert_eq!(std::fs::read(&external).unwrap(), b"outside");
        assert!(std::fs::symlink_metadata(&f.dest).unwrap().file_type().is_symlink());
    }

    #[test]
    fn an_intermediate_symlink_does_not_touch_the_target() {
        let f = Fixture::new();
        let external = f.root.join("external");
        std::fs::create_dir_all(&external).unwrap();
        std::fs::write(external.join("session.jsonl"), b"outside").unwrap();
        std::fs::remove_dir(f.dest.parent().unwrap()).unwrap();
        symlink(&external, f.dest.parent().unwrap()).unwrap();
        assert!(f.undo(std::slice::from_ref(&f.dest)).is_err());
        assert_eq!(std::fs::read(external.join("session.jsonl")).unwrap(), b"outside");
    }

    #[test]
    fn source_symlink_causes_the_copy_to_be_preserved() {
        let f = Fixture::new();
        let external = f.root.join("external");
        std::fs::write(&external, b"one\ntwo\n").unwrap();
        std::fs::remove_file(&f.source).unwrap();
        symlink(&external, &f.source).unwrap();
        std::fs::write(&f.dest, b"one\n").unwrap();
        f.undo(std::slice::from_ref(&f.dest)).unwrap();
        assert_eq!(std::fs::read(&external).unwrap(), b"one\ntwo\n");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\n");
    }

    #[test]
    fn a_nested_append_after_comparison_is_preserved() {
        use std::io::Write as _;
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\n").unwrap();
        let source = f.source_dir().join("nested");
        let dest = f.dest_dir().join("nested");
        for dir in [&source, &dest] {
            std::fs::create_dir_all(dir).unwrap();
            std::fs::write(dir.join("entry"), b"original").unwrap();
        }
        undo_created_with(&[f.dest_dir()], &f.dest, &f.source, f.identities(), || "nested".into(), |_| {
            for dir in [&source, &dest] {
                std::fs::OpenOptions::new().append(true).open(dir.join("entry")).unwrap().write_all(b" more").unwrap();
            }
        }).unwrap();
        assert_eq!(std::fs::read(f.kept(&f.dest_dir(), "nested").join("nested/entry")).unwrap(), b"original more");
    }

    #[test]
    fn removal_leaves_a_nested_entry_added_after_verification() {
        let f = Fixture::new();
        let source = f.source_dir().join("nested");
        let dest = f.dest_dir().join("nested");
        for dir in [&source, &dest] {
            std::fs::create_dir_all(dir).unwrap();
            std::fs::write(dir.join("entry"), b"original").unwrap();
        }
        let dp = parent(&f.dest).unwrap();
        let sp = parent(&f.source).unwrap();
        let name = OsStr::new("session");
        let verified = compare(&open_entry(&dp, name, true).unwrap(), &open_entry(&sp, name, true).unwrap(), true, false).unwrap();
        std::fs::write(dest.join("new"), b"new data").unwrap();
        assert!(remove_verified(&dp, name, &sp, name, &verified).is_err());
        assert_eq!(std::fs::read(dest.join("new")).unwrap(), b"new data");
    }

    #[test]
    fn a_created_path_from_another_parent_is_refused() {
        let f = Fixture::new();
        let other = f.source.with_file_name("another.jsonl");
        std::fs::write(&other, b"one\n").unwrap();
        std::fs::write(&f.dest, b"one\n").unwrap();
        let err = f.undo(&[other.clone(), f.dest.clone()]).unwrap_err();
        assert_eq!(err.kind(), io::ErrorKind::InvalidData);
        assert!(other.is_file() && f.dest.is_file());
    }

    #[test]
    fn a_cross_parent_hard_link_to_the_source_is_refused() {
        let f = Fixture::new();
        std::fs::hard_link(&f.source, &f.dest).unwrap();
        assert!(f.undo(std::slice::from_ref(&f.dest)).is_err());
        assert_eq!(std::fs::read(&f.source).unwrap(), b"one\ntwo\n");
        assert_eq!(std::fs::read(&f.dest).unwrap(), b"one\ntwo\n");
    }

    #[test]
    fn a_source_replaced_since_staging_is_refused_even_with_identical_bytes() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\n").unwrap();
        let expected = f.identities();
        std::fs::rename(&f.source, f.root.join("old")).unwrap();
        std::fs::write(&f.source, b"one\ntwo\n").unwrap();
        assert!(undo_created(std::slice::from_ref(&f.dest), &f.dest, &f.source, expected, || "unsafe".into()).is_err());
        assert_eq!(std::fs::read(&f.dest).unwrap(), b"one\n");
    }

    #[test]
    fn preservation_name_exhaustion_returns_an_error_and_keeps_all_copies() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"new data").unwrap();
        for n in 1..=32 {
            std::fs::write(f.kept(&f.dest, &format!("test-{n}")), b"existing").unwrap();
        }
        let err = f.undo(std::slice::from_ref(&f.dest)).unwrap_err();
        assert_eq!(err.kind(), io::ErrorKind::AlreadyExists);
        assert_eq!(std::fs::read(&f.dest).unwrap(), b"new data");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-32")).unwrap(), b"existing");
        assert!(!f.kept(&f.dest, "test-33").exists());
    }

    #[test]
    fn an_empty_source_path_or_file_leaves_the_copy_in_place() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\n").unwrap();
        assert!(undo_created(std::slice::from_ref(&f.dest), &f.dest, Path::new(""), f.identities(), || "unsafe".into()).is_err());
        std::fs::write(&f.source, b"").unwrap();
        assert!(f.undo(std::slice::from_ref(&f.dest)).is_err());
        assert_eq!(std::fs::read(&f.dest).unwrap(), b"one\n");
    }

    #[test]
    fn preserved_copy_does_not_block_the_next_stage() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\ntwo\nnew\n").unwrap();
        f.undo(std::slice::from_ref(&f.dest)).unwrap();
        let staged = crate::promote::stage_transcript(&f.source, f.dest.parent().unwrap(), "session").unwrap();
        assert_eq!(staged.dest, f.dest);
        assert_eq!(std::fs::read(&f.dest).unwrap(), b"one\ntwo\n");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\ntwo\nnew\n");
    }
}
