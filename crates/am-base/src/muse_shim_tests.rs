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

    fn run(&self, args: &[String]) -> Output {
        let own = self.bot_dir.join("bin");
        self.run_on(&format!("{}:{}:{}:/usr/bin:/bin", own.display(), own.display(), self.root.join("real dir").display()), args)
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
