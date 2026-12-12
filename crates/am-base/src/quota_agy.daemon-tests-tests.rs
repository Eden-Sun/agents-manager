
    use crate::runners::quota_agy::*;
    use super::*;
    use serde_json::json;

    /// 新版 command.data fixture：Gemini 與 Claude/GPT 組都有 weekly 與 5h 桶；只使用 Gemini。
    fn real() -> String {
        json!({"conversation_id": "", "status": "SUCCESS", "command": {"data": {"groups": [
            {"name": "Gemini Models", "buckets": [
                {"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.98, "reset_time": "2026-10-11T15:39:29Z"},
                {"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "five_hour", "remaining_fraction": 0.23, "reset_time": "2026-10-05T15:00:00Z"}
            ]},
            {"name": "Claude and GPT models", "buckets": [
                {"id": "claude-gpt-weekly", "window": "weekly", "remaining_fraction": 1.0, "reset_time": "2026-10-11T15:56:55Z"},
                {"id": "claude-gpt-5h", "name": "Five Hour Limit Remaining", "window": "five_hour", "remaining_fraction": 0.67, "reset_time": "2026-10-05T15:30:00Z"}
            ]}
        ]}}})
        .to_string()
    }

    /// 本機探測的結果分類（issue #870）：逾時前已印出的 `Authentication required` 要認得出來，其他逾時／失敗不能被當成沒登入。
    #[test]
    fn a_local_probe_that_printed_the_login_wall_and_hung_is_auth_required() {
        assert_eq!(read_local_run("local", true, "Authentication required\nPlease visit the URL to log in\n", "", 40).unwrap_err(), ProbeFail::AuthRequired);
        assert_eq!(read_local_run("local", true, "", "Authentication required", 40).unwrap_err(), ProbeFail::AuthRequired, "stderr 也看");
        match read_local_run("local", true, "starting…", "", 40).unwrap_err() {
            ProbeFail::Other { reason, message } => {
                assert_eq!(reason, "timeout");
                assert!(message.contains("did not finish within 40s") && message.contains("starting"), "{message}");
            }
            other => panic!("{other:?}"),
        }
        match read_local_run("local", true, "", "", 40).unwrap_err() {
            ProbeFail::Other { reason, .. } => assert_eq!(reason, "timeout"),
            other => panic!("{other:?}"),
        }
    }

    /// 逾時前已經印完整的額度 JSON（agy 印完卻沒結束）：那份讀數照樣可用，不能因為逾時整個丟掉。
    #[test]
    fn a_local_probe_that_printed_its_usage_and_then_hung_still_reads_it() {
        let got = read_local_run("local", true, &real(), "", 40).expect("逾時前已印出完整的額度，照讀");
        assert_eq!(got.iter().map(|(k, _)| *k).collect::<Vec<_>>(), ["agy"]);
        assert!(got[0].1.seven_day.is_some(), "週窗照常填入");
    }

    #[test]
    fn a_finished_local_probe_reads_usage_from_stdout_and_only_stderr_can_add_the_login_wall() {
        assert!(read_local_run("local", false, &real(), "", 40).is_ok());
        assert_eq!(read_local_run("local", false, "", "Authentication required", 40).unwrap_err(), ProbeFail::AuthRequired);
        assert!(read_local_run("local", false, &real(), "Authentication required (refreshing)", 40).is_ok());
        match read_local_run("local", false, "", "dial tcp: connection refused", 40).unwrap_err() {
            ProbeFail::Other { reason, .. } => assert_eq!(reason, "unreadable"),
            other => panic!("{other:?}"),
        }
    }

    #[test]
    fn the_real_output_keeps_both_gemini_windows_and_the_claude_gpt_pool_apart() {
        let got = parse_usage(&real()).expect("parsed");
        assert_eq!(got.iter().map(|(k, _)| *k).collect::<Vec<_>>(), ["agy"]);
        let (_, gemini) = &got[0];
        let week = gemini.seven_day.as_ref().unwrap();
        assert!((week.used_pct - 2.0).abs() < 1e-9, "98% remaining = 2% used");
        assert_eq!(week.resets_at.as_deref(), Some("2026-10-11T15:39:29.000Z"));
        let five = gemini.five_hour.as_ref().unwrap();
        assert!((five.used_pct - 77.0).abs() < 1e-9, "remaining_fraction .23 = 77% used");
        assert_eq!(five.resets_at.as_deref(), Some("2026-10-05T15:00:00.000Z"));
        assert!(gemini.fable.is_none());
        assert_eq!(gemini.source, "agy-usage");
        let c5 = gemini.claude_gpt_five_hour.as_ref().expect("Claude/GPT 5h 另存");
        assert!((c5.used_pct - 33.0).abs() < 1e-9, "remaining .67 = 33% used");
        assert_eq!(c5.resets_at.as_deref(), Some("2026-10-05T15:30:00.000Z"));
        let cw = gemini.claude_gpt_weekly.as_ref().expect("Claude/GPT 週另存");
        assert!(cw.used_pct.abs() < 1e-9, "remaining 1.0 = 0% used");
        assert_eq!(cw.resets_at.as_deref(), Some("2026-10-11T15:56:55.000Z"));
        assert!(gemini.five_hour.as_ref().unwrap().used_pct > 76.0, "Claude/GPT 組不蓋 Gemini 的 5h");
    }

    /// agy 尚未開窗的 Claude/GPT 桶回 `1970-01-01T00:00:00Z`：不是重置時刻，`resets_at` 為 `None`（不是過去、也不顯示 1970）。
    #[test]
    fn an_unopened_claude_gpt_window_has_no_reset_time() {
        let v = json!({"command": {"data": {"groups": [
            {"name": "Claude and GPT models", "buckets": [
                {"id": "claude-gpt-5h", "name": "Five Hour Limit Remaining", "window": "five_hour", "remaining_fraction": 1.0, "reset_time": "1970-01-01T00:00:00Z"},
                {"id": "claude-gpt-weekly", "window": "weekly", "remaining_fraction": 1.0, "reset_time": "2026-12-10T17:17:58Z"}
            ]}
        ]}}}).to_string();
        let got = parse_usage(&v).expect("parsed");
        let g = &got[0].1;
        let c5 = g.claude_gpt_five_hour.as_ref().expect("5h 桶在");
        assert_eq!(c5.resets_at, None);
        assert!(c5.used_pct.abs() < 1e-9);
        assert_eq!(g.claude_gpt_weekly.as_ref().unwrap().resets_at.as_deref(), Some("2026-12-10T17:17:58.000Z"));
        let v = serde_json::to_value(g).unwrap();
        assert!(v.get("claude_gpt_five_hour").is_some() && v.get("argon_weekly").is_none());
    }

    #[test]
    fn legacy_tab_rows_fill_the_gemini_week_and_the_claude_gpt_week() {
        let v = json!({"response": "Gemini Models\tWeekly Limit Remaining\t97%\t2026-12-12T23:43:15Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t2026-12-10T17:17:58Z\n"}).to_string();
        let got = parse_usage(&v).expect("legacy parsed");
        let g = &got[0].1;
        assert!((g.seven_day.as_ref().unwrap().used_pct - 3.0).abs() < 1e-9);
        assert!(g.claude_gpt_weekly.as_ref().unwrap().used_pct.abs() < 1e-9);
        assert!(g.claude_gpt_five_hour.is_none());
    }

    /// 三組真實結構（預設帳號 ag0）：Gemini 組、Claude/GPT 組、Gemini 4 Argon 組（只有週桶）。數值自編。
    fn with_argon() -> String {
        json!({"command": {"data": {"groups": [
            {"name": "Gemini Models", "buckets": [
                {"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.85, "reset_time": "2026-11-27T08:11:25Z"},
                {"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "five_hour", "remaining_fraction": 0.5, "reset_time": "2026-11-21T10:00:00Z"}
            ]},
            {"name": "Claude and GPT models", "buckets": [
                {"id": "3p-weekly", "window": "weekly", "remaining_fraction": 0.9, "reset_time": "2026-11-27T08:00:00Z"},
                {"id": "3p-5h", "window": "five_hour", "remaining_fraction": 0.7, "reset_time": "2026-11-21T10:00:00Z"}
            ]},
            {"name": "Gemini 4 Argon", "buckets": [
                {"id": "gemini-argon-wtu-weekly", "window": "weekly", "remaining_fraction": 0.875, "reset_time": "2026-11-27T08:02:23Z"}
            ]}
        ]}}})
        .to_string()
    }

    /// Argon 週額度另存；它的重置時刻比 Gemini 早，卻不准蓋掉 Gemini 的 weekly（2026-11-21 線上 bug）。
    #[test]
    fn argon_weekly_is_kept_apart_and_never_overwrites_gemini_weekly() {
        let got = parse_usage(&with_argon()).expect("parsed");
        assert_eq!(got.iter().map(|(k, _)| *k).collect::<Vec<_>>(), ["agy"]);
        let g = &got[0].1;
        let week = g.seven_day.as_ref().unwrap();
        assert!((week.used_pct - 15.0).abs() < 1e-9, "gemini-weekly 剩 85% → 用 15%");
        assert_eq!(week.resets_at.as_deref(), Some("2026-11-27T08:11:25.000Z"));
        assert!((g.five_hour.as_ref().unwrap().used_pct - 50.0).abs() < 1e-9);
        let argon = g.argon_weekly.as_ref().expect("Argon 另存到 argon_weekly");
        assert!((argon.used_pct - 12.5).abs() < 1e-9, "剩 87.5% → 用 12.5%");
        assert_eq!(argon.resets_at.as_deref(), Some("2026-11-27T08:02:23.000Z"));
        assert!(g.fable.is_none());
    }

    /// 沒有 Argon 組的帳號（ag1）：argon_weekly 是 None，序列化也不出現該 key；Argon 的 5h 桶不填、不建列。
    #[test]
    fn no_argon_group_means_no_argon_key_and_an_argon_five_hour_bucket_is_ignored() {
        let plain = json!({"command": {"data": {"groups": [
            {"name": "Gemini Models", "buckets": [{"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.5}]}
        ]}}}).to_string();
        let got = parse_usage(&plain).unwrap();
        assert!(got[0].1.argon_weekly.is_none());
        let v = serde_json::to_value(&got[0].1).unwrap();
        assert!(v.get("argon_weekly").is_none(), "沒有就不序列化");

        let argon_5h = json!({"command": {"data": {"groups": [
            {"name": "Gemini 4 Argon", "buckets": [{"id": "gemini-argon-5h", "window": "five_hour", "remaining_fraction": 0.5}]}
        ]}}}).to_string();
        assert!(parse_usage(&argon_5h).is_none(), "Argon 沒有 5 小時限制，只有 5h 桶就什麼都不讀");
    }

    #[test]
    fn the_plain_text_table_reads_all_four_rows_and_epoch_zero_is_none_in_its_utc_form() {
        let text = "Gemini Models          Weekly Limit Remaining     97%   2026-12-12 23:43 UTC\n\
Gemini Models          Five Hour Limit Remaining  94%   2026-12-06 04:43 UTC\n\
Claude and GPT models  Weekly Limit Remaining    100%   2026-12-10 17:17 UTC\n\
Claude and GPT models  Five Hour Limit Remaining 100%   1970-01-01 00:00 UTC\n";
        let got = parse_usage(text).expect("plain text table parsed");
        assert_eq!(got.iter().map(|(k, _)| *k).collect::<Vec<_>>(), ["agy"]);
        let g = &got[0].1;
        assert!((g.seven_day.as_ref().unwrap().used_pct - 3.0).abs() < 1e-9);
        assert_eq!(g.seven_day.as_ref().unwrap().resets_at.as_deref(), Some("2026-12-12T23:43:00.000Z"));
        assert!((g.five_hour.as_ref().unwrap().used_pct - 6.0).abs() < 1e-9);
        assert_eq!(g.five_hour.as_ref().unwrap().resets_at.as_deref(), Some("2026-12-06T04:43:00.000Z"));
        let cw = g.claude_gpt_weekly.as_ref().unwrap();
        assert!(cw.used_pct.abs() < 1e-9);
        assert_eq!(cw.resets_at.as_deref(), Some("2026-12-10T17:17:00.000Z"));
        let c5 = g.claude_gpt_five_hour.as_ref().unwrap();
        assert!(c5.used_pct.abs() < 1e-9);
        assert_eq!(c5.resets_at, None, "1970-01-01 00:00 UTC 是尚未開窗，不是重置時刻");
        let v = serde_json::to_value(g).unwrap();
        assert!(v.get("claude_gpt_five_hour").is_some(), "尚未開窗的 5h 仍序列化成一格，網頁顯示「尚未開始」");
    }

    #[test]
    fn epoch_zero_in_every_text_spelling_is_none_and_a_seconds_form_is_read() {
        let seconds = "Claude and GPT models  Weekly Limit Remaining 40%   2026-12-10 17:17:58 UTC\n\
Claude and GPT models  Five Hour Limit Remaining 60%   1970-01-01 00:00:00 UTC\n";
        let g = &parse_usage(seconds).expect("seconds form parsed")[0].1;
        assert_eq!(g.claude_gpt_weekly.as_ref().unwrap().resets_at.as_deref(), Some("2026-12-10T17:17:58.000Z"));
        assert_eq!(g.claude_gpt_five_hour.as_ref().unwrap().resets_at, None);
        let tab = json!({"response": "Gemini Models\tFive Hour Limit Remaining\t50%\t1970-01-01T00:00:00Z\n"}).to_string();
        assert_eq!(parse_usage(&tab).unwrap()[0].1.five_hour.as_ref().unwrap().resets_at, None);
        let json_text = json!({"command":{"data":{"groups":[{"name":"Claude and GPT models","buckets":[{"id":"claude-gpt-5h","window":"five_hour","remaining_fraction":1.0,"reset_time":"1970-01-01 00:00 UTC"}]}]}}}).to_string();
        assert_eq!(parse_usage(&json_text).unwrap()[0].1.claude_gpt_five_hour.as_ref().unwrap().resets_at, None);
        let bad = &parse_usage("Claude and GPT models  Weekly Limit Remaining 40%   2026-13-45 99:99 UTC\n").expect("百分比還讀得到")[0].1;
        assert_eq!(bad.claude_gpt_weekly.as_ref().unwrap().resets_at, None, "讀不懂的時間不編一個");
        assert!((bad.claude_gpt_weekly.as_ref().unwrap().used_pct - 60.0).abs() < 1e-9);
    }

    #[test]
    fn the_legacy_response_format_still_populates_its_weekly_window() {
        let legacy = json!({"response": "Gemini Models\tWeekly Limit Remaining\t98%\t2026-10-11T15:39:29Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t2026-10-11T15:56:55Z\n"}).to_string();
        let got = parse_usage(&legacy).expect("legacy output remains readable");
        assert_eq!(got.len(), 1, "legacy Claude/GPT row is ignored");
        assert_eq!(got[0].1.seven_day.as_ref().unwrap().used_pct, 2.0);
        assert!(got[0].1.five_hour.is_none());
    }

    #[test]
    fn a_format_change_is_none_never_a_made_up_number() {
        for bad in [
            "",
            "not json",
            r#"{"response": 5}"#,
            r#"{"status":"SUCCESS"}"#,
            r#"{"response": "nothing useful here\n"}"#,
            r#"{"response": "Gemini Models\tWeekly Limit Remaining\tunknown\t2026-10-11T15:39:29Z"}"#,
            r#"{"response": "Gemini Models\tDaily Limit Remaining\t90%\t2026-10-11T15:39:29Z"}"#,
            r#"{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"five_hour","remaining_fraction":1.4}]}]}}}"#,
            r#"{"command":{"data":{"groups":[{"name":"Claude and GPT models","buckets":[{"id":"claude-gpt-monthly","window":"monthly","remaining_fraction":0.5}]}]}}}"#,
            r#"{"response": "Some Other Models\tWeekly Limit Remaining\t90%\t2026-10-11T15:39:29Z"}"#,
        ] {
            assert!(parse_usage(bad).is_none(), "{bad:?}");
        }
    }

    #[test]
    fn missing_remaining_fields_are_unknown_not_a_parse_failure_or_exhausted() {
        let v = json!({"command": {"data": {"groups": [
            {"name": "Gemini Models", "buckets": [
                {"id": "gemini-weekly", "window": "weekly", "reset_time": "2026-10-11T15:39:29Z"},
                {"id": "gemini-5h", "window": "five_hour"}
            ]},
            {"name": "Claude and GPT models", "buckets": [
                {"id": "claude-gpt-weekly", "window": "weekly", "remaining_fraction": null, "remaining_amount": null},
                {"id": "claude-gpt-5h", "window": "five_hour", "remaining_amount": null, "reset_time": "2026-10-05T15:30:00Z"}
            ]}
        ]}}}).to_string();
        let got = parse_usage(&v).expect("缺剩餘欄位也要讀得到，歸為未知");
        assert_eq!(got.len(), 1);
        let g = &got[0].1;
        assert!(g.five_hour.is_none() && g.seven_day.is_none() && g.claude_gpt_five_hour.is_none() && g.claude_gpt_weekly.is_none() && g.argon_weekly.is_none(), "缺少剩餘欄位的窗是未知，不是 100% 已用");
        assert!(g.limit_hit.is_none());
        let res = read_usage("local", Some(0), &v).expect("read_usage 不回 unreadable");
        assert!(res[0].1.five_hour.is_none() && res[0].1.seven_day.is_none());
        let counted = json!({"command": {"data": {"groups": [{"name": "Claude and GPT models", "buckets": [{"id": "claude-gpt-weekly", "window": "weekly", "remaining_amount": 42}]}]}}}).to_string();
        let g = &parse_usage(&counted).expect("只有計次剩餘也要讀得到")[0].1;
        assert!(g.claude_gpt_weekly.is_none(), "計次桶沒有比例可換算，未知不編數字");
    }

    #[test]
    fn quota_info_unavailable_text_is_unknown_not_a_parse_failure_or_exhausted() {
        let text = "Gemini Models\tWeekly Limit Remaining\tquota info unavailable\t2026-10-11T15:39:29Z\nGemini Models\tFive Hour Limit Remaining\tQuota Info Unavailable\t2026-10-05T15:00:00Z\n";
        let got = parse_usage(text).expect("quota info unavailable 也要讀得到，歸為未知");
        let g = &got[0].1;
        assert!(g.seven_day.is_none() && g.five_hour.is_none(), "印 quota info unavailable 的窗是未知，不是 100% 已用");
        let legacy = json!({"response": "Gemini Models\tWeekly Limit Remaining\tquota info unavailable\t2026-10-11T15:39:29Z\n"}).to_string();
        let g = &parse_usage(&legacy).expect("legacy response 同樣認得")[0].1;
        assert!(g.seven_day.is_none());
        let res = read_usage("local", Some(0), text).expect("read_usage 不回 unreadable");
        assert!(res[0].1.seven_day.is_none() && res[0].1.five_hour.is_none());
        let counted_text = "Claude and GPT models\tWeekly Limit Remaining\t42 remaining\n";
        let g = &parse_usage(counted_text).expect("只有計次剩餘的文字也要讀得到")[0].1;
        assert!(g.claude_gpt_weekly.is_none(), "計次文字沒有百分比，未知不編數字");
    }

    #[test]
    fn mixed_buckets_keep_known_windows_and_leave_missing_or_counted_ones_unknown() {
        let v = json!({"command": {"data": {"groups": [
            {"name": "Gemini Models", "buckets": [
                {"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.98, "reset_time": "2026-10-11T15:39:29Z"},
                {"id": "gemini-5h", "window": "five_hour", "reset_time": "2026-10-05T15:00:00Z"}
            ]},
            {"name": "Claude and GPT models", "buckets": [
                {"id": "claude-gpt-weekly", "window": "weekly", "remaining_amount": 42},
                {"id": "claude-gpt-5h", "window": "five_hour", "remaining_fraction": 0.67, "remaining_amount": 7, "reset_time": "2026-10-05T15:30:00Z"}
            ]}
        ]}}}).to_string();
        let g = &parse_usage(&v).expect("混合樣本")[0].1;
        assert!((g.seven_day.as_ref().unwrap().used_pct - 2.0).abs() < 1e-9, "有剩餘比例的窗照常換算");
        assert!(g.five_hour.is_none(), "缺剩餘欄位的桶是未知，不是 100% 已用");
        assert!(g.claude_gpt_weekly.is_none(), "計次桶沒有比例可換算，未知不編數字");
        assert!((g.claude_gpt_five_hour.as_ref().unwrap().used_pct - 33.0).abs() < 1e-9, "有比例時用比例，不用計次");
        let text = "Gemini Models\tWeekly Limit Remaining\t97%\t2026-12-12T23:43:15Z\nGemini Models\tFive Hour Limit Remaining\tquota info unavailable\t2026-12-06T04:43:00Z\nClaude and GPT models\tWeekly Limit Remaining\t42 remaining\n";
        let g = &parse_usage(text).expect("混合文字")[0].1;
        assert!((g.seven_day.as_ref().unwrap().used_pct - 3.0).abs() < 1e-9);
        assert!(g.five_hour.is_none());
        assert!(g.claude_gpt_weekly.is_none(), "計次文字沒有百分比，未知不編數字");
    }

    #[test]
    fn extra_columns_a_missing_reset_and_out_of_range_percentages_are_tolerated() {
        let r = json!({"response": "Gemini Models\tWeekly Limit Remaining\t120%\nClaude and GPT models\tWeekly Limit Remaining\t40%\tnote\t2026-10-11T00:00:00+00:00\n"}).to_string();
        let got = parse_usage(&r).unwrap();
        let g = got[0].1.seven_day.as_ref().unwrap();
        assert_eq!((g.used_pct, g.resets_at.as_deref()), (0.0, None), "超過 100% 夾進範圍、沒有重置時間就是 None");
        assert_eq!(got.len(), 1, "Claude/GPT weekly row is ignored");
        let one = json!({"response": "Gemini Models\tWeekly Limit Remaining\t50%\t2026-10-11T00:00:00Z"}).to_string();
        assert_eq!(parse_usage(&one).unwrap().len(), 1);
    }

    #[test]
    fn the_probe_runs_in_a_throwaway_dir_without_updates_or_stdin_and_cleans_up() {
        let s = probe_script(Some("/home/u/.local/bin/agy"));
        assert!(s.contains("mktemp -d") && s.contains("rm -rf \"$d\""), "{s}");
        assert!(s.contains("AGY_CLI_DISABLE_AUTO_UPDATE=true") && s.contains("'/home/u/.local/bin/agy' usage --output-format json </dev/null"), "{s}");
        assert!(s.contains("'/home/u/.local/bin/agy' -p /usage --output-format json </dev/null"), "{s}");
        assert!(probe_script(Some("/tmp/a b/agy")).contains("'/tmp/a b/agy'"), "路徑要 quote");
        assert!(probe_script(None).contains(" agy usage") || probe_script(None).contains("'agy' usage") || probe_script(None).contains("agy usage"));
    }

    /// 真的跑一次那段 shell：用假 `agy`（輸出真機的 JSON），確認在別的目錄跑、目錄用完就刪、環境變數有帶、exit code 傳得出來。
    #[test]
    fn the_script_runs_a_fake_agy_in_a_temp_dir_that_is_gone_afterwards() {
        let dir = crate::testing::scratch_dir("am-agy-quota");
        let fake = dir.join("agy");
        let seen = dir.join("seen.txt");
        crate::testing::write_exec(
            &fake,
            format!("#!/bin/sh\npwd > {s}\necho \"$AGY_CLI_DISABLE_AUTO_UPDATE $*\" >> {s}\nprintf '%s' '{j}'\n", s = seen.display(), j = real()),
        );
        let out = crate::exec_retry::output(std::process::Command::new("/bin/sh").arg("-c").arg(probe_script(fake.to_str()))).unwrap();
        assert!(out.status.success());
        assert!(parse_usage(&String::from_utf8_lossy(&out.stdout)).is_some());
        let seen = std::fs::read_to_string(&seen).unwrap();
        let mut lines = seen.lines();
        let cwd = lines.next().unwrap();
        assert!(!cwd.starts_with(dir.to_str().unwrap()) && !std::path::Path::new(cwd).exists(), "拋棄式 cwd 用完刪掉：{cwd}");
        assert_eq!(lines.next().unwrap(), "true usage --output-format json");
    }

    #[test]
    fn the_script_falls_back_to_print_usage_when_usage_subcommand_is_unsupported() {
        let dir = crate::testing::scratch_dir("am-agy-quota-fallback");
        let fake = dir.join("agy");
        let calls = dir.join("calls.txt");
        crate::testing::write_exec(
            &fake,
            format!(
                "#!/bin/sh\necho \"$*\" >> {c}\nif [ \"$1\" = usage ]; then echo 'unknown command: usage' >&2; exit 2; fi\nprintf '%s\\n' '{j}'\n",
                c = calls.display(),
                j = real()
            ),
        );
        let out = crate::exec_retry::output(std::process::Command::new("/bin/sh").arg("-c").arg(probe_script(fake.to_str()))).unwrap();
        assert!(out.status.success());
        let stdout = String::from_utf8_lossy(&out.stdout);
        assert!(parse_usage(json_line(&stdout).expect("JSON line")).is_some());
        let got: Vec<String> = std::fs::read_to_string(&calls).unwrap().lines().map(str::to_string).collect();
        assert_eq!(got, vec!["usage --output-format json", "-p /usage --output-format json"]);
    }

    /// macOS 的 agy 憑證在 Keychain、沒有檔案（mac_builder 實測）：用假 `security`（PATH 前面）跑真的 sh，確認「有 Keychain 項目」算已登入、
    /// 登出會刪它；沒有 `security`（Linux）時只看檔案。假 HOME 底下沒有憑證檔。
    #[test]
    fn a_keychain_item_counts_as_logged_in_and_logout_deletes_it() {
        let dir = crate::testing::scratch_dir("am-agy-keychain");
        let home = dir.join("home");
        let bin = dir.join("bin");
        std::fs::create_dir_all(&home).unwrap();
        std::fs::create_dir_all(&bin).unwrap();
        let state = dir.join("item");
        crate::testing::write_exec(
            &bin.join("security"),
            format!(
                "#!/bin/sh\ncase \"$1 $2 $3 $4 $5\" in\n\"find-generic-password -s gemini -a antigravity\"*) [ -e {s} ] ;;\n\"delete-generic-password -s gemini -a antigravity\"*) rm -f {s} ;;\n*) exit 9 ;;\nesac\n",
                s = state.display()
            ),
        );
        let empty = dir.join("empty");
        std::fs::create_dir_all(&empty).unwrap();
        let run = |script: &str, with_security: bool| {
            let path = if with_security { format!("{}:/usr/bin:/bin", bin.display()) } else { empty.display().to_string() };
            let out = crate::exec_retry::output(std::process::Command::new("/bin/sh").arg("-c").arg(script).env("HOME", &home).env("PATH", path)).unwrap();
            String::from_utf8_lossy(&out.stdout).trim().to_string()
        };
        assert_eq!(run(REMOTE_PRESENT_SCRIPT, true), "AM_NO", "沒檔也沒 Keychain 項目");
        std::fs::write(&state, "x").unwrap();
        assert_eq!(run(REMOTE_PRESENT_SCRIPT, true), "AM_YES", "只有 Keychain 項目也算已登入");
        assert_eq!(run(REMOTE_PRESENT_SCRIPT, false), "AM_NO", "沒有 security（Linux）時不猜");
        assert_eq!(run(REMOTE_LOGOUT_SCRIPT, true), "AM_REMOVED");
        assert!(!state.exists(), "Keychain 項目被刪");
        assert_eq!(run(REMOTE_LOGOUT_SCRIPT, true), "AM_ABSENT");
        let tok = home.join(TOKEN_FILE);
        std::fs::create_dir_all(tok.parent().unwrap()).unwrap();
        std::fs::write(&tok, "t").unwrap();
        std::fs::write(&state, "x").unwrap();
        assert_eq!(run(REMOTE_PRESENT_SCRIPT, false), "AM_YES", "檔案照舊算");
        assert_eq!(run(REMOTE_LOGOUT_SCRIPT, true), "AM_REMOVED");
        assert!(!tok.exists() && !state.exists());
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn a_host_without_agy_is_not_probed_and_not_an_error() {
        let e = crate::testing::env().await;
        let tools = |agy: bool| crate::tools::HostTools {
            tools: agy
                .then(|| ("agy".to_string(), crate::tools::ToolInfo { installed: true, path: Some("/opt/agy".into()), version: None, logged_in: None }))
                .into_iter()
                .collect(),
            identities: Default::default(),
            shell_identities: vec![],
            utc_offset_secs: None,
            herdr_cli: None,
            checked_at: crate::db::now(),
        };
        e.app.tools.lock().await.insert(LOCAL_HOST.into(), tools(false));
        assert!(!refresh_agy(&e.app, LOCAL_HOST).await.expect("no agy: Ok(false), no error"));
        assert!(e.app.quotas.lock().await.get("agy").is_none());
    }

    #[tokio::test]
    async fn gemini_five_hour_and_weekly_windows_share_one_key_and_failed_probe_keeps_the_old_reading() {
        let e = crate::testing::env().await;
        let app = e.app.clone();
        for (key, q) in parse_usage(&real()).unwrap() {
            crate::quota::set(&app, LOCAL_HOST, key, q).await;
        }
        let again = parse_usage(&real()).unwrap().remove(0);
        crate::quota::set(&app, LOCAL_HOST, again.0, again.1).await;
        let q = app.quotas.lock().await.clone();
        assert!(q.contains_key("agy"), "{:?}", q.keys().collect::<Vec<_>>());
        assert!(!q.contains_key("agy:claude-gpt"), "不建立舊的 Claude/GPT key");
        let before = q["agy"].seven_day.clone();
        assert!(parse_usage("garbage").is_none());
        assert_eq!(app.quotas.lock().await["agy"].seven_day, before);
        let snap = crate::quota::snapshot(&app).await;
        assert!(snap["kinds"]["agy"]["five_hour"]["used_pct"].is_number() && snap["kinds"]["agy"]["seven_day"]["used_pct"].is_number(), "{snap}");
        assert!(snap["kinds"].get("agy:claude-gpt").is_none(), "{snap}");
    }

    #[tokio::test]
    async fn retired_agy_claude_gpt_cache_is_purged_on_load_and_cannot_be_saved_again() {
        let e = crate::testing::env().await;
        let app = e.app.clone();
        let q = quota_row("agy", &crate::db::now()).1;
        let raw = serde_json::to_string(&q).unwrap();
        for key in ["agy:claude-gpt", "agy-remote/agy:claude-gpt"] {
            sqlx::query("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?, ?, ?)")
                .bind(key)
                .bind(&raw)
                .bind(&q.updated_at)
                .execute(&app.db)
                .await
                .unwrap();
        }

        assert_eq!(crate::quota::load_cache(&app).await.unwrap(), 0);
        assert!(!app.quotas.lock().await.contains_key("agy:claude-gpt"));
        let old_rows: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM quota_cache WHERE key LIKE '%agy:claude-gpt'")
            .fetch_one(&app.db)
            .await
            .unwrap();
        assert_eq!(old_rows, 0, "startup purges local and remote old snapshots");

        crate::quota::set(&app, LOCAL_HOST, "agy:claude-gpt", q).await;
        assert!(!app.quotas.lock().await.contains_key("agy:claude-gpt"));
        let old_rows: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM quota_cache WHERE key LIKE '%agy:claude-gpt'")
            .fetch_one(&app.db)
            .await
            .unwrap();
        assert_eq!(old_rows, 0, "legacy callers cannot restore it");
    }

    /// agy 身份（HOME 換成身份目錄）：探測指令在 agy 前面帶 `HOME=…`（已展開的值，quote 過）；沒有身份時與預設探測一字不差。
    #[test]
    fn an_identity_probe_puts_its_home_in_front_of_agy_and_the_default_is_unchanged() {
        let env = std::collections::BTreeMap::from([("HOME".to_string(), "/home/u/.agy-ag1".to_string())]);
        let s = probe_script_with_env(Some("/home/u/.local/bin/agy"), &env);
        assert!(s.contains("AGY_CLI_DISABLE_AUTO_UPDATE=true HOME='/home/u/.agy-ag1' '/home/u/.local/bin/agy' usage"), "{s}");
        assert!(s.contains("AGY_CLI_DISABLE_AUTO_UPDATE=true HOME='/home/u/.agy-ag1' '/home/u/.local/bin/agy' -p /usage"), "{s}");
        assert_eq!(probe_script(Some("/a/agy")), probe_script_with_env(Some("/a/agy"), &Default::default()));
        let p = pane_probe_command_with_env(Some("/a/agy"), &env);
        assert!(p.contains("HOME='/home/u/.agy-ag1' '/a/agy' usage"), "{p}");
        assert!(p.contains("HOME='/home/u/.agy-ag1' '/a/agy' -p /usage"), "{p}");
        assert_eq!(pane_probe_command(Some("/a/agy")), pane_probe_command_with_env(Some("/a/agy"), &Default::default()));
        let bad = std::collections::BTreeMap::from([("A;rm".to_string(), "x".to_string())]);
        assert_eq!(env_assignments(&bad), "");
    }

    /// 真的跑：假 agy 把收到的 `HOME` 寫出來，確認身份的 HOME 真的帶到 agy 行程，而且探測結束後仍是呼叫端的 HOME。
    #[test]
    fn the_identity_probe_runs_agy_with_the_identity_home() {
        let dir = crate::testing::scratch_dir("am-agy-identity");
        let fake = dir.join("agy");
        let seen = dir.join("home.txt");
        crate::testing::write_exec(&fake, format!("#!/bin/sh\necho \"$HOME\" > {s}\nprintf '%s' '{j}'\n", s = seen.display(), j = real()));
        let env = std::collections::BTreeMap::from([("HOME".to_string(), dir.join("ag1-home").display().to_string())]);
        let out = crate::exec_retry::output(std::process::Command::new("/bin/sh").arg("-c").arg(probe_script_with_env(fake.to_str(), &env))).unwrap();
        assert!(out.status.success());
        assert!(parse_usage(&String::from_utf8_lossy(&out.stdout)).is_some());
        assert_eq!(std::fs::read_to_string(&seen).unwrap().trim(), dir.join("ag1-home").display().to_string());
    }

    const VERIFY_OUT: &str = "error: Eligibility check failed: Your current account is not eligible for Antigravity. Verify your account to continue.\n\nAlternatively, try signing in with another personal Google account.\n\nPlease verify your account in your browser to continue:\nhttps://accounts.example.test/signin?rapt=SECRET123";

    #[test]
    fn an_account_that_must_verify_is_a_verify_failure_on_every_path_and_never_carries_the_url() {
        let cases = [
            read_usage("local", Some(1), VERIFY_OUT),
            read_usage("local", None, VERIFY_OUT),
            read_local_run("local", false, VERIFY_OUT, "", 40),
            read_local_run("local", false, "", VERIFY_OUT, 40),
            read_local_run("local", true, VERIFY_OUT, "", 40),
            read_local_run("local", true, "", VERIFY_OUT, 40),
        ];
        for got in cases {
            match got.expect_err("驗證要擋下來，不能當成讀到額度") {
                ProbeFail::Other { reason, message } => {
                    assert_eq!(reason, "verify", "{message}");
                    assert!(!message.contains("http"), "{message}");
                    assert!(!message.contains("SECRET123"), "{message}");
                }
                other => panic!("{other:?}"),
            }
        }
    }

    #[test]
    fn verifying_is_not_a_logout() {
        assert!(!matches!(read_usage("local", Some(1), VERIFY_OUT), Err(ProbeFail::AuthRequired)));
        assert!(!matches!(read_local_run("local", true, VERIFY_OUT, "", 40), Err(ProbeFail::AuthRequired)));
    }

    #[test]
    fn a_pane_that_timed_out_on_the_verify_screen_is_a_verify_failure() {
        match probe_timeout_failure("local", 40, VERIFY_OUT) {
            ProbeFail::Other { reason, .. } => assert_eq!(reason, "verify"),
            other => panic!("{other:?}"),
        }
        match probe_timeout_failure("local", 40, "still starting up") {
            ProbeFail::Other { reason, .. } => assert_eq!(reason, "timeout"),
            other => panic!("{other:?}"),
        }
    }

    #[test]
    fn every_probe_message_has_its_urls_replaced_before_the_tail_is_taken() {
        let text = format!("{}https://example.test/x?token=TOKEN123", "padding ".repeat(60));
        match read_usage("local", Some(3), &text).unwrap_err() {
            ProbeFail::Other { message, .. } => {
                assert!(!message.contains("http"), "{message}");
                assert!(!message.contains("TOKEN123"), "{message}");
            }
            other => panic!("{other:?}"),
        }
        match ProbeFail::other("pane", "ssh failed: see https://host.example/err?k=KEY") {
            ProbeFail::Other { message, .. } => assert_eq!(message, "ssh failed: see <URL>"),
            other => panic!("{other:?}"),
        }
    }
