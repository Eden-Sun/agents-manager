use std::ffi::{OsStr, OsString};
use std::fs::File;
use std::io;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

pub(super) fn parent(path: &Path) -> io::Result<File> {
    let cwd = path.parent().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "missing parent"))?;
    if cwd.parent().and_then(Path::file_name) != Some(OsStr::new("projects")) {
        return Err(io::Error::new(io::ErrorKind::InvalidInput, "invalid projects directory"));
    }
    let relative = cwd.strip_prefix("/").map_err(io::Error::other)?;
    let parts = crate::trusted_open::safe_relative_components(relative)
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "unsafe staged path"))?;
    crate::trusted_open::open_bound_dir(Path::new("/"), &parts, None)
}

fn check_tree(dir: &File, preserve: bool) -> io::Result<()> {
    if preserve {
        dir.set_permissions(std::fs::Permissions::from_mode(0o700))?;
    }
    for entry in crate::trusted_open::read_dir_bound(dir)? {
        if entry.is_dir {
            check_tree(&crate::trusted_open::open_dir_entry_in(dir, &entry.name)?, preserve)?;
        } else if entry.is_file {
            let file = crate::trusted_open::open_entry_in(dir, &entry.name)?;
            if preserve {
                file.set_permissions(std::fs::Permissions::from_mode(0o600))?;
            }
        } else {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "unsafe entry"));
        }
    }
    Ok(())
}

fn open_entry(parent: &File, name: &OsStr, is_dir: bool) -> io::Result<File> {
    if is_dir {
        crate::trusted_open::open_dir_entry_in(parent, name)
    } else {
        crate::trusted_open::open_entry_in(parent, name)
    }
}

pub(super) fn undo_created(created: &[PathBuf], dest: &Path, preserve: bool, next: impl FnMut() -> String) -> io::Result<()> {
    undo_created_with(created, dest, preserve, next, |_| {})
}

fn undo_created_with(
    created: &[PathBuf],
    dest: &Path,
    preserve: bool,
    mut next: impl FnMut() -> String,
    mut before_move: impl FnMut(&Path),
) -> io::Result<()> {
    if created.is_empty() {
        return Ok(());
    }
    if !crate::lifecycle::transcript_stage::has_claude_transcript_shape(&dest.to_string_lossy()) {
        return Err(io::Error::new(io::ErrorKind::InvalidInput, "invalid staged transcript path"));
    }
    let dest_parent = match parent(dest) {
        Ok(parent) => parent,
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(()),
        Err(e) => return Err(e),
    };
    for path in created.iter().rev() {
        let Some(name) = path.file_name().filter(|_| path.parent() == dest.parent()) else {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "unexpected staged path"));
        };
        let is_dir = Some(name) == dest.file_stem();
        if !is_dir && Some(name) != dest.file_name() {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "unexpected staged entry"));
        }
        let target = match open_entry(&dest_parent, name, is_dir) {
            Ok(file) => file,
            Err(e) if e.kind() == io::ErrorKind::NotFound => continue,
            Err(e) => return Err(e),
        };
        let identity = super::file_identity(&target)?;
        before_move(path);
        let current_parent = parent(dest)?;
        if super::file_identity(&current_parent)? != super::file_identity(&dest_parent)? {
            return Err(io::Error::other("staged parent was replaced"));
        }
        if super::file_identity(&open_entry(&dest_parent, name, is_dir)?)? != identity {
            return Err(io::Error::other("staged copy was replaced"));
        }
        if is_dir {
            check_tree(&target, preserve)?;
        } else if preserve {
            target.set_permissions(std::fs::Permissions::from_mode(0o600))?;
        }
        let mut moved = None;
        for _ in 0..32 {
            if super::file_identity(&open_entry(&dest_parent, name, is_dir)?)? != identity {
                return Err(io::Error::other("staged copy was replaced"));
            }
            let mut new_name = OsString::from(name);
            new_name.push(".preserved-");
            new_name.push(next());
            match crate::trusted_open::rename_noreplace_in(&dest_parent, name, &new_name) {
                Ok(()) => {
                    moved = Some(new_name);
                    break;
                }
                Err(e) if e.kind() == io::ErrorKind::AlreadyExists => continue,
                Err(e) => return Err(e),
            }
        }
        let moved = moved.ok_or_else(|| io::Error::new(io::ErrorKind::AlreadyExists, "no available preservation name"))?;
        let verified = open_entry(&dest_parent, &moved, is_dir)
            .and_then(|file| super::file_identity(&file))
            .is_ok_and(|id| id == identity);
        if !verified {
            crate::trusted_open::rename_noreplace_in(&dest_parent, &moved, name)?;
            return Err(io::Error::other("staged copy was replaced during rename"));
        }
        if preserve {
            tracing::info!(path = %path.display(), preserved_as = %path.with_file_name(&moved).display(), "promote rollback preserved a staged copy");
        } else {
            crate::trusted_open::remove_tree_in(&dest_parent, &moved)?;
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
            let root = crate::testing::track(std::env::temp_dir().canonicalize().unwrap().join(format!("promote-undo-{}", crate::db::ulid())));
            let source = root.join("source/projects/child/session.jsonl");
            let dest = root.join("dest/projects/project/session.jsonl");
            std::fs::create_dir_all(source.parent().unwrap()).unwrap();
            std::fs::create_dir_all(dest.parent().unwrap()).unwrap();
            std::fs::write(&source, b"one\ntwo\n").unwrap();
            Self { root, source, dest }
        }
        fn undo(&self, paths: &[PathBuf], preserve: bool) -> io::Result<()> {
            let mut n = 0;
            undo_created(paths, &self.dest, preserve, || { n += 1; format!("test-{n}") })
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
    fn copies_are_removed_when_no_run_was_started() {
        for bytes in [b"one\n".as_slice(), b"one\ntwo\n".as_slice()] {
            let f = Fixture::new();
            std::fs::write(&f.dest, bytes).unwrap();
            f.undo(std::slice::from_ref(&f.dest), false).unwrap();
            assert!(!f.dest.exists());
            assert!(!f.kept(&f.dest, "test-1").exists());
            assert_eq!(std::fs::read(&f.source).unwrap(), b"one\ntwo\n");
        }
    }

    #[test]
    fn longer_copy_is_preserved_privately_and_retry_is_idempotent() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\ntwo\nnew\n").unwrap();
        std::fs::set_permissions(&f.dest, std::fs::Permissions::from_mode(0o644)).unwrap();
        f.undo(std::slice::from_ref(&f.dest), true).unwrap();
        let kept = f.kept(&f.dest, "test-1");
        assert!(!f.dest.exists());
        assert_eq!(std::fs::read(&kept).unwrap(), b"one\ntwo\nnew\n");
        assert_eq!(std::fs::metadata(&kept).unwrap().permissions().mode() & 0o777, 0o600);
        f.undo(std::slice::from_ref(&f.dest), true).unwrap();
        assert_eq!(std::fs::read(&kept).unwrap(), b"one\ntwo\nnew\n");
    }

    #[test]
    fn companion_tree_follows_the_rollback_decision() {
        for case in ["same", "extra", "changed", "shorter"] {
            let f = Fixture::new();
            std::fs::create_dir_all(f.source_dir()).unwrap();
            std::fs::create_dir_all(f.dest_dir()).unwrap();
            std::fs::write(f.source_dir().join("a"), b"original").unwrap();
            std::fs::write(f.dest_dir().join("a"), if case == "changed" { b"changed!".as_slice() } else if case == "shorter" { b"ori".as_slice() } else { b"original".as_slice() }).unwrap();
            if case == "extra" { std::fs::write(f.dest_dir().join("new"), b"new").unwrap(); }
            f.undo(&[f.dest_dir()], case != "same").unwrap();
            assert!(!f.dest_dir().exists());
            let kept = f.kept(&f.dest_dir(), "test-1");
            if case == "same" { assert!(!kept.exists()); }
            else {
                assert!(kept.is_dir());
                assert_eq!(std::fs::metadata(&kept).unwrap().permissions().mode() & 0o777, 0o700);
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
        f.undo(std::slice::from_ref(&f.dest), true).unwrap();
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\n");
    }

    #[test]
    fn an_existing_preservation_name_is_never_overwritten() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"new data").unwrap();
        std::fs::write(f.kept(&f.dest, "test-1"), b"existing").unwrap();
        f.undo(std::slice::from_ref(&f.dest), true).unwrap();
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"existing");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-2")).unwrap(), b"new data");
    }

    #[test]
    fn a_symlink_replacement_is_never_followed() {
        let f = Fixture::new();
        let outside = f.root.join("outside");
        std::fs::write(&outside, b"outside").unwrap();
        symlink(&outside, &f.dest).unwrap();
        assert!(f.undo(std::slice::from_ref(&f.dest), true).is_err());
        assert_eq!(std::fs::read(&outside).unwrap(), b"outside");
        assert!(std::fs::symlink_metadata(&f.dest).unwrap().file_type().is_symlink());
    }

    #[test]
    fn content_appended_before_rename_is_preserved() {
        use std::io::Write as _;
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\n").unwrap();
        undo_created_with(std::slice::from_ref(&f.dest), &f.dest, true, || "test-1".into(), |path| {
            let mut file = std::fs::OpenOptions::new().append(true).open(path).unwrap();
            file.write_all(b"new\n").unwrap();
        }).unwrap();
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\nnew\n");
    }

    #[test]
    fn a_symlink_installed_before_rename_is_not_removed_or_followed() {
        let f = Fixture::new();
        let external = f.root.join("external");
        std::fs::write(&external, b"outside").unwrap();
        std::fs::write(&f.dest, b"one\n").unwrap();
        let result = undo_created_with(std::slice::from_ref(&f.dest), &f.dest, false, || "unused".into(), |path| {
            std::fs::remove_file(path).unwrap();
            symlink(&external, path).unwrap();
        });
        assert!(result.is_err());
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
        assert!(f.undo(std::slice::from_ref(&f.dest), true).is_err());
        assert_eq!(std::fs::read(external.join("session.jsonl")).unwrap(), b"outside");
    }

    #[test]
    fn an_account_ancestor_swapped_during_rollback_is_refused() {
        let f = Fixture::new();
        let account = f.root.join("dest");
        let moved = f.root.join("moved");
        let outside = f.root.join("outside");
        let other = outside.join("projects/project/session.jsonl");
        std::fs::create_dir_all(other.parent().unwrap()).unwrap();
        std::fs::write(&other, b"outside").unwrap();
        std::fs::write(&f.dest, b"staged").unwrap();
        let result = undo_created_with(std::slice::from_ref(&f.dest), &f.dest, true, || "unused".into(), |_| {
            std::fs::rename(&account, &moved).unwrap();
            symlink(&outside, &account).unwrap();
        });
        assert!(result.is_err());
        assert_eq!(std::fs::read(other).unwrap(), b"outside");
        assert_eq!(std::fs::read(moved.join("projects/project/session.jsonl")).unwrap(), b"staged");
    }

    #[test]
    fn preservation_never_opens_the_source_symlink() {
        let f = Fixture::new();
        let external = f.root.join("external");
        std::fs::write(&external, b"one\ntwo\n").unwrap();
        std::fs::remove_file(&f.source).unwrap();
        symlink(&external, &f.source).unwrap();
        std::fs::write(&f.dest, b"one\n").unwrap();
        f.undo(std::slice::from_ref(&f.dest), true).unwrap();
        assert_eq!(std::fs::read(&external).unwrap(), b"one\ntwo\n");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\n");
    }

    #[test]
    fn preserved_copy_does_not_block_the_next_stage() {
        let f = Fixture::new();
        std::fs::write(&f.dest, b"one\ntwo\nnew\n").unwrap();
        f.undo(std::slice::from_ref(&f.dest), true).unwrap();
        let staged = crate::promote::stage_transcript(&f.source, f.dest.parent().unwrap(), "session").unwrap();
        assert_eq!(staged.dest, f.dest);
        assert_eq!(std::fs::read(&f.dest).unwrap(), b"one\ntwo\n");
        assert_eq!(std::fs::read(f.kept(&f.dest, "test-1")).unwrap(), b"one\ntwo\nnew\n");
    }
}
