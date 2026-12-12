use std::ffi::{OsStr, OsString};
use std::fs::File;
use std::io;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

fn parent(path: &Path) -> io::Result<File> {
    let cwd = path.parent().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "missing parent"))?;
    let projects = cwd.parent().filter(|p| p.file_name() == Some(OsStr::new("projects")))
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "invalid projects directory"))?;
    let base = projects.parent().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "missing account directory"))?;
    let key = cwd.file_name().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "missing project key"))?;
    crate::trusted_open::open_bound_dir(base, &[OsStr::new("projects"), key], None)
}

fn same_tree(dest: &File, source: &File) -> io::Result<bool> {
    let before_dest = super::file_version(dest)?;
    let before_source = super::file_version(source)?;
    for entry in crate::trusted_open::read_dir_bound(dest)? {
        if entry.is_dir {
            let d = crate::trusted_open::open_dir_entry_in(dest, &entry.name)?;
            let s = crate::trusted_open::open_dir_entry_in(source, &entry.name)?;
            if !same_tree(&d, &s)? { return Ok(false); }
        } else if entry.is_file {
            let d = crate::trusted_open::open_entry_in(dest, &entry.name)?;
            let s = crate::trusted_open::open_entry_in(source, &entry.name)?;
            let before_d = super::file_version(&d)?;
            let before_s = super::file_version(&s)?;
            if before_d.len != before_s.len || !crate::lifecycle::transcript_stage::is_prefix_of(&d, &s)?
                || before_d != super::file_version(&d)? || before_s != super::file_version(&s)?
            { return Ok(false); }
        } else {
            return Ok(false);
        }
    }
    Ok(before_dest == super::file_version(dest)? && before_source == super::file_version(source)?)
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

fn preserve(parent: &File, name: &OsStr, is_dir: bool, path: &Path, next: &mut impl FnMut() -> String) -> io::Result<()> {
    let target = if is_dir {
        let dir = crate::trusted_open::open_dir_entry_in(parent, name)?;
        private_tree(&dir)?;
        dir
    } else {
        let file = crate::trusted_open::open_entry_in(parent, name)?;
        file.set_permissions(std::fs::Permissions::from_mode(0o600))?;
        file
    };
    let identity = super::file_identity(&target)?;
    for _ in 0..32 {
        let current = if is_dir { crate::trusted_open::open_dir_entry_in(parent, name)? } else { crate::trusted_open::open_entry_in(parent, name)? };
        if super::file_identity(&current)? != identity {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "staged copy was replaced"));
        }
        let mut new_name = OsString::from(name);
        new_name.push(".preserved-");
        new_name.push(next());
        match crate::trusted_open::rename_noreplace_in(parent, name, &new_name) {
            Ok(()) => {
                tracing::warn!(path = %path.display(), preserved_as = %path.with_file_name(new_name).display(), "promote rollback preserved a staged copy");
                return Ok(());
            }
            Err(e) if e.kind() == io::ErrorKind::AlreadyExists => continue,
            Err(e) => return Err(e),
        }
    }
    Err(io::Error::new(io::ErrorKind::AlreadyExists, "no available preservation name"))
}

pub(super) fn undo_created(created: &[PathBuf], dest: &Path, source: &Path, next: impl FnMut() -> String) {
    undo_created_with(created, dest, source, next, |_| {});
}

fn undo_created_with(created: &[PathBuf], dest: &Path, source: &Path, mut next: impl FnMut() -> String, mut after_compare: impl FnMut(&Path)) {
    let Ok(dest_parent) = parent(dest) else { return };
    let source_parent = parent(source).ok();
    let Some(dest_file) = dest.file_name() else { return };
    let Some(dest_dir) = dest.file_stem() else { return };
    let Some(src_file) = source.file_name() else { return };
    let Some(src_dir) = source.file_stem() else { return };
    for path in created.iter().rev() {
        if path.parent() != dest.parent() { continue; }
        let Some(name) = path.file_name() else { continue };
        let is_dir = if name == dest_file { false } else if name == dest_dir { true } else { continue };
        let target = if is_dir { crate::trusted_open::open_dir_entry_in(&dest_parent, name) } else { crate::trusted_open::open_entry_in(&dest_parent, name) };
        let target = match target {
            Ok(f) => f,
            Err(e) if e.kind() == io::ErrorKind::NotFound => continue,
            Err(_) => { tracing::warn!(path = %path.display(), "promote rollback refused an unsafe staged copy"); continue; }
        };
        let same = source_parent.as_ref().and_then(|p| {
            if is_dir {
                let src = crate::trusted_open::open_dir_entry_in(p, src_dir).ok()?;
                same_tree(&target, &src).ok()
            } else {
                let src = crate::trusted_open::open_entry_in(p, src_file).ok()?;
                let before_dest = super::file_version(&target).ok()?;
                let before_src = super::file_version(&src).ok()?;
                let prefix = crate::lifecycle::transcript_stage::is_prefix_of(&target, &src).ok()?;
                Some(prefix && before_dest == super::file_version(&target).ok()? && before_src == super::file_version(&src).ok()?)
            }
        }).unwrap_or(false);
        if same {
            let verified = super::file_version(&target).ok();
            after_compare(path);
            let current = if is_dir { crate::trusted_open::open_dir_entry_in(&dest_parent, name) } else { crate::trusted_open::open_entry_in(&dest_parent, name) };
            let current = match current {
                Ok(f) if super::file_identity(&f).ok() == super::file_identity(&target).ok() => f,
                _ => { tracing::warn!(path = %path.display(), "promote rollback refused a replaced staged copy"); continue; }
            };
            let still_same = if is_dir {
                source_parent.as_ref().and_then(|p| crate::trusted_open::open_dir_entry_in(p, src_dir).ok())
                    .and_then(|src| same_tree(&current, &src).ok()).unwrap_or(false)
            } else { verified.is_some() && verified == super::file_version(&current).ok() };
            if !still_same {
                if preserve(&dest_parent, name, is_dir, path, &mut next).is_err() {
                    tracing::warn!(path = %path.display(), "promote rollback kept a staged copy in place");
                }
                continue;
            }
            if crate::trusted_open::remove_tree_in(&dest_parent, name).is_err() {
                tracing::warn!(path = %path.display(), "promote rollback could not remove a staged copy");
            }
        } else if preserve(&dest_parent, name, is_dir, path, &mut next).is_err() {
            tracing::warn!(path = %path.display(), "promote rollback kept a staged copy in place");
        }
    }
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
        fn undo(&self, paths: &[PathBuf]) {
            let mut n = 0;
            undo_created(paths, &self.dest, &self.source, || { n += 1; format!("test-{n}") });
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
            f.undo(std::slice::from_ref(&f.dest));
            assert!(!f.dest.exists());
            assert_eq!(std::fs::read(&f.source).unwrap(), b"one\ntwo\n");
        }
    }

    #[test]
    fn longer_copy_is_preserved_privately_and_retry_is_idempotent() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\ntwo\nnew\n").unwrap();
        std::fs::set_permissions(&f.dest, std::fs::Permissions::from_mode(0o644)).unwrap();
        f.undo(std::slice::from_ref(&f.dest));
        let kept = f.kept(&f.dest, "test-1");
        assert!(!f.dest.exists());
        assert_eq!(std::fs::read(&kept).unwrap(), b"one\ntwo\nnew\n");
        assert_eq!(std::fs::metadata(&kept).unwrap().permissions().mode() & 0o777, 0o600);
        f.undo(std::slice::from_ref(&f.dest));
        assert_eq!(std::fs::read(&kept).unwrap(), b"one\ntwo\nnew\n");
    }

    #[test]
    fn companion_tree_is_removed_only_when_unchanged() {
        for case in ["same", "extra", "changed", "shorter"] {
            let f = Fixture::new();
            std::fs::create_dir_all(f.source_dir()).unwrap();
            std::fs::create_dir_all(f.dest_dir()).unwrap();
            std::fs::write(f.source_dir().join("a"), b"original").unwrap();
            std::fs::write(f.dest_dir().join("a"), if case == "changed" { b"changed!".as_slice() } else if case == "shorter" { b"ori".as_slice() } else { b"original".as_slice() }).unwrap();
            if case == "extra" { std::fs::write(f.dest_dir().join("new"), b"new").unwrap(); }
            f.undo(&[f.dest_dir()]);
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
        f.undo(std::slice::from_ref(&f.dest));
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\n");
    }

    #[test]
    fn an_existing_preservation_name_is_never_overwritten() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"new data").unwrap();
        std::fs::write(f.kept(&f.dest, "test-1"), b"existing").unwrap();
        f.undo(std::slice::from_ref(&f.dest));
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"existing");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-2")).unwrap(), b"new data");
    }

    #[test]
    fn a_symlink_replacement_is_never_followed() {
        let f = Fixture::new();
        let outside = f.root.join("outside");
        std::fs::write(&outside, b"outside").unwrap();
        symlink(&outside, &f.dest).unwrap();
        f.undo(std::slice::from_ref(&f.dest));
        assert_eq!(std::fs::read(&outside).unwrap(), b"outside");
        assert!(std::fs::symlink_metadata(&f.dest).unwrap().file_type().is_symlink());
    }

    #[test]
    fn content_appended_after_comparison_is_preserved() {
        use std::io::Write as _;
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\n").unwrap();
        undo_created_with(std::slice::from_ref(&f.dest), &f.dest, &f.source, || "test-1".into(), |path| {
            let mut file = std::fs::OpenOptions::new().append(true).open(path).unwrap();
            file.write_all(b"new\n").unwrap();
        });
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\nnew\n");
    }

    #[test]
    fn a_symlink_installed_after_comparison_is_not_removed_or_followed() {
        let f = Fixture::new();
        let external = f.root.join("external");
        std::fs::write(&external, b"outside").unwrap();
        std::fs::write(&f.dest, b"one\n").unwrap();
        undo_created_with(std::slice::from_ref(&f.dest), &f.dest, &f.source, || "unused".into(), |path| {
            std::fs::remove_file(path).unwrap();
            symlink(&external, path).unwrap();
        });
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
        f.undo(std::slice::from_ref(&f.dest));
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
        f.undo(std::slice::from_ref(&f.dest));
        assert_eq!(std::fs::read(&external).unwrap(), b"one\ntwo\n");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\n");
    }

    #[test]
    fn preserved_copy_does_not_block_the_next_stage() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\ntwo\nnew\n").unwrap();
        f.undo(std::slice::from_ref(&f.dest));
        let staged = crate::promote::stage_transcript(&f.source, f.dest.parent().unwrap(), "session").unwrap();
        assert_eq!(staged.dest, f.dest);
        assert_eq!(std::fs::read(&f.dest).unwrap(), b"one\ntwo\n");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\ntwo\nnew\n");
    }
}
