use super::{clone_script, new_conversation_id, remove_script, CLONE_OK, GONE};
use std::{
    fs,
    os::unix::fs::{symlink, PermissionsExt},
    path::{Path, PathBuf},
    process::{Command, Output},
};

struct Sandbox(PathBuf);

impl Sandbox {
    fn new() -> Self {
        let path = std::env::temp_dir().join(format!("agy-copy-{}", new_conversation_id()));
        fs::create_dir(&path).unwrap();
        Self(path)
    }

    fn join(&self, path: &str) -> PathBuf {
        self.0.join(path)
    }
}

impl Drop for Sandbox {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

fn write(path: &Path, contents: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, contents).unwrap();
}

fn fixtures(root: &Path, id: &str) -> Vec<(PathBuf, String)> {
    [
        (format!("conversations/{id}.db"), "db"),
        (format!("conversations/{id}.db-wal"), "wal"),
        (format!("conversations/{id}.db-shm"), "shm"),
        (format!("brain/{id}/nested/reply"), "brain"),
    ]
    .into_iter()
    .map(|(name, kind)| {
        let path = root.join(name);
        let contents = format!("fake {kind} {id}");
        write(&path, &contents);
        (path, contents)
    })
    .collect()
}

fn assert_bytes(files: &[(PathBuf, String)]) {
    for (path, contents) in files {
        assert_eq!(fs::read(path).unwrap(), contents.as_bytes(), "{path:?}");
    }
}

fn absent(path: &Path) {
    assert_eq!(fs::symlink_metadata(path).unwrap_err().kind(), std::io::ErrorKind::NotFound, "{path:?}");
}

fn shell(script: String) -> Command {
    let mut cmd = Command::new("/bin/sh");
    cmd.arg("-c").arg(script);
    cmd
}

fn cleanup(root: &Path, ids: &[&str]) -> Command {
    shell(remove_script(&root.to_string_lossy(), &ids.iter().map(|id| id.to_string()).collect::<Vec<_>>()))
}

fn refused(output: &Output) {
    assert!(output.stdout.is_empty(), "{output:?}");
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(stderr.contains("refused"), "{output:?}");
    assert_eq!(stderr.lines().count(), 1, "{output:?}");
}

#[test]
fn cleanup_rejects_linked_parents() {
    for part in ["root", "conversations", "brain"] {
        let tmp = Sandbox::new();
        let (root, outside) = (tmp.join("root"), tmp.join("outside"));
        let mut files = fixtures(&outside, "target");
        if part == "root" {
            symlink(&outside, &root).unwrap();
        } else {
            let local = fixtures(&root, "target");
            fs::rename(root.join(part), tmp.join("spare")).unwrap();
            symlink(outside.join(part), root.join(part)).unwrap();
            files.extend(local.into_iter().filter(|(path, _)| !path.starts_with(root.join(part))));
        }
        refused(&cleanup(&root.join(""), &["target"]).output().unwrap());
        assert_bytes(&files);
    }
}

#[test]
fn cleanup_only_removes_named_artifacts_through_linked_home() {
    let tmp = Sandbox::new();
    let root = tmp.join("home-data/agy");
    let gone = fixtures(&root, "target");
    let mut kept = fixtures(&root, "other");
    let outside = tmp.join("foreign/outside");
    write(&outside, "outside bytes");
    symlink(outside.parent().unwrap(), root.join("brain/target/link")).unwrap();
    kept.push((outside, "outside bytes".into()));
    symlink(tmp.join("home-data"), tmp.join("home")).unwrap();
    let output = cleanup(&tmp.join("home/agy"), &["target", "../other"]).output().unwrap();
    assert!(output.status.success() && output.stderr.is_empty(), "{output:?}");
    assert_eq!(String::from_utf8(output.stdout).unwrap(), format!("{GONE} target\n"));
    for (path, _) in gone {
        absent(&path);
    }
    absent(&root.join("brain/target"));
    assert_bytes(&kept);
}

#[test]
fn cleanup_accepts_an_absent_side() {
    for part in ["conversations", "brain"] {
        let tmp = Sandbox::new();
        let root = tmp.join("root");
        fixtures(&root, "target");
        fs::rename(root.join(part), tmp.join("spare")).unwrap();
        let output = cleanup(&root, &["target", "missing"]).output().unwrap();
        assert!(output.status.success() && output.stderr.is_empty(), "{output:?}");
        assert_eq!(String::from_utf8(output.stdout).unwrap(), format!("{GONE} target\n{GONE} missing\n"));
        absent(&root.join("brain/target"));
        absent(&root.join("conversations/target.db"));
    }
}

#[test]
fn cleanup_rejects_terminal_links() {
    for leaf in ["conversations/target.db", "brain/target"] {
        let tmp = Sandbox::new();
        let (root, outside) = (tmp.join("root"), tmp.join("outside"));
        let mut kept = fixtures(&outside, "target");
        let local = fixtures(&root, "target");
        fs::rename(root.join(leaf), tmp.join("spare")).unwrap();
        symlink(outside.join(leaf), root.join(leaf)).unwrap();
        kept.extend(local.into_iter().filter(|(path, _)| !path.starts_with(root.join(leaf))));
        refused(&cleanup(&root, &["target"]).output().unwrap());
        assert_eq!(fs::read_link(root.join(leaf)).unwrap(), outside.join(leaf));
        assert_bytes(&kept);
    }
}

const CLEANUP_RACE: &str = r#"
import os, sys
mode = os.environ["AGY_TEST_MODE"]
root = os.environ["AGY_TEST_ROOT"]
outside = os.environ["AGY_TEST_OUTSIDE"]
def race(event, args):
    if mode == "before-open":
        trigger = event == "open" and args[0] == "conversations"
    elif mode == "reappear":
        trigger = event == "os.remove" and os.path.basename(args[0]) == "target.db-shm"
    else:
        trigger = event == "os.remove" and os.path.basename(args[0]) == "target.db"
    if not trigger:
        return
    global fired
    if fired:
        return
    fired = True
    path = os.path.join(root, "conversations")
    if mode == "reappear":
        with open(os.path.join(path, "target.db"), "w") as file:
            file.write("new db contents")
    else:
        os.rename(path, path + "-old")
        if mode == "real":
            os.mkdir(path)
        else:
            os.symlink(os.path.join(outside, "conversations"), path)
fired = False
sys.addaudithook(race)
"#;

#[test]
fn cleanup_detects_changes_during_deletion() {
    for mode in ["before-open", "symlink", "real", "reappear"] {
        let tmp = Sandbox::new();
        let (root, outside) = (tmp.join("root"), tmp.join("outside"));
        fixtures(&root, "target");
        let kept = fixtures(&outside, "target");
        write(&tmp.join("python/sitecustomize.py"), CLEANUP_RACE);
        let output = cleanup(&root, &["target"])
            .env("PYTHONPATH", tmp.join("python"))
            .env("AGY_TEST_MODE", mode)
            .env("AGY_TEST_ROOT", &root)
            .env("AGY_TEST_OUTSIDE", &outside)
            .output().unwrap();
        refused(&output);
        assert_bytes(&kept);
        let db = root.join("conversations/target.db");
        match mode {
            "real" => absent(&db),
            "reappear" => assert_bytes(&[(db, "new db contents".into())]),
            _ => assert_bytes(&[(db, "fake db target".into())]),
        }
    }
}

#[test]
fn cleanup_refuses_without_python_or_safe_operations() {
    for missing in [false, true] {
        let tmp = Sandbox::new();
        let root = tmp.join("root");
        let fixtures = fixtures(&root, "target");
        let mut cmd = cleanup(&root, &["target"]);
        let message = if missing {
            fs::create_dir(tmp.join("empty")).unwrap();
            cmd.env("PATH", tmp.join("empty"));
            "python3 unavailable"
        } else {
            write(&tmp.join("python/sitecustomize.py"), "import os\nos.supports_fd.discard(os.listdir)\n");
            cmd.env("PYTHONPATH", tmp.join("python"));
            "safe file operations are unavailable"
        };
        let output = cmd.output().unwrap();
        refused(&output);
        assert!(!output.status.success() && String::from_utf8_lossy(&output.stderr).contains(message), "{output:?}");
        assert_bytes(&fixtures);
    }
}

fn clone_source(root: &Path, brain: bool) {
    fs::create_dir_all(root.join("conversations")).unwrap();
    let output = Command::new("sqlite3")
        .arg(root.join("conversations/source.db"))
        .arg("CREATE TABLE trajectory_meta (cascade_id text); INSERT INTO trajectory_meta VALUES ('source');")
        .output().unwrap();
    assert!(output.status.success(), "{output:?}");
    if brain {
        write(&root.join("brain/source/reply"), "source reply");
    }
}

#[test]
fn rollback_preserves_preexisting_destinations() {
    for part in ["file", "empty-file", "wal", "shm", "brain"] {
        let tmp = Sandbox::new();
        let root = tmp.join("root");
        clone_source(&root, part != "brain");
        let db = root.join("conversations/target.db");
        let (path, text) = match part {
            "file" => (db.clone(), "existing db"),
            "empty-file" => (db.clone(), ""),
            "wal" => (root.join("conversations/target.db-wal"), "existing wal"),
            "shm" => (root.join("conversations/target.db-shm"), "existing shm"),
            _ => (root.join("brain/target/reply"), "existing brain"),
        };
        write(&path, text);
        let output = shell(clone_script(&root.to_string_lossy(), "source", "target")).output().unwrap();
        assert!(!output.status.success() && !String::from_utf8_lossy(&output.stdout).contains(CLONE_OK), "{output:?}");
        assert_bytes(&[(path, text.into())]);
        if part != "file" && part != "empty-file" {
            absent(&db);
        }
    }
}

#[test]
fn rollback_only_removes_owned_artifacts() {
    for mode in ["ordinary", "file-replaced", "brain-replaced", "parent-linked"] {
        let tmp = Sandbox::new();
        let (root, outside) = (tmp.join("root"), tmp.join("outside"));
        clone_source(&root, true);
        let kept = fixtures(&outside, "target");
        let db = root.join("conversations/target.db");
        let brain = root.join("brain/target");
        let on_copy = match mode {
            "ordinary" => r#"printf partial > "$AGY_TEST_BRAIN/reply""#,
            "file-replaced" => r#"mv "$AGY_TEST_DB" "$AGY_TEST_DB.own"
printf replacement > "$AGY_TEST_DB""#,
            "brain-replaced" => r#"mv "$AGY_TEST_BRAIN" "$AGY_TEST_BRAIN-own"
mkdir "$AGY_TEST_BRAIN"
printf replacement > "$AGY_TEST_BRAIN/reply""#,
            _ => r#"dir=${AGY_TEST_DB%/*}
mv "$dir" "$dir-old"
ln -s "$AGY_TEST_OUTSIDE/conversations" "$dir""#,
        };
        let cp = tmp.join("bin/cp");
        write(&cp, &format!("#!/bin/sh\nset -e\n{on_copy}\nexit 37\n"));
        fs::set_permissions(&cp, fs::Permissions::from_mode(0o700)).unwrap();
        let mut bins = vec![tmp.join("bin")];
        if let Some(path) = std::env::var_os("PATH") {
            bins.extend(std::env::split_paths(&path));
        }
        let output = shell(clone_script(&root.to_string_lossy(), "source", "target"))
            .env("PATH", std::env::join_paths(bins).unwrap())
            .env("AGY_TEST_DB", &db)
            .env("AGY_TEST_BRAIN", &brain)
            .env("AGY_TEST_OUTSIDE", &outside)
            .output().unwrap();
        assert_eq!(output.status.code(), Some(37), "{output:?}");
        assert!(output.stdout.is_empty(), "{output:?}");
        match mode {
            "ordinary" => {
                absent(&db);
                absent(&brain);
            }
            "file-replaced" => assert_bytes(&[(db, "replacement".into())]),
            "brain-replaced" => assert_bytes(&[(brain.join("reply"), "replacement".into())]),
            _ => {}
        }
        assert_bytes(&kept);
    }
}

const BRAIN_RESERVATION_RACE: &str = r#"
import os, sys
def race(event, args):
    if event != "os.mkdir" or args[0] != "target" or args[2] < 0:
        return
    path = os.environ["AGY_TEST_BRAIN_TARGET"]
    os.mkdir(path)
    with open(os.path.join(path, "other-reply"), "w") as file:
        file.write("existing brain")
sys.addaudithook(race)
"#;

#[test]
fn rollback_leaves_a_brain_created_by_someone_else() {
    let tmp = Sandbox::new();
    let root = tmp.join("root");
    clone_source(&root, true);
    let brain = root.join("brain/target");
    write(&tmp.join("python/sitecustomize.py"), BRAIN_RESERVATION_RACE);
    let output = shell(clone_script(&root.to_string_lossy(), "source", "target"))
        .env("PYTHONPATH", tmp.join("python"))
        .env("AGY_TEST_BRAIN_TARGET", &brain)
        .output().unwrap();
    assert!(!output.status.success() && output.stdout.is_empty(), "{output:?}");
    absent(&root.join("conversations/target.db"));
    assert_bytes(&[(brain.join("other-reply"), "existing brain".into())]);
}
