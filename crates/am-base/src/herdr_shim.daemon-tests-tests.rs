
    //! Runs the real script against a fake `herdr` that prints argv one per line.
    use std::path::Path;
    use std::process::Command;

    /// 剛寫好的腳本立刻 exec 可能撞上 `ETXTBSY`（issue #189）：共用 [`crate::exec_retry`]，遇到才重試。
    fn output_retrying(cmd: &mut Command) -> std::process::Output {
        crate::exec_retry::output(cmd).unwrap()
    }

    /// 寫一支測試用腳本（`body` 接在 `#!/bin/sh` 之後）並確定它已經可以被 exec：見 [`crate::testing::write_exec`]。
    fn write_script(path: &Path, body: &str) {
        crate::testing::write_exec(path, format!("#!/bin/sh\n{body}"))
    }

    struct Sandbox {
        dir: std::path::PathBuf,
    }

    impl Drop for Sandbox {
        fn drop(&mut self) {
            let _ = std::fs::remove_dir_all(&self.dir);
        }
    }

    impl Sandbox {
        fn new() -> Self {
            let dir = crate::testing::track(std::env::temp_dir().join(format!("am-shim-{}", crate::db::ulid())));
            std::fs::create_dir_all(&dir).unwrap();
            super::install_local(&dir).unwrap();
            let fake = dir.join("real");
            std::fs::create_dir_all(&fake).unwrap();
            write_script(
                &fake.join("herdr"),
                "if [ -n \"${AM_TEST_CALL_LOG:-}\" ]; then printf '%s %s\\n' \"$1\" \"$2\" >> \"$AM_TEST_CALL_LOG\"; fi\n\
                 if [ \"$1\" = agent ] && [ \"$2\" = get ]; then\n\
                   case \" ${AM_TEST_AGENTS:-} \" in *\" $3 \"*) printf '{\"result\":{\"agent\":{\"pane_id\":\"%s\"}}}\\n' \"$3\"; exit 0 ;; esac\n\
                   [ \"${AM_TEST_START_LOOKUP:-}\" != missing ] || exit 1\n\
                   if [ -f \"$TMPDIR/started-$3\" ]; then\n\
                     p=$(cat \"$TMPDIR/started-$3\"); [ \"${AM_TEST_START_LOOKUP:-}\" != wrong-pane ] || p=w9:p9\n\
                     printf '{\"result\":{\"agent\":{\"pane_id\":\"%s\"}}}\\n' \"$p\"; exit 0\n\
                   fi\n\
                   exit 1\n\
                 fi\n\
                 if [ \"$1 $2\" = 'integration install' ]; then\n\
                   printf '%s\\n' \"$CLAUDE_CONFIG_DIR\" >> \"${AM_TEST_INSTALL_LOG:-/dev/null}\"\n\
                   [ -z \"${AM_TEST_INSTALL_FAIL:-}\" ] || exit 1\n\
                   printf '{\"hooks\":{\"SessionStart\":[{\"hooks\":[{\"command\":\"bash herdr-agent-state.sh session\"}]}]}}' > \"$CLAUDE_CONFIG_DIR/settings.json\"\n\
                   exit 0\n\
                 fi\n\
                 if [ \"$1\" = pane ] && [ \"$2\" = get ]; then\n\
                   [ -n \"${AM_TEST_PANE_JSON:-}\" ] || exit 1\n\
                   printf '%s\\n' \"$AM_TEST_PANE_JSON\"; exit 0\n\
                 fi\n\
                 if [ -n \"${AM_TEST_CREATE_JSON:-}\" ] && [ \"$1\" != agent ]; then printf '%s\\n' \"$AM_TEST_CREATE_JSON\"; exit 0; fi\n\
                 if [ \"$1\" = pane ] && [ \"$2\" = send-text ]; then\n\
                   { for a in \"$@\"; do printf '%s\\n' \"$a\"; done; printf -- '---\\n'; } >> \"${AM_TEST_SENDTEXT_LOG:-/dev/null}\"\n\
                   exit 0\n\
                 fi\n\
                 if [ \"$1\" = agent ] && [ \"$2\" = start ]; then\n\
                   for a in \"$@\"; do\n\
                     if [ \"$(printf '%s' \"$a\" | LC_ALL=C tr -d '\\000-\\037\\177')\" != \"$a\" ]; then\n\
                       printf '{\"error\":{\"code\":\"invalid_agent_argument\"}}\\n' >&2; exit 1\n\
                     fi\n\
                   done\n\
                 fi\n\
                 if [ -n \"${AM_TEST_SIGNAL_PARENT:-}\" ]; then\n\
                   # INT 要送給 shim 本身：`$(…)` 裡的 herdr，$PPID 只是 command substitution 的子 shell。dash 下子 shell 被 INT 立刻死、shim 也跟著走；\n\
                   # macOS 的 bash 3.2 會等前景子行程（這個假 herdr）結束，它正常結束就把待處理的 INT 吞掉（#1964）。所以沿著祖先，把每個仍是這次 `agent start` 的行程都送一次。\n\
                   p=$PPID\n\
                   while [ -n \"$p\" ] && [ \"$p\" -gt 1 ]; do\n\
                     c=$(ps -o command= -p \"$p\" 2>/dev/null)\n\
                     case \"$c\" in *'agent start'*) kill -INT \"$p\"; p=$(ps -o ppid= -p \"$p\" 2>/dev/null | tr -d ' ') ;; *) break ;; esac\n\
                   done\n\
                   sleep 2; exit 1\n\
                 fi\n\
                 if [ \"$1 $2\" = 'agent start' ]; then\n\
                   prev=; name=; pane=\n\
                   for a in \"$@\"; do\n\
                     case \"$a\" in agent|start) continue ;; --) break ;; esac\n\
                     case \"$prev\" in --pane) pane=$a ;; --kind|--timeout) : ;; *) case \"$a\" in --pane=*) pane=${a#--pane=} ;; -*) : ;; *) [ -n \"$name\" ] || name=$a ;; esac ;; esac\n\
                     prev=$a\n\
                   done\n\
                   printf '%s' \"$pane\" > \"$TMPDIR/started-$name.$$\"; mv \"$TMPDIR/started-$name.$$\" \"$TMPDIR/started-$name\"\n\
                 fi\n\
                 for a in \"$@\"; do printf '%s\\n' \"$a\"; done\n\
                 [ -z \"${AM_TEST_HERDR_RC:-}\" ] || exit \"$AM_TEST_HERDR_RC\"\n",
            );
            write_script(
                &fake.join("curl"),
                "case \"$*\" in\n\
                   */api/pane-authorize*) printf '{\"allowed\":true,\"pane_id\":\"w1:p9\"}\\n200'; exit 0 ;;\n\
                   */api/spawn-authority*) printf '200'; exit 0 ;;\n\
                   */relay/spawn/begin*) printf '{\"permit_id\":\"test-permit\",\"spawn_id\":\"test-spawn\",\"child_token\":\"test-child-token\"}\\n200'; exit 0 ;;\n\
                   */relay/spawn/finish*) printf '{\"registered\":true}\\n200'; exit 0 ;;\n\
                   */relay/spawn/abort*) printf '{\"released\":true}\\n200'; exit 0 ;;\n\
                   *) exit 7 ;;\n\
                 esac\n",
            );
            Sandbox { dir }
        }

        fn run(&self, env: &[(&str, &str)], args: &[&str]) -> (Vec<String>, String) {
            let (out, err, _) = self.run_full(env, args);
            (out, err)
        }

        /// 假 curl（`real/curl`）：本體是 `body`。shim 的 `-w '\n%{http_code}'` 要靠它自己補狀態碼。
        fn install_fake_curl(&self, body: &str) {
            write_script(&self.dir.join("real").join("curl"), &format!("{body}\n"));
        }

        /// 同 [`Sandbox::run`]，另外回 shim 的結束碼。
        /// `pane send-text` 那一次呼叫（#389）：`(pane, 送進去的文字)`。env 補送一律只有一次呼叫。
        fn sent_text(&self) -> (String, String) {
            let sent = std::fs::read_to_string(self.dir.join("sendtext.log")).unwrap_or_default();
            let calls: Vec<&str> = sent.split("---\n").filter(|c| !c.trim().is_empty()).collect();
            assert_eq!(calls.len(), 1, "只補一次：{sent}");
            let lines: Vec<&str> = calls[0].lines().collect();
            assert_eq!(&lines[..2], ["pane", "send-text"], "{lines:?}");
            (lines[2].to_string(), lines[3..].join("\n"))
        }

        /// 只送一行 ` . '<檔>' && rm -f '<檔>'`，回暫存檔內容（檔案模式要是 0600）。
        fn sourced_env(&self) -> (String, String) {
            use std::os::unix::fs::PermissionsExt;
            let (pane, text) = self.sent_text();
            assert!(text.starts_with(" . '") && text.ends_with("\n") && text.matches('\n').count() == 1, "只送一行 source：{text:?}");
            let file = text.trim_end().strip_prefix(" . '").unwrap().split("' && rm -f '").next().unwrap().to_string();
            assert_eq!(text, format!(" . '{file}' && rm -f '{file}'\n"), "{text:?}");
            assert_eq!(std::fs::metadata(&file).unwrap().permissions().mode() & 0o777, 0o600, "暫存檔要 0600");
            (pane, std::fs::read_to_string(&file).unwrap())
        }

        fn run_full(&self, env: &[(&str, &str)], args: &[&str]) -> (Vec<String>, String, i32) {
            self.run_with_path(None, None, env, args)
        }

        /// 指定用哪個 shell 跑 shim（macOS 的 `/bin/sh`、`/bin/bash` 是 3.2，另有 `/bin/dash`）；`None` 照 shebang。
        fn run_in(&self, shell: Option<&str>, env: &[(&str, &str)], args: &[&str]) -> (Vec<String>, String, i32) {
            self.run_with_path(shell, None, env, args)
        }

        fn run_with_path(&self, shell: Option<&str>, path: Option<String>, env: &[(&str, &str)], args: &[&str]) -> (Vec<String>, String, i32) {
            let mut cmd = match shell {
                Some(sh) => {
                    let mut c = Command::new(sh);
                    c.arg(self.dir.join("bin/herdr"));
                    c
                }
                None => Command::new(self.dir.join("bin/herdr")),
            };
            let path = path.unwrap_or_else(|| {
                format!(
                    "{}:{}:/usr/bin:/bin",
                    self.dir.join("bin").display(),
                    self.dir.join("real").display()
                )
            });
            cmd.env("PATH", path).args(args);
            for (key, _) in std::env::vars() {
                if key.starts_with("AM_") {
                    cmd.env_remove(key);
                }
            }
            cmd.env_remove("HERDR_PANE_ID");
            cmd.env("TMPDIR", &self.dir);
            cmd.env("HOME", &self.dir);
            if args.starts_with(&["agent", "start"]) && env.iter().any(|(k, _)| *k == "AM_BOT_ID")
                && !env.iter().any(|(k, _)| matches!(*k, "AM_PORT" | "AM_DAEMON_URL" | "AM_TEST_NO_DAEMON")) {
                cmd.env("AM_DAEMON_URL", "http://daemon:7788").env("AM_BOT_TOKEN", "test-token");
            }
            for (k, v) in env {
                cmd.env(k, v);
            }
            unsafe {
                use std::os::unix::process::CommandExt as _;
                cmd.pre_exec(|| {
                    libc::signal(libc::SIGINT, libc::SIG_DFL);
                    libc::signal(libc::SIGTERM, libc::SIG_DFL);
                    Ok(())
                });
            }
            let out = output_retrying(&mut cmd);
            let stdout = String::from_utf8_lossy(&out.stdout).lines().map(String::from).collect();
            (stdout, String::from_utf8_lossy(&out.stderr).into_owned(), out.status.code().unwrap_or(-1))
        }
    }

    #[test]
    fn macos_local_expect_result_uses_remote_daemon_without_direct_herdr_prompt() {
        let s = Sandbox::new();
        let calls = s.dir.join("curl-args");
        s.install_fake_curl(&format!(r#"printf '%s\n' "$*" >> '{}'
case "$*" in
  */api/relay/resolve*) sleep 1; printf '{{"to_bot_id":"target","to_run_id":null,"to_agent":null}}\n200' ;;
  */api/bots/target/prompt*) printf '{{"request_id":"request-123"}}\n200' ;;
  *) exit 1 ;;
esac"#, calls.display()));
        let log = s.dir.join("herdr-calls");
        let env = [("AM_BOT_ID", "sender"), ("AM_BOT_TOKEN", "token"), ("AM_DAEMON_URL", "http://daemon:7788"), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
        let (out, err, rc) = s.run_full(&env, &["agent", "prompt", "bot:target", "--expect-result", "--request-id", "stable", "--track", "ticket-42", "--timeout", "5000", "hello"]);
        assert_eq!(rc, 0, "{err}");
        assert_eq!(out, ["request_id=request-123"]);
        let calls = std::fs::read_to_string(calls).unwrap();
        assert!(calls.contains("http://daemon:7788/api/relay/resolve"));
        assert!(calls.contains("http://daemon:7788/api/bots/target/prompt"));
        assert!(calls.contains("stable") && calls.contains("expect_result") && calls.contains("ticket-42"));
        let timeouts: Vec<f64> = calls.lines().map(|line| line.split("--max-time ").nth(1).unwrap().split_whitespace().next().unwrap().parse().unwrap()).collect();
        assert_eq!(timeouts.len(), 2);
        assert!(timeouts.iter().all(|t| *t > 0.0 && *t <= 5.0), "{timeouts:?}");
        assert!(timeouts[1] < timeouts[0] - 0.5, "resolution must consume the same deadline: {timeouts:?}");
        assert!(!std::fs::read_to_string(log).unwrap_or_default().contains("agent prompt"));
    }

    /// §6.5e：`--purpose` 是我們自己的旗標，不轉給 herdr；`tab create` 沒指定 workspace 時補專案的。
    #[test]
    fn pane_creation_strips_our_purpose_flag_and_defaults_the_workspace() {
        let s = Sandbox::new();
        let (out, _) = s.run(
            &[("AM_WORKSPACE_ID", "w1HJ"), ("AM_PROJECT_ID", "proj-1")],
            &["tab", "create", "--cwd", "/tmp", "--purpose", "dev-server"],
        );
        assert!(!out.iter().any(|a| a == "--purpose" || a == "dev-server"), "herdr 不認得這個旗標：{out:?}");
        assert!(out.windows(2).any(|w| w[0] == "--workspace" && w[1] == "w1HJ"), "{out:?}");
        assert!(out.windows(2).any(|w| w[0] == "--env" && w[1] == "AM_PROJECT_ID=proj-1"), "{out:?}");

        let (out, _) = s.run(
            &[("AM_WORKSPACE_ID", "w1HJ")],
            &["tab", "create", "--workspace", "w168", "--purpose=shell"],
        );
        assert_eq!(out.iter().filter(|a| *a == "--workspace").count(), 1, "{out:?}");
        assert!(out.iter().any(|a| a == "w168"), "{out:?}");
        assert!(!out.iter().any(|a| a.starts_with("--purpose")), "{out:?}");

        let (out, _) = s.run(&[("AM_WORKSPACE_ID", "w1HJ")], &["pane", "split", "--pane", "w168:p1"]);
        assert!(!out.iter().any(|a| a == "--workspace"), "{out:?}");
    }

    /// review 2026-09-16 core 7：AM_WORKSPACE_ID 是 daemon 在決定 workspace 之前算的——第一次啟動／herdr 重開後沒有，
    /// 舊映射失效時是死掉的 id。`tab create` 先問 herdr 母 pane 現在在哪，問不到才用它；子 pane 繼承實際落點。
    #[test]
    fn a_new_tab_lands_in_the_parent_panes_live_workspace() {
        let s = Sandbox::new();
        let parent = r#"{"id":"cli:pane:get","result":{"pane":{"agent":"claude","cwd":"/p","pane_id":"w5:p1","tab_id":"w5:t1","workspace_id": "w5"},"type":"pane_info"}}"#;
        for stale in [&[][..], &[("AM_WORKSPACE_ID", "w1DEAD")][..]] {
            let mut env = vec![("HERDR_PANE_ID", "w5:p1"), ("AM_TEST_PANE_JSON", parent)];
            env.extend_from_slice(stale);
            let (out, _) = s.run(&env, &["tab", "create", "--cwd", "/tmp"]);
            assert!(out.windows(2).any(|w| w[0] == "--workspace" && w[1] == "w5"), "{stale:?} → {out:?}");
            assert_eq!(out.iter().filter(|a| *a == "--workspace").count(), 1, "{out:?}");
            assert_eq!(env_values(&out, "AM_WORKSPACE_ID"), vec!["w5".to_string()], "子 pane 繼承實際落點：{out:?}");
        }
        let (out, _) = s.run(&[("HERDR_PANE_ID", "w5:p1"), ("AM_WORKSPACE_ID", "w1HJ")], &["tab", "create"]);
        assert!(out.windows(2).any(|w| w[0] == "--workspace" && w[1] == "w1HJ"), "{out:?}");
    }

    /// 沒把握 2（review 2026-09-16）：用途回報取「herdr 輸出裡第一個 pane_id」。herdr 0.8.2 的 tab_created 只有
    /// `root_pane` 帶 pane_id（TabInfo 沒有），所以第一個就是新開的那顆；冒號後面有空白也要認得。
    #[test]
    fn the_purpose_is_reported_for_the_pane_that_was_just_created() {
        let s = Sandbox::new();
        let fake_curl = s.dir.join("real").join("curl");
        let log = s.dir.join("curl.log");
        write_script(
            &fake_curl,
            &format!(
                "printf '%s\\n' \"$@\" >> '{}'\n\
                 case \"$*\" in\n\
                   */api/spawn-authority*) printf '200'; exit 0 ;;\n\
                   */relay/spawn/begin*) printf '{{\"permit_id\":\"test-permit\",\"spawn_id\":\"test-spawn\",\"child_token\":\"test-child-token\"}}\\n200'; exit 0 ;;\n\
                   */relay/spawn/finish*) printf '{{\"registered\":true}}\\n200'; exit 0 ;;\n\
                 esac\n",
                log.display()
            ),
        );
        let created = r#"{"id":"cli:tab:create","result":{"root_pane":{"agent":null,"pane_id": "w5:p9","tab_id":"w5:t4","workspace_id":"w5"},"tab":{"label":"sh","tab_id":"w5:t4","workspace_id":"w5"},"type":"tab_created"}}"#;
        let env = [("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "1"), ("AM_TEST_CREATE_JSON", created)];
        let (out, _) = s.run(&env, &["tab", "create", "--workspace", "w5", "--purpose", "dev-server"]);
        assert_eq!(out, [created.to_string()], "herdr 的輸出原樣印出");
        let sent = std::fs::read_to_string(&log).unwrap();
        assert!(sent.lines().any(|l| l == "pane_id=w5:p9"), "{sent}");
        assert!(sent.lines().any(|l| l == "purpose=dev-server"), "{sent}");
    }

    #[test]
    fn a_refused_spawn_gate_never_invokes_herdr() {
        let s = Sandbox::new();
        s.install_fake_curl("printf '{\"reason\":\"credential_rotation_pending\"}\\n409");
        let created = r#"{"id":"pane.created","result":{"pane":{"pane_id":"w1:p-child"}}}"#;
        let env = [
            ("AM_BOT_ID", "b1"),
            ("AM_HOOK_TOKEN", "tok"),
            ("AM_PORT", "7788"),
            ("AM_TEST_CREATE_JSON", created),
        ];
        let (out, err, rc) = s.run_full(&env, &["pane", "split", "--pane", "w1:p-parent"]);
        assert!(out.is_empty(), "herdr must not run when the gate refuses: {out:?} {err}");
        assert_eq!(rc, 75, "a closed gate is an explicit retryable refusal: {err}");
        assert!(err.contains("沒有建立子 pane"), "{err}");
    }

    /// 使用者 2026-10-04：`agent list` 後面附上子 agent 的 cache 狀態（stderr），stdout 與 exit code 照 herdr。
    #[test]
    fn agent_list_appends_the_childrens_cache_state_on_stderr() {
        let s = Sandbox::new();
        s.install_fake_curl("case \"$*\" in *relay/kids*) printf 'agents-manager: cache\\n  p-a  idle  cache 熱\\n' ;; *) exit 7 ;; esac");
        let env = [("AM_BOT_ID", "b1"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_TEST_HERDR_RC", "3")];
        let (out, err, rc) = s.run_full(&env, &["agent", "list"]);
        assert_eq!(out, ["agent", "list"], "herdr 的輸出原封不動：{err}");
        assert_eq!(rc, 3, "exit code 照 herdr");
        assert!(err.contains("p-a  idle  cache 熱"), "{err}");

        let (_, err, _) = s.run_full(&[("AM_CHILD_OF", "p"), env[0], env[1], env[2]], &["agent", "list"]);
        assert!(!err.contains("cache"), "{err}");
        s.install_fake_curl("exit 7");
        let (out, err, rc) = s.run_full(&env[..3], &["agent", "list"]);
        assert_eq!((out.len(), rc, err.as_str()), (2, 0, ""));
    }

    /// §6.5f：子 pane 寫的檔案也要落在母 bot 的 outbox，使用者才在同一個地方看得到。
    #[test]
    fn a_child_pane_inherits_the_outbox() {
        let s = Sandbox::new();
        let outbox = [("AM_OUTBOX", "/data/outbox/B1")];
        for argv in [&["pane", "split", "--pane", "w168:p1"][..], &["tab", "create", "--cwd", "/tmp"][..]] {
            let (out, _) = s.run(&outbox, argv);
            assert!(out.windows(2).any(|w| w[0] == "--env" && w[1] == "AM_OUTBOX=/data/outbox/B1"), "{argv:?} → {out:?}");
        }
        let (out, _) = s.run(&[], &["pane", "split", "--pane", "w168:p1"]);
        assert!(!out.iter().any(|a| a.starts_with("AM_OUTBOX=")), "母 pane 沒有就不帶：{out:?}");
    }

    /// issue #138：cargo shim 要把 check／test／clippy 轉到外部編譯主機，pane 裡得有 `AM_DAEMON_EXE` 與
    /// `AM_CONFIG_PATH`。daemon 起 bot 時會注入（`pane_env`），但 herdr 的 pane 是 **server** 生的、不繼承
    /// 呼叫端 shell，所以父 bot 用 `pane split`／`tab create` 開子 pane 時只有傳遞清單裡的 key 到得了——
    /// 這兩個當初（#104）沒進清單，於是每一個子 agent 的 cargo 都留在本機，沒有任何提示。
    #[test]
    fn a_child_pane_inherits_the_cargo_offload_helper_paths() {
        let s = Sandbox::new();
        let helper = [("AM_DAEMON_EXE", "/opt/am/agents-managerd"), ("AM_CONFIG_PATH", "/home/u/.config/agents-manager/config.toml")];
        for argv in [
            &["pane", "split", "--pane", "w168:p1"][..],
            &["pane", "new", "--cwd", "/tmp"][..],
            &["tab", "create", "--cwd", "/tmp"][..],
            &["workspace", "create", "--cwd", "/tmp"][..],
        ] {
            let (out, _) = s.run(&helper, argv);
            for (k, v) in helper {
                assert_eq!(env_values(&out, k), vec![v.to_string()], "{argv:?} 要把 {k} 傳給子 pane：{out:?}");
            }
        }
        let (out, _) = s.run(&[], &["pane", "split", "--pane", "w168:p1"]);
        assert!(env_values(&out, "AM_DAEMON_EXE").is_empty() && env_values(&out, "AM_CONFIG_PATH").is_empty(), "{out:?}");
        let (out, _) = s.run(&helper, &["pane", "split", "--pane", "w168:p1", "--env", "AM_DAEMON_EXE=/mine/agents-managerd"]);
        assert_eq!(env_values(&out, "AM_DAEMON_EXE"), vec!["/mine/agents-managerd".to_string()], "{out:?}");
        assert_eq!(env_values(&out, "AM_CONFIG_PATH"), vec![helper[1].1.to_string()], "沒自己給的那個照母 pane：{out:?}");
    }

    /// `agent start` 沒有 `--env`：重用一顆沒走過 `pane split` 的舊 pane 時，靠 send-text 補 export
    /// （issue #57）。同一份清單，所以這兩個也要補，不然那顆 pane 裡的 cargo 一樣留在本機。
    #[test]
    fn agent_start_reexports_the_cargo_offload_helper_paths_too() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_DAEMON_EXE", "/opt/am/agents-managerd"),
            ("AM_CONFIG_PATH", "/home/u/.config/agents-manager/config.toml"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        let (_, sent) = s.sourced_env();
        assert!(sent.contains("export AM_DAEMON_EXE='/opt/am/agents-managerd'"), "{sent}");
        assert!(sent.contains("export AM_CONFIG_PATH='/home/u/.config/agents-manager/config.toml'"), "{sent}");
    }

    /// #138 的根因是兩份清單各改各的：daemon 注入什麼進 pane（`lifecycle/setup.rs` 的 `env.insert`），
    /// 跟 shim 把什麼傳給子 pane（`AM_RESERVED_ENV_KEYS`＋隔離實例那兩個）。#104 加了兩個 key、只改了前者。
    /// 這條把兩邊綁在一起：daemon 注入的每一個 key，要嘛在傳遞清單裡，要嘛明列成「刻意不傳」並寫理由——
    /// 下一個新增 pane 環境變數的人不改 shim 就會在這裡紅。
    #[test]
    fn every_env_key_the_daemon_injects_reaches_child_panes_or_is_deliberately_left_out() {
        const LEFT_OUT: [(&str, &str); 5] = [
            ("CLAUDE_CODE_CHILD_SESSION", "空字串：daemon 用來洗掉它自己環境裡的 claude 標記；herdr server 開的子 pane 本來就沒有"),
            ("CLAUDECODE", "同上"),
            ("AGY_CLI_DISABLE_AUTO_UPDATE", "只給 agy bot 自己的 pane；agy 的 child agent 是第二階段（設計 #16），到時候要傳"),
            ("MUSE_NO_AUTO_UPDATE", "不照母 pane 的值傳：shim 開 muse 子 agent 時自己設（`am_reexport_env_before_start`），別的 kind 的子 agent 不需要"),
            ("AM_IDENTITIES", "只給母 pane 的 shim 查 `agent start --identity <名>`；子 agent 不能再開子 agent，不往下傳（issue #1775）"),
        ];
        let listed: Vec<&str> = super::SHIM_SH
            .lines()
            .find_map(|l| l.strip_prefix("AM_RESERVED_ENV_KEYS=\"").and_then(|r| r.strip_suffix('"')))
            .expect("shim 裡要有 AM_RESERVED_ENV_KEYS")
            .split_whitespace()
            .collect();
        let setup_src = include_str!("../../../crates/am-lifecycle/src/lifecycle/setup.rs");
        let needle = concat!("env", ".insert(\"");
        let injected: std::collections::BTreeSet<&str> = setup_src
            .match_indices(needle)
            .filter_map(|(i, _)| setup_src[i + needle.len()..].split('"').next())
            .filter(|k| k.chars().all(|c| c.is_ascii_uppercase() || c == '_'))
            .collect();
        assert!(injected.contains("AM_BOT_ID") && injected.contains("AM_DAEMON_EXE"), "解析 setup.rs 失敗：{injected:?}");
        for key in injected {
            let passed_down = listed.contains(&key) || matches!(key, "AM_INSTANCE" | "AM_DATA_DIR");
            let left_out = LEFT_OUT.iter().any(|(k, _)| *k == key);
            assert!(passed_down || left_out, "daemon 會把 {key} 注入 bot 的 pane，但 herdr shim 開子 pane 時不會傳它——加進 AM_RESERVED_ENV_KEYS，或列進 LEFT_OUT 並寫理由（issue #138）");
        }
    }

    /// claude child 的 session 靠身分目錄裡 herdr 的 SessionStart hook：缺就在 `agent start` 前補裝（先備份、只加不改）。
    fn claude_start_with_identity_dir(s: &Sandbox, settings: Option<&str>, extra: &[(&str, &str)]) -> (Vec<String>, String, std::path::PathBuf) {
        let cfg = s.dir.join("claude-cc1");
        std::fs::create_dir_all(&cfg).unwrap();
        if let Some(text) = settings {
            std::fs::write(cfg.join("settings.json"), text).unwrap();
        }
        let installs = s.dir.join("installs.log");
        let mut env = vec![
            ("AM_AGENT_NAME", "p-1"),
            ("AM_TEST_INSTALL_LOG", installs.to_str().unwrap()),
            ("CLAUDE_CONFIG_DIR", cfg.to_str().unwrap()),
        ];
        env.extend_from_slice(extra);
        let (out, err) = s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        (out, err, cfg)
    }

    #[test]
    fn a_claude_child_start_installs_the_missing_herdr_hook_after_backing_up_settings() {
        let s = Sandbox::new();
        let rtk = r#"{"hooks":{"PreToolUse":[]}}"#;
        let (out, err, cfg) = claude_start_with_identity_dir(&s, Some(rtk), &[]);
        assert!(out.starts_with(&["agent".to_string(), "start".to_string()]), "照常開 agent：{out:?}");
        assert!(err.contains("已補裝 herdr 的 SessionStart hook"), "{err}");
        assert!(std::fs::read_to_string(cfg.join("settings.json")).unwrap().contains("herdr-agent-state"));
        assert_eq!(std::fs::read_to_string(cfg.join("settings.json.am-bak-herdr")).unwrap(), rtk, "備份是原檔");
        assert_eq!(std::fs::read_to_string(s.dir.join("installs.log")).unwrap().trim(), cfg.to_str().unwrap(), "裝的是身分那個目錄");
    }

    #[test]
    fn a_claude_child_start_whose_hook_install_fails_says_so_but_still_starts() {
        let s = Sandbox::new();
        let (out, err, _) = claude_start_with_identity_dir(&s, Some("{}"), &[("AM_TEST_INSTALL_FAIL", "1")]);
        assert!(out.starts_with(&["agent".to_string(), "start".to_string()]), "{out:?}");
        assert!(err.contains("補裝失敗") && err.contains("不會有 session"), "{err}");
    }

    #[test]
    fn a_claude_child_start_leaves_a_dir_that_already_has_the_hook_alone() {
        let s = Sandbox::new();
        let (_, err, cfg) = claude_start_with_identity_dir(&s, Some(r#"{"hooks":{"SessionStart":[{"hooks":[{"command":"bash herdr-agent-state.sh session"}]}]}}"#), &[]);
        assert!(!err.contains("補裝") && !err.contains("警告"), "{err}");
        assert!(!s.dir.join("installs.log").exists() && !cfg.join("settings.json.am-bak-herdr").exists(), "冪等：沒有安裝、沒有備份");
    }

    #[test]
    fn agent_start_prefixes_the_child_name() {
        let s = Sandbox::new();
        let (out, err) =
            s.run(&[("AM_AGENT_NAME", "proj-abc123")], &["agent", "start", "review", "--kind", "claude"]);
        assert_eq!(out, ["agent", "start", "proj-abc123-review", "--kind", "claude"]);
        assert!(err.contains("proj-abc123-review"), "the rename is announced: {err}");
    }

    #[test]
    fn agent_start_prefixes_the_supplied_project_agent_name_positionally() {
        let s = Sandbox::new();
        let (out, _) = s.run(
            &[("AM_AGENT_NAME", "hub-kytpg9")],
            &["agent", "start", "hub-dgs9j9-dev", "--kind", "claude"],
        );
        assert_eq!(out, ["agent", "start", "hub-kytpg9-hub-dgs9j9-dev", "--kind", "claude"]);
    }

    /// #1952：子 agent pane 的 `$AM_AGENT_NAME` 是它自己的全名（herdr 登錄的那個），不是母 bot 的名字；
    /// `$AM_CHILD_OF` 照舊是母 bot 的 id。
    #[test]
    fn a_child_pane_gets_its_own_full_name_as_agent_name() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_BOT_ID", "b1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, _, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        assert_eq!(rc, 0, "{out:?}");
        let (_, sent) = s.sourced_env();
        assert!(sent.contains("export AM_AGENT_NAME='p-1-kid'\n"), "{sent}");
        assert!(!sent.contains("export AM_AGENT_NAME='p-1'\n"), "母 bot 的名字不能再當子 pane 的名字：{sent}");
        assert!(sent.contains("export AM_CHILD_OF='b1'\n"), "{sent}");
    }

    /// #1952：名字含怪字元（引號、`$`、`;`、空白）就整個拒絕：不 herdr agent start、不送 env 到 pane。
    #[test]
    fn a_child_name_with_shell_metacharacters_is_refused_before_anything_is_sent() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "ki'd;$x y", "--kind", "claude", "--pane", "w1:p9"]);
        assert_ne!(rc, 0, "{out:?}");
        assert!(err.contains("不允許的字元"), "{err}");
        assert!(out.is_empty(), "herdr 不該被呼叫：{out:?}");
        assert!(!log.exists(), "pane 不該收到任何東西");
    }

    /// #1952：頂層 bot 開 pane 沒有帶名字（`agent start` 沒有位置參數）時，`$AM_AGENT_NAME` 還是母 pane 自己的值。
    #[test]
    fn a_start_without_a_name_keeps_the_parent_agent_name() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        s.run(&env, &["agent", "start", "--kind", "claude", "--pane", "w1:p9"]);
        let (_, sent) = s.sourced_env();
        assert!(sent.contains("export AM_AGENT_NAME='p-1'\n"), "{sent}");
    }

    /// #1789：fork 出來的 bot 繼承了原 bot 的對話，會把子 agent 改名回原 bot 的前綴，daemon 就把它掛到原 bot 底下。
    /// A display rename cannot change the parent recorded by stable ID.
    #[test]
    fn agent_rename_does_not_treat_a_display_prefix_as_ownership() {
        let s = Sandbox::new();
        let (out, err, rc) = s.run_full(&[("AM_AGENT_NAME", "hub-bbbbbb")], &["agent", "rename", "old-name", "hub-aaaaaa-sd1"]);
        assert_eq!(rc, 0, "{err}");
        assert_eq!(out, ["agent", "rename", "old-name", "hub-aaaaaa-sd1"], "display names do not encode ownership");
    }

    #[test]
    fn agent_rename_to_own_prefix_is_forwarded() {
        let s = Sandbox::new();
        let (out, _) = s.run(&[("AM_AGENT_NAME", "hub-aaaaaa")], &["agent", "rename", "old-name", "hub-aaaaaa-sd1"]);
        assert_eq!(out, ["agent", "rename", "old-name", "hub-aaaaaa-sd1"]);
    }

    /// `--clear` 沒有新名字，不是改成別人的前綴，照舊轉發。
    #[test]
    fn agent_rename_clear_is_forwarded() {
        let s = Sandbox::new();
        let (out, _) = s.run(&[("AM_AGENT_NAME", "hub-aaaaaa")], &["agent", "rename", "old-name", "--clear"]);
        assert_eq!(out, ["agent", "rename", "old-name", "--clear"]);
    }

    /// 沒有 `AM_AGENT_NAME`（使用者自己的 pane）不套規則。
    #[test]
    fn agent_rename_without_an_agent_name_is_forwarded() {
        let s = Sandbox::new();
        let (out, _) = s.run(&[], &["agent", "rename", "old-name", "hub-bbbbbb-sd1"]);
        assert_eq!(out, ["agent", "rename", "old-name", "hub-bbbbbb-sd1"]);
    }

    /// 回報 daemon 失敗（測試裡沒有 daemon）也不能擋住轉發。
    #[test]
    fn agent_prompt_prefixes_the_target_and_forwards_the_text() {
        let s = Sandbox::new();
        let (out, _) = s.run(
            &[("AM_AGENT_NAME", "proj-abc123"), ("AM_TEST_AGENTS", "proj-abc123-review")],
            &["agent", "prompt", "review", "把 daemon 重建一次，然後回報"],
        );
        assert_eq!(out, ["agent", "prompt", "proj-abc123-review", "把 daemon 重建一次，然後回報"]);
    }

    /// 既有目標（AGM、頂層 bot）不改名，否則 unknown_target。
    #[test]
    fn an_existing_target_is_prompted_under_its_own_name() {
        let s = Sandbox::new();
        let env = [("AM_AGENT_NAME", "proj-abc123"), ("AM_TEST_AGENTS", "agm-pxf2pv proj-abc123-review")];
        let (out, err) = s.run(&env, &["agent", "prompt", "agm-pxf2pv", "請准我重啟 daemon"]);
        assert_eq!(out, ["agent", "prompt", "agm-pxf2pv", "請准我重啟 daemon"]);
        assert!(!err.contains("已改名"), "{err}");
        let (out, _) = s.run(&env, &["agent", "prompt", "review", "hi"]);
        assert_eq!(out, ["agent", "prompt", "proj-abc123-review", "hi"]);
    }

    /// daemon 說「這是寫給 AGM 的，但現在排不進佇列」（issue #143，5xx＋`routing_unavailable`）：不能照舊直送——
    /// 那會繞過協調佇列、打進 AGM 的 pane。明確失敗，讓寄件的 bot 自己重試。
    #[test]
    fn a_request_the_daemon_could_not_route_is_not_typed_into_the_pane() {
        let s = Sandbox::new();
        let fake_curl = s.dir.join("real").join("curl");
        write_script(&fake_curl, "printf '%s\\n%s' \"${AM_TEST_CURL_REPLY:-}\" \"${AM_TEST_CURL_CODE:-200}\"\n");
        let mut env = vec![("AM_AGENT_NAME", "proj-abc123"), ("AM_TEST_AGENTS", "agm-pxf2pv"), ("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "1")];
        env.push(("AM_TEST_CURL_REPLY", r#"{"error":"routing_unavailable","routing_unavailable":true,"retryable":true}"#));
        env.push(("AM_TEST_CURL_CODE", "503"));
        let (out, err) = s.run(&env, &["agent", "prompt", "agm-pxf2pv", "請准我重啟 daemon"]);
        assert!(out.is_empty(), "排不進協調佇列不能退回直送：{out:?}");
        assert!(err.contains("routing_unavailable") || err.contains("稍後重試"), "{err}");
    }

    /// 這台機器上有的 shell（沒有的略過）。macOS 的 `/bin/sh`／`/bin/bash` 是 3.2——腳本改動要在那個版本也驗。
    fn shells() -> Vec<&'static str> {
        ["/bin/sh", "/bin/bash", "/bin/dash"].into_iter().filter(|p| std::path::Path::new(p).exists()).collect()
    }

    /// issue #143（重開）：daemon 有回、但不是「排進佇列」也不是明確的 `{}`——非 2xx（400／401／403／404／5xx，body 沒有 `routing_unavailable`）、
    /// 或 2xx 卻是看不懂的內容。以前一律退回直送 pane：佇列的申請可能已經 commit，直送就是佇列一份、pane 一份；401／403 更是把認證失敗變成繞過控制面的旁路。
    /// 現在一律不直送、明確失敗（75；身份被拒 77）。每一種都驗真的 herdr 沒被叫到 `agent prompt`。
    #[test]
    fn a_daemon_that_refuses_or_answers_nonsense_never_gets_a_direct_prompt() {
        let cases: [(&str, &str, i32); 9] = [
            ("400", r#"{"error":"bad form"}"#, 75),
            ("401", r#"{"error":"unknown bot or bad token"}"#, 77),
            ("403", r#"{"error":"forbidden"}"#, 77),
            ("404", "", 75),
            ("500", r#"{"error":"boom"}"#, 75),
            ("502", "<html>Bad Gateway</html>", 75),
            ("503", r#"{"error":"busy"}"#, 75),
            ("200", "<html>hello</html>", 75),
            ("200", "", 75),
        ];
        for (sh, (code, reply, want_rc)) in shells().into_iter().flat_map(|sh| cases.into_iter().map(move |c| (sh, c))) {
            let s = Sandbox::new();
            s.install_fake_curl("printf '%s\\n%s' \"${AM_TEST_CURL_REPLY:-}\" \"${AM_TEST_CURL_CODE:-200}\"");
            let env = [
                ("AM_AGENT_NAME", "proj-abc123"),
                ("AM_TEST_AGENTS", "agm-pxf2pv"),
                ("AM_BOT_ID", "b1"),
                ("AM_HOOK_TOKEN", "tok"),
                ("AM_PORT", "1"),
                ("AM_TEST_CURL_CODE", code),
                ("AM_TEST_CURL_REPLY", reply),
            ];
            let (out, err, rc) = s.run_in(Some(sh), &env, &["agent", "prompt", "agm-pxf2pv", "請准我重啟 daemon"]);
            let why = format!("{sh} HTTP {code} {reply:?}: {err}");
            assert!(out.is_empty(), "不能退回直送 pane：{why} {out:?}");
            assert_eq!(rc, want_rc, "{why}");
            assert!(err.contains("沒有送出"), "要講明沒送出：{why}");
        }
    }

    /// 受管的 bot（有 bot 身份與 `AM_PORT`）而這台機器沒有 curl：問不了 daemon 這句要不要走佇列——一樣不直送，明確失敗。
    /// 沒有 bot 身份的人工 shell 照舊直送（daemon 根本不知道它）。
    #[test]
    fn a_managed_bot_without_curl_does_not_type_into_the_pane() {
        let s = Sandbox::new();
        std::fs::remove_file(s.dir.join("real/curl")).unwrap();
        let tools = s.dir.join("tools");
        std::fs::create_dir_all(&tools).unwrap();
        for t in ["tr", "sed", "cut", "dirname", "head", "tail", "cat", "env", "sh", "python3"] {
            for base in ["/usr/bin", "/bin"] {
                let src = std::path::Path::new(base).join(t);
                if src.exists() {
                    let _ = std::os::unix::fs::symlink(&src, tools.join(t));
                    break;
                }
            }
        }
        let path = format!("{}:{}:{}", s.dir.join("bin").display(), s.dir.join("real").display(), tools.display());
        let managed = [("AM_AGENT_NAME", "proj-abc123"), ("AM_TEST_AGENTS", "agm-pxf2pv"), ("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "1")];
        let (out, err, rc) = s.run_with_path(None, Some(path.clone()), &managed, &["agent", "prompt", "agm-pxf2pv", "請准我重啟 daemon"]);
        assert!(out.is_empty(), "{out:?} {err}");
        assert_eq!(rc, 75, "{err}");
        assert!(err.contains("沒有 curl"), "{err}");
        let (out, _, rc) = s.run_with_path(None, Some(path), &[("AM_TEST_AGENTS", "agm-pxf2pv")], &["agent", "prompt", "agm-pxf2pv", "hi"]);
        assert_eq!((rc, out), (0, vec!["agent".to_string(), "prompt".into(), "agm-pxf2pv".into(), "hi".into()]));
    }

    #[test]
    fn an_agent_prompt_with_flags_first_requires_a_stable_target() {
        let s = Sandbox::new();
        let (out, _, rc) = s.run_full(&[("AM_AGENT_NAME", "proj-abc123")], &["agent", "prompt", "--json", "review", "hi"]);
        assert_eq!(rc, 75);
        assert!(out.is_empty(), "missing a stable target must not reach herdr");
    }

    #[test]
    fn a_prefixed_name_and_the_argv_order_are_left_alone() {
        let s = Sandbox::new();
        let (out, err) =
            s.run(&[("AM_AGENT_NAME", "proj-abc123")], &["agent", "start", "proj-abc123-ui", "--kind", "codex"]);
        assert_eq!(out, ["agent", "start", "proj-abc123-ui", "--kind", "codex", "--", "--no-daemon"]);
        assert_eq!(err, "");

        let (out, _) = s.run(
            &[("AM_AGENT_NAME", "p-1")],
            &["agent", "start", "--kind", "claude", "--pane", "w1:p3", "ui", "--", "--model", "opus"],
        );
        assert_eq!(out, ["agent", "start", "--kind", "claude", "--pane", "w1:p3", "p-1-ui", "--", "--model", "opus"]);
    }

    /// clap 也收 `--kind=codex`／`--pane=ID`：等號拼法要跟空白拼法一樣處理。以前 `_kind`／`_pane` 只認空白拼法，
    /// `--kind=codex` 的子 agent 被當成「沒指定 kind」而補上母 bot（claude）的 `--model`，指示旗標也照母 bot 的 kind 補；
    /// `--pane=ID` 則被當成沒有 `--pane`，bot 的 agent start 直接被擋、也繞過「不能指到自己的 pane」的檢查。
    #[test]
    fn the_equals_spelling_of_kind_and_pane_is_understood() {
        let s = Sandbox::new();
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_KIND", "claude"), ("AM_MODEL", "opus"), ("AM_EFFORT", "medium")];
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind=codex"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind=codex", "--", "--no-daemon"], "別的 kind 不借母 bot 的模型：{out:?}");

        let bot = [("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "1"), ("AM_AGENT_NAME", "p-1")];
        let (_, err, rc) = s.run_full(&bot, &["agent", "start", "kid", "--kind", "claude", "--pane=w1:p3"]);
        assert_eq!(rc, 0, "有 --pane 的等號拼法不能被當成沒給：{err}");
        let mut own = bot.to_vec();
        own.push(("HERDR_PANE_ID", "w1:p1"));
        let (_, err, rc) = s.run_full(&own, &["agent", "start", "kid", "--kind", "claude", "--pane=w1:p1"]);
        assert_eq!(rc, 2, "指到自己的 pane 要擋：{err}");
    }

    /// `agent start --timeout` 要原樣帶給 begin（`timeout_ms`），permit 才撐得過那麼久；沒帶就是空字串（daemon 用預設）。
    #[test]
    fn begin_carries_the_agent_start_timeout() {
        for (args, want) in [
            (vec!["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p3", "--timeout", "120000"], "timeout_ms=120000"),
            (vec!["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p3", "--timeout=90000"], "timeout_ms=90000"),
            (vec!["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p3"], "timeout_ms="),
        ] {
            let s = Sandbox::new();
            let log = s.dir.join("curl.log");
            write_script(
                &s.dir.join("real").join("curl"),
                &format!(
                    "printf '%s\\n' \"$@\" >> '{}'\n\
                     case \"$*\" in\n\
                       */api/pane-authorize*) printf '{{\"allowed\":true,\"pane_id\":\"w1:p9\"}}\\n200'; exit 0 ;;\n\
                       */api/spawn-authority*) printf '200'; exit 0 ;;\n\
                   */relay/spawn/begin*) printf '{{\"permit_id\":\"test-permit\",\"spawn_id\":\"test-spawn\",\"child_token\":\"test-child-token\"}}\\n200'; exit 0 ;;\n\
                       */relay/spawn/finish*) printf '{{\"registered\":true}}\\n200'; exit 0 ;;\n\
                     esac\n",
                    log.display()
                ),
            );
            let env = [("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "1"), ("AM_AGENT_NAME", "p-1")];
            let (_, err, rc) = s.run_full(&env, &args);
            assert_eq!(rc, 0, "{err}");
            let sent = std::fs::read_to_string(&log).unwrap();
            assert!(sent.lines().any(|l| l == want), "{args:?} → {sent}");
            if want != "timeout_ms=" {
                assert!(!sent.contains("p-1-120000") && !sent.contains("p-1-90000"), "{sent}");
            }
        }
    }

    /// `agent start` 的 `--kind`（或退回母 bot 的 `AM_KIND`）要帶給 begin（`kind`），以供 agy 預先信任。
    #[test]
    fn begin_carries_the_agent_start_kind() {
        for (args, env_kind, want) in [
            (vec!["agent", "start", "kid", "--kind", "agy", "--pane", "w1:p3"], "codex", "kind=agy"),
            (vec!["agent", "start", "kid", "--kind=agy", "--pane", "w1:p3"], "codex", "kind=agy"),
            (vec!["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p3"], "agy", "kind=codex"),
            (vec!["agent", "start", "kid", "--pane", "w1:p3"], "agy", "kind=agy"),
        ] {
            let s = Sandbox::new();
            let log = s.dir.join("curl.log");
            write_script(
                &s.dir.join("real").join("curl"),
                &format!(
                    "printf '%s\\n' \"$@\" >> '{}'\n\
                     case \"$*\" in\n\
                       */api/pane-authorize*) printf '{{\"allowed\":true,\"pane_id\":\"w1:p9\"}}\\n200'; exit 0 ;;\n\
                       */api/spawn-authority*) printf '200'; exit 0 ;;\n\
                       */relay/spawn/begin*) printf '{{\"permit_id\":\"test-permit\",\"spawn_id\":\"test-spawn\",\"child_token\":\"test-child-token\"}}\\n200'; exit 0 ;;\n\
                       */relay/spawn/finish*) printf '{{\"registered\":true}}\\n200'; exit 0 ;;\n\
                     esac\n",
                    log.display()
                ),
            );
            let env = [("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "1"), ("AM_AGENT_NAME", "p-1"), ("AM_KIND", env_kind)];
            let (_, err, rc) = s.run_full(&env, &args);
            assert_eq!(rc, 0, "{err}");
            let sent = std::fs::read_to_string(&log).unwrap();
            assert!(sent.lines().any(|l| l == want), "{args:?} with AM_KIND={env_kind} → {sent}");
        }
    }

    /// `agent start --identity <名>` 的身份名也要帶給 begin（`identity`）：daemon 據此把預先信任寫進那個身份的設定檔。
    /// 沒帶 `--identity` 就送空值（daemon 照舊從母 bot 推）。
    #[test]
    fn begin_carries_the_agent_start_identity() {
        for (args, want) in [
            (vec!["agent", "start", "kid", "--kind", "agy", "--pane", "w1:p3", "--identity", "ag1"], "identity=ag1"),
            (vec!["agent", "start", "kid", "--kind", "agy", "--identity=ag1", "--pane", "w1:p3"], "identity=ag1"),
            (vec!["agent", "start", "kid", "--kind", "agy", "--pane", "w1:p3"], "identity="),
        ] {
            let s = Sandbox::new();
            let log = s.dir.join("curl.log");
            write_script(
                &s.dir.join("real").join("curl"),
                &format!(
                    "printf '%s\\n' \"$@\" >> '{}'\n\
                     case \"$*\" in\n\
                       */api/pane-authorize*) printf '{{\"allowed\":true,\"pane_id\":\"w1:p9\"}}\\n200'; exit 0 ;;\n\
                       */api/spawn-authority*) printf '200'; exit 0 ;;\n\
                       */relay/spawn/begin*) printf '{{\"permit_id\":\"test-permit\",\"spawn_id\":\"test-spawn\",\"child_token\":\"test-child-token\"}}\\n200'; exit 0 ;;\n\
                       */relay/spawn/finish*) printf '{{\"registered\":true}}\\n200'; exit 0 ;;\n\
                     esac\n",
                    log.display()
                ),
            );
            let env = [("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "1"), ("AM_AGENT_NAME", "p-1"), ("AM_KIND", "codex"), ("AM_IDENTITIES", "agy/ag1:HOME=/h/.agy-ag1;claude/cc1:CLAUDE_CONFIG_DIR=/h/.claude-cc1")];
            let (_, err, rc) = s.run_full(&env, &args);
            assert_eq!(rc, 0, "{err}");
            let sent = std::fs::read_to_string(&log).unwrap();
            assert!(sent.lines().any(|l| l == want), "{args:?} → {sent}");
        }
    }

    /// 2026-09-08：沒帶 `--model` 的子 agent 跑 CLI 預設；同 kind 才補母 bot 的，自己有寫的不動。
    #[test]
    fn a_child_without_a_model_inherits_the_parents() {
        let s = Sandbox::new();
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_KIND", "claude"), ("AM_MODEL", "opus"), ("AM_EFFORT", "medium")];
        let (out, err) = s.run(&env, &["agent", "start", "kid", "--kind", "claude"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "claude", "--", "--model", "opus", "--effort", "medium"]);
        assert!(err.contains("沿用母 bot"), "{err}");

        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--", "--model", "sonnet"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "claude", "--", "--model", "sonnet"]);

        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "codex"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "codex", "--", "--no-daemon"]);

        let cenv = [("AM_AGENT_NAME", "p-1"), ("AM_KIND", "codex"), ("AM_MODEL", "gpt-5.6-luna")];
        let (out, _) = s.run(&cenv, &["agent", "start", "kid", "--kind", "codex", "--", "-m", "o3"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "codex", "--", "-m", "o3", "--no-daemon"]);
        let (out, _) = s.run(&cenv, &["agent", "start", "kid", "--", "-c", "model=o3"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--", "-c", "model=o3", "--no-daemon"]);
        let (out, _) = s.run(&cenv, &["agent", "start", "kid", "--", "-m=o3"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--", "-m=o3", "--no-daemon"]);

        let (out, _) = s.run(&env, &["agent", "start", "kid", "--", "--verbose"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--", "--verbose", "--model", "opus", "--effort", "medium"]);
    }

    /// 2026-10-17：agy 子 agent 沒指定模型用最低強度（agy 自己的預設是 high）；自己寫了 `--model` 的照用，母 bot 是 agy 也不沿用。
    #[test]
    fn an_agy_child_without_a_model_runs_at_the_lowest_effort() {
        let s = Sandbox::new();
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_KIND", "claude"), ("AM_MODEL", "opus")];
        let (out, err) = s.run(&env, &["agent", "start", "kid", "--kind", "agy"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "agy", "--", "--model", "gemini-3.8-flash-low"]);
        assert!(err.contains("最低強度"), "{err}");

        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "agy", "--", "--model", "gemini-3.8-flash-high"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "agy", "--", "--model", "gemini-3.8-flash-high"]);

        let aenv = [("AM_AGENT_NAME", "p-1"), ("AM_KIND", "agy"), ("AM_MODEL", "gemini-3.8-flash-high")];
        let (out, _) = s.run(&aenv, &["agent", "start", "kid"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--", "--model", "gemini-3.8-flash-low"]);
    }

    #[test]
    fn an_option_value_is_never_mistaken_for_the_name() {
        let s = Sandbox::new();
        let (out, _) = s.run(&[("AM_AGENT_NAME", "p-1")], &["agent", "start", "--pane", "w1:p3", "kid"]);
        assert_eq!(out, ["agent", "start", "--pane", "w1:p3", "p-1-kid"]);
    }

    #[test]
    fn a_long_name_is_cut_to_herdrs_32_characters() {
        let s = Sandbox::new();
        let parent = "proj-abc123";
        let (out, _) = s.run(&[("AM_AGENT_NAME", parent)], &["agent", "start", &"x".repeat(40)]);
        assert_eq!(out[2], "proj-abc123-320016");
        assert_ne!(out[2], parent);
        assert!(out[2].len() <= 32);
        let (other, _) = s.run(&[("AM_AGENT_NAME", parent)], &["agent", "start", &"y".repeat(40)]);
        assert_eq!(other[2], "proj-abc123-890150");
        assert_ne!(other[2], parent);
        assert!(other[2].len() <= 32);
    }

    #[test]
    fn a_new_pane_carries_the_parents_account_and_hook_env() {
        let s = Sandbox::new();
        let (out, _) = s.run(
            &[
                ("AM_AGENT_NAME", "p-1"),
                ("AM_BOT_ID", "b1"),
                ("AM_HOOK_TOKEN", "tok"),
                ("AM_PORT", "7788"),
                ("CLAUDE_CONFIG_DIR", "/home/u/.claude-cc2"),
            ],
            &["pane", "split", "--pane", "w1:p1", "--direction", "right"],
        );
        assert_eq!(&out[..6], ["pane", "split", "--pane", "w1:p1", "--direction", "right"]);
        for want in ["CLAUDE_CONFIG_DIR=/home/u/.claude-cc2", "AM_BOT_ID=b1", "AM_HOOK_TOKEN=tok", "AM_PORT=7788"] {
            assert!(out.contains(&want.to_string()), "{want} was not passed down: {out:?}");
        }
    }

    #[test]
    fn an_env_the_caller_set_is_not_overridden() {
        let s = Sandbox::new();
        let (out, _) = s.run(
            &[("CLAUDE_CONFIG_DIR", "/home/u/.claude")],
            &["tab", "create", "--workspace", "w1", "--env", "CLAUDE_CONFIG_DIR=/other"],
        );
        assert_eq!(out.iter().filter(|a| a.starts_with("CLAUDE_CONFIG_DIR=")).count(), 1);
        assert!(out.contains(&"CLAUDE_CONFIG_DIR=/other".to_string()));
    }

    /// `--env=KEY=V` 也是呼叫者設過了。以前比對的是整串 argv 裡有沒有「空白＋KEY=」，
    /// 這種拼法前面是 `=`，於是同一個 key 被補第二份——子 agent 可能跑在母 bot 的帳號下。
    #[test]
    fn the_equals_spelling_also_counts_as_the_caller_setting_it() {
        let s = Sandbox::new();
        let (out, _) = s.run(
            &[("CLAUDE_CONFIG_DIR", "/home/u/.claude")],
            &["tab", "create", "--workspace", "w1", "--env=CLAUDE_CONFIG_DIR=/other"],
        );
        assert_eq!(env_values(&out, "CLAUDE_CONFIG_DIR"), vec!["/other".to_string()], "{out:?}");
    }

    /// 別的參數的值裡剛好有「 KEY=」不該讓那個 env 消失：以前比對整串 argv，
    /// `--label 'run with AM_PORT=x'` 會讓 AM_PORT 整個不被傳下去。
    #[test]
    fn a_label_that_mentions_a_key_does_not_swallow_that_env() {
        let s = Sandbox::new();
        let (out, _) = s.run(
            &[("AM_PORT", "7788")],
            &["tab", "create", "--workspace", "w1", "--label", "run with AM_PORT=x"],
        );
        assert_eq!(env_values(&out, "AM_PORT"), vec!["7788".to_string()], "{out:?}");
    }

    /// `--env KEY=V`／`--env=KEY=V` 裡某個 key 的所有值（只看 `--` 之前）。
    fn env_values(argv: &[String], key: &str) -> Vec<String> {
        let head = argv.iter().position(|a| a == "--").unwrap_or(argv.len());
        let argv = &argv[..head];
        argv.iter()
            .enumerate()
            .filter_map(|(i, a)| {
                let v = a.strip_prefix("--env=").map(String::from).or_else(|| (i > 0 && argv[i - 1] == "--env").then(|| a.clone()))?;
                v.strip_prefix(&format!("{key}=")).map(String::from)
            })
            .collect()
    }

    const PARENTS: [&[(&str, &str)]; 2] = [
        &[("AM_AGENT_NAME", "p-1")],
        &[("AM_AGENT_NAME", "p-1"), ("AM_INSTANCE", "a1b2"), ("AM_DATA_DIR", "/data/iso")],
    ];
    const FORGED: [&str; 4] = ["--env", "AM_INSTANCE=forged", "--env=AM_DATA_DIR=/forged", "--no-focus"];

    /// 會建 pane 的指令（herdr 0.8.2 有 `--env` 的：pane split、tab create、workspace create；pane new 沿用同一條）：
    /// 呼叫者自帶的偽造值（兩種寫法）一律剝掉，只留母 pane 的值；母 pane 沒有（正式、遠端）就完全不帶（sol 五、六輪）。
    #[test]
    fn reserved_env_comes_only_from_the_parent_pane() {
        let s = Sandbox::new();
        let commands: [Vec<&str>; 4] = [
            vec!["pane", "split", "--pane", "w1:p1", "--direction", "right"],
            vec!["pane", "new", "--workspace", "w1"],
            vec!["tab", "create", "--workspace", "w1"],
            vec!["workspace", "create", "--cwd", "/tmp"],
        ];
        for parent in PARENTS {
            let iso = parent.iter().any(|(k, _)| *k == "AM_INSTANCE");
            for cmd in &commands {
                let mut args = cmd.clone();
                args.extend(FORGED);
                args.extend(["--env", "FOO=kept"]);
                let (out, err) = s.run(parent, &args);
                let case = format!("iso={iso} cmd={cmd:?} out={out:?} err={err}");
                let want = |v: &str| if iso { vec![v.to_string()] } else { vec![] };
                assert_eq!(env_values(&out, "AM_INSTANCE"), want("a1b2"), "{case}");
                assert_eq!(env_values(&out, "AM_DATA_DIR"), want("/data/iso"), "{case}");
                assert!(!out.iter().any(|a| a.contains("forged")), "{case}");
                assert_eq!(env_values(&out, "FOO"), vec!["kept".to_string()], "其他 --env 照舊：{case}");
                assert_eq!(&out[..cmd.len()], cmd.as_slice(), "子命令與原參數順序不變：{case}");
            }
        }
    }

    /// `herdr agent start` 沒有 `--env`（0.8.2：只有 NAME、--kind、--pane、--timeout、`--` 之後的 agent 參數）。
    /// 母 pane 有值也不能補，否則每一次開 child 都是未知旗標（sol 六輪）；呼叫者自帶的保留值照樣剝掉。
    #[test]
    fn agent_start_never_gains_an_env_flag() {
        let s = Sandbox::new();
        for parent in PARENTS {
            let mut args = vec!["agent", "start", "review", "--kind", "claude", "--pane", "w1:p1"];
            args.extend(&FORGED[..3]);
            args.extend(["--", "--env", "AM_INSTANCE=agent-cli-own"]);
            let (out, err) = s.run(parent, &args);
            let case = format!("parent={parent:?} out={out:?} err={err}");
            let head = out.iter().position(|a| a == "--").unwrap();
            assert!(!out[..head].iter().any(|a| a == "--env" || a.starts_with("--env=")), "`--` 之前不能有 --env：{case}");
            assert_eq!(&out[head..], ["--", "--env", "AM_INSTANCE=agent-cli-own"], "agent CLI 自己的參數原樣：{case}");
        }
    }

    /// issue #57：`agent start` 沒有 `--env`，全靠假設「`--pane` 指到的是 `pane split` 剛開的、帳號早
    /// 注入了」——這個假設一旦不成立（漏了 pane split、重用一顆沒走過那條路的舊 pane），子 agent 就
    /// 默默吃到預設帳號的額度。`exec` 真的 `agent start` 前，先對那個 `--pane` 補一行 export，不再只靠假設。
    #[test]
    fn agent_start_reexports_the_parents_account_env_into_the_target_pane_first() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_BOT_ID", "b1"),
            ("AM_HOOK_TOKEN", "tok"),
            ("AM_PORT", "7788"),
            ("CLAUDE_CONFIG_DIR", "/home/u/.claude-cc2"),
            ("AM_INSTANCE", "a1b2"),
            ("AM_DATA_DIR", "/data/iso"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "claude", "--pane", "w1:p9"], "agent start 的 argv 不變（herdr 沒有 --env）");
        let (pane, text) = s.sourced_env();
        assert_eq!(pane, "w1:p9", "補的是 --pane 指到的目標");
        assert!(text.contains("export CLAUDE_CONFIG_DIR='/home/u/.claude-cc2'"), "{text}");
        assert!(text.contains("export AM_BOT_ID='b1'"), "{text}");
        assert!(text.contains("export AM_HOOK_TOKEN='tok'"), "{text}");
        assert!(text.contains("export AM_INSTANCE='a1b2'"), "隔離實例的保留變數也補：{text}");
        assert!(text.contains("export AM_DATA_DIR='/data/iso'"), "{text}");
        assert!(text.contains("export AM_CHILD_OF='b1'"), "子 agent 的 pane 要標出 parent：{text}");
    }

    /// issue #1775：`agent start --identity <名>` 用母 pane 的 `AM_IDENTITIES` 挑這台的身份。帳號目錄照那個身份走，
    /// 母 pane 自己的 `CLAUDE_CONFIG_DIR` 不帶過去；`--identity` 只在 shim 這裡認，不轉給 herdr。
    #[test]
    fn an_identity_start_unsets_the_account_dir_the_parent_had_and_strips_the_flag() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_BOT_ID", "b1"),
            ("AM_HOOK_TOKEN", "tok"),
            ("AM_PORT", "7788"),
            ("CLAUDE_CONFIG_DIR", "/h/.claude-cc1"),
            ("AM_IDENTITIES", "claude/cc0;claude/cc1:CLAUDE_CONFIG_DIR=/h/.claude-cc1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9", "--identity", "cc0", "--", "--model", "sonnet"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "claude", "--pane", "w1:p9", "--", "--model", "sonnet"], "--identity 不轉給 herdr");
        let (pane, text) = s.sourced_env();
        assert_eq!(pane, "w1:p9", "補的是 --pane 指到的目標");
        assert!(text.contains("unset CLAUDE_CONFIG_DIR"), "cc0 是預設帳號，沒有 CLAUDE_CONFIG_DIR：{text}");
        assert!(!text.contains("export CLAUDE_CONFIG_DIR"), "母 pane 的 cc1 不能帶過去：{text}");
        assert!(text.contains("export AM_BOT_ID='b1'"), "其他保留變數照舊：{text}");
    }

    /// 母 pane 沒有帳號目錄、`--identity=cc1`：子 pane 要拿到 cc1 的目錄（等號寫法同義）。沒有 AM_BOT_ID 的人工 shell 也一樣。
    #[test]
    fn an_identity_start_exports_its_account_dir_when_the_parent_had_none() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_IDENTITIES", "claude/cc0;claude/cc1:CLAUDE_CONFIG_DIR=/h/.claude-cc1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9", "--identity=cc1"]);
        let (_, text) = s.sourced_env();
        assert!(text.contains("export CLAUDE_CONFIG_DIR='/h/.claude-cc1'"), "{text}");
        assert!(!text.contains("unset CLAUDE_CONFIG_DIR"), "{text}");
    }

    /// muse 子 agent（#2561）：母 pane 是 claude 身份時，`CLAUDE_CONFIG_DIR`／`CODEX_HOME` 不帶進去還要 unset（muse 會把它們讀成
    /// foreign personal context）；其他 `AM_*` 照常；關掉 launcher 的自動更新；旗標比照 daemon 的啟動參數補 `--disable-sandbox`、
    /// `--contributor-mode on`（使用者 2026-12-11 裁示）與兩個 context 開關。
    #[test]
    fn a_muse_child_drops_the_foreign_account_dirs_and_gets_the_same_flags_as_a_daemon_start() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_BOT_ID", "b1"),
            ("AM_KIND", "claude"),
            ("AM_HOOK_TOKEN", "tok"),
            ("AM_PORT", "7788"),
            ("CLAUDE_CONFIG_DIR", "/h/.claude-cc1"),
            ("CODEX_HOME", "/h/.codex-co1"),
            ("XDG_CONFIG_HOME", "/h/.unrelated-xdg"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "muse", "--pane", "w1:p9"]);
        assert_eq!(
            out,
            ["agent", "start", "p-1-kid", "--kind", "muse", "--pane", "w1:p9", "--", "--disable-sandbox", "--contributor-mode", "on", "-c", "context.foreign_personal_rules=false", "-c", "context.foreign_personal_skills=false"]
        );
        let (_, text) = s.sourced_env();
        assert!(text.contains("unset CLAUDE_CONFIG_DIR CODEX_HOME"), "{text}");
        assert!(!text.contains("export CLAUDE_CONFIG_DIR") && !text.contains("export CODEX_HOME"), "{text}");
        assert!(text.contains("export MUSE_NO_AUTO_UPDATE=1"), "{text}");
        assert!(text.contains("export AM_BOT_ID='b1'"), "其他 AM_* 照常：{text}");
        assert!(!text.contains("XDG_CONFIG_HOME"), "母 bot 不是 muse，它的 XDG_CONFIG_HOME 不是 muse 身分：{text}");

        let (out, _) = s.run(&env, &["agent", "start", "kid2", "--kind", "muse", "--pane", "w1:p9", "--", "--contributor-mode", "off", "--disable-sandbox"]);
        assert_eq!(out.iter().filter(|a| *a == "--contributor-mode").count(), 1, "使用者自己寫了就不重複補：{out:?}");
        assert_eq!(out.iter().filter(|a| *a == "--disable-sandbox").count(), 1, "{out:?}");
        assert!(out.contains(&"off".to_string()) && !out.contains(&"on".to_string()), "{out:?}");

        std::fs::remove_file(&log).unwrap();
        let (out, _) = s.run(&env, &["agent", "start", "kid3", "--kind", "claude", "--pane", "w1:p9"]);
        assert!(!out.iter().any(|a| a.contains("contributor") || a.contains("foreign_personal") || a.contains("sandbox")), "別的 kind 不補：{out:?}");
        let (_, text) = s.sourced_env();
        assert!(text.contains("export CLAUDE_CONFIG_DIR='/h/.claude-cc1'") && !text.contains("MUSE_NO_AUTO_UPDATE"), "別的 kind 照舊：{text}");
    }

    /// `--identity m1`：`XDG_CONFIG_HOME`（與 `XDG_DATA_HOME`）照身分走，身分目錄補成影子目錄（`muse/` 是自己的）；
    /// 身分沒有 `XDG_DATA_HOME` 就 unset。沒帶 `--identity` 的 muse→muse 沿用母 pane 的帳號目錄。
    #[test]
    fn a_muse_identity_start_exports_its_xdg_dirs_and_prepares_the_shadow() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let (m1, m2, data) = (s.dir.join("muse-m1"), s.dir.join("muse-m2"), s.dir.join("muse-m2-data"));
        let ids = format!("muse/m1:XDG_CONFIG_HOME={};muse/m2:XDG_CONFIG_HOME={},XDG_DATA_HOME={}", m1.display(), m2.display(), data.display());
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_KIND", "muse"),
            ("XDG_CONFIG_HOME", m2.to_str().unwrap()),
            ("XDG_DATA_HOME", data.to_str().unwrap()),
            ("AM_IDENTITIES", ids.as_str()),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p9", "--identity", "m1"]);
        assert_eq!(rc, 0, "{err}");
        assert!(!out.contains(&"--identity".to_string()), "{out:?}");
        let (_, text) = s.sourced_env();
        assert!(text.contains(&format!("export XDG_CONFIG_HOME='{}'", m1.display())), "{text}");
        assert!(text.contains("unset XDG_DATA_HOME"), "m1 沒有自己的 data 目錄，母 pane 的不能帶過去：{text}");
        assert!(!text.contains("muse-m2"), "{text}");
        assert!(m1.join("muse").is_dir(), "身分自己的 muse 目錄要建好");

        std::fs::remove_file(&log).unwrap();
        s.run(&env, &["agent", "start", "kid2", "--pane", "w1:p9", "--identity=m2"]);
        let (_, text) = s.sourced_env();
        assert!(text.contains(&format!("export XDG_CONFIG_HOME='{}'", m2.display())), "{text}");
        assert!(text.contains(&format!("export XDG_DATA_HOME='{}'", data.display())) && !text.contains("unset XDG_DATA_HOME"), "{text}");
        assert!(data.join("muse").is_dir());

        std::fs::remove_file(&log).unwrap();
        s.run(&env, &["agent", "start", "kid3", "--pane", "w1:p9"]);
        let (_, text) = s.sourced_env();
        assert!(text.contains(&format!("export XDG_CONFIG_HOME='{}'", m2.display())), "沒帶 --identity 沿用母 pane 的帳號：{text}");
        assert!(text.contains(&format!("export XDG_DATA_HOME='{}'", data.display())), "{text}");

        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid4", "--pane", "w1:p9", "--identity", "nope"]);
        assert_eq!(rc, 2, "{err}");
        assert!(out.is_empty() && err.contains("m1") && err.contains("m2"), "{err}");
    }

    #[test]
    fn the_shim_carries_the_same_shadow_function_as_the_daemon() {
        assert!(super::SHIM_SH.contains(crate::muse_identity::SHADOW_FN_SH));
    }

    /// 這台沒有那個身份：exit 2、不呼叫 herdr、不送任何東西進 pane，stderr 列出這台同 kind 可用的身份。
    #[test]
    fn an_identity_this_host_does_not_have_stops_before_herdr_or_any_pane() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_IDENTITIES", "claude/cc0;claude/cc1:CLAUDE_CONFIG_DIR=/h/.claude-cc1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9", "--identity=nope"]);
        assert_eq!(rc, 2, "{err}");
        assert!(out.is_empty(), "沒有呼叫 herdr：{out:?}");
        assert!(!log.exists(), "沒有送任何東西進 pane");
        assert!(err.contains("nope") && err.contains("cc0") && err.contains("cc1"), "要列出可用的身份：{err}");
    }

    /// 內建預設帳號 `ag0`（agy，不在 AM_IDENTITIES 裡，2026-11-21 m4p 被拒）：不查清單、HOME 改回真家目錄，不帶母 pane 的 ag1 HOME。
    #[test]
    fn the_builtin_default_agy_identity_uses_the_real_home_not_the_parents() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("HOME", "/h/.agy-ag1"),
            ("AM_IDENTITIES", "agy/ag1:HOME=/h/.agy-ag1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "agy", "--pane", "w1:p9", "--identity", "ag0"]);
        assert_eq!(rc, 0, "{err}");
        assert!(!out.is_empty(), "有呼叫 herdr");
        let (_, text) = s.sourced_env();
        assert!(text.contains("export HOME='"), "{text}");
        assert!(!text.contains("/h/.agy-ag1"), "不帶母 pane 的 ag1 HOME：{text}");
    }

    /// `--identity ag1`（清單裡的一般身份）照舊：HOME＝ag1 的目錄。
    #[test]
    fn a_listed_agy_identity_still_exports_its_own_home() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_IDENTITIES", "agy/ag1:HOME=/h/.agy-ag1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (_, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "agy", "--pane", "w1:p9", "--identity", "ag1"]);
        assert_eq!(rc, 0, "{err}");
        let (_, text) = s.sourced_env();
        assert!(text.contains("export HOME='/h/.agy-ag1'"), "{text}");
    }

    /// 不存在的身份：exit 2、不呼叫 herdr，錯誤訊息的可用清單含預設帳號 ag0。
    #[test]
    fn an_unknown_agy_identity_lists_the_default_name_too() {
        let s = Sandbox::new();
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_IDENTITIES", "agy/ag1:HOME=/h/.agy-ag1")];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "agy", "--pane", "w1:p9", "--identity", "nope"]);
        assert_eq!(rc, 2, "{err}");
        assert!(out.is_empty(), "沒有呼叫 herdr：{out:?}");
        assert!(err.contains("nope") && err.contains("ag0") && err.contains("ag1"), "{err}");
    }

    /// 遠端 bot（沒有 `AM_PORT`，不走 spawn fence）同樣能用 `--identity`，`--identity=` 寫在名字前面也一樣。
    #[test]
    fn a_remote_bot_without_a_daemon_port_gets_the_same_identity_switch() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("AM_BOT_ID", "b1"),
            ("CLAUDE_CONFIG_DIR", "/h/.claude-cc1"),
            ("AM_IDENTITIES", "claude/cc0;claude/cc1:CLAUDE_CONFIG_DIR=/h/.claude-cc1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, _) = s.run(&env, &["agent", "start", "--identity=cc0", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "claude", "--pane", "w1:p9"]);
        let (_, text) = s.sourced_env();
        assert!(text.contains("unset CLAUDE_CONFIG_DIR") && !text.contains("export CLAUDE_CONFIG_DIR"), "{text}");
    }

    /// 沒有 `--identity` 時照舊：母 pane 的帳號目錄照樣帶下去，`AM_IDENTITIES` 不影響。
    #[test]
    fn without_identity_the_parents_account_dir_is_still_passed_down() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [
            ("AM_AGENT_NAME", "p-1"),
            ("CLAUDE_CONFIG_DIR", "/h/.claude-cc1"),
            ("AM_IDENTITIES", "claude/cc0;claude/cc1:CLAUDE_CONFIG_DIR=/h/.claude-cc1"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        let (_, text) = s.sourced_env();
        assert!(text.contains("export CLAUDE_CONFIG_DIR='/h/.claude-cc1'"), "{text}");
        assert!(!text.contains("unset CLAUDE_CONFIG_DIR"), "{text}");
    }

    /// macOS 的 /bin/sh 是 bash 3.2：`$VAR` 後面直接接全形標點會被併進變數名（#412）。shim 是寫在 Rust 字串裡的
    /// shell，`scripts/ops/lint-shell-vars.sh` 掃不到它；#772 的 grok `--rules` 就因 `$_instr：` 在 Mac 上展開成空字串。
    #[test]
    fn the_generated_shim_passes_the_shell_var_lint() {
        let s = Sandbox::new();
        let f = s.dir.join("herdr.sh");
        std::fs::write(&f, super::SHIM_SH).unwrap();
        let lint = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../scripts/ops/lint-shell-vars.sh");
        let out = std::process::Command::new("bash").arg(&lint).arg(&f).output().unwrap();
        assert!(out.status.success(), "{}{}", String::from_utf8_lossy(&out.stdout), String::from_utf8_lossy(&out.stderr));
    }

    /// #1902：codex 0.163 的 `resume`／`fork` 自己帶 `-c` 時，子命令前的 `-c` 整批被丟掉（狀態列強度變 default）。
    /// shim 追加 `-c project_doc_max_bytes=0` 之後，子命令前的 `-c` 要在子命令 token 後面再補一份。
    #[test]
    fn root_level_codex_config_overrides_are_repeated_after_resume_and_fork() {
        let s = Sandbox::new();
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_INSTRUCTIONS_FILE", "/nonexistent-instructions.md")];
        let effort = "model_reasoning_effort=medium";
        for sub in ["resume", "fork"] {
            let (out, _) = s.run(
                &env,
                &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--", "--model", "gpt-6.1-sol", "-c", effort, "--sandbox", "danger-full-access", sub, "sid-1"],
            );
            assert_eq!(
                &out[7..],
                ["--", "--model", "gpt-6.1-sol", "-c", effort, "--sandbox", "danger-full-access", sub, "-c", effort, "sid-1", "-c", "project_doc_max_bytes=0", "--no-daemon"],
                "{out:?}"
            );
        }
        let (out, _) = s.run(
            &env,
            &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--", "-c", "a=1", "--config=b=\"x y\"", "resume", "sid-1", "-c", "a=2"],
        );
        assert_eq!(&out[8..], ["-c", "a=1", "--config=b=\"x y\"", "resume", "-c", "a=1", "-c", "b=\"x y\"", "sid-1", "-c", "a=2", "-c", "project_doc_max_bytes=0", "--no-daemon"], "{out:?}");
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--", "resume", "sid-1"]);
        assert_eq!(out.iter().filter(|a| *a == "-c").count(), 1, "{out:?}");
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--", "-c", effort, "go"]);
        assert_eq!(out.iter().filter(|a| a.as_str() == effort).count(), 1, "{out:?}");
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--", "-c", effort, "--profile", "resume", "go"]);
        assert_eq!(out.iter().filter(|a| a.as_str() == effort).count(), 1, "{out:?}");
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "grok", "--pane", "w1:p9", "--", "-c", effort, "resume", "sid-1"]);
        assert_eq!(out.iter().filter(|a| a.as_str() == effort).count(), 1, "{out:?}");
    }

    /// 使用者 2026-11-04：bot 開的 codex 子 agent 直接 `--yolo`（workspace-write 擋網路、cache、`.git`）。
    /// 呼叫者自己決定了沙箱就不補；`resume`／`fork` 之後照樣補，且不動 #1902 的 `-c` 搬運；人工 shell（沒有 AM_BOT_ID）與別的 kind 不補。
    #[test]
    fn a_codex_child_started_by_a_bot_gets_yolo_unless_the_caller_chose_a_sandbox() {
        let s = Sandbox::new();
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1")];
        let start = |env: &[(&str, &str)], kind: &str, extra: &[&str]| {
            let mut args = vec!["agent", "start", "kid", "--kind", kind, "--pane", "w1:p9"];
            if !extra.is_empty() {
                args.push("--");
                args.extend(extra);
            }
            let (out, err, rc) = s.run_full(env, &args);
            assert_eq!(rc, 0, "{err}");
            out
        };
        let yolo = |out: &[String]| out.iter().filter(|a| *a == "--yolo").count();
        let out = start(&env, "codex", &[]);
        assert_eq!(&out[7..], ["--", "--no-daemon", "--yolo"], "{out:?}");
        let out = start(&env, "codex", &["-m", "o3"]);
        assert_eq!(&out[7..], ["--", "-m", "o3", "--no-daemon", "--yolo"], "{out:?}");
        let out = start(&env, "codex", &["-c", "model_reasoning_effort=medium", "fork", "--last"]);
        assert_eq!(&out[7..], ["--", "-c", "model_reasoning_effort=medium", "fork", "-c", "model_reasoning_effort=medium", "--last", "--no-daemon", "--yolo"], "{out:?}");
        let out = start(&env, "codex", &["resume", "sid-1"]);
        assert_eq!(&out[7..], ["--", "resume", "sid-1", "--no-daemon", "--yolo"], "{out:?}");
        for own in [&["--sandbox", "danger-full-access"][..], &["--sandbox=read-only"], &["-s", "read-only"], &["--yolo"], &["--dangerously-bypass-approvals-and-sandbox"], &["--full-auto"], &["-c", "sandbox_mode=\"read-only\""]] {
            let out = start(&env, "codex", own);
            assert_eq!(yolo(&out), usize::from(own[0] == "--yolo"), "{own:?} → {out:?}");
            assert!(out.iter().any(|a| a == "--no-daemon"), "{out:?}");
        }
        let out = start(&[("AM_AGENT_NAME", "p-1")], "codex", &[]);
        assert_eq!(yolo(&out), 0, "{out:?}");
        let out = start(&env, "claude", &[]);
        assert_eq!(yolo(&out), 0, "{out:?}");
        let out = start(&env, "grok", &[]);
        assert_eq!(yolo(&out), 0, "{out:?}");
    }

    /// 2026-11-07：agy 子 agent 沒帶核准旗標時每個指令都停下來要權限；bot 開的 child 補 `--dangerously-skip-permissions`。
    #[test]
    fn an_agy_child_skips_permission_prompts() {
        let s = Sandbox::new();
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1")];
        let skip = |out: &[String]| out.iter().filter(|a| *a == "--dangerously-skip-permissions").count();
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "agy", "--pane", "w1:p9"]);
        assert_eq!(rc, 0, "{err}");
        assert_eq!(&out[7..], ["--", "--model", "gemini-3.8-flash-low", "--dangerously-skip-permissions"], "{out:?}");
        for own in [&["--dangerously-skip-permissions"][..], &["--mode", "plan"], &["--mode=accept-edits"], &["--sandbox"]] {
            let mut args = vec!["agent", "start", "kid", "--kind", "agy", "--pane", "w1:p9", "--"];
            args.extend(own);
            let (out, err, rc) = s.run_full(&env, &args);
            assert_eq!(rc, 0, "{err}");
            assert_eq!(skip(&out), usize::from(own[0] == "--dangerously-skip-permissions"), "{own:?} → {out:?}");
        }
        let (out, _, _) = s.run_full(&[("AM_AGENT_NAME", "p-1")], &["agent", "start", "kid", "--kind", "agy", "--pane", "w1:p9"]);
        assert_eq!(skip(&out), 0, "{out:?}");
        let (out, _, _) = s.run_full(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9"]);
        assert_eq!(skip(&out), 0, "{out:?}");
    }

    /// §6.5i：子 agent 的指示跟母 bot 同一份（`AM_INSTRUCTIONS_FILE`），CLI 自己的指示檔不讀；呼叫者自己帶了就尊重。
    #[test]
    fn a_child_agent_gets_the_parents_instructions_file() {
        let s = Sandbox::new();
        let f = s.dir.join("instructions.md");
        let body = "RULES say \"hi\" \\ done\n\n\t- second line 中文";
        std::fs::write(&f, format!("{body}\n")).unwrap();
        let fp = f.to_str().unwrap();
        let codex_home = s.dir.join("codex-home");
        let ch = codex_home.to_str().unwrap();
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1"), ("AM_INSTRUCTIONS_FILE", fp), ("CODEX_HOME", ch)];
        let every_arg_fits_herdr = |out: &[String], err: &str| {
            assert!(!out.is_empty() && !err.contains("invalid_agent_argument"), "{out:?} {err}");
            assert!(out.iter().all(|a| !a.chars().any(char::is_control) && a.len() < 300), "{out:?}");
        };
        let (out, err) = s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        every_arg_fits_herdr(&out, &err);
        assert_eq!(&out[..10], ["agent", "start", "p-1-kid", "--kind", "claude", "--pane", "w1:p9", "--", "--append-system-prompt-file", fp]);
        let (out, err) = s.run(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--", "fork", "--last", "go"]);
        every_arg_fits_herdr(&out, &err);
        assert_eq!(
            &out[..15],
            ["agent", "start", "p-1-kid", "--kind", "codex", "--pane", "w1:p9", "--", "fork", "--last", "go", "-p", "am-child-b1", "-c", "project_doc_max_bytes=0"]
        );
        let profile = std::fs::read_to_string(codex_home.join("am-child-b1.config.toml")).unwrap();
        let parsed: toml::Table = toml::from_str(&profile).expect("profile 必須是合法 TOML");
        let got = parsed["developer_instructions"].as_str().unwrap();
        assert!(got.starts_with(body), "{got}");
        assert!(got.contains("Co-Authored-By: OpenAI Codex <noreply@openai.com>"), "{got}");
        let (out, err) = s.run(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--", "--model", "gpt-6.2-astra"]);
        every_arg_fits_herdr(&out, &err);
        let profile_m = std::fs::read_to_string(codex_home.join("am-child-b1.config.toml")).unwrap();
        assert!(profile_m.contains("Co-Authored-By: Codex (gpt-6.2-astra) <noreply@openai.com>"), "{profile_m}");
        let (out, err) = s.run(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--", "--profile", "mine"]);
        assert_eq!(out.iter().filter(|a| *a == "-p" || *a == "--profile").count(), 1, "{out:?}");
        assert!(err.contains("沒帶指示檔"), "{err}");
        let (out, err) = s.run(&env, &["agent", "start", "kid", "--kind", "grok", "--pane", "w1:p9"]);
        every_arg_fits_herdr(&out, &err);
        let rules = out.iter().position(|a| a == "--rules").expect("--rules");
        assert!(out[rules + 1].contains(fp), "{out:?}");
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9", "--", "--append-system-prompt", "mine"]);
        assert_eq!(out.iter().filter(|a| a.starts_with("--append-system-prompt")).count(), 1, "{out:?}");
        let gone = s.dir.join("gone.md");
        let (out, _) = s.run(&[("AM_AGENT_NAME", "p-1"), ("AM_INSTRUCTIONS_FILE", gone.to_str().unwrap()), ("CODEX_HOME", ch)], &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9"]);
        assert_eq!(&out[out.len() - 4..], ["--", "-c", "project_doc_max_bytes=0", "--no-daemon"]);
        let (out, _) = s.run(
            &[("AM_AGENT_NAME", "p-1"), ("AM_INSTRUCTIONS_FILE", gone.to_str().unwrap()), ("AM_KEEP_CLI_DOCS", "1"), ("CODEX_HOME", ch)],
            &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9"],
        );
        assert!(!out.iter().any(|a| a.contains("project_doc_max_bytes")), "{out:?}");
        std::fs::write(&f, "a '''b'''").unwrap();
        let (out, err) = s.run(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9"]);
        assert!(!out.iter().any(|a| a == "-p"), "{out:?}");
        assert!(err.contains("TOML 表示不了"), "{err}");
    }

    /// 假 herdr 跟 0.9.x 一樣擋控制字元：呼叫者自己塞多行參數會失敗，上面「herdr 收得下」的檢查才有意義（#772）。
    #[test]
    fn the_fake_herdr_rejects_control_characters_like_herdr_0_9() {
        let s = Sandbox::new();
        for bad in ["a\nb", "a\tb", "a\rb", "a\u{1b}b", "a\u{7f}b"] {
            let (out, err, rc) = s.run_full(&[("AM_AGENT_NAME", "p-1")], &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9", "--", bad]);
            assert_eq!(rc, 1, "{bad:?} {out:?}");
            assert!(err.contains("invalid_agent_argument"), "{bad:?} {err}");
        }
        let (out, _, rc) = s.run_full(&[("AM_AGENT_NAME", "p-1")], &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9", "--", "中文 'q' \"dq\" $HOME"]);
        assert_eq!(rc, 0, "{out:?}");
    }

    /// `agent start --help` 只是查用法：原樣轉給 herdr，不能把 env 補送打進呼叫者自己的 pane（2026-10-01 實際發生）。
    #[test]
    fn agent_start_help_is_passed_through_without_touching_any_pane() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [("AM_AGENT_NAME", "p-1"), ("HERDR_PANE_ID", "w1:p1"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()), ("TMPDIR", s.dir.to_str().unwrap())];
        let (out, _) = s.run(&env, &["agent", "start", "--help"]);
        assert_eq!(out, ["agent", "start", "--help"]);
        assert!(!log.exists(), "沒有任何 send-text：{:?}", std::fs::read_to_string(&log));
    }

    /// Bot-created panes carry `AM_CHILD_OF=<parent bot ID>`; inherited legacy markers still block grandchildren.
    /// 有這個標記的 pane 開 `agent start` 一律拒絕，而且 herdr 根本沒被叫到。
    #[test]
    fn a_child_pane_is_marked_and_cannot_start_a_grandchild() {
        let s = Sandbox::new();
        let parent = [("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1")];
        let (out, _) = s.run(&parent, &["pane", "split", "--pane", "w1:p1", "--env", "AM_CHILD_OF=forged"]);
        assert_eq!(env_values(&out, "AM_CHILD_OF"), vec!["b1".to_string()], "{out:?}");
        let (out, _) = s.run(&[("AM_AGENT_NAME", "p-1")], &["pane", "split", "--pane", "w1:p1"]);
        assert!(env_values(&out, "AM_CHILD_OF").is_empty(), "沒有 bot 身份的人工 shell 不標：{out:?}");

        let child = [("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1"), ("AM_CHILD_OF", "p-1")];
        let (out, _) = s.run(&child, &["pane", "split", "--pane", "w1:p2"]);
        assert_eq!(env_values(&out, "AM_CHILD_OF"), vec!["p-1".to_string()], "子代的 pane 沿用同一個 parent：{out:?}");
        let (out, err, rc) = s.run_full(&child, &["agent", "start", "grandkid", "--pane", "w1:p2"]);
        assert_eq!(rc, 77, "{out:?} {err}");
        assert!(out.is_empty(), "herdr 不能被叫到：{out:?}");
        assert!(err.contains("禁止再開子 agent") && err.contains("`p-1` 決定"), "{err}");
    }

    /// 全域 claude_codex 模式已撤回：啟動時帶進 pane 的舊 `AM_MODEL_MODE` 不能再擋 codex 開 child。
    #[test]
    fn stale_claude_codex_env_does_not_block_codex_children() {
        let s = Sandbox::new();
        let env = [("AM_AGENT_NAME", "parent"), ("AM_KIND", "codex"), ("AM_MODEL_MODE", "claude_codex")];
        let (_, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p9"]);
        assert_eq!(rc, 0, "{err}");
        assert!(!err.contains("codex 不開 child"), "{err}");
    }

    #[test]
    fn ordinary_expert_prompt_is_guarded_on_local_and_remote() {
        for (key, address) in [("AM_PORT", "7788"), ("AM_DAEMON_URL", "http://daemon:7788")] {
            let s = Sandbox::new();
            let log = s.dir.join("guard.log");
            s.install_fake_curl(&format!("printf '%s' \"$*\" > '{}'; printf '{{\"error\":\"forbidden\",\"reason\":\"executor 只接受 manager\"}}\\n403'", log.display()));
            let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PROJECT_MODE", "expert"), (key, address)];
            let (out, err, rc) = s.run_full(&env, &["agent", "prompt", "w1:p2", "work"]);
            assert_eq!(rc, 77, "{out:?} {err}");
            assert!(out.is_empty());
            assert!(err.contains("executor"), "{err}");
            assert!(std::fs::read_to_string(log).unwrap().contains("/api/relay/resolve"));
        }
        let s = Sandbox::new();
        let (_, err, rc) = s.run_full(&[("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PROJECT_MODE", "expert")], &["agent", "prompt", "w1:p2", "work"]);
        assert_eq!(rc, 77); assert!(err.contains("daemon"));
    }

    #[test]
    fn macos_local_managed_top_level_commands_are_allowlisted() {
        let s = Sandbox::new(); let log = s.dir.join("top-level.log");
        let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
        for args in [vec![], vec!["--remote", "host"], vec!["session", "attach", "x"], vec!["server", "stop"], vec!["server"], vec!["session", "stop", "x"], vec!["session", "delete", "x"], vec!["update"], vec!["config", "reset-keys"], vec!["channel", "set", "preview"], vec!["machine", "add", "x"], vec!["unknown", "command"]] {
            let (_, _, rc) = s.run_full(&env, &args); assert_eq!(rc, 75, "{args:?}");
        }
        assert!(std::fs::read_to_string(&log).unwrap_or_default().is_empty());
        for args in [vec!["status"], vec!["session", "list"], vec!["api", "snapshot"], vec!["api", "schema"], vec!["integration", "install"], vec!["--help"]] {
            let (_, err, rc) = s.run_full(&env, &args); assert_eq!(rc, 0, "{args:?}: {err}");
        }
        let (_, _, rc) = s.run_full(&[], &["session", "attach", "x"]); assert_eq!(rc, 0);
    }

    #[test]
    fn macos_local_global_flags_cannot_bypass_daemon_auth() {
        for args in [vec!["--session", "test", "agent", "prompt", "w1:p2", "work"], vec!["--machine", "local", "agent", "start", "kid", "--pane", "w1:p9"], vec!["--unknown", "x", "pane", "run", "w1:p2", "work"]] {
            let s = Sandbox::new(); let log = s.dir.join("calls.log");
            let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_TEST_NO_DAEMON", "1"), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
            let (_, _, rc) = s.run_full(&env, &args); assert_ne!(rc, 0, "{args:?}");
            assert!(std::fs::read_to_string(log).unwrap_or_default().is_empty(), "{args:?}");
        }
        for args in [vec!["--session", "test", "agent", "prompt", "w1:p2", "work"], vec!["--machine", "local", "agent", "start", "kid", "--pane", "w1:p9"]] {
            let s = Sandbox::new(); let log = s.dir.join("calls.log"); s.install_fake_curl("printf '{\"error\":\"forbidden\"}\\n403'");
            let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
            let (_, _, rc) = s.run_full(&env, &args); assert_ne!(rc, 0, "{args:?}");
            assert!(std::fs::read_to_string(log).unwrap_or_default().is_empty(), "{args:?}");
        }
    }

    #[test]
    fn macos_local_authorized_global_flags_are_forwarded_to_child_start() {
        let s = Sandbox::new(); let log = s.dir.join("global.log");
        write_script(&s.dir.join("real/herdr"), &format!("printf '%s\\n' \"$*\" >> '{}'; while [ \"$1\" = --session ] || [ \"$1\" = --machine ]; do shift 2; done; case \"$1 $2\" in 'pane get') printf '{{\"result\":{{\"pane\":{{\"agent\":null}}}}}}\\n';; 'agent get') printf '{{\"result\":{{\"agent\":{{\"pane_id\":\"w1:p9\"}}}}}}\\n';; *) printf '{{\"ok\":true}}\\n';; esac", log.display()));
        s.install_fake_curl("case \"$*\" in */api/pane-authorize*) printf '{\"allowed\":true,\"pane_id\":\"w1:p9\"}\\n200';; */api/spawn-authority*) printf 200;; */relay/spawn/begin*) printf '{\"permit_id\":\"permit\",\"spawn_id\":\"spawn\",\"child_token\":\"child-token\"}\\n200';; *) printf '{}\\n200';; esac");
        let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_AGENT_NAME", "parent"), ("AM_KIND", "codex")];
        let (_, err, rc) = s.run_full(&env, &["--machine", "local", "--session", "test", "agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9"]);
        assert_eq!(rc, 0, "{err}");
        let calls = std::fs::read_to_string(log).unwrap();
        assert!(calls.contains("--machine local --session test agent start parent-kid"), "{calls}");
    }

    #[test]
    fn macos_local_managed_pane_writes_require_daemon_and_preserve_global_flags() {
        for args in [vec!["pane", "send-text", "w1:p2", "text"], vec!["pane", "send-keys", "w1:p2", "Enter"], vec!["pane", "run", "w1:p2", "command"], vec!["pane", "close", "w1:p2"], vec!["agent", "send-keys", "peer", "Esc"], vec!["agent", "attach", "peer"], vec!["agent", "rename", "peer", "new-name"], vec!["pane", "rename", "w1:p2", "name"], vec!["pane", "input", "--right-click", "menu", "w1:p2"], vec!["pane", "report-agent", "--source", "test", "--agent", "claude", "--state", "idle", "w1:p2"], vec!["pane", "report-agent-session", "--source", "test", "--agent", "claude", "w1:p2"], vec!["pane", "release-agent", "--source", "test", "--agent", "claude", "w1:p2"], vec!["pane", "report-metadata", "--source", "test", "w1:p2"]] {
            for script in ["exit 7", "printf '{}\\n403'", "printf '{}\\n503'", "exit 28", "printf '{}\\n200'"] {
                let s = Sandbox::new(); let log = s.dir.join("calls.log"); s.install_fake_curl(script);
                let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
                let (_, _, rc) = s.run_full(&env, &args); assert_ne!(rc, 0, "{args:?} {script}");
                assert!(std::fs::read_to_string(log).unwrap_or_default().is_empty(), "{args:?} {script}");
            }
        }
        let s = Sandbox::new(); s.install_fake_curl("printf '{\"allowed\":true,\"pane_id\":\"w1:p2\"}\\n200'");
        let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788")];
        let (out, err, rc) = s.run_full(&env, &["--session", "test", "pane", "send-text", "w1:p2", "hello"]);
        assert_eq!(rc, 0, "{err}"); assert_eq!(out, ["--session", "test", "pane", "send-text", "w1:p2", "hello"]);
    }

    /// `terminal session observe` 只讀，比照 `pane read` 直接放行；`control` 會送輸入，要先過 daemon 的 pane 授權。
    #[test]
    fn managed_terminal_session_observe_passes_and_control_needs_pane_authorization() {
        let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788")];
        let s = Sandbox::new();
        s.install_fake_curl("exit 7");
        let (out, err, rc) = s.run_full(&env, &["terminal", "session", "observe", "w1:p2"]);
        assert_eq!(rc, 0, "{err}");
        assert_eq!(out, ["terminal", "session", "observe", "w1:p2"]);
        for script in ["exit 7", "printf '{}\\n403'"] {
            let s = Sandbox::new();
            s.install_fake_curl(script);
            let (_, _, rc) = s.run_full(&env, &["terminal", "session", "control", "w1:p2"]);
            assert_ne!(rc, 0, "{script}");
        }
        let s = Sandbox::new();
        s.install_fake_curl("printf '{\"allowed\":true,\"pane_id\":\"w1:p2\"}\\n200'");
        let (out, err, rc) = s.run_full(&env, &["terminal", "session", "control", "w1:p2"]);
        assert_eq!(rc, 0, "{err}");
        assert_eq!(out, ["terminal", "session", "control", "w1:p2"]);
        let (_, _, rc) = s.run_full(&env, &["terminal", "attach", "w1:p2"]);
        assert_ne!(rc, 0, "其他 terminal 子命令仍不放行");
        let (_, _, rc) = s.run_full(&env, &["terminal", "session", "control"]);
        assert_ne!(rc, 0, "沒有目標就拒絕");
    }

    #[test]
    fn macos_local_managed_actions_fail_closed_without_daemon() {
        let s = Sandbox::new(); let log = s.dir.join("calls.log");
        let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PROJECT_MODE", "parent_child"), ("AM_TEST_NO_DAEMON", "1"), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
        for args in [vec!["agent", "prompt", "w1:p2", "work"], vec!["agent", "start", "kid", "--pane", "w1:p9"]] {
            let (_, err, rc) = s.run_full(&env, &args); assert_ne!(rc, 0); assert!(err.contains("重啟"), "{err}");
        }
        assert!(std::fs::read_to_string(log).unwrap_or_default().is_empty());
    }

    #[test]
    fn macos_local_managed_prompt_never_direct_sends_on_daemon_failure() {
        for script in ["exit 7", "printf '{}\\n403'", "printf '{}\\n503'", "exit 28", "printf 'unknown\\n200'"] {
            let s = Sandbox::new(); let log = s.dir.join("calls.log"); s.install_fake_curl(script);
            let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
            let (_, _, rc) = s.run_full(&env, &["agent", "prompt", "w1:p2", "work"]); assert_ne!(rc, 0, "{script}");
            assert!(std::fs::read_to_string(log).unwrap_or_default().is_empty(), "{script}");
        }
    }

    #[test]
    fn prompt_error_body_and_retry_guidance_are_visible() {
        for (status, retry) in [(400, false), (403, false), (503, true)] {
            let s = Sandbox::new();
            s.install_fake_curl(&format!(r#"case "$*" in *relay/resolve*) printf '{{"to_bot_id":"target"}}\n200';; *) printf '{{"error":"example_code","message":"詳細原因"}}\n{}';; esac"#, status));
            let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788")];
            let (_, err, rc) = s.run_full(&env, &["agent", "prompt", "w1:p2", "--request-id", "test-id", "work"]);
            assert_ne!(rc, 0);
            assert!(err.contains("example_code") && err.contains("詳細原因"), "{err}");
            assert_eq!(err.contains("--request-id test-id"), retry, "{err}");
        }
    }

    #[test]
    fn macos_local_managed_child_start_never_calls_herdr_when_daemon_fails() {
        for script in ["exit 7", "printf 403", "printf 503", "exit 28"] {
            let s = Sandbox::new(); let log = s.dir.join("calls.log"); s.install_fake_curl(script);
            let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_AGENT_NAME", "parent"), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
            let (_, _, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p9"]); assert_ne!(rc, 0, "{script}");
            assert!(std::fs::read_to_string(log).unwrap_or_default().is_empty(), "{script}");
        }
    }

    #[test]
    fn macos_local_managed_prompt_rejects_unrecognized_successful_delivery() {
        for reply in ["{}", "not-json", "{\"turn_id\":null}"] {
            let s = Sandbox::new(); let log = s.dir.join("calls.log");
            s.install_fake_curl(&format!("case \"$*\" in *relay/resolve*) printf '{{\"to_bot_id\":\"target\"}}\\n200';; *) printf '%s\\n200' '{}';; esac", reply));
            let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
            let (_, _, rc) = s.run_full(&env, &["agent", "prompt", "w1:p2", "work"]);
            assert_ne!(rc, 0, "{reply}"); assert!(std::fs::read_to_string(log).unwrap_or_default().is_empty());
        }
    }

    #[test]
    fn macos_local_managed_prompt_uses_daemon_for_local_remote_and_results() {
        for (key, value, target, expect) in [("AM_PORT", "7788", "w1:p2", false), ("AM_DAEMON_URL", "http://daemon:7788", "worker", false), ("AM_DAEMON_URL", "http://daemon:7788", "bot:target", true)] {
            let s = Sandbox::new(); let log = s.dir.join("calls.log"); let curl_log = s.dir.join("curl.log");
            s.install_fake_curl(&format!("printf '%s\\n' \"$*\" >> '{}'; case \"$*\" in *relay/resolve*) printf '{{\"to_bot_id\":\"target\"}}\\n200';; *) printf '{{\"request_id\":\"01ARZ3NDEKTSV4RRFFQ69G5FAV\",\"turn_id\":\"turn\",\"message_id\":\"message\",\"delivery\":\"queued\"}}\\n200';; esac", curl_log.display()));
            let env = [("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "tok"), (key, value), ("AM_TEST_CALL_LOG", log.to_str().unwrap())];
            let args = if expect { vec!["agent", "prompt", target, "--expect-result", "work"] } else { vec!["agent", "prompt", target, "work"] };
            let (out, err, rc) = s.run_full(&env, &args); assert_eq!(rc, 0, "{err}");
            if expect { assert!(out.iter().any(|s| s.starts_with("request_id="))); }
            let calls = std::fs::read_to_string(curl_log).unwrap(); assert!(calls.contains("/api/relay/resolve") && calls.contains("/api/bots/target/prompt"));
            assert!(std::fs::read_to_string(log).unwrap_or_default().is_empty());
        }
    }

    #[test]
    fn obsolete_global_mode_does_not_restrict_or_propagate() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [("AM_AGENT_NAME", "parent"), ("AM_KIND", "codex"), ("AM_MODEL_MODE", "claude_codex"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()), ("TMPDIR", s.dir.to_str().unwrap())];
        let (_, _, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p9"]);
        assert_eq!(rc, 0);
        let (_, sent) = s.sourced_env();
        assert!(!sent.contains("export AM_MODEL_MODE="), "{sent}");
    }

    /// 值裡有單引號要逃脫，不然那個 export 的邊界會斷在半路。
    #[test]
    fn agent_start_reexport_escapes_single_quotes_in_values() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_OUTBOX", "/data/o'tbox"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()), ("TMPDIR", s.dir.to_str().unwrap())];
        s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        let (_, sent) = s.sourced_env();
        assert!(sent.contains(r"export AM_OUTBOX='/data/o'\''tbox'"), "{sent}");
        let quoted = s.dir.join("q'dir");
        std::fs::create_dir_all(&quoted).unwrap();
        std::fs::remove_file(&log).unwrap();
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()), ("TMPDIR", quoted.to_str().unwrap())];
        s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        let (_, sent) = s.sent_text();
        assert!(sent.starts_with(" . '") && sent.contains(r"q'\''dir"), "{sent}");
    }

    /// #389：PATH 去重（保留第一次出現的順序），而且 send-text 沒有整串 export 的痕跡；其他變數照舊完整。
    #[test]
    fn agent_start_env_file_dedupes_path_and_keeps_every_other_variable() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let base = format!("{}:{}:/usr/bin:/bin", s.dir.join("bin").display(), s.dir.join("real").display());
        let fat = format!("{base}:/opt/vercel/0.49.1:/opt/ts:/opt/vercel/0.49.1:{base}:/opt/vercel/0.49.2:/opt/ts");
        let env = [
            ("PATH", fat.as_str()),
            ("AM_AGENT_NAME", "p-1"),
            ("AM_BOT_ID", "b1"),
            ("AM_HOOK_TOKEN", "tok"),
            ("AM_PORT", "7788"),
            ("CODEX_HOME", "/home/u/.codex"),
            ("CLAUDE_CONFIG_DIR", "/home/u/.claude-cc2"),
            ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        let (_, body) = s.sourced_env();
        let want = format!("{base}:/opt/vercel/0.49.1:/opt/ts:/opt/vercel/0.49.2");
        assert!(body.contains(&format!("export PATH='{want}'\n")), "{body}");
        for kv in ["AM_BOT_ID='b1'", "CODEX_HOME='/home/u/.codex'", "CLAUDE_CONFIG_DIR='/home/u/.claude-cc2'", "AM_AGENT_NAME='p-1-kid'"] {
            assert!(body.contains(&format!("export {kv}\n")), "{kv} 要完整帶到：{body}");
        }
        let (_, on_screen) = s.sent_text();
        assert!(!on_screen.contains("export") && !on_screen.contains("/opt/"), "畫面上只有 source 一行：{on_screen}");
    }

    /// 暫存檔不准放 scratchpad／outbox：`$TMPDIR` 指到那裡就改用 /tmp。
    #[test]
    fn the_env_file_never_lands_in_a_scratchpad_or_outbox() {
        for bad in ["scratchpad", "outbox/bot1"] {
            let s = Sandbox::new();
            let log = s.dir.join("sendtext.log");
            let dir = s.dir.join(bad);
            std::fs::create_dir_all(&dir).unwrap();
            let env = [("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()), ("TMPDIR", dir.to_str().unwrap())];
            s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
            let (_, text) = s.sent_text();
            assert!(text.starts_with(" . '/tmp/am-env."), "{bad}：{text}");
            let file = text.trim().strip_prefix(". '").unwrap().split('\'').next().unwrap().to_string();
            let _ = std::fs::remove_file(file);
        }
    }

    /// 暫存檔寫不出來（目錄不存在）：退回逐行 export，環境不能丟。
    #[test]
    fn an_unwritable_env_file_falls_back_to_inline_exports() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()), ("TMPDIR", "/nonexistent-am-dir")];
        s.run(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        let text = s.sent_text().1;
        assert!(text.contains("export AM_AGENT_NAME='p-1-kid'; "), "{text}");
    }

    #[test]
    fn an_unwritable_child_credential_file_refuses_to_start() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "7788"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()), ("TMPDIR", "/nonexistent-am-dir")];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        assert_eq!(rc, 75, "{err}");
        assert!(out.is_empty() && !log.exists());
        assert!(err.contains("無法安全注入"));
    }

    /// `--pane` 沒給（herdr 自己會因為缺必要旗標報錯）：shim 沒有目標可補，不猜、不炸。
    #[test]
    fn agent_start_without_a_pane_does_not_reexport_anything() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [("AM_AGENT_NAME", "p-1"), ("CLAUDE_CONFIG_DIR", "/home/u/.claude-cc2"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap())];
        let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", "claude"]);
        assert_eq!(out, ["agent", "start", "p-1-kid", "--kind", "claude"]);
        assert!(!log.exists() || std::fs::read_to_string(&log).unwrap().trim().is_empty(), "沒有目標 pane，不猜著補");
    }

    /// 2026-10-02：別顆 bot 拿錯 pane id、指到一個正在跑 agent 的 pane——補送 env 那行會打進那顆 agent 的輸入框。
    /// `pane get` 說裡面有 agent 就擋；問不到（pane 不在）照舊交給 herdr。
    #[test]
    fn agent_start_never_types_into_a_pane_that_already_runs_an_agent() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let busy = r#"{"id":"cli:pane:get","result":{"pane":{"agent":"claude","agent_status":"working","pane_id":"w2:p3"}}}"#;
        let env = [("AM_AGENT_NAME", "p-1"), ("HERDR_PANE_ID", "w1:p1"), ("AM_TEST_PANE_JSON", busy), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap())];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w2:p3"]);
        assert_eq!(rc, 2, "{err}");
        assert!(out.is_empty() && err.contains("已經在跑 claude"), "{out:?} {err}");
        assert!(!log.exists() || std::fs::read_to_string(&log).unwrap().trim().is_empty(), "那顆 agent 一個字都不能收到");
        let shell = r#"{"id":"cli:pane:get","result":{"pane":{"agent":null,"agent_status":"unknown","pane_id":"w2:p4"}}}"#;
        let env = [("AM_AGENT_NAME", "p-1"), ("HERDR_PANE_ID", "w1:p1"), ("AM_TEST_PANE_JSON", shell), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap())];
        let (_, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w2:p4"]);
        assert_eq!(rc, 0, "{err}");
    }

    /// 2026-10-01：`pane split` 失敗、`--pane ""` 傳下來時，shim 退回 $HERDR_PANE_ID（呼叫者自己的 pane），
    /// 把補送 env 那一行打進了使用者的輸入框。空的 `--pane`、沒帶、指到自己，都不能碰自己的 pane。
    #[test]
    fn agent_start_never_types_into_the_callers_own_pane() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let base = [("AM_AGENT_NAME", "p-1"), ("HERDR_PANE_ID", "w1:p1"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap()), ("TMPDIR", s.dir.to_str().unwrap())];
        let (out, _) = s.run(&base, &["agent", "start", "kid", "--kind", "claude", "--pane", ""]);
        assert_eq!(&out[..3], ["agent", "start", "p-1-kid"]);
        let managed: Vec<(&str, &str)> = base.iter().copied().chain([("AM_BOT_ID", "b1"), ("AM_HOOK_TOKEN", "tok"), ("AM_PORT", "1")]).collect();
        for argv in [&["agent", "start", "kid", "--kind", "claude", "--pane", ""][..], &["agent", "start", "kid", "--kind", "claude"][..]] {
            let (out, err, rc) = s.run_full(&managed, argv);
            assert_eq!(rc, 2, "{argv:?} {err}");
            assert!(out.is_empty() && err.contains("pane split"), "{argv:?} {out:?} {err}");
        }
        let (out, err, rc) = s.run_full(&base, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p1"]);
        assert_eq!(rc, 2, "{err}");
        assert!(out.is_empty(), "{out:?}");
        assert!(!log.exists() || std::fs::read_to_string(&log).unwrap().trim().is_empty(), "自己的 pane 一個字都不能收到");
    }

    /// 只有 `AM_TEST_REAL_HERDR=1` 才拿真的 herdr 來驗；pane 裡本來就有 `AM_REAL_HERDR`／PATH 上的 herdr，
    /// 不能當成同意（#1149）。
    fn real_herdr_opt_in(opt_in: Option<&str>) -> bool {
        opt_in == Some("1")
    }

    #[test]
    fn the_real_herdr_check_is_opt_in() {
        assert!(!real_herdr_opt_in(None), "pane 裡有 AM_REAL_HERDR 也不跑");
        assert!(!real_herdr_opt_in(Some("")) && !real_herdr_opt_in(Some("0")));
        assert!(real_herdr_opt_in(Some("1")));
    }

    /// 明講 `AM_TEST_REAL_HERDR=1` 時，把 shim 產生的 argv 丟給真的 herdr 的 parser：在最後（`--` 之前）放一個假旗標，
    /// 回報的未知選項是那個假旗標，就代表前面每個參數它都認得。手動驗證：
    /// `AM_TEST_REAL_HERDR=1 cargo test -p agents-managerd -- the_generated_argv_parses_with_the_real_herdr`。
    #[test]
    fn the_generated_argv_parses_with_the_real_herdr() {
        if !real_herdr_opt_in(std::env::var("AM_TEST_REAL_HERDR").ok().as_deref()) {
            eprintln!("skip: AM_TEST_REAL_HERDR=1 才拿真的 herdr 驗 argv");
            return;
        }
        let Some(real) = real_herdr() else { panic!("AM_TEST_REAL_HERDR=1 但找不到真的 herdr") };
        let s = Sandbox::new();
        let cases: [Vec<&str>; 4] = [
            vec!["agent", "start", "review", "--kind", "claude", "--pane", "w1:p1", "--env", "AM_INSTANCE=forged"],
            vec!["pane", "split", "--pane", "w1:p1", "--direction", "right", "--env", "AM_DATA_DIR=/forged"],
            vec!["tab", "create", "--workspace", "w1", "--env=AM_INSTANCE=forged"],
            vec!["workspace", "create", "--cwd", "/tmp", "--env", "AM_INSTANCE=forged"],
        ];
        for parent in PARENTS {
            for args in &cases {
                let (mut out, _) = s.run(parent, args);
                let at = out.iter().position(|a| a == "--").unwrap_or(out.len());
                out.insert(at, "--am-dry-parse".into());
                let mut cmd = std::process::Command::new(&real);
                cmd.args(&out);
                for (key, _) in std::env::vars() {
                    if key.starts_with("AM_") || key.starts_with("HERDR_") {
                        cmd.env_remove(key);
                    }
                }
                cmd.env("HERDR_SOCKET_PATH", s.dir.join("no-such-herdr.sock")).env("HOME", &s.dir).env("TMPDIR", &s.dir);
                let res = cmd.output().unwrap();
                let text = format!("{}{}", String::from_utf8_lossy(&res.stdout), String::from_utf8_lossy(&res.stderr));
                assert!(
                    text.contains("unknown option: --am-dry-parse") || text.contains("unexpected argument '--am-dry-parse'"),
                    "真的 herdr 不認得 shim 產生的參數：parent={parent:?} argv={out:?}\n{text}"
                );
            }
        }
    }

    /// PATH 上第一個不是 agents-manager shim 的 herdr（或 `AM_REAL_HERDR`）。
    fn real_herdr() -> Option<std::path::PathBuf> {
        if let Some(p) = std::env::var_os("AM_REAL_HERDR").map(std::path::PathBuf::from).filter(|p| p.is_file()) {
            return Some(p);
        }
        std::env::split_paths(&std::env::var_os("PATH")?)
            .map(|d| d.join("herdr"))
            .find(|p| p.is_file() && !std::fs::read(p).map(|b| b.starts_with(b"#!")).unwrap_or(true))
    }

    #[test]
    fn every_other_subcommand_is_forwarded_verbatim() {
        let s = Sandbox::new();
        let (out, err) = s.run(&[("AM_AGENT_NAME", "p-1")], &["agent", "list"]);
        assert_eq!(out, ["agent", "list"]);
        assert_eq!(err, "");
    }

    fn curl_log(s: &Sandbox) -> std::path::PathBuf {
        let log = s.dir.join("curl.log");
        s.install_fake_curl(&format!(
            "printf '%s\\n' \"$*\" >> '{}'\n\
             case \"$*\" in\n\
               */api/pane-authorize*) printf '{{\"allowed\":true,\"pane_id\":\"w1:p9\"}}\\n200'; exit 0 ;;\n\
               */api/spawn-authority*) printf '200'; exit 0 ;;\n\
                   */relay/spawn/begin*) printf '{{\"permit_id\":\"test-permit\",\"spawn_id\":\"test-spawn\",\"child_token\":\"test-child-token\"}}\\n200'; exit 0 ;;\n\
               */relay/spawn/abort*) printf '{{\"released\":true}}\\n200'; exit 0 ;;\n\
               */relay/spawn/finish*) printf '{{\"registered\":true}}\\n200'; exit 0 ;;\n\
             esac\n",
            log.display()
        ));
        log
    }

    #[test]
    fn spawn_gate_credentials_are_not_exposed_in_curl_arguments() {
        let s = Sandbox::new();
        let argv_log = s.dir.join("curl-argv.log");
        let headers_log = s.dir.join("curl-headers.log");
        s.install_fake_curl(&format!(
            "printf '%s\\n' \"$*\" >> '{}'\n\
             cat >> '{}'\n\
             case \"$*\" in\n\
               */api/spawn-authority*) printf '200'; exit 0 ;;\n\
                   */relay/spawn/begin*) printf '{{\"permit_id\":\"test-permit\",\"spawn_id\":\"test-spawn\",\"child_token\":\"test-child-token\"}}\\n200'; exit 0 ;;\n\
               */relay/spawn/finish*) printf '{{\"registered\":true}}\\n200'; exit 0 ;;\n\
               */relay/spawn/abort*) printf '{{\"released\":true}}\\n200'; exit 0 ;;\n\
             esac\n",
            argv_log.display(),
            headers_log.display()
        ));
        write_script(
            &s.dir.join("real/herdr"),
            "if [ \"$1 $2\" = \"pane get\" ]; then exit 1; fi\n\
             if [ -n \"$AM_TEST_HERDR_RC\" ]; then exit \"$AM_TEST_HERDR_RC\"; fi\n\
             printf '%s\\n' '{\"pane_id\":\"w1:p2\"}'\n",
        );
        let token = "test-secret-token-should-not-be-in-argv";
        let common = [
            ("AM_BOT_ID", "b1"),
            ("AM_BOT_TOKEN", token),
            ("AM_PORT", "7788"),
        ];
        let (out, err, rc) = s.run_full(&common, &["pane", "split", "--pane", "w1:p1"]);
        assert_eq!(rc, 0, "{out:?} {err}");
        assert!(!out.join("\n").contains(token), "{out:?}");
        assert!(!err.contains(token), "{err}");

        let failing = [
            ("AM_BOT_ID", "b1"),
            ("AM_BOT_TOKEN", token),
            ("AM_PORT", "7788"),
            ("AM_TEST_HERDR_RC", "5"),
        ];
        let (out, err, rc) = s.run_full(&failing, &["pane", "split", "--pane", "w1:p1"]);
        assert_eq!(rc, 5, "{out:?} {err}");
        assert!(!out.join("\n").contains(token), "{out:?}");
        assert!(!err.contains(token), "{err}");

        let argv = std::fs::read_to_string(argv_log).unwrap();
        assert!(!argv.contains(token), "credential leaked through curl argv: {argv}");
        let headers = std::fs::read_to_string(headers_log).unwrap();
        assert_eq!(
            headers.matches(&format!("X-AM-Bot-Token: {token}")).count(),
            4,
            "begin, finish, begin, abort must receive the header over stdin: {headers}"
        );

        let shim = s.dir.join("bin/herdr");
        let sourced_shim = s.dir.join("bin/herdr-sourced");
        std::fs::rename(&shim, &sourced_shim).unwrap();
        write_script(
            &shim,
            &format!("set -x\n. '{}' \"$@\"\n", sourced_shim.display()),
        );
        let (out, err, rc) = s.run_full(&common, &["pane", "split", "--pane", "w1:p1"]);
        assert_eq!(rc, 0, "{out:?} {err}");
        assert!(!out.join("\n").contains(token), "{out:?}");
        assert!(
            !err.contains(token),
            "credential leaked through shell tracing: {err}"
        );
    }

    /// #664：agent start 失敗要 abort，不能把 permit 留到 daemon 重啟。
    #[test]
    fn a_failed_agent_start_releases_the_spawn_permit() {
        let s = Sandbox::new();
        let log = curl_log(&s);
        let env = [
            ("AM_AGENT_NAME", "parent"),
            ("AM_BOT_ID", "b1"),
            ("AM_HOOK_TOKEN", "tok"),
            ("AM_PORT", "7788"),
            ("HERDR_PANE_ID", "w1:p0"),
            ("AM_TEST_HERDR_RC", "3"),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p1"]);
        assert_eq!(rc, 3, "{out:?} {err}");
        let sent = std::fs::read_to_string(&log).unwrap();
        assert!(sent.contains("/relay/spawn/abort"), "{sent}");
        assert!(!sent.contains("/relay/spawn/finish"), "失敗沒有新 pane，不能 finish：{sent}");
    }

    /// issue #1790：`agent start` 成功後，shim 一律向 daemon 登記「這顆 pane 是我（`AM_BOT_ID`）開的」，
    /// daemon 之後以它認 parent，不看 herdr 名字前綴。
    #[test]
    fn a_successful_agent_start_registers_the_pane_as_this_bots_own() {
        let s = Sandbox::new();
        let log = curl_log(&s);
        let env = [
            ("AM_RUN_ID", "run-b1"),
            ("AM_AGENT_NAME", "parent"),
            ("AM_BOT_ID", "b1"),
            ("AM_HOOK_TOKEN", "tok"),
            ("AM_PORT", "7788"),
            ("HERDR_PANE_ID", "w1:p0"),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p1"]);
        assert_eq!(rc, 0, "{out:?} {err}");
        let sent = std::fs::read_to_string(&log).unwrap();
        let claim: Vec<&str> = sent.lines().filter(|l| l.contains("/relay/spawn/claim")).collect();
        assert_eq!(claim.len(), 1, "登記一次：{sent}");
        assert!(claim[0].contains("parent_run_id=run-b1"), "{}", claim[0]);
        assert!(claim[0].contains("bot_id=b1") && claim[0].contains("pane_id=w1:p1"), "{}", claim[0]);
    }

    /// issue #1790：登記失敗（daemon 回 5xx、連不上）只印 warn，`agent start` 照樣成功。
    #[test]
    fn a_failed_spawn_claim_does_not_fail_agent_start() {
        let s = Sandbox::new();
        s.install_fake_curl(
            "case \"$*\" in\n\
               */api/pane-authorize*) printf '{\"allowed\":true,\"pane_id\":\"w1:p9\"}\\n200'; exit 0 ;;\n\
               */api/spawn-authority*) printf '200'; exit 0 ;;\n\
                   */relay/spawn/begin*) printf '{\"permit_id\":\"test-permit\",\"spawn_id\":\"test-spawn\",\"child_token\":\"test-child-token\"}\\n200'; exit 0 ;;\n\
               */relay/spawn/finish*) printf '{\"registered\":true}\\n200'; exit 0 ;;\n\
               */relay/spawn/claim*) printf '{}\\n503'; exit 0 ;;\n\
             esac\n",
        );
        let env = [
            ("AM_AGENT_NAME", "parent"),
            ("AM_BOT_ID", "b1"),
            ("AM_HOOK_TOKEN", "tok"),
            ("AM_PORT", "7788"),
            ("HERDR_PANE_ID", "w1:p0"),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p1"]);
        assert_eq!(rc, 0, "登記失敗不能讓 start 失敗：{out:?} {err}");
        assert!(err.contains("登記") && err.contains("w1:p1"), "要有一行 warn：{err}");
    }

    /// issue #1790：遠端 bot（沒有 `AM_PORT`）打不到 daemon，登記改寫進自己 bot 的 hook spool（跟報備同一條路）。
    #[test]
    fn a_remote_bots_agent_start_spools_a_spawn_claim() {
        let s = Sandbox::new();
        let log = curl_log(&s);
        let home = s.dir.join("home");
        let spool = home.join(".config/agents-manager/bots/B-REMOTE/hook-spool.d");
        std::fs::create_dir_all(spool.parent().unwrap()).unwrap();
        let home_s = home.to_string_lossy().to_string();
        let env = [
            ("AM_RUN_ID", "run-b1"),
            ("HOME", home_s.as_str()),
            ("AM_AGENT_NAME", "parent"),
            ("AM_BOT_ID", "B-REMOTE"),
            ("AM_KIND", "claude"),
            ("AM_HOOK_TOKEN", "tok"),
            ("HERDR_PANE_ID", "w1:p0"),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p1"]);
        assert_eq!(rc, 0, "{out:?} {err}");
        let files: Vec<_> = std::fs::read_dir(&spool).unwrap().map(|e| e.unwrap().path()).filter(|p| p.extension().is_some_and(|x| x == "json")).collect();
        assert_eq!(files.len(), 1, "一則登記：{files:?}");
        let body: serde_json::Value = serde_json::from_str(std::fs::read_to_string(&files[0]).unwrap().trim()).unwrap();
        assert_eq!(body["bot_id"], "B-REMOTE");
        assert_eq!(body["payload"]["hook_event_name"], "AmSpawnClaim");
        assert_eq!(body["payload"]["pane_id"], "w1:p1");
        assert_eq!(body["payload"]["parent_run_id"], "run-b1");
        assert_eq!(body["run_id"], "run-b1");
        assert!(!std::fs::read_to_string(&log).unwrap_or_default().contains("/relay/spawn/claim"), "遠端不打 curl");
    }

    /// herdr 回 timeout（agent 還沒起好、之後才起來）也要登記：2026-10-16 mac_builder ro-ocr 開 cifable 就是這樣漏登記。
    #[test]
    fn a_timed_out_agent_start_still_spools_a_spawn_claim() {
        let s = Sandbox::new();
        let home = s.dir.join("home");
        let spool = home.join(".config/agents-manager/bots/B-REMOTE/hook-spool.d");
        std::fs::create_dir_all(spool.parent().unwrap()).unwrap();
        let home_s = home.to_string_lossy().to_string();
        let env = [
            ("AM_RUN_ID", "run-b1"),
            ("HOME", home_s.as_str()),
            ("AM_AGENT_NAME", "parent"),
            ("AM_BOT_ID", "B-REMOTE"),
            ("AM_KIND", "claude"),
            ("AM_HOOK_TOKEN", "tok"),
            ("HERDR_PANE_ID", "w1:p0"),
            ("AM_TEST_HERDR_RC", "1"),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p1"]);
        assert_eq!(rc, 1, "herdr 的失敗碼照樣傳回：{out:?} {err}");
        assert!(err.contains("尚未確認名稱 parent-kid") && err.contains("不要重複開啟"), "{err}");
        let files: Vec<_> = std::fs::read_dir(&spool).unwrap().map(|e| e.unwrap().path()).filter(|p| p.extension().is_some_and(|x| x == "json")).collect();
        assert_eq!(files.len(), 1, "start 失敗（timeout）也有一則登記：{files:?}");
        let body: serde_json::Value = serde_json::from_str(std::fs::read_to_string(&files[0]).unwrap().trim()).unwrap();
        assert_eq!(body["payload"]["pane_id"], "w1:p1");
        assert_eq!(body["payload"]["parent_run_id"], "run-b1");
        assert_eq!(body["run_id"], "run-b1");
    }

    /// 成功回覆仍需查名稱；失敗時保留 parent claim，不自動重開或送任務。
    #[test]
    fn macos_local_child_start_requires_the_registered_name_to_match_its_pane() {
        for (lookup, expected_rc) in [("", 0), ("missing", 1), ("wrong-pane", 1)] {
            let s = Sandbox::new();
            let home = s.dir.join("home");
            let spool = home.join(".config/agents-manager/bots/B-REMOTE/hook-spool.d");
            std::fs::create_dir_all(spool.parent().unwrap()).unwrap();
            let home_s = home.to_string_lossy().to_string();
            let calls_path = s.dir.join("calls.log");
            let calls_s = calls_path.to_string_lossy().to_string();
            let env = [
                ("HOME", home_s.as_str()),
                ("AM_AGENT_NAME", "parent"),
                ("AM_BOT_ID", "B-REMOTE"),
                ("AM_KIND", "codex"),
                ("HERDR_PANE_ID", "w1:p0"),
                ("AM_TEST_START_LOOKUP", lookup),
                ("AM_TEST_CALL_LOG", calls_s.as_str()),
            ];
            let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p1"]);
            assert_eq!(rc, expected_rc, "{lookup}: {out:?} {err}");
            if expected_rc == 0 {
                assert_eq!(&out[..3], ["agent", "start", "parent-kid"]);
            } else {
                assert!(out.is_empty(), "do not emit an unverified success response: {out:?}");
            }
            assert_eq!(err.contains("名稱登錄未確認"), expected_rc != 0, "{err}");
            if expected_rc != 0 {
                assert!(err.contains("禁止重複開啟或對該名稱派工"), "{err}");
            }
            let claims: Vec<_> = std::fs::read_dir(&spool).unwrap().map(|e| e.unwrap().path()).collect();
            assert_eq!(claims.len(), 1, "{lookup}: parent claim must survive");
            let claim: serde_json::Value = serde_json::from_slice(&std::fs::read(&claims[0]).unwrap()).unwrap();
            assert_eq!(claim["payload"]["pane_id"], "w1:p1");
            let calls = std::fs::read_to_string(calls_path).unwrap();
            assert_eq!(calls.lines().filter(|l| *l == "agent start").count(), 1, "no start retry: {calls}");
            assert!(!calls.contains("agent prompt") && !calls.contains("agent rename") && !calls.contains("pane split"), "no automatic recovery actions: {calls}");
        }
    }

    /// #664：herdr 還在跑時被中斷，trap 也要 abort。
    #[test]
    fn an_interrupted_agent_start_releases_the_spawn_permit() {
        let s = Sandbox::new();
        let log = curl_log(&s);
        let env = [
            ("AM_AGENT_NAME", "parent"),
            ("AM_BOT_ID", "b1"),
            ("AM_HOOK_TOKEN", "tok"),
            ("AM_PORT", "7788"),
            ("HERDR_PANE_ID", "w1:p0"),
            ("AM_TEST_SIGNAL_PARENT", "1"),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p1"]);
        assert_eq!(rc, 130, "{out:?} {err}");
        let sent = std::fs::read_to_string(&log).unwrap();
        assert!(sent.contains("/relay/spawn/abort"), "{sent}");
    }

    #[test]
    fn macos_local_spawn_model_shim_rewrites_supported_spellings_without_rewriting_prompt_arguments() {
        let s = Sandbox::new();
        s.install_fake_curl(r#"
            case "$*" in
                */api/pane-authorize*) printf '{"allowed":true,"pane_id":"w1:p9"}\n200';;
                */api/spawn-authority*) printf 200;;
                */relay/spawn/begin*model=AsTrA*) printf '{"permit_id":"permit","spawn_id":"spawn","child_token":"test","resolved_model":"gpt-7.2-astra"}\n200';;
                */relay/spawn/begin*) printf '{"error":"model argument missing"}\n422';;
                *) printf '{}\n200';;
            esac
        "#);
        let env = [("AM_AGENT_NAME", "parent"), ("AM_BOT_ID", "b1")];
        for (model_args, expected) in [
            (&["--model", "AsTrA"][..], "gpt-7.2-astra"),
            (&["--model=AsTrA"][..], "--model=gpt-7.2-astra"),
            (&["-m", "AsTrA"][..], "gpt-7.2-astra"),
            (&["-m=AsTrA"][..], "-m=gpt-7.2-astra"),
            (&["-c", "model=AsTrA"][..], "model=gpt-7.2-astra"),
            (&["-c", "model=\"AsTrA\""][..], "model=\"gpt-7.2-astra\""),
        ] {
            let mut args = vec!["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--"];
            args.extend_from_slice(model_args);
            args.extend(["fork", "--last", "--", "--model=AsTrA"]);
            let (out, err, rc) = s.run_full(&env, &args);
            assert_eq!(rc, 0, "{model_args:?}: {out:?} {err}");
            assert!(out.iter().any(|arg| arg == expected), "{out:?}");
            assert!(out.iter().any(|arg| arg == "--model=AsTrA"), "{out:?}");
            assert!(err.contains("模型 AsTrA 解析為 gpt-7.2-astra"), "{err}");
            if model_args[0] == "-c" {
                assert_eq!(out.iter().filter(|arg| *arg == expected).count(), 2, "{out:?}");
            }
        }
    }

    #[test]
    fn macos_local_spawn_model_shim_prints_a_422_and_never_calls_herdr() {
        let s = Sandbox::new();
        s.install_fake_curl(r#"
            case "$*" in
                */api/pane-authorize*) printf '{"allowed":true,"pane_id":"w1:p9"}\n200';;
                */api/spawn-authority*) printf 200;;
                */relay/spawn/begin*model=gpt-6-astra*) printf '{"error":"上一代模型，請改用 gpt-7.2-astra 或 astra。"}\n422';;
                *) exit 7;;
            esac
        "#);
        let calls = s.dir.join("herdr-calls");
        let env = [("AM_AGENT_NAME", "parent"), ("AM_BOT_ID", "b1"), ("AM_TEST_CALL_LOG", calls.to_str().unwrap())];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9", "--", "-m=gpt-6-astra"]);
        assert_eq!(rc, 2, "{out:?} {err}");
        assert!(err.contains("上一代模型，請改用 gpt-7.2-astra 或 astra。"), "{err}");
        assert!(!calls.exists());
    }

    #[test]
    fn macos_local_spawn_model_cli_uses_the_daemon_url_or_local_port_and_bot_headers() {
        let s = Sandbox::new();
        s.install_fake_curl(r#"
            cat > "$TMPDIR/models-headers"
            printf '%s\n' "$@" > "$TMPDIR/models-args"
            printf '{"models":[{"id":"a-cached-model"}]}\n'
        "#);
        for (settings, url) in [
            (("AM_PORT", "7788"), "http://127.0.0.1:7788/api/models"),
            (("AM_DAEMON_URL", "http://daemon:7788/"), "http://daemon:7788/api/models"),
        ] {
            let (out, err, rc) = s.run_full(
                &[("AM_BOT_ID", "bot"), ("AM_BOT_TOKEN", "test-proof"), settings],
                &["models", "--kind", "codex", "--identity", "codex-test"],
            );
            assert_eq!(rc, 0, "{out:?} {err}");
            assert!(out[0].contains("a-cached-model"), "{out:?}");
            let args = std::fs::read_to_string(s.dir.join("models-args")).unwrap();
            for expected in [url, "kind=codex", "self_host=1", "identity=codex-test"] {
                assert!(args.lines().any(|arg| arg == expected), "{args}");
            }
            let headers = std::fs::read_to_string(s.dir.join("models-headers")).unwrap();
            assert_eq!(headers, "X-AM-Bot-Id: bot\nX-AM-Bot-Token: test-proof\n");
        }
    }

    /// 遠端沒有 AM_PORT 時也必須用明確的 daemon URL 授權。
    #[test]
    fn a_remote_bot_uses_daemon_url_to_spawn_children() {
        let s = Sandbox::new();
        let log = curl_log(&s);
        let created = r#"{"id":"pane.created","result":{"pane":{"pane_id":"w1:p-child"}}}"#;
        let env = [
            ("AM_AGENT_NAME", "parent"),
            ("AM_BOT_ID", "b1"),
            ("AM_BOT_TOKEN", "tok"),
            ("HERDR_PANE_ID", "w1:p0"),
            ("AM_TEST_CREATE_JSON", created),
            ("TMPDIR", s.dir.to_str().unwrap()),
        ];
        let (out, err, rc) = s.run_full(&env, &["pane", "split", "--pane", "w1:p1"]);
        assert_eq!(rc, 0, "{out:?} {err}");
        assert!(!out.is_empty(), "herdr pane split 要真的跑：{err}");
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--pane", "w1:p1"]);
        assert_eq!(rc, 0, "{out:?} {err}");
        assert!(!err.contains("拒絕"), "{err}");
        let calls = std::fs::read_to_string(&log).unwrap();
        assert!(calls.contains("http://daemon:7788/api/spawn-authority") && calls.contains("/relay/spawn/begin"), "{calls}");
        assert!(!calls.contains("127.0.0.1"), "{calls}");
    }

    /// #665：母名已經 32 字時，子 agent 不能被改成母 bot 自己；不同字尾也不能撞成同一個名字。
    #[test]
    fn a_child_of_a_max_length_parent_is_not_renamed_to_the_parent() {
        let s = Sandbox::new();
        let parent = "paaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
        assert_eq!(parent.len(), 32, "{parent}");
        let env = [("AM_AGENT_NAME", parent), ("HERDR_PANE_ID", "w1:p1")];
        let mut names = Vec::new();
        for suffix in ["review", "reviewer2"] {
            let (out, err, rc) = s.run_full(&env, &["agent", "start", suffix]);
            assert_eq!(rc, 0, "{suffix}: {out:?} {err}");
            let name = out.iter().find(|a| *a != "agent" && *a != "start").cloned().unwrap();
            assert_ne!(name, parent, "{err}");
            assert!(name.len() <= 32 && name.contains('-'), "{name}");
            assert!(err.contains(&name), "{err}");
            names.push(name);
        }
        assert_ne!(names[0], names[1], "兩個字尾不能截成同一個名字：{names:?}");

        let mut prompt_env = env.to_vec();
        prompt_env.push(("AM_TEST_AGENTS", names[0].as_str()));
        let (out, err, rc) = s.run_full(&prompt_env, &["agent", "prompt", "review", "please check"]);
        assert_eq!(rc, 0, "{out:?} {err}");
        assert_eq!(out.first().map(String::as_str), Some("agent"));
        assert_eq!(out.get(1).map(String::as_str), Some("prompt"));
        assert_ne!(out.get(2).map(String::as_str), Some(parent), "prompt 不能打回母 bot：{out:?}");
        assert_eq!(out.get(2).map(String::as_str), Some(names[0].as_str()), "prompt 用的名字要跟 start 一樣：{out:?}");
    }

    /// 子 agent 的 codex 環境：回 `(sandbox, instructions 檔, CODEX_HOME)`。
    fn codex_child(s: &Sandbox, body: &[u8]) -> (std::path::PathBuf, std::path::PathBuf) {
        let f = s.dir.join("instructions.md");
        std::fs::write(&f, body).unwrap();
        (f, s.dir.join("codex-home"))
    }

    fn start_codex(s: &Sandbox, f: &Path, home: &Path, bot: &str) -> (Vec<String>, String, i32) {
        s.run_full(
            &[("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", bot), ("AM_INSTRUCTIONS_FILE", f.to_str().unwrap()), ("CODEX_HOME", home.to_str().unwrap())],
            &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9"],
        )
    }

    /// codex 讀到壞掉的 profile 會整個起不來（`TOML parse error`，真 codex 0.160 實測）。指示檔裡的控制字元
    /// （ESC、DEL、單獨的 CR、表單換頁…）在 TOML 多行字面字串裡不合法，所以要先濾掉；tab、換行、中文、反斜線、
    /// 結尾的單引號照舊保留。
    #[test]
    fn the_codex_profile_is_valid_toml_whatever_control_characters_the_instructions_hold() {
        let cases: [&[u8]; 6] = [
            b"rule\x1b[31mred\x1b[0m\x7f\x0c end\r\nnext\rlone-cr\ttab \\ \xe4\xb8\xad\xe6\x96\x87\n",
            b"ends with one quote '\n",
            b"ends with two quotes ''\n",
            b"has '' and ' inside, but never three\n",
            b"\nstarts with a blank line\n",
            b"C1 controls \xc2\x80\xc2\x85\xc2\x9f between text\n",
        ];
        let expected = |raw: &[u8]| -> String {
            String::from_utf8(raw.to_vec())
                .unwrap()
                .chars()
                .filter(|c| *c == '\t' || *c == '\n' || !c.is_control())
                .collect::<String>()
                .trim_end_matches('\n')
                .to_string()
        };
        for (i, raw) in cases.iter().enumerate() {
            let s = Sandbox::new();
            let (f, home) = codex_child(&s, raw);
            let (out, err, rc) = start_codex(&s, &f, &home, "b1");
            assert_eq!(rc, 0, "case {i}: {err}");
            assert!(out.iter().any(|a| a == "-p"), "case {i}: 指示該帶上：{out:?} {err}");
            let text = std::fs::read_to_string(home.join("am-child-b1.config.toml")).unwrap();
            let parsed: toml::Table = toml::from_str(&text).unwrap_or_else(|e| panic!("case {i}: profile 不是合法 TOML：{e}\n{text:?}"));
            let got = parsed["developer_instructions"].as_str().unwrap();
            let (prefix, suffix) = got.rsplit_once("\n\n").expect("尾端應附 codex Co-Authored-By 規則");
            assert!(suffix.contains("Co-Authored-By: OpenAI Codex <noreply@openai.com>"), "case {i}: {suffix}");
            assert_eq!(prefix.trim_start_matches('\n'), expected(raw).trim_start_matches('\n'), "case {i}");
        }
    }

    /// profile 內容是 AG Man 的規則：0600；寫到一半被殺掉留下的暫存檔、以及很久沒用的別顆 bot 的 profile 要清掉
    /// （profile 每次開 child 都重寫，所以刪掉舊的不會害到誰），但 CODEX_HOME 裡不是我們的檔案一個都不能動。
    #[test]
    fn the_codex_profile_is_private_and_stale_leftovers_are_swept() {
        use std::os::unix::fs::PermissionsExt as _;
        let s = Sandbox::new();
        let (f, home) = codex_child(&s, b"rules\n");
        std::fs::create_dir_all(&home).unwrap();
        let now = std::time::SystemTime::now();
        let old_tmp = now - std::time::Duration::from_secs(10 * 60 + 5);
        let old_profile_at = now - std::time::Duration::from_secs(30 * 24 * 3600 + 5);
        let old_unmanaged = now - std::time::Duration::from_secs(40 * 24 * 3600);
        let age = |p: &Path, t: std::time::SystemTime| std::fs::File::options().write(true).open(p).unwrap().set_modified(t).unwrap();
        let stale_tmp = home.join("am-child-b1.config.toml.4242");
        let old_profile = home.join("am-child-gone.config.toml");
        let fresh_profile = home.join("am-child-live.config.toml");
        let mine = home.join("mine.config.toml");
        let main_cfg = home.join("config.toml");
        for p in [&stale_tmp, &old_profile, &fresh_profile, &mine, &main_cfg] {
            std::fs::write(p, "x = 1\n").unwrap();
        }
        age(&stale_tmp, old_tmp);
        age(&old_profile, old_profile_at);
        age(&mine, old_unmanaged);
        age(&main_cfg, old_unmanaged);
        let (_, err, rc) = start_codex(&s, &f, &home, "b1");
        assert_eq!(rc, 0, "{err}");
        let mode = std::fs::metadata(home.join("am-child-b1.config.toml")).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600, "profile 帶著 AG Man 規則，不該全世界可讀");
        assert!(!stale_tmp.exists(), "寫到一半被殺掉的暫存檔要掃掉");
        assert!(!old_profile.exists(), "很久沒用的 am-child profile 要掃掉");
        assert!(fresh_profile.exists(), "新的別顆 bot profile 不能動");
        assert!(mine.exists() && main_cfg.exists(), "不是 am-child-* 的檔案一個都不能動");
        let left: Vec<String> = std::fs::read_dir(&home).unwrap().flatten().map(|e| e.file_name().to_string_lossy().into_owned()).collect();
        assert!(!left.iter().any(|n| n.starts_with("am-child-b1.config.toml.")), "沒有暫存檔殘留：{left:?}");
    }

    /// 可預測的 PID 暫存路徑若被預放 symlink，`>` 會改寫目標檔，`mv` 還會把 symlink 變成 profile。
    #[test]
    fn a_preexisting_codex_temp_symlink_cannot_redirect_or_expose_profile_data() {
        use std::os::unix::fs::PermissionsExt as _;
        let s = Sandbox::new();
        let (f, home) = codex_child(&s, b"private rules\n");
        let fake_mkdir = s.dir.join("real/mkdir");
        write_script(
            &fake_mkdir,
            "if [ \"$1\" = -p ]; then\n\
               /bin/mkdir -p \"$2\" || exit $?\n\
               shim_pid=$(/bin/ps -o ppid= -p \"$PPID\" | tr -d ' ')\n\
               tmp=\"$2/am-child-b1.config.toml.$shim_pid\"\n\
               printf untouched > \"$2/outside\"\n\
               ln -s \"$2/outside\" \"$tmp\"\n\
               exit 0\n\
             fi\n\
             exit 2\n",
        );
        let (_, err, rc) = start_codex(&s, &f, &home, "b1");
        assert_eq!(rc, 0, "{err}");
        let profile = home.join("am-child-b1.config.toml");
        assert_eq!(std::fs::read_to_string(home.join("outside")).unwrap(), "untouched", "暫存檔不能讓重導向改寫 symlink 目標");
        assert!(!std::fs::symlink_metadata(&profile).unwrap().file_type().is_symlink(), "Codex profile 必須是實檔");
        assert_eq!(std::fs::metadata(&profile).unwrap().permissions().mode() & 0o777, 0o600, "既有暫存檔也要在 rename 前收成 0600");
        assert!(std::fs::read_to_string(profile).unwrap().contains("private rules"));
    }

    /// CODEX_HOME 寫不進去（是個檔案、或唯讀）：子 agent 照開、只是沒帶指示，而且不留任何東西。
    #[test]
    fn an_unwritable_codex_home_still_starts_the_child_without_instructions() {
        use std::os::unix::fs::PermissionsExt as _;
        let s = Sandbox::new();
        let (f, _) = codex_child(&s, b"rules\n");
        let a_file = s.dir.join("not-a-dir");
        std::fs::write(&a_file, "").unwrap();
        let (out, err, rc) = start_codex(&s, &f, &a_file, "b1");
        assert_eq!(rc, 0, "{err}");
        assert!(!out.iter().any(|a| a == "-p"), "{out:?}");
        assert!(err.contains("寫不進"), "{err}");

        let ro = s.dir.join("ro-home");
        std::fs::create_dir_all(&ro).unwrap();
        std::fs::set_permissions(&ro, std::fs::Permissions::from_mode(0o500)).unwrap();
        write_script(
            &s.dir.join("real/mktemp"),
            "case \"$1\" in *ro-home/am-child-*) exit 1 ;; esac\nexec /usr/bin/mktemp \"$@\"\n",
        );
        let (out, err, rc) = start_codex(&s, &f, &ro, "b1");
        std::fs::set_permissions(&ro, std::fs::Permissions::from_mode(0o700)).unwrap();
        assert_eq!(rc, 0, "{err}");
        assert!(!out.iter().any(|a| a == "-p"), "{out:?}");
        assert_eq!(std::fs::read_dir(&ro).unwrap().count(), 0, "唯讀目錄裡不留任何東西");
    }

    /// 同一顆 bot 同時開多個 codex child 都在改寫同一份 profile：讀的人任何時候都只能看到完整、合法的一份。
    #[test]
    fn concurrent_codex_children_of_one_bot_never_expose_a_half_written_profile() {
        let s = std::sync::Arc::new(Sandbox::new());
        let body = format!("{}\n", "規則 line with \\ and ' quote\n".repeat(4000));
        let (f, home) = codex_child(&s, body.as_bytes());
        let stop = std::sync::Arc::new(std::sync::atomic::AtomicBool::new(false));
        let reader = {
            let (stop, path, want) = (stop.clone(), home.join("am-child-b1.config.toml"), body.trim_end_matches('\n').to_string());
            std::thread::spawn(move || {
                let mut seen = 0;
                while !stop.load(std::sync::atomic::Ordering::SeqCst) {
                    let Ok(text) = std::fs::read_to_string(&path) else { continue };
                    let t: toml::Table = toml::from_str(&text).unwrap_or_else(|e| panic!("讀到半份 profile：{e}"));
                    let got = t["developer_instructions"].as_str().unwrap();
                    let (prefix, suffix) = got.rsplit_once("\n\n").expect("尾端應附 codex Co-Authored-By 規則");
                    assert_eq!(prefix, want);
                    assert!(suffix.contains("Co-Authored-By: OpenAI Codex <noreply@openai.com>"));
                    seen += 1;
                }
                seen
            })
        };
        let writers: Vec<_> = (0..6)
            .map(|_| {
                let (s, f, home) = (s.clone(), f.clone(), home.clone());
                std::thread::spawn(move || start_codex(&s, &f, &home, "b1").2)
            })
            .collect();
        for w in writers {
            assert_eq!(w.join().unwrap(), 0);
        }
        stop.store(true, std::sync::atomic::Ordering::SeqCst);
        reader.join().unwrap();
        let left: Vec<String> = std::fs::read_dir(&home).unwrap().flatten().map(|e| e.file_name().to_string_lossy().into_owned()).collect();
        assert_eq!(left, ["am-child-b1.config.toml"], "沒有暫存檔殘留");
    }

    /// 指示檔路徑含空白、全形字、引號：整條路徑是一個 argv 元素，herdr 收得下，grok 的那句話裡路徑也要完整、可辨認。
    #[test]
    fn instruction_paths_with_spaces_and_full_width_characters_stay_one_argument() {
        let s = Sandbox::new();
        let dir = s.dir.join("全形 dir 'q' \"dq\"").join("with  space");
        std::fs::create_dir_all(&dir).unwrap();
        let f = dir.join("指示 檔.md");
        std::fs::write(&f, "rules\n").unwrap();
        let fp = f.to_str().unwrap();
        let ch = s.dir.join("codex home");
        let env = [("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1"), ("AM_INSTRUCTIONS_FILE", fp), ("CODEX_HOME", ch.to_str().unwrap())];
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"]);
        assert_eq!(rc, 0, "{err}");
        assert_eq!(&out[out.len() - 2..], ["--append-system-prompt-file", fp], "{out:?}");
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "grok", "--pane", "w1:p9"]);
        assert_eq!(rc, 0, "{err}");
        let rules = &out[out.iter().position(|a| a == "--rules").unwrap() + 1];
        assert!(rules.contains(&format!("`{fp}`")), "路徑要用反引號框起來，有空白才分得出哪裡到哪裡：{rules}");
        let (out, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9"]);
        assert_eq!(rc, 0, "{err}");
        assert!(out.iter().any(|a| a == "-p"), "{out:?}");
        assert!(ch.join("am-child-b1.config.toml").exists(), "CODEX_HOME 有空白也寫得進去");
    }

    /// 注入的值（路徑、模型）含控制字元：herdr ≥0.9 會因為一個壞參數拒絕整個 `agent start`（#772），
    /// 子 agent 就開不起來。寧可不帶那個參數、說一聲，也不要讓 herdr 收到。
    #[test]
    fn an_injected_value_with_a_control_character_is_dropped_not_sent_to_herdr() {
        let s = Sandbox::new();
        let weird = s.dir.join("line\nbreak.md");
        std::fs::write(&weird, "rules\n").unwrap();
        for kind in ["claude", "grok"] {
            let (out, err, rc) = s.run_full(
                &[("AM_AGENT_NAME", "p-1"), ("AM_BOT_ID", "b1"), ("AM_INSTRUCTIONS_FILE", weird.to_str().unwrap())],
                &["agent", "start", "kid", "--kind", kind, "--pane", "w1:p9"],
            );
            assert_eq!(rc, 0, "{kind}: herdr 不該被餵控制字元：{out:?} {err}");
            assert!(!out.iter().any(|a| a.starts_with("--append-system-prompt") || a == "--rules"), "{kind}: {out:?}");
            assert!(err.contains("控制字元"), "{kind}: 要說一聲：{err}");
        }
        for model in ["opus\n", "op\tus", "opus\u{1b}[0m", "opus\u{85}model"] {
            let (out, err, rc) = s.run_full(
                &[("AM_AGENT_NAME", "p-1"), ("AM_KIND", "claude"), ("AM_MODEL", model)],
                &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"],
            );
            assert_eq!(rc, 0, "{model:?}: {out:?} {err}");
            assert!(!out.iter().any(|a| a == "--model"), "{model:?}: {out:?}");
            assert!(err.contains("控制字元"), "{model:?}: {err}");
        }
        let (out, err, rc) = s.run_full(
            &[("AM_AGENT_NAME", "p-1"), ("AM_KIND", "claude"), ("AM_MODEL", "opus"), ("AM_EFFORT", "high\n")],
            &["agent", "start", "kid", "--kind", "claude", "--pane", "w1:p9"],
        );
        assert_eq!(rc, 0, "{out:?} {err}");
        assert!(out.iter().any(|a| a == "--model") && !out.iter().any(|a| a == "--effort"), "{out:?}");
    }

    /// 真的 router（同 daemon）起在 `127.0.0.1:0`，回埠與要 abort 的 task。
    async fn serve_daemon_router(app: std::sync::Arc<crate::state::App>) -> (u16, tokio::task::JoinHandle<()>) {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let router = crate::api::router(app);
        let server = tokio::spawn(async move {
            let _ = axum::serve(listener, router.into_make_service_with_connect_info::<std::net::SocketAddr>()).await;
        });
        (port, server)
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 3)]
    async fn macos_local_child_credential_can_create_and_use_shell_but_not_parent_pane() {
        let e = crate::testing::env().await;
        let parent = crate::testing::claude_bot(&e.app, &e.project_id, "credential-parent").await;
        let child = crate::testing::claude_bot(&e.app, &e.project_id, "credential-child").await;
        sqlx::query("UPDATE bots SET managed_by='child',parent_bot_id=? WHERE id=?").bind(&parent.id).bind(&child.id).execute(&e.app.db).await.unwrap();
        crate::testing::fake_run(&e.app, &parent.id).await;
        let run = crate::testing::fake_run(&e.app, &child.id).await;
        sqlx::query("UPDATE runs SET native_session_id='sess-1' WHERE id=?").bind(&run).execute(&e.app.db).await.unwrap();
        let child_pane = format!("pane-{}", child.id); let parent_pane = format!("pane-{}", parent.id);
        e.herdr.set_agent("credential-parent-child", &child_pane, true);
        e.herdr.set_agent("credential-parent", &parent_pane, false);
        let spawn = crate::db::ulid(); let token = crate::projection::new_token();
        sqlx::query("INSERT INTO child_credentials(spawn_id,token_hash,parent_bot_id,child_name,host,herdr_session,pane_id,state,created_at,expires_at,child_bot_id,run_id) VALUES(?,?,?,'credential-parent-child','local','test',?,'active',?,?,?,?)")
            .bind(&spawn).bind(crate::child_credentials::hash_token(&token)).bind(&parent.id).bind(&child_pane).bind(crate::db::now()).bind(crate::db::iso_in(900)).bind(&child.id).bind(&run).execute(&e.app.db).await.unwrap();
        use tower::ServiceExt as _;
        let denied = axum::http::Request::builder().method("POST").uri("/relay/spawn/begin")
            .header("host", "127.0.0.1:7799").header("X-AM-Child-Spawn-Id", &spawn).header("X-AM-Child-Token", &token)
            .header("content-type", "application/x-www-form-urlencoded")
            .body(axum::body::Body::from(format!("bot_id={}&purpose=agent", parent.id))).unwrap();
        let response = crate::api::router(e.app.clone()).oneshot(denied).await.unwrap();
        assert_eq!(response.status(), axum::http::StatusCode::FORBIDDEN);
        let denial = axum::body::to_bytes(response.into_body(), 4096).await.unwrap();
        let denial: serde_json::Value = serde_json::from_slice(&denial).unwrap();
        assert_eq!(denial["reason"], "child_scope_denied");
        let (_, shell) = e.app.herdr.workspace_create("/tmp", "shell", serde_json::json!({})).await.unwrap();
        let created = serde_json::json!({"result":{"pane":{"pane_id":shell.pane_id}}}).to_string();
        let (port, server) = serve_daemon_router(e.app.clone()).await;
        let vars: Vec<(&str, String)> = vec![("AM_BOT_ID", parent.id.clone()), ("AM_BOT_TOKEN", "parent-inherited".into()), ("AM_CHILD_OF", parent.id.clone()), ("AM_CHILD_SPAWN_ID", spawn), ("AM_CHILD_TOKEN", token), ("AM_PORT", port.to_string()), ("AM_TEST_CREATE_JSON", created)];
        let shell_id = shell.pane_id.clone(); let parent_id = parent_pane.clone();
        let s = Sandbox::new(); std::fs::remove_file(s.dir.join("real/curl")).unwrap();
        let results = tokio::task::spawn_blocking(move || {
            let env: Vec<(&str, &str)> = vars.iter().map(|(k,v)| (*k,v.as_str())).collect();
            [s.run_full(&env, &["pane", "split", "--pane", &child_pane]), s.run_full(&env, &["pane", "send-text", &shell_id, "hello"]), s.run_full(&env, &["pane", "send-text", &parent_id, "forbidden"]), s.run_full(&env, &["agent", "list"]), s.run_full(&env, &["agent", "start", "grandchild", "--pane", &shell_id])]
        }).await.unwrap();
        assert_eq!(results[0].2, 0, "{:?}", results[0]);
        assert_eq!(results[1].2, 0, "{:?}", results[1]);
        assert_ne!(results[2].2, 0, "{:?}", results[2]); assert!(results[2].0.is_empty());
        assert_eq!(results[3].2, 0, "{:?}", results[3]);
        assert_eq!(results[4].2, 77, "{:?}", results[4]);
        server.abort();
    }

    /// #1456（#1412 的回歸）：bot 在自己的 pane 裡開子 pane，shim 經**真的** router 跟 daemon 走完 spawn fence。
    /// `pane split` 開出來的是沒有 agent 的空 shell pane；daemon 要驗得到它、回 200，shim exit 0。
    /// #1412 沒修時 finish 會因為要求 agent 而回 503、shim exit 75——這條在那時就紅。
    #[tokio::test(flavor = "multi_thread", worker_threads = 3)]
    async fn a_pane_split_through_the_real_daemon_exits_zero_and_registers_the_pane() {
        let e = crate::testing::env().await;
        let parent = crate::testing::claude_bot(&e.app, &e.project_id, "parent").await;
        sqlx::query("UPDATE bots SET hook_token='tok-parent' WHERE id=?").bind(&parent.id).execute(&e.app.db).await.unwrap();
        crate::testing::fake_run(&e.app, &parent.id).await;
        let (_, pane) = e.app.herdr.workspace_create("/tmp", "w", serde_json::json!({})).await.unwrap();
        let created = serde_json::json!({"result": {"pane": {"pane_id": pane.pane_id}}}).to_string();
        let (port, server) = serve_daemon_router(e.app.clone()).await;
        let vars: Vec<(&str, String)> = vec![
            ("AM_BOT_ID", parent.id.clone()),
            ("AM_HOOK_TOKEN", "tok-parent".into()),
            ("AM_AGENT_NAME", "parent".into()),
            ("AM_PORT", port.to_string()),
            ("AM_TEST_CREATE_JSON", created.clone()),
        ];
        let s = Sandbox::new();
        std::fs::remove_file(s.dir.join("real/curl")).unwrap();
        let (out, err, rc) = tokio::task::spawn_blocking(move || {
            let env: Vec<(&str, &str)> = vars.iter().map(|(k, v)| (*k, v.as_str())).collect();
            s.run_full(&env, &["pane", "split", "--pane", "w1:p1", "--purpose", "login shell"])
        })
        .await
        .unwrap();
        assert_eq!(rc, 0, "空 shell pane 必須登記成功：{out:?} {err}");
        assert!(out.iter().any(|l| l.contains(&pane.pane_id)), "herdr 的輸出原樣印出：{out:?}");
        assert!(!err.contains("尚未登記"), "{err}");
        let owner: Option<Option<String>> = sqlx::query_scalar("SELECT owner_bot_id FROM panes WHERE pane_id = ?")
            .bind(&pane.pane_id)
            .fetch_optional(&e.app.db)
            .await
            .unwrap();
        assert_eq!(owner, Some(Some(parent.id.clone())), "子 pane 歸屬到開它的 bot");
        server.abort();
    }

    /// #1415：已停止的 managed shell 仍持有 bot proof，使用者可以從它開新 pane。
    /// 這裡刻意不插入 run，並讓真 shim 經真 router 完成 begin／finish。
    #[tokio::test(flavor = "multi_thread", worker_threads = 3)]
    async fn spawn_run_missing_regression_managed_shell_without_active_run_can_split_through_real_daemon() {
        let e = crate::testing::env().await;
        let parent = crate::testing::claude_bot(&e.app, &e.project_id, "stopped-shell").await;
        sqlx::query("UPDATE bots SET hook_token='tok-stopped-shell' WHERE id=?").bind(&parent.id).execute(&e.app.db).await.unwrap();
        assert!(crate::db::active_run(&e.app.db, &parent.id).await.unwrap().is_none());
        let (_, pane) = e.app.herdr.workspace_create("/tmp", "w", serde_json::json!({})).await.unwrap();
        let created = serde_json::json!({"result": {"pane": {"pane_id": pane.pane_id}}}).to_string();
        let (port, server) = serve_daemon_router(e.app.clone()).await;
        let vars: Vec<(&str, String)> = vec![
            ("AM_BOT_ID", parent.id.clone()),
            ("AM_HOOK_TOKEN", "tok-stopped-shell".into()),
            ("AM_AGENT_NAME", "stopped-shell".into()),
            ("AM_PORT", port.to_string()),
            ("AM_TEST_CREATE_JSON", created),
        ];
        let s = Sandbox::new();
        std::fs::remove_file(s.dir.join("real/curl")).unwrap();
        let (out, err, rc) = tokio::task::spawn_blocking(move || {
            let env: Vec<(&str, &str)> = vars.iter().map(|(k, v)| (*k, v.as_str())).collect();
            s.run_full(&env, &["pane", "split", "--pane", "w1:p1", "--purpose", "login shell"])
        })
        .await
        .unwrap();
        assert_eq!(rc, 0, "managed shell without an active run must be allowed to split: {out:?} {err}");
        assert!(out.iter().any(|line| line.contains(&pane.pane_id)), "shim preserves herdr output: {out:?}");
        let owner: Option<Option<String>> = sqlx::query_scalar("SELECT owner_bot_id FROM panes WHERE pane_id = ?")
            .bind(&pane.pane_id)
            .fetch_optional(&e.app.db)
            .await
            .unwrap();
        assert_eq!(owner, Some(Some(parent.id)), "the new shell pane is registered to its managed bot");
        server.abort();
    }

    /// #1418：母 run 停止後仍活著的 child 繼承 proof，需能經正式 shim 建立 pane。
    #[tokio::test(flavor = "multi_thread", worker_threads = 3)]
    async fn spawn_run_missing_regression_live_child_can_split_after_parent_run_stops_through_real_daemon() {
        let e = crate::testing::env().await;
        let parent = crate::testing::claude_bot(&e.app, &e.project_id, "parent-with-live-child").await;
        sqlx::query("UPDATE bots SET hook_token='tok-live-child' WHERE id=?").bind(&parent.id).execute(&e.app.db).await.unwrap();
        let run = crate::testing::fake_run(&e.app, &parent.id).await;
        let (_, pane) = e.app.herdr.workspace_create("/tmp", "w", serde_json::json!({})).await.unwrap();
        e.herdr.live_pane(&pane.pane_id, crate::testing::LivePane { rows: Some(40), ..Default::default() });
        e.herdr.set_agent("surviving-child", &pane.pane_id, false);
        sqlx::query("UPDATE runs SET state='stopped', ended_at=? WHERE id=?")
            .bind(crate::db::now())
            .bind(&run)
            .execute(&e.app.db)
            .await
            .unwrap();
        assert!(crate::db::active_run(&e.app.db, &parent.id).await.unwrap().is_none(), "the parent run is stopped");
        assert!(e.herdr.calls_to("agent.get").is_empty(), "pane creation does not require agent.get");
        let created = serde_json::json!({"result": {"pane": {"pane_id": pane.pane_id}}}).to_string();
        let (port, server) = serve_daemon_router(e.app.clone()).await;
        let vars: Vec<(&str, String)> = vec![
            ("AM_BOT_ID", parent.id.clone()),
            ("AM_HOOK_TOKEN", "tok-live-child".into()),
            ("AM_AGENT_NAME", "surviving-child".into()),
            ("AM_PORT", port.to_string()),
            ("AM_TEST_CREATE_JSON", created),
        ];
        let s = Sandbox::new();
        std::fs::remove_file(s.dir.join("real/curl")).unwrap();
        let (out, err, rc) = tokio::task::spawn_blocking(move || {
            let env: Vec<(&str, &str)> = vars.iter().map(|(k, v)| (*k, v.as_str())).collect();
            s.run_full(&env, &["pane", "split", "--pane", "w1:p1", "--purpose", "child shell"])
        })
        .await
        .unwrap();
        assert_eq!(rc, 0, "a child that outlives its parent run may still split: {out:?} {err}");
        assert!(out.iter().any(|line| line.contains(&pane.pane_id)), "shim preserves herdr output: {out:?}");
        let owner: Option<Option<String>> = sqlx::query_scalar("SELECT owner_bot_id FROM panes WHERE pane_id = ?")
            .bind(&pane.pane_id)
            .fetch_optional(&e.app.db)
            .await
            .unwrap();
        assert_eq!(owner, Some(Some(parent.id)), "the child pane is registered to the bot whose proof it inherited");
        server.abort();
    }

    /// #1314 的本意：daemon 找不到的 pane id（例如主機改指後拿別台的 pane id 來 finish）不能算登記成功。
    #[tokio::test(flavor = "multi_thread", worker_threads = 3)]
    async fn a_pane_the_daemon_cannot_find_keeps_the_fence_and_exits_75() {
        let e = crate::testing::env().await;
        let parent = crate::testing::claude_bot(&e.app, &e.project_id, "parent").await;
        sqlx::query("UPDATE bots SET hook_token='tok-parent' WHERE id=?").bind(&parent.id).execute(&e.app.db).await.unwrap();
        crate::testing::fake_run(&e.app, &parent.id).await;
        let created = serde_json::json!({"result": {"pane": {"pane_id": "w9:pNope"}}}).to_string();
        let (port, server) = serve_daemon_router(e.app.clone()).await;
        let vars: Vec<(&str, String)> = vec![
            ("AM_BOT_ID", parent.id.clone()),
            ("AM_HOOK_TOKEN", "tok-parent".into()),
            ("AM_AGENT_NAME", "parent".into()),
            ("AM_PORT", port.to_string()),
            ("AM_TEST_CREATE_JSON", created),
        ];
        let s = Sandbox::new();
        std::fs::remove_file(s.dir.join("real/curl")).unwrap();
        let (_out, err, rc) = tokio::task::spawn_blocking(move || {
            let env: Vec<(&str, &str)> = vars.iter().map(|(k, v)| (*k, v.as_str())).collect();
            s.run_full(&env, &["pane", "split", "--pane", "w1:p1", "--purpose", "login shell"])
        })
        .await
        .unwrap();
        assert_eq!(rc, 75, "daemon 找不到的 pane 不能算登記：{err}");
        assert!(err.contains("尚未登記"), "{err}");
        let rows: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM panes WHERE pane_id = 'w9:pNope'").fetch_one(&e.app.db).await.unwrap();
        assert_eq!(rows, 0, "沒有登記任何一列");
        server.abort();
    }

    /// token 不對：begin 就被擋，herdr 完全不跑（stdout 是空的，假 herdr 會把 argv 印出來）。
    #[tokio::test(flavor = "multi_thread", worker_threads = 3)]
    async fn a_wrong_bot_token_never_reaches_herdr() {
        let e = crate::testing::env().await;
        let parent = crate::testing::claude_bot(&e.app, &e.project_id, "parent").await;
        sqlx::query("UPDATE bots SET hook_token='tok-parent' WHERE id=?").bind(&parent.id).execute(&e.app.db).await.unwrap();
        crate::testing::fake_run(&e.app, &parent.id).await;
        let created = serde_json::json!({"result": {"pane": {"pane_id": "w1:p-child"}}}).to_string();
        let (port, server) = serve_daemon_router(e.app.clone()).await;
        let vars: Vec<(&str, String)> = vec![
            ("AM_BOT_ID", parent.id.clone()),
            ("AM_HOOK_TOKEN", "wrong".into()),
            ("AM_AGENT_NAME", "parent".into()),
            ("AM_PORT", port.to_string()),
            ("AM_TEST_CREATE_JSON", created),
        ];
        let s = Sandbox::new();
        std::fs::remove_file(s.dir.join("real/curl")).unwrap();
        let (out, err, rc) = tokio::task::spawn_blocking(move || {
            let env: Vec<(&str, &str)> = vars.iter().map(|(k, v)| (*k, v.as_str())).collect();
            s.run_full(&env, &["pane", "split", "--pane", "w1:p1", "--purpose", "login shell"])
        })
        .await
        .unwrap();
        assert!(out.is_empty(), "token 不對，herdr 不能跑：{out:?} {err}");
        assert_ne!(rc, 0, "{err}");
        server.abort();
    }

    #[test]
    fn macos_local_codex_child_explicitly_selects_embedded_mode() {
        let s = Sandbox::new();
        let (f, home) = codex_child(&s, b"test instructions");
        let env = [("AM_AGENT_NAME", "p"), ("AM_KIND", "codex"),
            ("AM_INSTRUCTIONS_FILE", f.to_str().unwrap()), ("CODEX_HOME", home.to_str().unwrap())];
        for args in [
            vec!["agent", "start", "kid", "--kind", "codex"],
            vec!["agent", "start", "kid", "--kind=codex", "--", "fork", "--last", "task"],
            vec!["agent", "start", "kid", "--", "resume", "--last"],
            vec!["agent", "start", "kid", "--kind", "codex", "--", "--no-daemon"],
        ] {
            let (out, err) = s.run(&env, &args);
            let split = out.iter().position(|a| a == "--").unwrap();
            assert_eq!(out[split + 1..].iter().filter(|a| a.as_str() == "--no-daemon").count(), 1,
                "Codex config/profile overrides must explicitly select embedded mode: {out:?} {err}");
        }
        for kind in ["claude", "grok"] {
            let (out, _) = s.run(&env, &["agent", "start", "kid", "--kind", kind]);
            assert!(!out.iter().any(|a| a == "--no-daemon"), "{out:?}");
        }
    }

    #[test]
    fn nr_claim_child_marker_survives_parent_rename_and_old_name_reuse() {
        let s = Sandbox::new();
        for name in ["original", "renamed"] {
            let (out, _) = s.run(&[("AM_AGENT_NAME", name), ("AM_BOT_ID", "stable-bot")], &["pane", "split", "--pane", "w1:p1"]);
            assert_eq!(env_values(&out, "AM_CHILD_OF"), vec!["stable-bot"]);
        }
        let (out, _) = s.run(&[("AM_AGENT_NAME", "original"), ("AM_BOT_ID", "other-bot")], &["pane", "split", "--pane", "w1:p1"]);
        assert_eq!(env_values(&out, "AM_CHILD_OF"), vec!["other-bot"], "reusing a display name cannot reuse parent identity");
        s.install_fake_curl("printf '{\"allowed\":true,\"pane_id\":\"w1:p2\"}\\n200'");
        let (out, _, rc) = s.run_full(&[("AM_AGENT_NAME", "renamed"), ("AM_BOT_ID", "stable-bot"), ("AM_BOT_TOKEN", "tok"), ("AM_PORT", "7788")], &["agent", "rename", "w1:p2", "free-display-name"]);
        assert_eq!(rc, 0);
        assert_eq!(out, ["agent", "rename", "w1:p2", "free-display-name"]);
    }

    #[test]
    fn nr_claim_prompt_freezes_the_child_pane_before_reusing_a_name() {
        let s = Sandbox::new();
        write_script(&s.dir.join("real/herdr"), r#"
if [ "$1" = agent ] && [ "$2" = get ]; then
    case "$3" in
        parent-review) printf '%s\n' '{"result":{"agent":{"pane_id":"w1:p-child","name":"renamed"}}}' ;;
        review) printf '%s\n' '{"result":{"agent":{"pane_id":"w1:p-stranger","name":"review"}}}' ;;
        *) exit 1 ;;
    esac
    exit 0
fi
for a in "$@"; do printf '%s\n' "$a"; done
"#);
        let (out, _, rc) = s.run_full(&[("AM_AGENT_NAME", "parent")], &["agent", "prompt", "review", "hello"]);
        assert_eq!(rc, 0);
        assert_eq!(out, ["agent", "prompt", "w1:p-child", "hello"]);
    }

    #[test]
    fn nr_claim_explicit_pane_ids_do_not_go_through_a_name_lookup() {
        let s = Sandbox::new();
        let (out, _, rc) = s.run_full(&[("AM_AGENT_NAME", "parent")], &["agent", "prompt", "w1:p2", "hello"]);
        assert_eq!(rc, 0);
        assert_eq!(out, ["agent", "prompt", "w1:p2", "hello"]);
    }

    #[test]
    fn child_start_injects_the_daemon_issued_credential() {
        let s = Sandbox::new();
        let log = s.dir.join("sendtext.log");
        let env = [("AM_AGENT_NAME", "parent"), ("AM_BOT_ID", "parent-id"),
                   ("AM_BOT_TOKEN", "parent-token"), ("AM_TEST_SENDTEXT_LOG", log.to_str().unwrap())];
        let (_, err, rc) = s.run_full(&env, &["agent", "start", "kid", "--kind", "codex", "--pane", "w1:p9"]);
        assert_eq!(rc, 0, "{err}");
        let (_, injected) = s.sourced_env();
        assert!(injected.contains("export AM_CHILD_SPAWN_ID='test-spawn'"));
        assert!(injected.contains("export AM_CHILD_TOKEN='test-child-token'"));
        assert!(injected.contains("export AM_CHILD_OF='parent-id'"));
    }

    #[test]
    fn child_prompt_uses_child_headers_instead_of_inherited_parent_headers() {
        let s = Sandbox::new();
        let headers = s.dir.join("headers");
        s.install_fake_curl(&format!("cat > '{}'; printf '{{\"error\":\"denied\"}}\\n403'", headers.display()));
        let env = [("AM_BOT_ID", "parent"), ("AM_BOT_TOKEN", "parent-secret"),
                   ("AM_CHILD_SPAWN_ID", "spawn"), ("AM_CHILD_TOKEN", "child-secret"),
                   ("AM_DAEMON_URL", "http://daemon:7788")];
        let (_, _, rc) = s.run_full(&env, &["agent", "prompt", "bot:parent", "hello"]);
        assert_eq!(rc, 77);
        let headers = std::fs::read_to_string(headers).unwrap();
        assert!(headers.contains("X-AM-Child-Spawn-Id: spawn"));
        assert!(headers.contains("X-AM-Child-Token: child-secret"));
        assert!(!headers.contains("parent-secret"));
    }

    #[test]
    fn legacy_child_without_credential_cannot_self_relay_as_parent() {
        let s = Sandbox::new();
        let calls = s.dir.join("calls");
        s.install_fake_curl("printf '{\"error\":\"relay_self\"}\\n400'");
        let env = [("AM_BOT_ID", "parent"), ("AM_BOT_TOKEN", "parent-token"),
                   ("AM_CHILD_OF", "parent"), ("AM_DAEMON_URL", "http://daemon:7788"),
                   ("AM_TEST_CALL_LOG", calls.to_str().unwrap())];
        let (_, _, rc) = s.run_full(&env, &["agent", "prompt", "bot:parent", "hello"]);
        assert_ne!(rc, 0);
        assert!(!std::fs::read_to_string(calls).unwrap_or_default().contains("agent prompt"));
    }
