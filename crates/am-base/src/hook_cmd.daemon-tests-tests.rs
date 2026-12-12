
    use super::*;

    /// 隔離跑的 daemon 會把自己的資料目錄注入 pane env；spool 一定要落在那裡，
    /// 否則隔離的 daemon 不會重播、正式 daemon 反而吃到它（2026-09-14 事故）。
    #[test]
    fn the_spool_follows_the_injected_data_dir() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-hook-spool-{}", std::process::id())));
        let _ = std::fs::remove_dir_all(&dir);
        spool_to(&dir, "b1", &serde_json::json!({"event": "Stop"}));

        let line = std::fs::read_to_string(dir.join("bots/b1/hook-spool.jsonl")).unwrap();
        assert!(line.contains("\"event\":\"Stop\""), "{line}");
        let home_spool = data_dir_from(None).join("bots/b1/hook-spool.jsonl");
        assert!(!home_spool.starts_with(&dir), "沒注入時才回到預設目錄");

        assert_eq!(data_dir_from(Some("/tmp/am-iso".into())), PathBuf::from("/tmp/am-iso"));
        assert_eq!(data_dir_from(Some("".into())), data_dir_from(None), "空字串當沒設");

        assert_eq!(resolve_data_dir("/tmp/am-iso"), PathBuf::from("/tmp/am-iso"));
        assert_eq!(resolve_data_dir("  "), data_dir_from(std::env::var_os("AM_DATA_DIR")), "沒給才看 env");
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// #1004：子 agent 的 pane 帶 `AM_CHILD_OF`，它繼承的 bot 身份是母 bot 的——hook 子行程看到就不送。
    #[test]
    fn a_child_pane_never_reports_as_its_parent() {
        assert!(is_child_pane(Some("proj-abc123".into())));
        assert!(!is_child_pane(None));
        assert!(!is_child_pane(Some("".into())));
        assert!(!is_child_pane(Some("  ".into())));
    }

    /// #1005：409（provider 不符）與 410（bot 已刪）是 daemon 明確的永久拒絕，重放也一樣丟，不進 spool。
    #[test]
    fn permanent_rejections_are_not_spooled() {
        assert!(!worth_spooling(409));
        assert!(!worth_spooling(410));
        assert!(worth_spooling(401));
        assert!(worth_spooling(503));
        assert!(worth_spooling(500));
        assert!(worth_spooling(413));
    }

    #[test]
    fn explicit_token_wins_over_env() {
        assert_eq!(hook_token("cli"), "cli");
    }

    #[test]
    fn empty_token_reads_env_or_stays_empty() {
        let from_env = std::env::var("AM_HOOK_TOKEN").unwrap_or_default();
        assert_eq!(hook_token(""), from_env);
    }

    /// issue #92：body 帶上這個行程自己的 run id，daemon 才分得出「同一個 session、不同行程」的遲到 hook。
    /// 沒有值（舊 pane、手動跑）就整個不帶，不送一個空字串進去。
    #[test]
    fn the_body_names_the_run_its_process_was_started_for() {
        let with = hook_body("b1", "claude", serde_json::json!({"a": 1}), "2026-09-18T00:00:00.000Z", false, Some("01RUN"));
        assert_eq!(with["run_id"], "01RUN");
        assert_eq!((with["bot_id"].as_str(), with["payload"]["a"].as_i64()), (Some("b1"), Some(1)));
        let parsed: crate::hookrecv::HookBody = serde_json::from_value(with).unwrap();
        assert_eq!(parsed.run_id.as_deref(), Some("01RUN"), "daemon 那一側讀得回來");
        for none in [None, Some(""), Some("  ")] {
            let without = hook_body("b1", "claude", serde_json::json!({}), "t", false, none);
            assert!(without.get("run_id").is_none(), "{none:?} → {without}");
        }
    }

    #[test]
    fn object_payload_passes_through() {
        let v = parse_payload(r#"{"a":1}"#);
        assert_eq!(v["a"], 1);
    }

    #[test]
    fn non_object_json_becomes_raw() {
        assert_eq!(parse_payload("[1,2]")["raw"], "[1,2]");
        assert_eq!(parse_payload("not json")["raw"], "not json");
        assert_eq!(parse_payload("")["raw"], "");
    }

    #[test]
    fn truncation_respects_char_boundaries() {
        let s = "aa\u{4f60}\u{597d}";
        assert_eq!(truncate_utf8(s, 4), "aa");
        assert_eq!(truncate_utf8(s, 5), "aa\u{4f60}");
        assert_eq!(truncate_utf8(s, 99), s);
    }

    /// agy：payload 沒有事件名、`Stop` 沒有回覆文字——hook 子行程補事件名，並從 transcript 讀最近一回合的問答放進 payload。
    #[test]
    fn an_agy_stop_gets_its_event_name_and_the_reply_read_from_the_transcript() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-hook-agy-{}", crate::db::ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let t = dir.join("transcript_full.jsonl");
        std::fs::write(
            &t,
            concat!(
                r#"{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>\nsay OK\n</USER_REQUEST>\n<ADDITIONAL_METADATA>x</ADDITIONAL_METADATA>"}"#, "\n",
                r#"{"step_index":1,"type":"PLANNER_RESPONSE","content":"OK","input_tokens":11824}"#, "\n",
            ),
        )
        .unwrap();
        let mut p = serde_json::json!({"conversationId": "c-1", "transcriptPath": t, "fullyIdle": true});
        enrich_agy_payload(&mut p, "Stop");
        assert_eq!(p["hookEventName"], "Stop");
        assert_eq!(p["lastAssistantMessage"], "OK");
        assert_eq!(p["lastUserMessage"], "say OK");
        assert_eq!(p["lastInputTokens"], 11824, "context 大小＝最後一筆回覆讀進去的 token 數");

        let mut p = serde_json::json!({"conversationId": "c-1", "transcriptPath": t});
        enrich_agy_payload(&mut p, "PreInvocation");
        assert_eq!(p["hookEventName"], "PreInvocation");
        assert!(p.get("lastAssistantMessage").is_none());

        let mut p = serde_json::json!({"transcriptPath": "/no/such/transcript_full.jsonl"});
        enrich_agy_payload(&mut p, "Stop");
        assert_eq!(p["hookEventName"], "Stop");
        assert!(p.get("lastAssistantMessage").is_none());
        let mut p = serde_json::json!({"transcriptPath": "/etc/passwd"});
        enrich_agy_payload(&mut p, "Stop");
        assert!(p.get("lastAssistantMessage").is_none(), "只讀 .jsonl");
        let mut p = serde_json::json!([1, 2]);
        enrich_agy_payload(&mut p, "Stop");

        let raw_pre_fixture = r#"{"artifactDirectoryPath":"/tmp/d/.gemini/antigravity-cli/brain/c-1","conversationId":"d721abb5-bb6b-48ad-a655-24bc51e375a4","initialNumSteps":1,"invocationNum":0,"lastUserInput":"test_last_user_input_ping","modelName":"gemini-3.8-flash-low","transcriptPath":"/tmp/d/.gemini/antigravity-cli/brain/c-1/.system_generated/logs/transcript_full.jsonl","workspacePaths":["/tmp/d"]}"#;
        let mut from_fixture = parse_payload(raw_pre_fixture);
        enrich_agy_payload(&mut from_fixture, "PreInvocation");
        assert_eq!(from_fixture["hookEventName"], "PreInvocation");
        assert_eq!(from_fixture["lastUserInput"], "test_last_user_input_ping");

        let mut without_input = serde_json::json!({"conversationId": "c-1"});
        enrich_agy_payload(&mut without_input, "PreInvocation");
        assert_eq!(without_input["hookEventName"], "PreInvocation");
        assert!(without_input.get("lastUserInput").is_none());

        let mut wrong_type = serde_json::json!({"conversationId": "c-1", "lastUserInput": 12345});
        enrich_agy_payload(&mut wrong_type, "PreInvocation");
        assert_eq!(wrong_type["hookEventName"], "PreInvocation");
        assert_eq!(wrong_type["lastUserInput"], 12345);

        let mut from_payload_event = serde_json::json!({
            "hookEventName": "PreInvocation",
            "cwd": "/path/to/workdir",
            "toolCall": {"id": "call_abc", "name": "run_command", "args": {"CommandLine": "echo 1"}}
        });
        enrich_agy_payload(&mut from_payload_event, "");
        assert_eq!(from_payload_event["hookEventName"], "PreInvocation");
        assert_eq!(from_payload_event["cwd"], "/path/to/workdir");
        assert_eq!(from_payload_event["toolCall"]["id"], "call_abc");

        let mut stop_with_continuation = serde_json::json!({
            "hookEventName": "Stop",
            "continuation_active": true
        });
        enrich_agy_payload(&mut stop_with_continuation, "");
        assert_eq!(stop_with_continuation["hookEventName"], "Stop");
        assert_eq!(stop_with_continuation["continuation_active"], true);

        let bom_payload = "\u{feff}{\"conversationId\":\"c-bom\",\"hookEventName\":\"PreInvocation\"}";
        let parsed_bom = parse_payload(bom_payload);
        assert_eq!(parsed_bom["conversationId"], "c-bom");
        assert_eq!(parsed_bom["hookEventName"], "PreInvocation");
    }

    const MIB: u64 = 1024 * 1024;

    /// 一個全新的資料目錄（測試之間互不相干）。
    fn fresh_data_dir(name: &str) -> PathBuf {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-spool-cap-{name}-{}", std::process::id())));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        dir
    }

    /// 稀疏檔：總長 `len`，尾巴是 `tail`。不真的寫滿磁碟，但大小與換行都是真的。
    fn sparse(path: &std::path::Path, len: u64, tail: &[u8]) {
        let f = std::fs::File::create(path).unwrap();
        f.set_len(len - tail.len() as u64).unwrap();
        drop(f);
        let mut f = std::fs::OpenOptions::new().append(true).open(path).unwrap();
        f.write_all(tail).unwrap();
    }

    /// #1256：一顆 bot 的 spool（`.replaying`、`.claim`、`hook-spool.jsonl`）加起來不能超過 64 MiB。
    /// 超過時從最舊的檔丟起：先 `.replaying`，再 `.claim`，最新的那個最後才碰。這裡丟掉 `.replaying` 就夠了，`.claim` 留著。
    #[test]
    fn the_spool_drops_its_oldest_file_first_when_the_total_would_pass_the_cap() {
        let data = fresh_data_dir("oldest-first");
        let bot = data.join("bots/b1");
        std::fs::create_dir_all(&bot).unwrap();
        sparse(&bot.join("hook-spool.jsonl.replaying"), 40 * MIB, b"old-a\n");
        sparse(&bot.join("hook-spool.jsonl.claim"), 30 * MIB, b"mid-b\n");
        std::fs::write(bot.join("hook-spool.jsonl"), "new-c\n").unwrap();

        spool_to(&data, "b1", &serde_json::json!({"event": "Stop", "tag": "fresh"}));

        assert!(!bot.join("hook-spool.jsonl.replaying").exists(), "最舊的先丟");
        assert!(bot.join("hook-spool.jsonl.claim").exists(), "丟到夠了就停，中間那個不動");
        let active = std::fs::read_to_string(bot.join("hook-spool.jsonl")).unwrap();
        assert!(active.contains("new-c") && active.contains("\"tag\":\"fresh\""), "最新的留著，這一行也寫進去了：{active}");
        let _ = std::fs::remove_dir_all(&data);
    }

    /// #1256：只剩最新那個檔還超過上限：從它的最前面丟（行邊界對齊），最新的幾行留著，檔案大小回到上限以下。
    #[test]
    fn when_only_the_newest_file_is_over_the_cap_its_oldest_lines_go_and_the_newest_stay() {
        let data = fresh_data_dir("newest-trim");
        let bot = data.join("bots/b1");
        std::fs::create_dir_all(&bot).unwrap();
        let tail: Vec<u8> = (0..20_000).flat_map(|i| format!("{{\"n\":{i}}}\n").into_bytes()).collect();
        sparse(&bot.join("hook-spool.jsonl"), 64 * MIB, &tail);

        spool_to(&data, "b1", &serde_json::json!({"event": "Stop", "tag": "fresh"}));

        let len = std::fs::metadata(bot.join("hook-spool.jsonl")).unwrap().len();
        assert!(len <= 64 * MIB, "寫完之後不能超過上限：{len}");
        let body = std::fs::read(bot.join("hook-spool.jsonl")).unwrap();
        let text = String::from_utf8_lossy(&body);
        assert!(text.ends_with("\"tag\":\"fresh\"}\n"), "新的那行一定在最後");
        assert!(text.contains("{\"n\":19999}\n"), "最新的舊行要留著");
        assert!(!text.contains("{\"n\":0}\n"), "最舊的舊行要丟掉");
        assert!(text.starts_with("{\"n\":"), "從行邊界開始，不留半行");
        let _ = std::fs::remove_dir_all(&data);
    }

    /// #1256：每次丟棄記一行 warn 到 bot 的 hook.log，丟掉的行數累加到 `hook-spool.dropped`（重啟也還在）。
    #[test]
    fn dropped_records_are_counted_cumulatively_and_logged() {
        let data = fresh_data_dir("counted");
        let bot = data.join("bots/b1");
        std::fs::create_dir_all(&bot).unwrap();
        sparse(&bot.join("hook-spool.jsonl.replaying"), 40 * MIB, b"a\nb\nc\n");
        sparse(&bot.join("hook-spool.jsonl.claim"), 30 * MIB, b"d\n");

        spool_to(&data, "b1", &serde_json::json!({"event": "Stop"}));

        let total: u64 = std::fs::read_to_string(bot.join("hook-spool.dropped")).unwrap().trim().parse().unwrap();
        assert_eq!(total, 3, "丟掉的 `.replaying` 有三行");
        let log = std::fs::read_to_string(bot.join("hook.log")).unwrap();
        assert!(log.contains("spool over cap") && log.contains("hook-spool.jsonl.replaying"), "{log}");
        let _ = std::fs::remove_dir_all(&data);
    }

    /// #1884：PreToolUse 守門「判不出來所以放行」的原因要進 bot 的 hook.log（agy 的 dispatcher 把 hook 的 stderr 丟掉，只剩這份看得到）；
    /// 乾淨的放行不寫；不 POST、不 spool。
    #[test]
    fn a_kill_guard_pass_with_a_reason_is_logged_to_hook_log_and_a_clean_one_is_not() {
        let data = fresh_data_dir("killguard-log");
        let args = |command: &str| HookArgs {
            provider: "agy".into(),
            bot: "b1".into(),
            token: "t".into(),
            port: 1,
            data_dir: data.to_string_lossy().into_owned(),
            event: "PreToolUse".into(),
            env_file: String::new(),
            payload_arg: Some(serde_json::json!({"toolCall": {"args": {"CommandLine": command}}}).to_string()),
        };
        run(args("pkill -f next-server"));
        assert!(!data.join("bots/b1/hook.log").exists(), "乾淨的放行不寫 log");
        run(args("pkill -f claude 'unterminated"));
        let log = std::fs::read_to_string(data.join("bots/b1/hook.log")).unwrap();
        assert!(log.contains("kill_guard:") && log.contains("解析失敗"), "{log}");
        assert!(!data.join("bots/b1/hook-spool.jsonl").exists(), "守門不 spool");
        let _ = std::fs::remove_dir_all(&data);
    }

    #[test]
    fn codex_stop_stdin_process_helper() {
        let Some(dir) = std::env::var_os("CODEX_STOP_TEST_DATA") else { return };
        let port: u16 = std::env::var("CODEX_STOP_TEST_PORT").unwrap().parse().unwrap();
        run(HookArgs {
            provider: "codex".into(), bot: "b-stdin".into(), token: "fixture-only".into(),
            port, data_dir: PathBuf::from(dir).to_string_lossy().into_owned(),
            event: String::new(), env_file: String::new(), payload_arg: None,
        });
    }

    #[test]
    fn macos_local_codex_stop_stdin_over_the_single_argument_limit_is_spooled_intact() {
        let data = fresh_data_dir("codex-stdin");
        let socket = tokio::net::TcpSocket::new_v4().unwrap();
        socket.bind("127.0.0.1:0".parse().unwrap()).unwrap();
        let port = socket.local_addr().unwrap().port();
        let reply = "x".repeat(256 * 1024);
        let payload = serde_json::json!({
            "hook_event_name": "Stop", "session_id": "stdin-session", "turn_id": "stdin-turn",
            "stop_hook_active": false, "last_assistant_message": reply,
        });
        let encoded = serde_json::to_vec(&payload).unwrap();
        assert!(encoded.len() > 128 * 1024);
        assert!(encoded.len() < 1024 * 1024);
        let mut child = std::process::Command::new(std::env::current_exe().unwrap())
            .args(["--exact", &format!("{}::codex_stop_stdin_process_helper", module_path!().split_once("::").unwrap().1), "--nocapture"])
            .env("CODEX_STOP_TEST_DATA", &data).env("CODEX_STOP_TEST_PORT", port.to_string())
            .env_remove("AM_CHILD_OF")
            .stdin(std::process::Stdio::piped()).stdout(std::process::Stdio::piped())
            .stderr(std::process::Stdio::piped()).spawn().unwrap();
        child.stdin.take().unwrap().write_all(&encoded).unwrap();
        let output = child.wait_with_output().unwrap();
        assert!(output.status.success(), "helper failed: {}", String::from_utf8_lossy(&output.stderr));
        let text = std::fs::read_to_string(data.join("bots/b-stdin/hook-spool.jsonl")).unwrap();
        let bodies: Vec<serde_json::Value> = text.lines().map(|s| serde_json::from_str(s).unwrap()).collect();
        assert_eq!(bodies.len(), 1);
        assert_eq!(bodies[0]["payload"], payload);
        assert_eq!(bodies[0]["truncated"], false);
        assert!(!String::from_utf8_lossy(&output.stdout).contains("stdin-session"));
        std::fs::remove_dir_all(data).unwrap();
    }

    #[test]
    fn muse_stop_process_helper() {
        let Some(dir) = std::env::var_os("MUSE_HOOK_TEST_DATA") else { return };
        let port: u16 = std::env::var("MUSE_HOOK_TEST_PORT").unwrap().parse().unwrap();
        let env_file = std::env::var("MUSE_HOOK_TEST_ENV_FILE").unwrap_or_default();
        run(HookArgs {
            provider: "muse".into(), bot: "b-muse".into(), token: if env_file.is_empty() { "fixture-only".into() } else { String::new() },
            port, data_dir: PathBuf::from(dir).to_string_lossy().into_owned(),
            event: String::new(), env_file, payload_arg: None,
        });
    }

    fn muse_fixture(name: &str) -> PathBuf {
        PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../crates/am-base/tests/fixtures/muse").join(name)
    }

    fn run_muse_hook(data: &std::path::Path, xdg_data: &std::path::Path, thread: &str, session: &str) -> Vec<serde_json::Value> {
        let socket = tokio::net::TcpSocket::new_v4().unwrap();
        socket.bind("127.0.0.1:0".parse().unwrap()).unwrap();
        let port = socket.local_addr().unwrap().port();
        let mut child = std::process::Command::new(std::env::current_exe().unwrap())
            .args(["--exact", &format!("{}::muse_stop_process_helper", module_path!().split_once("::").unwrap().1), "--nocapture"])
            .env("MUSE_HOOK_TEST_DATA", data).env("MUSE_HOOK_TEST_PORT", port.to_string())
            .env("XDG_DATA_HOME", xdg_data).env("MUSE_THREAD_ID", thread).env("MUSE_SESSION_ID", session)
            .env_remove("AM_CHILD_OF")
            .stdin(std::process::Stdio::piped()).stdout(std::process::Stdio::piped())
            .stderr(std::process::Stdio::piped()).spawn().unwrap();
        child.stdin.take().unwrap().write_all(&std::fs::read(muse_fixture("stop.json")).unwrap()).unwrap();
        let output = child.wait_with_output().unwrap();
        assert!(output.status.success(), "helper failed: {}", String::from_utf8_lossy(&output.stderr));
        std::fs::read_to_string(data.join("bots/b-muse/hook-spool.jsonl"))
            .unwrap_or_default()
            .lines()
            .map(|s| serde_json::from_str(s).unwrap())
            .collect()
    }

    fn run_muse_hook_with_scrubbed_env(data: &std::path::Path, env_file: &std::path::Path, session: &str) {
        let mut child = std::process::Command::new(std::env::current_exe().unwrap())
            .args(["--exact", &format!("{}::muse_stop_process_helper", module_path!().split_once("::").unwrap().1), "--nocapture"])
            .env_clear()
            .env("PATH", "/usr/bin:/bin").env("HOME", data)
            .env("MUSE_THREAD_ID", session).env("MUSE_SESSION_ID", session)
            .env("MUSE_HOOK_TEST_DATA", data).env("MUSE_HOOK_TEST_PORT", "0").env("MUSE_HOOK_TEST_ENV_FILE", env_file)
            .stdin(std::process::Stdio::piped()).stdout(std::process::Stdio::piped())
            .stderr(std::process::Stdio::piped()).spawn().unwrap();
        child.stdin.take().unwrap().write_all(&std::fs::read(muse_fixture("stop.json")).unwrap()).unwrap();
        let output = child.wait_with_output().unwrap();
        assert!(output.status.success(), "helper failed: {}", String::from_utf8_lossy(&output.stderr));
    }

    fn accept_one_hook(listener: std::net::TcpListener) -> std::thread::JoinHandle<(String, serde_json::Value)> {
        std::thread::spawn(move || {
            use std::io::BufRead as _;
            let (stream, _) = listener.accept().unwrap();
            let mut reader = std::io::BufReader::new(stream);
            let mut head = String::new();
            while !head.ends_with("\r\n\r\n") {
                assert!(reader.read_line(&mut head).unwrap() > 0, "{head}");
            }
            let head = head.to_ascii_lowercase();
            let len: usize = head.lines().find_map(|l| l.strip_prefix("content-length:")).unwrap().trim().parse().unwrap();
            let mut body = vec![0; len];
            reader.read_exact(&mut body).unwrap();
            reader.get_mut().write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\nconnection: close\r\n\r\n").unwrap();
            (head, serde_json::from_slice(&body).unwrap())
        })
    }

    #[test]
    fn a_muse_hook_without_the_pane_variables_reaches_the_daemon_through_its_run_file() {
        let data = fresh_data_dir("muse-run-env");
        let (xdg, session) = muse_data_home("muse-run-env-xdg");
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let server = accept_one_hook(listener);
        let file = data.join("01OLDRUN");
        std::fs::write(&file, format!("AM_HOOK_TOKEN=run-secret=\nAM_RUN_ID=01OLDRUN\nAM_PORT={port}\nXDG_DATA_HOME={}\n", xdg.display())).unwrap();
        std::fs::write(data.join("01NEWRUN"), "AM_HOOK_TOKEN=other\nAM_RUN_ID=01NEWRUN\nAM_PORT=1\n").unwrap();

        run_muse_hook_with_scrubbed_env(&data, &file, &session);

        assert!(!data.join("bots/b-muse/hook-spool.jsonl").exists(), "有送達就不進 spool");
        let (head, body) = server.join().unwrap();
        assert!(head.contains("x-am-bot-token: run-secret=\r\n"), "{head}");
        assert_eq!(body["run_id"], "01OLDRUN");
        assert_eq!(body["payload"]["agm_user_text"], "Use your request_user_input tool to ask me: red or blue? Do nothing else.");
        std::fs::remove_dir_all(data).unwrap();
        std::fs::remove_dir_all(xdg).unwrap();
    }

    #[test]
    fn a_late_muse_hook_whose_run_file_is_gone_still_names_its_own_run() {
        let data = fresh_data_dir("muse-run-gone");
        let (env, err) = RunEnv::load(&data.join("01OLDRUN").to_string_lossy());
        assert!(err.is_some());
        assert_eq!(env.run_id().as_deref(), Some("01OLDRUN"));
        let (none, err) = RunEnv::load("");
        let default = RunEnv::default();
        assert!(err.is_none());
        assert_eq!(none.run_id(), default.run_id());
        assert_eq!(none.var("XDG_DATA_HOME"), default.var("XDG_DATA_HOME"));
        std::fs::remove_dir_all(data).unwrap();
    }

    fn muse_data_home(name: &str) -> (PathBuf, String) {
        let stop: serde_json::Value = serde_json::from_slice(&std::fs::read(muse_fixture("stop.json")).unwrap()).unwrap();
        let session = stop["session_id"].as_str().unwrap().to_string();
        let xdg = fresh_data_dir(name);
        let log_dir = xdg.join("muse/sessions/2026/12/11").join(&session);
        std::fs::create_dir_all(&log_dir).unwrap();
        std::fs::copy(muse_fixture("session.jsonl"), log_dir.join("session.jsonl")).unwrap();
        (xdg, session)
    }

    #[test]
    fn a_local_muse_stop_from_a_background_agent_thread_is_not_sent() {
        let data = fresh_data_dir("muse-bg");
        let (xdg, session) = muse_data_home("muse-bg-xdg");
        assert!(run_muse_hook(&data, &xdg, "01a265dc-ffff-7000-8000-000000000000", &session).is_empty());
        std::fs::remove_dir_all(data).unwrap();
        std::fs::remove_dir_all(xdg).unwrap();
    }

    #[test]
    fn a_local_muse_main_stop_is_spooled_with_the_prompt_read_from_the_session_log() {
        let data = fresh_data_dir("muse-main");
        let (xdg, session) = muse_data_home("muse-main-xdg");
        let bodies = run_muse_hook(&data, &xdg, &session, &session);
        assert_eq!(bodies.len(), 1);
        let payload = &bodies[0]["payload"];
        assert_eq!(payload["hook_event_name"], "Stop");
        assert_eq!(payload["prompt_id"], payload["turn_id"]);
        assert_eq!(payload["last_assistant_message"], "You chose Red.");
        assert_eq!(payload["agm_user_text"], "Use your request_user_input tool to ask me: red or blue? Do nothing else.");
        std::fs::remove_dir_all(data).unwrap();
        std::fs::remove_dir_all(xdg).unwrap();
    }
