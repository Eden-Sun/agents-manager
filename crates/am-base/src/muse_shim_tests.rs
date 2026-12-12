use super::*;
use crate::muse_hook::{hook_args, hooks_config};
use crate::test_dirs::{scratch_dir, write_exec};
use serde_json::Value;
use std::process::{Command, Output};

const REAL: &str = "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done\nexit 7\n";

struct Env {
    root: PathBuf,
    bot_dir: PathBuf,
}

impl Env {
    fn new() -> Env {
        let root = scratch_dir("am-muse-shim");
        let bot_dir = root.join("data/bots/01SELF");
        install_local(&bot_dir).unwrap();
        std::fs::create_dir_all(root.join("real dir")).unwrap();
        write_exec(root.join("real dir/muse"), REAL);
        Env { root, bot_dir }
    }

    fn run_on(&self, path: &str, args: &[String]) -> Output {
        crate::exec_retry::output(Command::new(self.bot_dir.join("bin/muse")).args(args).env("PATH", path)).unwrap()
    }

    fn path(&self) -> String {
        let own = self.bot_dir.join("bin");
        format!("{}:{}:{}:/usr/bin:/bin", own.display(), own.display(), self.root.join("real dir").display())
    }

    fn run(&self, args: &[String]) -> Output {
        self.run_on(&self.path(), args)
    }

    fn launch(&self, pane: &[(&str, &str)]) -> Output {
        let file = self.bot_dir.join(HOOKS_FILE);
        std::fs::write(&file, "{\"Stop\":[]}").unwrap();
        let mut cmd = Command::new(self.bot_dir.join("bin/muse"));
        cmd.args(hook_args(&file.to_string_lossy())).env_clear().env("PATH", self.path()).envs(pane.iter().copied());
        crate::exec_retry::output(&mut cmd).unwrap()
    }

    fn run_file(&self, run: &str) -> PathBuf {
        PathBuf::from(run_env_path(&self.bot_dir.to_string_lossy(), run).unwrap())
    }
}

fn lines(out: &Output) -> Vec<String> {
    String::from_utf8(out.stdout.clone()).unwrap().lines().map(str::to_string).collect()
}

fn strings(args: &[&str]) -> Vec<String> {
    args.iter().map(|a| a.to_string()).collect()
}

#[test]
fn the_marker_becomes_the_whole_hooks_file_and_every_other_argument_is_untouched() {
    let e = Env::new();
    let file = e.bot_dir.join(HOOKS_FILE);
    let want = hooks_config("'/opt/a b/agents-managerd' hook muse --bot 01SELF", true);
    std::fs::write(&file, want.to_string()).unwrap();
    let mut args = strings(&["--trust-workspace", "-c", "tui.hud.quota=true"]);
    args.extend(hook_args(&file.to_string_lossy()));
    args.extend(strings(&["", "a b", "$HOME", "it's", "hooks=@/not/after/dash-c", "resume", "sid"]));

    let out = e.run(&args);

    assert_eq!(out.status.code(), Some(7), "{out:?}");
    let got = lines(&out);
    let at = got.iter().position(|a| a.starts_with("hooks={")).unwrap();
    assert_eq!(serde_json::from_str::<Value>(got[at].strip_prefix("hooks=").unwrap()).unwrap(), want);
    let mut rest = got;
    rest[at] = args[at].clone();
    assert_eq!(rest, args);
}

#[test]
fn without_the_marker_nothing_is_added() {
    let e = Env::new();
    std::fs::write(e.bot_dir.join(HOOKS_FILE), "{\"Stop\":[]}").unwrap();
    let args = strings(&["-c", "hooks={\"a\":1}", "--version"]);
    assert_eq!(lines(&e.run(&args)), args);
    assert!(lines(&e.run(&[])).is_empty());
}

#[test]
fn an_unreadable_hooks_file_starts_muse_without_hooks_and_says_so() {
    let e = Env::new();
    let out = e.run(&hook_args(&e.bot_dir.join(HOOKS_FILE).to_string_lossy()));
    assert_eq!(lines(&out), ["-c", "hooks={}"]);
    assert!(String::from_utf8_lossy(&out.stderr).contains(HOOKS_FILE), "{out:?}");
}

#[test]
fn it_never_runs_itself_or_another_bots_shim() {
    let e = Env::new();
    let other = install_local(&e.root.join("data/bots/01OTHER")).unwrap();
    let link = e.root.join("link");
    std::os::unix::fs::symlink(e.bot_dir.join("bin"), &link).unwrap();
    let shims = format!("{}:{}:{}/", link.display(), other.display(), e.bot_dir.join("bin").display());

    let found = e.run_on(&format!("{shims}:{}:/usr/bin:/bin", e.root.join("real dir").display()), &strings(&["x"]));
    assert_eq!((found.status.code(), lines(&found)), (Some(7), strings(&["x"])), "{found:?}");

    let missing = e.run_on(&format!("{shims}:/usr/bin:/bin"), &strings(&["x"]));
    assert_eq!(missing.status.code(), Some(127), "{missing:?}");
    assert!(missing.stdout.is_empty());
}

#[test]
fn each_launch_leaves_the_pane_variables_in_a_private_file_of_its_own_run() {
    use std::os::unix::fs::PermissionsExt as _;
    let e = Env::new();
    let token = "s3 cr$et`x`";
    let out = e.launch(&[
        ("AM_RUN_ID", "01RUNA"),
        ("AM_HOOK_TOKEN", token),
        ("AM_BOT_ID", "01SELF"),
        ("AM_PORT", "7788"),
        ("HERDR_PANE_ID", "w1:p2"),
        ("XDG_DATA_HOME", "/data home"),
        ("AM_DAEMON_URL", "http://a\nAM_RUN_ID=forged"),
        ("SOMETHING_ELSE", "x"),
    ]);
    assert_eq!(lines(&out), ["-c", "hooks={\"Stop\":[]}"], "{out:?}");
    assert!(!String::from_utf8_lossy(&out.stderr).contains(token), "{out:?}");
    let file = e.run_file("01RUNA");
    let first = std::fs::read_to_string(&file).unwrap();
    assert_eq!(first, format!("AM_HOOK_TOKEN={token}\nAM_BOT_ID=01SELF\nAM_RUN_ID=01RUNA\nAM_PORT=7788\nHERDR_PANE_ID=w1:p2\nXDG_DATA_HOME=/data home\n"));
    assert_eq!(std::fs::metadata(&file).unwrap().permissions().mode() & 0o777, 0o600);
    assert_eq!(std::fs::metadata(file.parent().unwrap()).unwrap().permissions().mode() & 0o777, 0o700);

    e.launch(&[("AM_RUN_ID", "01RUNB"), ("AM_HOOK_TOKEN", "new")]);
    assert_eq!(std::fs::read_to_string(&file).unwrap(), first, "舊行程的檔案不准換成新 run 的值");
    assert!(std::fs::read_to_string(e.run_file("01RUNB")).unwrap().contains("AM_HOOK_TOKEN=new\n"));

    e.launch(&[("AM_RUN_ID", "01RUNA"), ("AM_HOOK_TOKEN", "again")]);
    assert_eq!(std::fs::read_to_string(&file).unwrap(), "AM_HOOK_TOKEN=again\nAM_RUN_ID=01RUNA\n");
}

#[test]
fn only_the_latest_run_files_are_kept() {
    let e = Env::new();
    for (i, run) in ["01A", "01B", "01C", "01D", "01E"].into_iter().enumerate() {
        e.launch(&[("AM_RUN_ID", run), ("AM_HOOK_TOKEN", "t")]);
        let at = std::time::SystemTime::UNIX_EPOCH + std::time::Duration::from_secs(1_000_000 + i as u64 * 60);
        std::fs::File::options().write(true).open(e.run_file(run)).unwrap().set_modified(at).unwrap();
    }
    let mut left: Vec<String> = std::fs::read_dir(e.bot_dir.join(RUN_ENV_DIR)).unwrap().map(|f| f.unwrap().file_name().into_string().unwrap()).collect();
    left.sort();
    assert_eq!(left, ["01C", "01D", "01E"]);
}

#[test]
fn a_child_agent_gets_neither_the_hooks_nor_a_credential_file() {
    let e = Env::new();
    let out = e.launch(&[("AM_CHILD_OF", "01SELF"), ("AM_RUN_ID", "01RUNA"), ("AM_HOOK_TOKEN", "parent")]);
    assert_eq!(lines(&out), ["-c", "hooks={}"]);
    assert!(!e.bot_dir.join(RUN_ENV_DIR).exists());
}

#[test]
fn a_run_id_that_is_not_a_plain_name_never_becomes_a_path() {
    let e = Env::new();
    for bad in ["", "../x", "a/b", "a b", "."] {
        assert!(run_env_path("/d/bots/b", bad).is_err(), "{bad}");
    }
    let out = e.launch(&[("AM_RUN_ID", "../../escape"), ("AM_HOOK_TOKEN", "t")]);
    assert_eq!(lines(&out), ["-c", "hooks={\"Stop\":[]}"]);
    assert!(!e.bot_dir.join(RUN_ENV_DIR).exists());
    assert!(String::from_utf8_lossy(&out.stderr).contains("spool"), "{out:?}");
}
