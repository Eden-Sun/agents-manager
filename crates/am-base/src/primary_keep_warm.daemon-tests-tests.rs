
    use super::*;
    use crate::testing as tt;

    async fn settle_skip(env: &tt::Env, bot: &db::Bot, run: &db::Run, now: chrono::DateTime<chrono::Utc>) {
        let db = DbContext::new(env.app.db.clone());
        let events = crate::app_ports_p4::AppEventSink::new(&env.app);
        settle_skip_with(&db, &events, bot, run, now).await;
    }

    #[test]
    fn thresholds_are_58_minutes_and_20k_tokens_for_claude() {
        assert_eq!(KEEP_WARM_AFTER_SECS, 3480);
        assert_eq!(HOT_COMPACT_MIN_TOKENS_CLAUDE, 200_000.0);
        assert_eq!(WARM_COMPACT_MIN_CONTEXT_PCT_CLAUDE, 30.0, "冰凍路徑沿用百分比");
        assert_eq!(warm_compact_min_context_pct("claude"), Some(30.0));
        assert_eq!(warm_compact_min_context_pct("codex"), None, "codex 的 cache 不會涼掉，沒有熱壓");
        assert_eq!(warm_compact_min_context_pct("grok"), None);
        assert_eq!(warm_compact_min_context_pct("agy"), None, "agy 沒有熱壓門檻");
    }

    #[test]
    fn the_warm_compactions_own_activity_is_not_a_new_anchor() {
        let c = db::parse_ts("2026-10-04T12:00:00.000Z").unwrap();
        let at = |m: i64| c + chrono::Duration::minutes(m);
        assert!(is_warm_compact_echo(at(0), Some(c)));
        assert!(is_warm_compact_echo(at(3), Some(c)), "/compact 讓 statusLine 變、報 working");
        assert!(!is_warm_compact_echo(at(30), Some(c)), "之後真的有活動就重新計時");
        assert!(!is_warm_compact_echo(at(-120), Some(c)), "壓縮之前的錨點照常");
        assert!(!is_warm_compact_echo(at(0), None));
    }

    fn inputs(age: i64, cache_age: i64, kept_age: Option<i64>, ctx_over: bool) -> PlanInputs {
        PlanInputs {
            age_secs: age * 60,
            cache_age_secs: cache_age * 60,
            kept_age_secs: kept_age.map(|k| k * 60),
            ttl_secs: 3600,
            compacted_since_anchor: false,
            context_over: ctx_over,
            keep_warm_after_secs: KEEP_WARM_AFTER_SECS,
        }
    }

    /// 預設規則（#2324）：58 分保溫；保溫之後約 58 分（cache 年齡 56–58 分）且 context ≥ 20 萬才熱壓；保溫前不熱壓。
    #[test]
    fn hot_compact_comes_58_minutes_after_the_keep_warm() {
        let r = CompactRule::AfterKeep;
        assert_eq!(decide_step(inputs(57, 57, None, true), r), Step::Wait, "57 分還沒保溫");
        assert_eq!(decide_step(inputs(58, 58, None, true), r), Step::KeepWarm, "58 分保溫一次");
        assert_eq!(decide_step(inputs(116, 58, None, true), r), Step::Wait, "保溫前不熱壓，即使已到 116 分");
        assert_eq!(decide_step(inputs(116, 58, Some(58), true), r), Step::WarmCompact, "保溫後 58 分、剩 2 分：熱壓");
        assert_eq!(decide_step(inputs(115, 57, Some(57), true), r), Step::WarmCompact, "保溫後 57 分也在視窗內");
        assert_eq!(decide_step(inputs(114, 56, Some(56), true), r), Step::WarmCompact, "視窗下限 56 分");
        assert_eq!(decide_step(inputs(113, 55, Some(55), true), r), Step::Wait, "還沒到視窗");
        assert_eq!(decide_step(inputs(116, 58, Some(58), false), r), Step::Wait, "context 不到 20 萬不壓，之後也不再保溫");
        assert_eq!(decide_step(inputs(130, 60, Some(60), true), r), Step::Wait, "cache 已涼就讓它涼");
        let mut done = inputs(116, 58, Some(58), true);
        done.compacted_since_anchor = true;
        assert_eq!(decide_step(done, r), Step::Wait, "同一個錨點只壓縮一次");
    }

    /// 熱壓的兩分鐘餘裕看剩餘時間：cache 年齡超過 TTL 減 2 分就不壓。
    #[test]
    fn warm_compact_keeps_the_two_minute_margin() {
        let r = CompactRule::AfterKeep;
        assert_eq!(decide_step(inputs(116, 58, Some(58), true), r), Step::WarmCompact, "剩 2 分");
        assert_eq!(decide_step(inputs(117, 59, Some(59), true), r), Step::Wait, "剩 1 分：讓它涼");
    }

    /// 角色 policy 明確設了 `hot_compact_after_min` 與 `hot_compact_min_pct`：照舊從錨點算、百分比（相容）。
    #[test]
    fn explicit_settings_keep_the_anchored_rule() {
        let r = CompactRule::Anchored { after_secs: 110 * 60 };
        assert_eq!(decide_step(inputs(110, 52, Some(52), true), r), Step::WarmCompact);
        assert_eq!(decide_step(inputs(110, 58, Some(58), true), r), Step::WarmCompact, "剩 2 分正好還算熱");
        assert_eq!(decide_step(inputs(110, 59, Some(59), true), r), Step::Wait, "剩不到 2 分：讓它涼");
        assert_eq!(decide_step(inputs(110, 52, Some(52), false), r), Step::Wait);
        assert_eq!(decide_step(inputs(111, 111, None, true), r), Step::Wait, "沒保溫過、cache 已涼：不壓");
        assert_eq!(decide_step(inputs(58, 58, None, true), r), Step::KeepWarm, "保溫時間照舊");
    }

    #[test]
    fn claude_context_tokens_follow_the_percentage_source() {
        let sj = |cw: &str| serde_json::from_str::<serde_json::Value>(&format!(r#"{{"context_window":{cw}}}"#)).unwrap();
        assert_eq!(claude_context_tokens(&sj(r#"{"context_window_size":1000000,"total_input_tokens":285000}"#)), Some(285000.0));
        assert_eq!(claude_context_tokens(&sj(r#"{"context_window_size":1000000,"total_input_tokens":9999999,"current_usage":{"input_tokens":1000,"cache_read_input_tokens":240000}}"#)), Some(241000.0), "累計超過視窗改用 current_usage");
        assert_eq!(claude_context_tokens(&sj(r#"{"context_window_size":1000000,"used_percentage":40}"#)), None, "沒有 token 數不反推");
        assert_eq!(claude_context_tokens(&sj(r#"{"context_window_size":1000000,"total_input_tokens":null,"current_usage":{"input_tokens":5000}}"#)), None, "與百分比同一套：沒有 total 就不看 current_usage");
        assert_eq!(context_used_tokens_hot("codex", Some(r#"{"context_window":{"context_window_size":1000,"total_input_tokens":500}}"#)), None);
        assert_eq!(context_used_tokens_hot("claude", Some(r#"{"context_window":{"context_window_size":1000000,"total_input_tokens":200000},"_agm_resumed_context":true}"#)), None);
        assert_eq!(context_used_tokens_hot("agy", Some(r#"{"context_window":{"context_window_size":1000000,"total_input_tokens":250000}}"#)), Some(250_000.0), "agy 與 claude 同一套 token 來源");
        assert_eq!(context_used_pct("agy", "r1", Some(r#"{"context_window":{"used_percentage":12}}"#)), Some(12.0));
    }

    #[test]
    fn context_used_pct_comes_from_the_statusline_for_claude() {
        let sj = |p: &str| format!(r#"{{"context_window":{{"used_percentage":{p},"context_window_size":1000000}}}}"#);
        assert_eq!(context_used_pct("claude", "r1", Some(&sj("45"))), Some(45.0));
        assert_eq!(context_used_pct("claude", "r1", Some(&sj("12.5"))), Some(12.5));
        assert_eq!(context_used_pct("claude", "r1", Some(&sj("null"))), None, "剛開的 session 用量是 null");
        assert_eq!(context_used_pct("claude", "r1", Some("{}")), None);
        assert_eq!(context_used_pct("claude", "r1", Some("壞掉")), None);
        assert_eq!(context_used_pct("claude", "r1", None), None);
        assert_eq!(context_used_pct("grok", "r1", Some(&sj("90"))), None, "只有 claude／codex");
        assert_eq!(context_used_pct("codex", "r-no-rollout", Some(&sj("90"))), None, "codex 不看 statusLine，沒讀到 rollout 就是 None");
    }

    #[test]
    fn provisional_resume_context_is_not_an_automatic_or_frozen_compaction_measurement() {
        for marker in ["_agm_resumed_context", "_agm_context_invalidated"] {
            let status = serde_json::json!({(marker): "s1",
                "context_window": {"used_percentage": 95, "context_window_size": 1000000}});
            assert_eq!(context_used_pct("claude", "r1", Some(&status.to_string())), None);
        }
        let measured = r#"{"context_window":{"used_percentage":95,"context_window_size":1000000}}"#;
        assert_eq!(context_used_pct("claude", "r1", Some(measured)), Some(95.0));
    }

    #[test]
    fn claude_context_pct_is_total_input_over_the_window_on_both_cli_versions() {
        let sj = |body: &str| format!(r#"{{"context_window":{body}}}"#);
        let close = |got: Option<f64>, want: f64| got.is_some_and(|g| (g - want).abs() < 1e-6);
        let v2_1_336 = sj(r#"{"used_percentage":57,"context_window_size":1000000,"total_input_tokens":284905}"#);
        assert!(close(context_used_pct("claude", "r1", Some(&v2_1_336)), 28.4905), "2.1.336 的 used_percentage 以自動壓縮視窗為分母，不能直接拿");
        let v2_1_335 = sj(r#"{"used_percentage":37,"context_window_size":1000000,"total_input_tokens":374765}"#);
        assert!(close(context_used_pct("claude", "r1", Some(&v2_1_335)), 37.4765), "2.1.335 與新算法同義");
    }

    #[test]
    fn claude_context_pct_falls_back_to_used_percentage_when_a_number_is_missing() {
        let sj = |body: &str| format!(r#"{{"context_window":{body}}}"#);
        assert_eq!(context_used_pct("claude", "r1", Some(&sj(r#"{"used_percentage":57,"context_window_size":1000000}"#))), Some(57.0), "沒有 total");
        assert_eq!(context_used_pct("claude", "r1", Some(&sj(r#"{"used_percentage":57,"total_input_tokens":284905}"#))), Some(57.0), "沒有視窗大小");
        assert_eq!(context_used_pct("claude", "r1", Some(&sj(r#"{"used_percentage":57,"context_window_size":0,"total_input_tokens":284905}"#))), Some(57.0), "視窗 0");
    }

    #[test]
    fn claude_2_1_336_without_tokens_does_not_fall_back_to_the_compact_window_percentage() {
        let sj = |cw: &str| format!(r#"{{"version":"2.1.336","context_window":{cw}}}"#);
        assert_eq!(context_used_pct("claude", "r1", Some(&sj(r#"{"used_percentage":57,"context_window_size":1000000}"#))), None);
        let by_tokens = context_used_pct("claude", "r1", Some(&sj(r#"{"used_percentage":57,"context_window_size":1000000,"total_input_tokens":284905}"#)));
        assert!(by_tokens.is_some_and(|p| (p - 28.4905).abs() < 1e-9));
    }

    #[test]
    fn claude_context_pct_drops_a_cumulative_total_for_the_current_usage_sum() {
        let sj = |body: &str| format!(r#"{{"context_window":{body}}}"#);
        let cumulative = sj(r#"{"used_percentage":12,"context_window_size":1000000,"total_input_tokens":9999999,
            "current_usage":{"input_tokens":1000,"cache_creation_input_tokens":8000,"cache_read_input_tokens":441000}}"#);
        assert_eq!(context_used_pct("claude", "r1", Some(&cumulative)), Some(45.0), "累計超過 100：改用本次 current_usage 的 input＋cache_creation＋cache_read");
        let no_usage = sj(r#"{"used_percentage":12,"context_window_size":1000000,"total_input_tokens":9999999}"#);
        assert_eq!(context_used_pct("claude", "r1", Some(&no_usage)), Some(12.0), "沒有 current_usage 退回 used_percentage");
        let still_wrong = sj(r#"{"used_percentage":12,"context_window_size":1000000,"total_input_tokens":9999999,"current_usage":{"input_tokens":2000000}}"#);
        assert_eq!(context_used_pct("claude", "r1", Some(&still_wrong)), Some(12.0), "current_usage 也超過 100 退回 used_percentage");
    }

    #[test]
    fn only_an_idle_primary_claude_with_nothing_pending_is_touched() {
        assert!(eligible("claude", true, "running", "idle", false, false));
        assert!(!eligible("codex", true, "running", "idle", false, false), "codex 的 cache 不會涼掉，不保溫");
        assert!(!eligible("grok", true, "running", "idle", false, false));
        assert!(eligible("agy", true, "running", "idle", false, false), "#2326：主力 agy 也保溫、熱壓");
        assert!(!eligible("agy", false, "running", "idle", false, false), "非主力 agy 照舊只看 40 萬");
        assert!(cache_clock::ttl_secs("agy").is_some(), "agy 有倒數");
        assert_eq!(warm_compact_min_context_pct("agy"), None, "agy 沒有熱壓門檻");
        assert!(!eligible("claude", false, "running", "idle", false, false), "不是主力");
        assert!(!eligible("claude", true, "stopping", "idle", false, false));
        for status in ["blocked", "working", "unknown"] {
            assert!(!eligible("claude", true, "running", status, false, false), "{status}：絕不送");
        }
        assert!(!eligible("claude", true, "running", "idle", true, false), "有回合在飛");
        assert!(!eligible("claude", true, "running", "idle", false, true), "有排隊的回合");
    }

    #[test]
    fn the_window_swallows_statusline_activity_until_it_settles() {
        let run = "r-keep-warm-window";
        let a = r#"{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5}}"#;
        let b = r#"{"cost":{"total_api_duration_ms":180},"context_window":{"total_output_tokens":9}}"#;
        let c = r#"{"cost":{"total_api_duration_ms":260},"context_window":{"total_output_tokens":14}}"#;
        assert!(!window_open(run));
        open_window(run);
        assert!(window_open(run));
        assert!(!cache_clock::on_statusline(run, Some(a), Some(b), "2026-10-04T11:00:00.000Z"), "保溫造成的指紋變化不算活動");
        assert_eq!(cache_clock::statusline_at(run), None);
        settle_window(run, true);
        assert!(window_open(run));
        age_window_opened_for_test(run, WINDOW_MIN);
        settle_window(run, false);
        assert!(window_open(run), "回合還在跑就不收");
        settle_window(run, true);
        assert!(window_open(run), "收尾後還有寬限");
        age_window_closed_for_test(run, WINDOW_GRACE);
        settle_window(run, true);
        assert!(!window_open(run));
        assert!(echo_open(run), "視窗收掉之後還有回音期");
        age_window_closed_for_test(run, WINDOW_GRACE + WINDOW_ECHO);
        assert!(!echo_open(run));
        assert!(cache_clock::on_statusline(run, Some(b), Some(c), "2026-10-04T12:00:00.000Z"), "視窗與回音期都過了，真的活動照算");
        open_window(run);
        age_window_opened_for_test(run, WINDOW_MAX);
        assert!(!window_open(run) && echo_open(run));
        drop_window(run);
    }

    /// #1885：保溫收尾後約 5 分鐘，claude 的背景 API 呼叫（或晚到的遠端 statusLine）讓指紋變化；不能當成真的活動把錨點前移。
    /// 視窗與回音期看同一筆時間戳即時推算：寬限／最長期限到期的那一刻回音期就接上，不靠巡邏。
    #[test]
    fn a_statusline_change_after_the_window_settled_is_an_echo_not_activity() {
        let run = "r-keep-warm-echo";
        let a = r#"{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5}}"#;
        let b = r#"{"cost":{"total_api_duration_ms":180},"context_window":{"total_output_tokens":9}}"#;
        let c = r#"{"cost":{"total_api_duration_ms":260},"context_window":{"total_output_tokens":14}}"#;
        let second = Duration::from_secs(1);
        open_window(run);
        age_window_opened_for_test(run, WINDOW_MIN);
        settle_window(run, true);
        age_window_closed_for_test(run, WINDOW_GRACE - second);
        assert!(window_open(run) && !echo_open(run));
        age_window_closed_for_test(run, WINDOW_GRACE);
        assert!(!window_open(run) && echo_open(run), "寬限一到回音期接上");
        assert!(!cache_clock::on_statusline(run, Some(a), Some(b), "2026-10-04T11:00:20.000Z"), "空窗期的指紋變化不算活動");
        age_window_closed_for_test(run, WINDOW_GRACE + Duration::from_secs(5 * 60));
        assert!(!window_open(run) && echo_open(run));
        assert!(!cache_clock::on_statusline(run, Some(a), Some(b), "2026-10-04T11:05:00.000Z"));
        assert_eq!(cache_clock::statusline_at(run), None);
        age_window_closed_for_test(run, WINDOW_GRACE + WINDOW_ECHO - second);
        assert!(echo_open(run));
        age_window_closed_for_test(run, WINDOW_GRACE + WINDOW_ECHO);
        assert!(!window_open(run) && !echo_open(run));
        assert!(cache_clock::on_statusline(run, Some(b), Some(c), "2026-10-04T12:00:00.000Z"), "回音期過了，真的活動照算");
        settle_window(run, true);
        assert!(!window_open(run) && !echo_open(run), "過期的記錄由巡邏丟掉");

        open_window(run);
        age_window_opened_for_test(run, WINDOW_MAX);
        assert!(!window_open(run) && echo_open(run));
        assert!(!cache_clock::on_statusline(run, Some(c), Some(a), "2026-10-04T13:00:00.000Z"));
        open_window(run);
        assert!(!echo_open(run) && window_open(run));
        drop_window(run);
        assert!(!echo_open(run) && !window_open(run));
    }

    #[test]
    fn a_keep_warm_in_flight_does_not_reset_the_age() {
        let run = "r-keep-warm-annotate";
        let t = cache_clock::LastTurn { status: "completed".into(), completed_at: Some("2026-10-04T10:00:00.000Z".into()), kept_warm_at: None, ..Default::default() };
        let mut json = serde_json::json!({"id": run, "agent_status": "working"});
        open_window(run);
        cache_clock::annotate(&mut json, "claude", Some(&t));
        assert_eq!(json["last_api_at"], "2026-10-04T10:00:00.000Z", "保溫回合在跑：年齡照真實的算");
        let live = cache_clock::LastTurn { status: "in_flight".into(), completed_at: None, kept_warm_at: None, ..Default::default() };
        let mut json = serde_json::json!({"id": run, "agent_status": "working"});
        cache_clock::annotate(&mut json, "claude", Some(&live));
        assert_ne!(json["last_api_at"], "2026-10-04T10:00:00.000Z");
        drop_window(run);
    }

    /// #1285：視窗只在記憶體。保溫回合在飛時 daemon 重啟，回覆造成的 statusLine 變化不能被當成真的活動（年齡歸零）。
    #[tokio::test]
    async fn a_restart_rearms_the_window_of_a_keep_warm_still_in_flight() {
        let env = tt::env().await;
        let (bot, run) = primary(&env, "rearm-a", "working").await;
        turn(&env, &bot, "kw-in-flight", Some("keep-warm:x"), "in_flight", &db::now(), None).await;
        sqlx::query("UPDATE turns SET run_id = ? WHERE id = 'kw-in-flight'").bind(&run.id).execute(&env.app.db).await.unwrap();
        drop_window(&run.id);
        assert!(!window_open(&run.id));
        assert_eq!(rearm_windows(&env.app.db).await.unwrap(), 1, "在飛的保溫要重開視窗");
        assert!(window_open(&run.id));
        let a = r#"{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5}}"#;
        let b = r#"{"cost":{"total_api_duration_ms":180},"context_window":{"total_output_tokens":9}}"#;
        assert!(!cache_clock::on_statusline(&run.id, Some(a), Some(b), &db::now()), "保溫回覆造成的指紋變化不算活動");
        drop_window(&run.id);
    }

    /// 剛收尾的保溫（寬限內）也要補；收尾很久以前的不補，不然真的活動會被當成保溫吞掉。
    #[tokio::test]
    async fn a_restart_does_not_rearm_a_keep_warm_that_settled_long_ago() {
        let env = tt::env().await;
        let (bot, run) = primary(&env, "rearm-b", "idle").await;
        turn(&env, &bot, "kw-old", Some("keep-warm:y"), "completed", &at(180, chrono::Utc::now()), Some(&at(120, chrono::Utc::now()))).await;
        sqlx::query("UPDATE turns SET run_id = ? WHERE id = 'kw-old'").bind(&run.id).execute(&env.app.db).await.unwrap();
        drop_window(&run.id);
        assert_eq!(rearm_windows(&env.app.db).await.unwrap(), 0);
        assert!(!window_open(&run.id));
    }

    /// #1885：重啟時已收掉、還在回音期的視窗也要補（記憶體帳）：保溫回覆之後、熱壓之後（第 11 分鐘的指紋變化）都一樣；
    /// 收尾超過寬限＋回音期的不補。
    #[tokio::test]
    async fn a_restart_rearms_the_echo_of_a_keep_warm_or_warm_compact_that_settled_recently() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let a = r#"{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5}}"#;
        let b = r#"{"cost":{"total_api_duration_ms":180},"context_window":{"total_output_tokens":9}}"#;

        let (bot, run) = primary(&env, "rearm-echo", "idle").await;
        turn(&env, &bot, "kw-echo", Some("keep-warm:z"), "completed", &at(8, now), Some(&at(5, now))).await;
        sqlx::query("UPDATE turns SET run_id = ? WHERE id = 'kw-echo'").bind(&run.id).execute(&env.app.db).await.unwrap();
        drop_window(&run.id);
        assert!(!echo_open(&run.id));
        assert_eq!(rearm_windows(&env.app.db).await.unwrap(), 0, "視窗已過，只補回音期");
        assert!(echo_open(&run.id) && !window_open(&run.id));
        assert!(!cache_clock::on_statusline(&run.id, Some(a), Some(b), &db::now()), "重啟後保溫回音一樣不算活動");

        let (cbot, crun) = primary(&env, "rearm-echo-compact", "idle").await;
        assert!(claim_warm_compact(&env.app.db, &cbot.id, "anchor-1", &crun.id, 111).await.unwrap());
        settle_warm_compact(&env.app.db, &cbot.id, "anchor-1").await.unwrap();
        sqlx::query("UPDATE primary_cache_actions SET done_at = ?, claimed_at = ? WHERE bot_id = ?")
            .bind(at(11, now))
            .bind(at(11, now))
            .bind(&cbot.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        drop_window(&crun.id);
        rearm_windows(&env.app.db).await.unwrap();
        assert!(window_open(&crun.id) && !echo_open(&crun.id), "熱壓後 11 分鐘重啟：壓縮可能還在跑，視窗仍開著");
        assert!(!cache_clock::on_statusline(&crun.id, Some(a), Some(b), &db::now()));

        let (sbot, srun) = primary(&env, "rearm-echo-slow-compact", "idle").await;
        assert!(claim_warm_compact(&env.app.db, &sbot.id, "anchor-3", &srun.id, 111).await.unwrap());
        settle_warm_compact(&env.app.db, &sbot.id, "anchor-3").await.unwrap();
        sqlx::query("UPDATE primary_cache_actions SET done_at = ?, claimed_at = ? WHERE bot_id = ?")
            .bind(at(16, now))
            .bind(at(16, now))
            .bind(&sbot.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        drop_window(&srun.id);
        rearm_windows(&env.app.db).await.unwrap();
        assert!(echo_open(&srun.id) && !window_open(&srun.id), "第 16 分：視窗上限（15 分）已過，進回音期");
        assert!(!cache_clock::on_statusline(&srun.id, Some(a), Some(b), &db::now()));
        let (wbot, wrun) = primary(&env, "rearm-window-compact", "idle").await;
        assert!(claim_warm_compact(&env.app.db, &wbot.id, "anchor-4", &wrun.id, 111).await.unwrap());
        sqlx::query("UPDATE primary_cache_actions SET claimed_at = ? WHERE bot_id = ?").bind(at(6, now)).bind(&wbot.id).execute(&env.app.db).await.unwrap();
        drop_window(&wrun.id);
        rearm_windows(&env.app.db).await.unwrap();
        assert!(window_open(&wrun.id) && !echo_open(&wrun.id));
        let (xbot, xrun) = primary(&env, "rearm-echo-too-old-compact", "idle").await;
        assert!(claim_warm_compact(&env.app.db, &xbot.id, "anchor-5", &xrun.id, 111).await.unwrap());
        sqlx::query("UPDATE primary_cache_actions SET claimed_at = ? WHERE bot_id = ?").bind(at(31, now)).bind(&xbot.id).execute(&env.app.db).await.unwrap();
        drop_window(&xrun.id);
        rearm_windows(&env.app.db).await.unwrap();
        assert!(!window_open(&xrun.id) && !echo_open(&xrun.id));
        for id in [&srun.id, &wrun.id, &xrun.id] {
            drop_window(id);
        }

        let (obot, orun) = primary(&env, "rearm-echo-old", "idle").await;
        turn(&env, &obot, "kw-echo-old", Some("keep-warm:w"), "completed", &at(40, now), Some(&at(30, now))).await;
        sqlx::query("UPDATE turns SET run_id = ? WHERE id = 'kw-echo-old'").bind(&orun.id).execute(&env.app.db).await.unwrap();
        let (dbot, drun) = primary(&env, "rearm-echo-old-compact", "idle").await;
        assert!(claim_warm_compact(&env.app.db, &dbot.id, "anchor-2", &drun.id, 111).await.unwrap());
        sqlx::query("UPDATE primary_cache_actions SET claimed_at = ? WHERE bot_id = ?").bind(at(35, now)).bind(&dbot.id).execute(&env.app.db).await.unwrap();
        drop_window(&orun.id);
        drop_window(&drun.id);
        rearm_windows(&env.app.db).await.unwrap();
        assert!(!echo_open(&orun.id) && !echo_open(&drun.id));
        for id in [&run.id, &crun.id] {
            drop_window(id);
        }
    }

    /// #1885 回歸：保溫回覆收尾 5 分鐘後 statusLine 指紋變化，錨點仍是真的活動（回合），不前移，也不會每小時再保溫。
    #[tokio::test]
    async fn an_echo_after_the_keep_warm_does_not_move_the_anchor_or_keep_warming() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-echo-plan", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        let p = plan(&env.app, &bot, &run, now).await.unwrap().unwrap();
        assert_eq!(p.step, Step::KeepWarm);
        turn(&env, &bot, "t-keep", Some(&keep_warm_crid(&p.anchor)), "completed", &db::iso_at(now), Some(&db::iso_at(now))).await;
        open_window(&run.id);
        age_window_opened_for_test(&run.id, WINDOW_MIN);
        settle_window(&run.id, true);
        age_window_closed_for_test(&run.id, WINDOW_GRACE + Duration::from_secs(5 * 60));
        assert!(!window_open(&run.id) && echo_open(&run.id));
        let a = r#"{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5}}"#;
        let b = r#"{"cost":{"total_api_duration_ms":180},"context_window":{"total_output_tokens":9}}"#;
        let echo_at = now + chrono::Duration::minutes(5);
        assert!(!cache_clock::on_statusline(&run.id, Some(a), Some(b), &db::iso_at(echo_at)));
        for min in [6, 62, 63, 64] {
            let later = now + chrono::Duration::minutes(min);
            let after = plan(&env.app, &bot, &run, later).await.unwrap().unwrap();
            assert_eq!((after.step, after.anchor.as_str()), (Step::Wait, at(59, now).as_str()), "{min} 分：錨點不前移、不再保溫");
        }
        let fresh = now + chrono::Duration::minutes(20);
        turn(&env, &bot, "t-user", None, "completed", &db::iso_at(fresh), Some(&db::iso_at(fresh))).await;
        let p = plan(&env.app, &bot, &run, fresh + chrono::Duration::minutes(58)).await.unwrap().unwrap();
        assert_eq!((p.step, p.anchor.as_str()), (Step::KeepWarm, db::iso_at(fresh).as_str()));
        drop_window(&run.id);
    }

    /// #1885 反例：回音期內有真的回合（web 送 prompt、使用者在 pane 打字形成的外部回合）時，錨點照樣前移、之後照常保溫。
    #[tokio::test]
    async fn a_real_turn_inside_the_echo_period_still_moves_the_anchor() {
        for origin in ["web", "external"] {
            let env = tt::env().await;
            let now = chrono::Utc::now();
            let (bot, run) = primary(&env, &format!("kw-echo-real-{origin}"), "idle").await;
            turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
            let p = plan(&env.app, &bot, &run, now).await.unwrap().unwrap();
            assert_eq!(p.step, Step::KeepWarm);
            turn(&env, &bot, "t-keep", Some(&keep_warm_crid(&p.anchor)), "completed", &db::iso_at(now), Some(&db::iso_at(now))).await;
            open_window(&run.id);
            age_window_opened_for_test(&run.id, WINDOW_MIN);
            settle_window(&run.id, true);
            age_window_closed_for_test(&run.id, WINDOW_GRACE + Duration::from_secs(4 * 60));
            assert!(!window_open(&run.id) && echo_open(&run.id), "{origin}：在回音期內");
            let real_at = now + chrono::Duration::minutes(4);
            turn(&env, &bot, "t-user", None, "completed", &db::iso_at(real_at), Some(&db::iso_at(real_at))).await;
            sqlx::query("UPDATE turns SET origin = ? WHERE id = 't-user'").bind(origin).execute(&env.app.db).await.unwrap();
            let a = r#"{"cost":{"total_api_duration_ms":100},"context_window":{"total_output_tokens":5}}"#;
            let b = r#"{"cost":{"total_api_duration_ms":180},"context_window":{"total_output_tokens":9}}"#;
            assert!(!cache_clock::on_statusline(&run.id, Some(a), Some(b), &db::iso_at(real_at)), "{origin}：回音期內 statusLine 不記");
            let early = plan(&env.app, &bot, &run, real_at + chrono::Duration::minutes(1)).await.unwrap();
            assert_eq!(early, None, "{origin}：錨點前移到真回合，年齡重來");
            let p = plan(&env.app, &bot, &run, real_at + chrono::Duration::minutes(58)).await.unwrap().unwrap();
            assert_eq!((p.step, p.anchor.as_str()), (Step::KeepWarm, db::iso_at(real_at).as_str()), "{origin}：之後照常保溫");
            drop_window(&run.id);
        }
    }

    /// 壓縮過（任何一種，不只熱壓）：cache 已作廢，不再為它保溫；之後有新回合就照常。
    #[tokio::test]
    async fn a_compacted_bot_is_not_kept_warm_until_a_new_turn() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-compacted", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, Step::KeepWarm);
        let conv = db::conversation_id(&env.app.db, &bot.id).await.unwrap();
        crate::lifecycle::insert_message(&env.app, &conv, None, "system", "手動 /compact：200K tokens → 摘要 9K tokens", "system", false, None)
            .await
            .unwrap();
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, Step::Wait, "壓縮後不保溫");
        let fresh = now + chrono::Duration::minutes(1);
        turn(&env, &bot, "t-user", None, "completed", &db::iso_at(fresh), Some(&db::iso_at(fresh))).await;
        let p = plan(&env.app, &bot, &run, fresh + chrono::Duration::minutes(58)).await.unwrap().unwrap();
        assert_eq!(p.step, Step::KeepWarm, "新回合之後照常保溫");
    }

    fn status_with_cache(expires_in_secs: i64, now: chrono::DateTime<chrono::Utc>, warm: bool, ttl: &str, ctx_tokens: i64) -> String {
        serde_json::json!({
            "_agm_statusline": true,
            "prompt_cache": { "warm": warm, "expires_at": now.timestamp() + expires_in_secs, "ttl": ttl },
            "context_window": { "total_input_tokens": ctx_tokens, "context_window_size": 1_000_000 }
        })
        .to_string()
    }

    async fn report_status(env: &tt::Env, bot: &db::Bot, run: &db::Run, status: String, received: chrono::DateTime<chrono::Utc>) -> db::Run {
        sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?").bind(status).bind(&run.id).execute(&env.app.db).await.unwrap();
        cache_clock::on_statusline_received(&run.id, &db::iso_at(received));
        db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap()
    }

    /// statusLine 說 cache 已涼：推算（59 分就保溫）讓位給它，不補送保溫。
    #[tokio::test]
    async fn a_statusline_that_says_cold_wins_over_the_inferred_age() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-sl-cold", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, Step::KeepWarm, "沒有 statusLine：照推算保溫");
        let run = report_status(&env, &bot, &run, status_with_cache(-60, now, false, "1h", 450_000), now).await;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, Step::Wait, "statusLine 說涼了就不保溫");
    }

    /// 5 分的 cache：58 分保溫與 110 分熱壓都不適用，不送（即使 statusLine 還說熱）。
    #[tokio::test]
    async fn a_five_minute_cache_never_gets_keep_warm_or_warm_compact() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-sl-5m-keep", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        let run = report_status(&env, &bot, &run, status_with_cache(180, now, true, "5m", 450_000), now).await;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap(), None, "5 分的 cache 不保溫");

        let (bot, run) = primary(&env, "kw-sl-5m-compact", "idle").await;
        turn(&env, &bot, "t-real-2", None, "completed", &at(111, now), Some(&at(110, now))).await;
        let run = report_status(&env, &bot, &run, status_with_cache(180, now, true, "5m", 450_000), now).await;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap(), None, "5 分的 cache 不熱壓，即使還剩 3 分");
    }

    /// 熱壓的兩分鐘餘裕看真實剩餘時間：保溫後 58 分、剩 10 分照壓，只剩 1 分就讓它涼。
    #[tokio::test]
    async fn warm_compact_margin_is_the_real_remaining_time() {
        for (left, expected) in [(600, Step::WarmCompact), (60, Step::Wait)] {
            let env = tt::env().await;
            let now = chrono::Utc::now();
            let (bot, run) = primary(&env, &format!("kw-sl-margin-{left}"), "idle").await;
            turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
            turn(&env, &bot, "t-keep", Some(&keep_warm_crid(&at(59, now))), "completed", &at(58, now), Some(&at(58, now))).await;
            let run = report_status(&env, &bot, &run, status_with_cache(left, now, true, "1h", 450_000), now).await;
            assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, expected, "剩 {left} 秒");
        }
    }

    /// statusLine 比最近一次真的活動還舊（遠端晚到）或沒有 `prompt_cache`（舊版）：退回推算，行為不變。
    #[tokio::test]
    async fn a_stale_or_cacheless_statusline_falls_back_to_the_inferred_age() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-sl-stale", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        let run = report_status(&env, &bot, &run, status_with_cache(-60, now, false, "1h", 450_000), now - chrono::Duration::minutes(60)).await;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, Step::KeepWarm, "statusLine 早於錨點：不採信");

        let (bot, run) = primary(&env, "kw-sl-nocache", "idle").await;
        turn(&env, &bot, "t-real-2", None, "completed", &at(64, now), Some(&at(59, now))).await;
        let no_cache = serde_json::json!({ "context_window": { "total_input_tokens": 450_000, "context_window_size": 1_000_000 } }).to_string();
        let run = report_status(&env, &bot, &run, no_cache, now).await;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, Step::KeepWarm, "沒有 prompt_cache：照推算");
    }

    /// statusLine 的 `expires_at` 會被保溫回合刷新，但錨點不動：保溫過就不再續；保溫後 57 分照常熱壓，cache 涼了就不動。
    #[tokio::test]
    async fn a_keep_warm_refreshing_the_statusline_does_not_move_the_anchor() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-sl-anchor", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        let run = report_status(&env, &bot, &run, status_with_cache(60, now, true, "1h", 450_000), now).await;
        let p = plan(&env.app, &bot, &run, now).await.unwrap().unwrap();
        assert_eq!((p.step, p.anchor.as_str()), (Step::KeepWarm, at(59, now).as_str()));

        turn(&env, &bot, "t-keep", Some(&keep_warm_crid(&p.anchor)), "completed", &db::iso_at(now), Some(&db::iso_at(now))).await;
        let run = report_status(&env, &bot, &run, status_with_cache(3600, now, true, "1h", 450_000), now).await;
        let after = plan(&env.app, &bot, &run, now).await.unwrap().unwrap();
        assert_eq!((after.step, after.anchor.as_str()), (Step::Wait, at(59, now).as_str()), "保溫刷新了 expires_at，錨點不前移、不再保溫");

        let later = now + chrono::Duration::minutes(57);
        let p = plan(&env.app, &bot, &run, later).await.unwrap().unwrap();
        assert_eq!((p.step, p.anchor.as_str()), (Step::WarmCompact, at(59, now).as_str()), "保溫後 57 分、cache 還剩 3 分，照常熱壓");

        let colder = now + chrono::Duration::minutes(61);
        assert_eq!(plan(&env.app, &bot, &run, colder).await.unwrap().unwrap().step, Step::Wait, "cache 已涼就讓它涼");
    }

    async fn primary(env: &tt::Env, name: &str, agent_status: &str) -> (db::Bot, db::Run) {
        let bot = tt::claude_bot(&env.app, &env.project_id, name).await;
        sqlx::query("UPDATE bots SET is_primary = 1 WHERE id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
        let run_id = tt::fake_run(&env.app, &bot.id).await;
        sqlx::query("UPDATE runs SET agent_status = ? WHERE id = ?").bind(agent_status).bind(&run_id).execute(&env.app.db).await.unwrap();
        let bot = db::bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        let run = db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap();
        (bot, run)
    }

    async fn turn(env: &tt::Env, bot: &db::Bot, id: &str, crid: Option<&str>, status: &str, created: &str, completed: Option<&str>) {
        let conv = db::conversation_id(&env.app.db, &bot.id).await.unwrap();
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, created_at, completed_at)
             VALUES (?,?, 'web', ?, 'ok', ?, ?, ?)",
        )
        .bind(id)
        .bind(&conv)
        .bind(status)
        .bind(crid)
        .bind(created)
        .bind(completed)
        .execute(&env.app.db)
        .await
        .unwrap();
    }

    fn at(min_ago: i64, now: chrono::DateTime<chrono::Utc>) -> String {
        db::iso_at(now - chrono::Duration::minutes(min_ago))
    }

    /// 錨點＝最後一筆真的回合；保溫回合（持久的 `keepalive:` 前綴）不算，保溫過就不再續，壓縮靠系統訊息記號。
    #[tokio::test]
    async fn plan_reads_the_anchor_from_real_turns_only_and_remembers_what_it_did() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-plan", "idle").await;

        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap(), None);

        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        let p = plan(&env.app, &bot, &run, now).await.unwrap().unwrap();
        assert_eq!((p.step, p.anchor.as_str()), (Step::KeepWarm, at(59, now).as_str()));
        assert_eq!(keep_warm_crid(&p.anchor), format!("keep-warm:{}", at(59, now)));

        let kept_at = db::iso_at(now);
        turn(&env, &bot, "t-keep", Some(&keep_warm_crid(&p.anchor)), "completed", &kept_at, Some(&kept_at)).await;
        let after = plan(&env.app, &bot, &run, now).await.unwrap().unwrap();
        assert_eq!((after.step, after.anchor.as_str()), (Step::Wait, at(59, now).as_str()), "保溫回合不算活動，且同錨點只續一次");
        let last = cache_clock::last_turn_for_bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        assert_eq!(last.completed_at.as_deref(), Some(at(59, now).as_str()));
        assert_eq!(last.kept_warm_at.as_deref(), Some(kept_at.as_str()), "顏色用的「保溫時間」來自保溫回合");

        let later = now + chrono::Duration::minutes(57);
        let p = plan(&env.app, &bot, &run, later).await.unwrap().unwrap();
        assert_eq!((p.step, p.age_secs / 60), (Step::Wait, 116), "run 還沒有 context 用量：保守不壓縮");
        let with_tokens = |tokens: i64| format!(r#"{{"context_window":{{"total_input_tokens":{tokens},"context_window_size":1000000}}}}"#);
        let set_ctx = |json: String| {
            let (db, run_id) = (env.app.db.clone(), run.id.clone());
            async move { sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?").bind(json).bind(run_id).execute(&db).await.unwrap() }
        };
        set_ctx(with_tokens(150_000)).await;
        let low = db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap();
        assert_eq!(plan(&env.app, &bot, &low, later).await.unwrap().unwrap().step, Step::Wait, "不到 20 萬不壓縮，讓它涼掉");
        set_ctx(with_tokens(250_000)).await;
        let run = db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap();
        let p = plan(&env.app, &bot, &run, later).await.unwrap().unwrap();
        assert_eq!((p.step, p.age_secs / 60), (Step::WarmCompact, 116), "≥ 20 萬照壓");
        let conv = db::conversation_id(&env.app.db, &bot.id).await.unwrap();
        let note = format!("{WARM_COMPACT_NOTE_PREFIX}cache 年齡已 116 分鐘，自動送出 /compact");
        crate::lifecycle::insert_message(&env.app, &conv, None, "system", &note, "system", false, None).await.unwrap();
        let p = plan(&env.app, &bot, &run, later + chrono::Duration::seconds(5)).await.unwrap().unwrap();
        assert_eq!(p.step, Step::Wait, "壓縮記號比錨點晚，同一錨點不再壓縮");
        for min in [10, 30, 60, 300] {
            let t = later + chrono::Duration::minutes(min);
            assert_eq!(plan(&env.app, &bot, &run, t).await.unwrap().map(|p| p.step), Some(Step::Wait), "熱壓後 {min} 分");
        }
        let last = cache_clock::last_turn_for_bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        assert_eq!(last.kept_warm_at, None, "熱壓後 cache_kept_warm_at 不帶：晶片顯示涼");
        let mut json = serde_json::json!({"id": run.id, "agent_status": "idle"});
        cache_clock::annotate(&mut json, "claude", Some(&last));
        assert!(json["cache_kept_warm_at"].is_null());
        assert_eq!(json["last_api_at"], at(59, now), "真實年齡照舊；web 以 max(last_api_at, cache_kept_warm_at) 起算＝已超過 TTL＝涼");

        let fresh = later + chrono::Duration::minutes(20);
        turn(&env, &bot, "t-user", None, "completed", &db::iso_at(fresh), Some(&db::iso_at(fresh))).await;
        assert_eq!(plan(&env.app, &bot, &run, fresh + chrono::Duration::minutes(1)).await.unwrap(), None);
        let p = plan(&env.app, &bot, &run, fresh + chrono::Duration::minutes(58)).await.unwrap().unwrap();
        assert_eq!((p.step, p.anchor.as_str()), (Step::KeepWarm, db::iso_at(fresh).as_str()), "活動後重新計時");
        let kw_at = fresh + chrono::Duration::minutes(58);
        turn(&env, &bot, "t-kw2", Some(&keep_warm_crid(&p.anchor)), "completed", &db::iso_at(kw_at), Some(&db::iso_at(kw_at))).await;
        let last = cache_clock::last_turn_for_bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        assert_eq!(last.kept_warm_at.as_deref(), Some(db::iso_at(kw_at).as_str()), "熱壓之後的新保溫又算");
    }

    #[tokio::test]
    async fn plan_never_touches_a_blocked_busy_or_non_primary_bot() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        for status in ["blocked", "working", "unknown"] {
            let (bot, run) = primary(&env, &format!("kw-{status}"), status).await;
            turn(&env, &bot, &format!("t-{status}"), None, "completed", &at(75, now), Some(&at(70, now))).await;
            assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap(), None, "{status}");
        }
        let (bot, run) = primary(&env, "kw-queued", "idle").await;
        turn(&env, &bot, "t-q1", None, "completed", &at(75, now), Some(&at(70, now))).await;
        turn(&env, &bot, "t-q2", None, "queued", &at(1, now), None).await;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap(), None, "有排隊的回合");
        let (mut bot, run) = primary(&env, "kw-plain", "idle").await;
        turn(&env, &bot, "t-p1", None, "completed", &at(75, now), Some(&at(70, now))).await;
        bot.is_primary = 0;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap(), None, "不是主力");
    }

    /// 把保溫那一輪（持久的 crid）塞進去：舊資料用 `keepalive:` 前綴。
    async fn plain_message(env: &tt::Env, bot: &db::Bot, turn_id: &str, role: &str, at: &str) -> String {
        let conv = db::conversation_id(&env.app.db, &bot.id).await.unwrap();
        let id = db::ulid();
        sqlx::query("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,?,?,?,'x','hook',?)")
            .bind(&id)
            .bind(&conv)
            .bind(turn_id)
            .bind(role)
            .bind(at)
            .execute(&env.app.db)
            .await
            .unwrap();
        id
    }

    /// 「不用保溫」：按下之後這一輪跳過；真的活動（新回合）後自動恢復；新的錨點照樣 58 分才保溫。
    #[tokio::test]
    async fn skip_passes_this_round_and_real_activity_restores_keep_warm() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-skip", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, Step::KeepWarm);

        assert!(set_skip(&env.app.db, &bot.id, true).await.unwrap(), "第一次按：狀態變了");
        assert!(!set_skip(&env.app.db, &bot.id, true).await.unwrap(), "再按同一個值是 no-op");
        let idle = |p: Option<Plan>| p.is_none_or(|p| p.step == Step::Wait);
        assert!(idle(plan(&env.app, &bot, &run, now).await.unwrap()), "跳過這一輪：不保溫");
        let later = now + chrono::Duration::minutes(55);
        assert!(idle(plan(&env.app, &bot, &run, later).await.unwrap()), "cache 已過期、context 不明：也不壓縮");
        settle_skip(&env, &bot, &run, later).await;
        assert!(skip_since(&env.app.db, &bot.id).await.unwrap().is_some());
        open_window(&run.id);
        let fresh = now + chrono::Duration::minutes(1);
        turn(&env, &bot, "t-kw-self", Some(&keep_warm_crid("x")), "completed", &db::iso_at(fresh), Some(&db::iso_at(fresh))).await;
        settle_skip(&env, &bot, &run, later).await;
        assert!(skip_since(&env.app.db, &bot.id).await.unwrap().is_some());
        drop_window(&run.id);

        turn(&env, &bot, "t-user", None, "completed", &db::iso_at(fresh), Some(&db::iso_at(fresh))).await;
        settle_skip(&env, &bot, &run, later).await;
        assert!(skip_since(&env.app.db, &bot.id).await.unwrap().is_none(), "活動後自動恢復");
        let p = plan(&env.app, &bot, &run, fresh + chrono::Duration::minutes(59)).await.unwrap().unwrap();
        assert_eq!(p.step, Step::KeepWarm, "新的錨點照樣到 58 分才保溫");
    }

    /// 冰凍（不用保溫）的主力：不保溫，context 超過熱壓門檻時在 cache 到期前 6 分鐘內壓一次（使用者 2026-10-14）；
    /// 太早、太晚（剩不到 2 分鐘）、context 不夠大都不壓；壓縮自己的活動不會把「不用保溫」清掉。
    #[tokio::test]
    async fn a_frozen_primary_compacts_once_just_before_the_cache_expires() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-frozen", "idle").await;
        let ctx = |pct: f64| serde_json::json!({"context_window": {"used_percentage": pct}}).to_string();
        sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?").bind(ctx(45.0)).bind(&run.id).execute(&env.app.db).await.unwrap();
        let run = db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap();
        turn(&env, &bot, "t-real", None, "completed", &at(60, now), Some(&at(60, now))).await;
        set_skip(&env.app.db, &bot.id, true).await.unwrap();

        let at_min = |m: i64| now + chrono::Duration::minutes(m);
        let step = |p: Option<Plan>| p.map(|p| p.step);
        assert_eq!(step(plan(&env.app, &bot, &run, at_min(-10)).await.unwrap()), None, "活動後 50 分：還早");
        assert_eq!(step(plan(&env.app, &bot, &run, at_min(-5)).await.unwrap()), Some(Step::WarmCompact), "55 分、cache 還熱：壓");
        assert_eq!(step(plan(&env.app, &bot, &run, at_min(-1)).await.unwrap()), Some(Step::Wait), "59 分：剩不到 2 分鐘，不壓");
        assert_eq!(decide_frozen(55 * 60, 3600, true, Some(45.0), 30.0), Step::Wait, "這個錨點壓過了不再壓");
        assert_eq!(decide_frozen(55 * 60, 3600, false, Some(20.0), 30.0), Step::Wait, "context 不夠大：讓它涼");
        assert_eq!(decide_frozen(4 * 60, 5 * 60, false, Some(90.0), 30.0), Step::Wait, "TTL 太短不壓");

        let anchor = plan(&env.app, &bot, &run, at_min(-5)).await.unwrap().unwrap().anchor;
        assert!(claim_warm_compact(&env.app.db, &bot.id, &anchor, &run.id, 55).await.unwrap());
        settle_warm_compact(&env.app.db, &bot.id, &anchor).await.unwrap();
        let echo = chrono::Utc::now() + chrono::Duration::seconds(30);
        turn(&env, &bot, "t-compact-echo", None, "completed", &db::iso_at(echo), Some(&db::iso_at(echo))).await;
        settle_skip(&env, &bot, &run, echo + chrono::Duration::seconds(5)).await;
        assert!(skip_since(&env.app.db, &bot.id).await.unwrap().is_some(), "壓縮自己的活動不算回來");
    }

    /// 即使巡邏還沒來，新的（非保溫）prompt 一進來就恢復；保溫自己的 prompt 不算。
    #[tokio::test]
    async fn a_new_prompt_clears_skip_but_the_keep_warm_prompt_does_not() {
        let env = tt::env().await;
        let (bot, _run) = primary(&env, "kw-note", "idle").await;
        set_skip(&env.app.db, &bot.id, true).await.unwrap();
        note_prompt(&env.app, &bot.id, &keep_warm_crid("2026-10-04T10:00:00.000Z")).await;
        note_prompt(&env.app, &bot.id, "keepalive:2026-10-04T10:00:00.000Z").await;
        assert!(skip_since(&env.app.db, &bot.id).await.unwrap().is_some());
        note_prompt(&env.app, &bot.id, "web-123").await;
        assert!(skip_since(&env.app.db, &bot.id).await.unwrap().is_none());
    }

    /// 跳過的狀態在 DB：daemon 重啟（重開 DB、記憶體視窗歸零）後仍然跳過。
    #[tokio::test]
    async fn skip_survives_a_daemon_restart() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-restart", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        set_skip(&env.app.db, &bot.id, true).await.unwrap();
        drop_window(&run.id);
        let reopened = crate::app_ports_p1::open(&env.dir.join("data").join("db.sqlite3")).await.unwrap();
        assert!(skip_since(&reopened, &bot.id).await.unwrap().is_some(), "重開 DB 後還在");
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().map(|p| p.step), Some(Step::Wait), "重啟後仍然不保溫");
        let last = cache_clock::last_turn_for_bot(&reopened, &bot.id).await.unwrap().unwrap();
        assert!(last.keep_warm_skip, "run JSON 的 keep_warm_skip 也從 DB 來");
    }

    #[tokio::test]
    async fn skip_route_only_accepts_a_primary_claude() {
        let env = tt::env().await;
        let (bot, _run) = primary(&env, "kw-route", "idle").await;
        assert!(skip_route(&env.app, &bot.id, true).await.unwrap());
        assert!(skip_since(&env.app.db, &bot.id).await.unwrap().is_some());
        assert!(!skip_route(&env.app, &bot.id, false).await.unwrap());
        assert!(skip_since(&env.app.db, &bot.id).await.unwrap().is_none(), "再按一次取消");

        let plain = tt::claude_bot(&env.app, &env.project_id, "kw-plain").await;
        match skip_route(&env.app, &plain.id, true).await {
            Err(crate::lifecycle::LcError::BadValue(v)) => assert_eq!(v["error"], "not_primary"),
            other => panic!("not_primary expected: {other:?}"),
        }
        assert!(skip_since(&env.app.db, &plain.id).await.unwrap().is_none());
        assert!(matches!(skip_route(&env.app, "no-such-bot", true).await, Err(crate::lifecycle::LcError::NotFound(_))));
    }

    /// 保溫回覆：保溫回合完成後才有；使用者送新 prompt（非保溫回合）就清成 `null`。
    #[tokio::test]
    async fn keep_warm_reply_is_set_after_the_reply_and_cleared_by_the_next_user_prompt() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, _run) = primary(&env, "kw-replied", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        let last = cache_clock::last_turn_for_bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        assert_eq!(last.keep_warm_replied_at, None, "還沒保溫");
        turn(&env, &bot, "t-kw", Some(&keep_warm_crid("a")), "in_flight", &at(1, now), None).await;
        let last = cache_clock::last_turn_for_bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        assert_eq!(last.keep_warm_replied_at, None, "保溫還沒回覆完");
        sqlx::query("UPDATE turns SET status='completed', completed_at=? WHERE id='t-kw'").bind(at(0, now)).execute(&env.app.db).await.unwrap();
        let last = cache_clock::last_turn_for_bot(&env.app.db.clone(), &bot.id).await.unwrap().unwrap();
        assert_eq!(last.keep_warm_replied_at.as_deref(), Some(at(0, now).as_str()));
        let mut json = serde_json::json!({"id": "r-kw-replied", "agent_status": "idle"});
        cache_clock::annotate(&mut json, "claude", Some(&last));
        assert_eq!(json["keep_warm_replied_at"], at(0, now));
        let fresh = db::iso_at(now + chrono::Duration::seconds(30));
        turn(&env, &bot, "t-user2", None, "in_flight", &fresh, None).await;
        let last = cache_clock::last_turn_for_bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        assert_eq!(last.keep_warm_replied_at, None);
        let mut json = serde_json::json!({"id": "r-kw-replied", "agent_status": "working"});
        cache_clock::annotate(&mut json, "claude", Some(&last));
        assert!(json["keep_warm_replied_at"].is_null());
    }

    /// 舊資料的 `keepalive:` 前綴一樣被認得（cache_clock、keep_warm 標記、未讀、保溫過沒）。
    #[tokio::test]
    async fn the_legacy_keepalive_prefix_is_still_recognised() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "kw-legacy", "idle").await;
        turn(&env, &bot, "t-real", None, "completed", &at(64, now), Some(&at(59, now))).await;
        turn(&env, &bot, "t-old", Some("keepalive:old-anchor"), "completed", &at(1, now), Some(&at(0, now))).await;
        let after = plan(&env.app, &bot, &run, now).await.unwrap().unwrap();
        assert_eq!(after.step, Step::Wait, "舊前綴的保溫回合也算「這個錨點之後保溫過了」");
        let last = cache_clock::last_turn_for_bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        assert_eq!((last.completed_at.as_deref(), last.kept_warm_at.as_deref()), (Some(at(59, now).as_str()), Some(at(0, now).as_str())));
        assert_eq!(last.keep_warm_replied_at.as_deref(), Some(at(0, now).as_str()));

        turn(&env, &bot, "t-new", Some("keep-warm:new-anchor"), "completed", &at(2, now), Some(&at(2, now))).await;
        turn(&env, &bot, "t-chat", None, "completed", &at(3, now), Some(&at(3, now))).await;
        let mut ids = vec![];
        for (t, role) in [("t-old", "user"), ("t-old", "assistant"), ("t-new", "user"), ("t-new", "assistant"), ("t-chat", "user"), ("t-chat", "assistant")] {
            ids.push((t, role, plain_message(&env, &bot, t, role, &at(0, now)).await));
        }
        for (t, role, id) in ids {
            let flag: i64 = sqlx::query_scalar("SELECT keep_warm FROM messages WHERE id=?").bind(&id).fetch_one(&env.app.db).await.unwrap();
            assert_eq!(flag, i64::from(t != "t-chat"), "{t} {role}");
        }
        let unread = crate::read_marks::unread_counts(&env.app.db).await.unwrap();
        assert_eq!(unread.get(&bot.id), Some(&1), "只有一般回合的回覆算未讀");
        sqlx::query("UPDATE messages SET keep_warm = 0").execute(&env.app.db).await.unwrap();
        let reopened = crate::app_ports_p1::open(&env.dir.join("data").join("db.sqlite3")).await.unwrap();
        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM messages WHERE keep_warm = 1").fetch_one(&reopened).await.unwrap();
        assert_eq!(n, 4, "舊資料回填");
    }

    use am_core::{BotId, NoticeRequest, PortError, RunId, TurnError, TurnId};
    use std::collections::VecDeque;

    #[derive(Default)]
    struct FakeTurns {
        prompts: Mutex<Vec<PromptRequest>>,
        compacts: Mutex<Vec<(String, Option<String>)>>,
        /// 每次 `compact_bot` 依序取一個結果；用完回 `Ok`。
        compact_script: Mutex<VecDeque<Result<(), TurnError>>>,
    }

    impl TurnControl for FakeTurns {
        fn start_bot(&self, _bot: BotId) -> impl std::future::Future<Output = Result<RunId, TurnError>> + Send + '_ {
            async { Err(TurnError::Failed("unused".into())) }
        }
        fn stop_bot(&self, _bot: BotId, _reason: Option<String>) -> impl std::future::Future<Output = Result<(), TurnError>> + Send + '_ {
            async { Ok(()) }
        }
        fn send_prompt(&self, request: PromptRequest) -> impl std::future::Future<Output = Result<TurnId, TurnError>> + Send + '_ {
            async move {
                self.prompts.lock().unwrap().push(request);
                Ok("turn-fake".to_string())
            }
        }
        fn compact_bot(&self, bot: BotId, expected_run_id: Option<RunId>) -> impl std::future::Future<Output = Result<(), TurnError>> + Send + '_ {
            async move {
                self.compacts.lock().unwrap().push((bot, expected_run_id));
                self.compact_script.lock().unwrap().pop_front().unwrap_or(Ok(()))
            }
        }
        fn interrupt(&self, _bot: BotId, _reason: String) -> impl std::future::Future<Output = Result<(), TurnError>> + Send + '_ {
            async { Ok(()) }
        }
        fn queue_notice(&self, _notice: NoticeRequest) -> impl std::future::Future<Output = Result<(), TurnError>> + Send + '_ {
            async { Ok(()) }
        }
    }

    #[derive(Default)]
    struct FakeNotes {
        notes: Mutex<Vec<(String, String)>>,
        seen_keys: Mutex<std::collections::HashSet<String>>,
        /// 前 N 次 `append_system_message` 回 Err（`usize::MAX`＝永遠）。
        fail_first: Mutex<usize>,
    }

    impl FakeNotes {
        fn failing(n: usize) -> Self {
            Self { fail_first: Mutex::new(n), ..Default::default() }
        }
    }

    impl SystemMessageWriter for FakeNotes {
        fn append_system_message(&self, bot: BotId, content: String) -> impl std::future::Future<Output = Result<(), PortError>> + Send + '_ {
            self.append_system_message_idempotent(bot, content, None)
        }

        fn append_system_message_idempotent(
            &self,
            bot: BotId,
            content: String,
            idempotency_key: Option<String>,
        ) -> impl std::future::Future<Output = Result<(), PortError>> + Send + '_ {
            async move {
                let mut left = self.fail_first.lock().unwrap();
                if *left > 0 {
                    *left = left.saturating_sub(1);
                    return Err(PortError::Unavailable("note store down".into()));
                }
                if let Some(key) = idempotency_key {
                    let mut keys = self.seen_keys.lock().unwrap();
                    if !keys.insert(key) {
                        return Ok(());
                    }
                }
                self.notes.lock().unwrap().push((bot, content));
                Ok(())
            }
        }
    }

    struct FixedClock(chrono::DateTime<chrono::Utc>);

    impl Clock for FixedClock {
        fn now_unix_ms(&self) -> i64 {
            self.0.timestamp_millis()
        }
    }

    async fn sweep(env: &tt::Env, turns: &FakeTurns, notes: &FakeNotes, now: chrono::DateTime<chrono::Utc>) {
        let db = DbContext::new(env.app.db.clone());
        let events = crate::app_ports_p4::AppEventSink::new(&env.app);
        sweep_with(&db, turns, notes, &events, &FixedClock(now), &tokio_util::sync::CancellationToken::new()).await;
    }

    async fn warm_compact_due(env: &tt::Env, name: &str, now: chrono::DateTime<chrono::Utc>) -> (db::Bot, db::Run) {
        warm_compact_due_as(env, name, now, "claude").await
    }

    /// 該熱壓的主力（kind 可指定）：錨點 111 分前、保溫後 58 分（cache 剛好還剩 2 分）；claude 45 萬 token、agy 25 萬（#2324／#2326）。
    async fn warm_compact_due_as(env: &tt::Env, name: &str, now: chrono::DateTime<chrono::Utc>, kind: &str) -> (db::Bot, db::Run) {
        let (bot, run) = primary(env, name, "idle").await;
        let bot = if kind == "claude" {
            bot
        } else {
            sqlx::query("UPDATE bots SET kind = ? WHERE id = ?").bind(kind).bind(&bot.id).execute(&env.app.db).await.unwrap();
            db::bot(&env.app.db, &bot.id).await.unwrap().unwrap()
        };
        let tokens = if kind == "agy" { 250_000 } else { 450_000 };
        turn(env, &bot, &format!("t-real-{name}"), None, "completed", &at(116, now), Some(&at(111, now))).await;
        let anchor = at(111, now);
        turn(env, &bot, &format!("t-kw-{name}"), Some(&keep_warm_crid(&anchor)), "completed", &at(59, now), Some(&at(58, now))).await;
        sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?")
            .bind(format!(r#"{{"context_window":{{"total_input_tokens":{tokens},"context_window_size":1000000,"used_percentage":45}}}}"#))
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let run = db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap();
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, Step::WarmCompact, "前提：該熱壓");
        (bot, run)
    }

    /// #2326：主力 agy 也走保溫後 58 分的熱壓（20 萬）；40 萬的溢出保護仍在。
    #[tokio::test]
    async fn agy_primary_compacts_58_minutes_after_its_keep_warm_when_over_200k() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due_as(&env, "agy-hot", now, "agy").await;
        let turns = FakeTurns::default();
        let notes = FakeNotes::default();
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 1, "保溫後 58 分、≥ 20 萬：熱壓一次");
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 1)));
        assert_eq!(notes.notes.lock().unwrap().len(), 1, "agy 熱壓也寫「主力熱壓」說明");
        drop_window(&run.id);
    }

    #[tokio::test]
    async fn agy_primary_under_200k_is_left_to_go_cold_and_is_not_kept_again() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due_as(&env, "agy-cold", now, "agy").await;
        sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?")
            .bind(r#"{"context_window":{"total_input_tokens":150000,"context_window_size":1000000}}"#)
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let run = db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap();
        let turns = FakeTurns::default();
        sweep(&env, &turns, &FakeNotes::default(), now).await;
        assert!(turns.compacts.lock().unwrap().is_empty(), "不到 20 萬：不壓");
        assert!(turns.prompts.lock().unwrap().is_empty(), "保溫已做過，不再續");
        assert_eq!(plan(&env.app, &bot, &run, now).await.unwrap().unwrap().step, Step::Wait);
        drop_window(&run.id);
    }

    #[tokio::test]
    async fn agy_primary_without_a_successful_keep_warm_never_compacts() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "agy-nokeep", "idle").await;
        sqlx::query("UPDATE bots SET kind = 'agy' WHERE id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
        let bot = db::bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?")
            .bind(r#"{"context_window":{"total_input_tokens":250000,"context_window_size":1000000}}"#)
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let run = db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap();
        turn(&env, &bot, "t-real-agy-nokeep", None, "completed", &at(116, now), Some(&at(111, now))).await;
        let turns = FakeTurns::default();
        sweep(&env, &turns, &FakeNotes::default(), now).await;
        assert!(turns.compacts.lock().unwrap().is_empty(), "沒有成功保溫：不熱壓");
        assert!(turns.prompts.lock().unwrap().is_empty(), "cache 已涼：不再保溫");
        drop_window(&run.id);
    }

    #[tokio::test]
    async fn agy_primary_is_kept_warm_at_58_minutes_idle() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "agy-keep", "idle").await;
        sqlx::query("UPDATE bots SET kind = 'agy' WHERE id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
        let bot = db::bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        turn(&env, &bot, "t-real-agy-keep", None, "completed", &at(64, now), Some(&at(59, now))).await;
        let turns = FakeTurns::default();
        sweep(&env, &turns, &FakeNotes::default(), now).await;
        let prompts = turns.prompts.lock().unwrap();
        assert_eq!(prompts.len(), 1, "閒置 58 分：送一次保溫");
        assert_eq!(prompts[0].client_request_id.as_deref(), Some(keep_warm_crid(&at(59, now)).as_str()));
        drop(prompts);
        assert!(turns.compacts.lock().unwrap().is_empty());
        drop_window(&run.id);
    }

    #[tokio::test]
    async fn agy_primary_still_hits_the_400k_overflow_guard_right_away() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "agy-overflow", "idle").await;
        sqlx::query("UPDATE bots SET kind = 'agy' WHERE id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
        let bot = db::bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?")
            .bind(r#"{"context_window":{"total_input_tokens":450000,"context_window_size":1000000}}"#)
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let run = db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap();
        let p = plan(&env.app, &bot, &run, now).await.unwrap().unwrap();
        assert_eq!(p.step, Step::WarmCompact, "40 萬溢出保護不變");
        assert!(p.anchor.starts_with("agy-ctx:"));
    }

    /// #2326：agy 的保溫回覆寫在 transcript 裡，不前移 `last_api_at`；熱壓時點仍是保溫後 58 分。真的回覆照常算。
    #[tokio::test]
    async fn an_agy_keep_warm_reply_in_the_transcript_is_not_activity() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = primary(&env, "agy-echo", "idle").await;
        sqlx::query("UPDATE bots SET kind = 'agy' WHERE id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
        let bot = db::bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?")
            .bind(r#"{"context_window":{"total_input_tokens":250000,"context_window_size":1000000}}"#)
            .bind(&run.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let run = db::active_run(&env.app.db, &bot.id).await.unwrap().unwrap();
        turn(&env, &bot, "t-real-agy-echo", None, "completed", &at(64, now), Some(&at(60, now))).await;
        turn(&env, &bot, "t-kw-agy-echo", Some(&keep_warm_crid(&at(60, now))), "completed", &at(59, now), Some(&at(58, now))).await;

        cache_clock::record_agy_transcript(&env.app.db, &bot.id, &run.id, &at(58, now)).await.unwrap();
        assert_eq!(cache_clock::statusline_at(&run.id), None, "保溫的回覆不是活動");
        let last = cache_clock::last_turn_for_bot(&env.app.db, &bot.id).await.unwrap().unwrap();
        let mut json = serde_json::json!({"id": run.id, "agent_status": "idle"});
        cache_clock::annotate(&mut json, "agy", Some(&last));
        assert_eq!(json["last_api_at"], at(60, now), "last_api_at 不前進：仍是真的活動（錨點）");
        assert_eq!(json["cache_kept_warm_at"], at(58, now), "保溫時間另記");

        let p = plan(&env.app, &bot, &run, now).await.unwrap().unwrap();
        assert_eq!((p.step, p.age_secs / 60), (Step::WarmCompact, 60), "保溫後 58 分熱壓，錨點仍是 60 分");

        cache_clock::record_agy_transcript(&env.app.db, &bot.id, &run.id, &at(1, now)).await.unwrap();
        assert_eq!(cache_clock::statusline_at(&run.id).as_deref(), Some(at(1, now).as_str()), "真的回覆照常算活動");
        drop_window(&run.id);
    }

    async fn receipt(env: &tt::Env, bot_id: &str) -> Option<(String, i64)> {
        sqlx::query_as("SELECT status, note_written FROM primary_cache_actions WHERE bot_id = ?").bind(bot_id).fetch_optional(&env.app.db).await.unwrap()
    }

    /// #872：保溫與熱壓都帶計畫當時的 run id，由 bot 鎖內比對。
    #[tokio::test]
    async fn keep_warm_and_warm_compact_carry_the_planned_run_id() {
        let env = tt::env().await;
        let now = chrono::Utc::now();

        let (kw_bot, kw_run) = primary(&env, "kw-carry-keep", "idle").await;
        turn(&env, &kw_bot, "t-real-keep", None, "completed", &at(64, now), Some(&at(59, now))).await;
        let turns = FakeTurns::default();
        sweep(&env, &turns, &FakeNotes::default(), now).await;
        {
            let prompts = turns.prompts.lock().unwrap();
            assert_eq!(prompts.len(), 1);
            assert_eq!(prompts[0].bot_id, kw_bot.id);
            assert_eq!(prompts[0].expected_run_id.as_deref(), Some(kw_run.id.as_str()));
        }
        drop_window(&kw_run.id);

        let env = tt::env().await;
        let (bot, run) = warm_compact_due(&env, "kw-carry-compact", now).await;
        let turns = FakeTurns::default();
        sweep(&env, &turns, &FakeNotes::default(), now).await;
        assert_eq!(*turns.compacts.lock().unwrap(), vec![(bot.id.clone(), Some(run.id.clone()))]);
        drop_window(&run.id);
    }

    /// #872：鎖內被 `superseded_run` 擋下（回 Busy）＝沒壓縮：不寫熱壓說明、視窗關掉，下一輪依新 run 重判。
    #[tokio::test]
    async fn a_superseded_compact_records_no_note_and_closes_the_window() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due(&env, "kw-superseded", now).await;
        let turns = FakeTurns::default();
        turns.compact_script.lock().unwrap().push_back(Err(TurnError::Busy(bot.id.clone())));
        let notes = FakeNotes::default();
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 1);
        assert!(notes.notes.lock().unwrap().is_empty(), "沒壓縮就不寫熱壓說明");
        assert!(!window_open(&run.id), "被拒絕時視窗不留著");
    }

    /// #864：壓縮已送出、說明寫失敗，之後再怎麼巡也不會對同一個錨點重壓。
    #[tokio::test]
    async fn a_failed_note_after_compact_does_not_compact_again() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due(&env, "kw-note-fails", now).await;
        let turns = FakeTurns::default();
        let notes = FakeNotes::failing(usize::MAX);
        for _ in 0..3 {
            sweep(&env, &turns, &notes, now).await;
        }
        assert_eq!(turns.compacts.lock().unwrap().len(), 1, "同一錨點只壓一次");
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 0)), "收據定案、說明還沒寫成");
        drop_window(&run.id);
    }

    /// #864：重啟（記憶體視窗歸零）後再巡，收據在 DB，同一錨點仍只壓一次。
    #[tokio::test]
    async fn a_fresh_sweep_after_restart_does_not_recompact_the_same_anchor() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (_bot, run) = warm_compact_due(&env, "kw-restart-compact", now).await;
        let turns = FakeTurns::default();
        let notes = FakeNotes::failing(usize::MAX);
        sweep(&env, &turns, &notes, now).await;
        drop_window(&run.id);
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 1);
        drop_window(&run.id);
    }

    /// #864：說明下一輪補寫，不會再壓縮；寫成功才記 `note_written = 1`。
    #[tokio::test]
    async fn the_note_is_retried_without_recompacting() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due(&env, "kw-note-retry", now).await;
        let turns = FakeTurns::default();
        let notes = FakeNotes::failing(1);
        sweep(&env, &turns, &notes, now).await;
        assert!(notes.notes.lock().unwrap().is_empty());
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(notes.notes.lock().unwrap().len(), 1);
        assert!(notes.notes.lock().unwrap()[0].1.starts_with(WARM_COMPACT_NOTE_PREFIX));
        assert_eq!(turns.compacts.lock().unwrap().len(), 1);
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 1)));
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(notes.notes.lock().unwrap().len(), 1, "補寫過就不再寫");
        drop_window(&run.id);
    }

    /// #864：確定沒打字的拒絕（Busy 等）撤回 claim，下一輪可以再試。
    #[tokio::test]
    async fn a_refused_compact_releases_the_claim() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due(&env, "kw-refused", now).await;
        let turns = FakeTurns::default();
        turns.compact_script.lock().unwrap().push_back(Err(TurnError::Busy(bot.id.clone())));
        let notes = FakeNotes::default();
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(receipt(&env, &bot.id).await, None, "被拒絕：收據撤回");
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 2, "第一次被拒、第二次成功");
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 1)));
        drop_window(&run.id);
    }

    /// #864：結果不明（可能已經打出 `/compact`）保留 claim，這個錨點不再重試。
    #[tokio::test]
    async fn an_ambiguous_compact_failure_keeps_the_claim() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due(&env, "kw-ambiguous", now).await;
        let turns = FakeTurns::default();
        turns.compact_script.lock().unwrap().push_back(Err(TurnError::Unavailable("herdr dropped the reply".into())));
        let notes = FakeNotes::default();
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(receipt(&env, &bot.id).await, Some(("claimed".to_string(), 0)));
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 1, "不再呼叫 compact_bot");
        assert!(notes.notes.lock().unwrap().is_empty());
        drop_window(&run.id);
    }

    /// #1041 (1): 收據為 done, note_written=0 但聊天室已有該次說明的 system message，sweep 不加第二則 note 且 settle 收據。
    #[tokio::test]
    async fn seed_receipt_with_already_written_system_message_does_not_duplicate_and_settles_receipt() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due(&env, "kw-seed-exist", now).await;
        let anchor = at(115, now);
        sqlx::query(
            "INSERT INTO primary_cache_actions (bot_id, anchor, kind, run_id, status, age_min, claimed_at, done_at, note_written)
             VALUES (?, ?, 'warm_compact', ?, 'done', 110, ?, ?, 0)",
        )
        .bind(&bot.id)
        .bind(&anchor)
        .bind(&run.id)
        .bind(&anchor)
        .bind(&anchor)
        .execute(&env.app.db)
        .await
        .unwrap();
        let conv = db::conversation_id(&env.app.db, &bot.id).await.unwrap();
        let note_content = warm_compact_note(110);
        let msg_id = db::ulid();
        sqlx::query(
            "INSERT INTO messages (id, conversation_id, role, content, source, incomplete, created_at)
             VALUES (?, ?, 'system', ?, 'system', 0, ?)",
        )
        .bind(&msg_id)
        .bind(&conv)
        .bind(&note_content)
        .bind(&anchor)
        .execute(&env.app.db)
        .await
        .unwrap();

        let turns = FakeTurns::default();
        let notes = FakeNotes::default();
        sweep(&env, &turns, &notes, now).await;

        assert!(notes.notes.lock().unwrap().is_empty(), "不加第二則 note");
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 1)), "settle 收據");
        drop_window(&run.id);
    }

    /// #1041 (2): 說明成功 INSERT 後更新收據失敗（模擬 crash/busy，note_written 維持 0），下次 sweep 仍只有一則說明。
    #[tokio::test]
    async fn receipt_update_failure_after_note_insert_leaves_exactly_one_note_on_next_sweep() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due(&env, "kw-update-fail", now).await;
        let turns = FakeTurns::default();
        let notes = FakeNotes::default();

        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 1);
        assert_eq!(notes.notes.lock().unwrap().len(), 1);
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 1)));

        sqlx::query("UPDATE primary_cache_actions SET note_written = 0 WHERE bot_id = ?")
            .bind(&bot.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 0)));

        drop_window(&run.id);
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(notes.notes.lock().unwrap().len(), 1, "仍只有一則 note");
        assert_eq!(turns.compacts.lock().unwrap().len(), 1, "不再 compact");
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 1)), "收據重新標記為 1");
        drop_window(&run.id);
    }

    /// #1041 (3): 初次 note INSERT 失敗時，重試恰好建立一則 note。
    #[tokio::test]
    async fn initial_note_insert_failure_retries_and_creates_one_note() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due(&env, "kw-retry-once", now).await;
        let turns = FakeTurns::default();
        let notes = FakeNotes::failing(1);

        sweep(&env, &turns, &notes, now).await;
        assert!(notes.notes.lock().unwrap().is_empty(), "第一次失敗");
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 0)));

        sweep(&env, &turns, &notes, now).await;
        assert_eq!(notes.notes.lock().unwrap().len(), 1, "重試成功恰好一則");
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 1)));
        drop_window(&run.id);
    }

    /// #1041 (4): 同一收據的並發 sweep 不會重複寫入（unique key/claim 保障）。
    #[tokio::test]
    async fn concurrent_sweeps_of_the_same_receipt_cannot_write_duplicates() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let (bot, run) = warm_compact_due(&env, "kw-concurrent-sweep", now).await;
        let anchor = at(115, now);
        sqlx::query(
            "INSERT INTO primary_cache_actions (bot_id, anchor, kind, run_id, status, age_min, claimed_at, done_at, note_written)
             VALUES (?, ?, 'warm_compact', ?, 'done', 110, ?, ?, 0)",
        )
        .bind(&bot.id)
        .bind(&anchor)
        .bind(&run.id)
        .bind(&anchor)
        .bind(&anchor)
        .execute(&env.app.db)
        .await
        .unwrap();

        let turns = FakeTurns::default();
        let notes = FakeNotes::default();
        let ((), (), (), ()) = tokio::join!(
            sweep(&env, &turns, &notes, now),
            sweep(&env, &turns, &notes, now),
            sweep(&env, &turns, &notes, now),
            sweep(&env, &turns, &notes, now),
        );

        assert_eq!(notes.notes.lock().unwrap().len(), 1, "並發 sweep 只有一則 note");
        assert_eq!(receipt(&env, &bot.id).await, Some(("done".to_string(), 1)), "收據為 1");
        drop_window(&run.id);
    }

    #[tokio::test]
    async fn agy_context_threshold_compacts_when_idle_and_skips_when_below_or_busy() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let bot = tt::claude_bot(&env.app, &env.project_id, "agy-ctx").await;
        sqlx::query("UPDATE bots SET kind = 'agy', is_primary = 0, runtime_override_json = ? WHERE id = ?")
            .bind(r#"{"context_tokens":400000}"#)
            .bind(&bot.id)
            .execute(&env.app.db)
            .await
            .unwrap();
        let run_id = tt::fake_run(&env.app, &bot.id).await;
        let set_tokens = |tokens: i64| {
            let (db, id) = (env.app.db.clone(), run_id.clone());
            async move {
                let sj = serde_json::json!({
                    "_agm_statusline": true,
                    "context_window": {
                        "total_input_tokens": tokens,
                        "context_window_size": 1_048_576,
                        "used_percentage": 38.1
                    }
                })
                .to_string();
                sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?").bind(sj).bind(id).execute(&db).await.unwrap();
            }
        };

        set_tokens(399_999).await;
        let turns = FakeTurns::default();
        let notes = FakeNotes::default();
        sweep(&env, &turns, &notes, now).await;
        assert!(turns.compacts.lock().unwrap().is_empty());

        set_tokens(400_000).await;
        sqlx::query("UPDATE runs SET agent_status = 'working' WHERE id = ?").bind(&run_id).execute(&env.app.db).await.unwrap();
        sweep(&env, &turns, &notes, now).await;
        assert!(turns.compacts.lock().unwrap().is_empty());

        sqlx::query("UPDATE runs SET agent_status = 'idle' WHERE id = ?").bind(&run_id).execute(&env.app.db).await.unwrap();
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(*turns.compacts.lock().unwrap(), vec![(bot.id.clone(), Some(run_id.clone()))]);
        assert!(notes.notes.lock().unwrap().is_empty());

        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 1);
        drop_window(&run_id);
    }

    #[tokio::test]
    async fn agy_compact_turns_never_become_the_anchor_and_do_not_retrigger() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let bot = tt::claude_bot(&env.app, &env.project_id, "agy-ctx-loop").await;
        sqlx::query("UPDATE bots SET kind = 'agy', is_primary = 0 WHERE id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
        let run_id = tt::fake_run(&env.app, &bot.id).await;
        let sj = serde_json::json!({
            "_agm_statusline": true,
            "context_window": { "total_input_tokens": 400_000, "context_window_size": 1_048_576, "used_percentage": 38.1 }
        })
        .to_string();
        sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?").bind(sj).bind(&run_id).execute(&env.app.db).await.unwrap();
        let turns = FakeTurns::default();
        let notes = FakeNotes::default();
        let conv = db::conversation_id(&env.app.db, &bot.id).await.unwrap();
        let user_turn = |id: &'static str, min_ago: i64| {
            let (db, conv, run) = (env.app.db.clone(), conv.clone(), run_id.clone());
            async move {
                sqlx::query(
                    "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, prompt_text, created_at, completed_at)
                     VALUES (?, ?, ?, 'web', 'completed', 'ok', NULL, 'hi', ?, ?)",
                )
                .bind(id)
                .bind(&conv)
                .bind(&run)
                .bind(at(min_ago, now))
                .bind(at(min_ago, now))
                .execute(&db)
                .await
                .unwrap();
            }
        };

        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 1, "第一次超過門檻就壓");
        user_turn("agy-u1", 3).await;
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 2, "新的使用者回合之後壓一次");

        sqlx::query(
            "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, prompt_text, created_at, completed_at)
             VALUES ('agy-c1', ?, ?, 'external', 'completed', 'ok', NULL, '', ?, ?)",
        )
        .bind(&conv)
        .bind(&run_id)
        .bind(at(2, now))
        .bind(at(2, now))
        .execute(&env.app.db)
        .await
        .unwrap();
        for _ in 0..3 {
            sweep(&env, &turns, &notes, now).await;
        }
        assert_eq!(turns.compacts.lock().unwrap().len(), 2, "daemon 自己送的 /compact 回合不能當新錨點，讀數沒變就不重送");

        user_turn("agy-u2", 1).await;
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 3, "之後真的有新的使用者回合才再壓");
        drop_window(&run_id);
    }

    async fn agy_context_defaults_to_400k_and_resends_only_after_a_new_turn() {
        let env = tt::env().await;
        let now = chrono::Utc::now();
        let bot = tt::claude_bot(&env.app, &env.project_id, "agy-ctx-default").await;
        sqlx::query("UPDATE bots SET kind = 'agy', is_primary = 0 WHERE id = ?").bind(&bot.id).execute(&env.app.db).await.unwrap();
        let run_id = tt::fake_run(&env.app, &bot.id).await;
        let set_tokens = |tokens: i64| {
            let (db, id) = (env.app.db.clone(), run_id.clone());
            async move {
                let sj = serde_json::json!({
                    "_agm_statusline": true,
                    "context_window": { "total_input_tokens": tokens, "context_window_size": 1_048_576, "used_percentage": 38.1 }
                })
                .to_string();
                sqlx::query("UPDATE runs SET status_json = ? WHERE id = ?").bind(sj).bind(id).execute(&db).await.unwrap();
            }
        };
        let turns = FakeTurns::default();
        let notes = FakeNotes::default();

        set_tokens(399_999).await;
        sweep(&env, &turns, &notes, now).await;
        assert!(turns.compacts.lock().unwrap().is_empty(), "沒設也低於 400k 不壓");

        set_tokens(400_000).await;
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 1, "沒設覆寫、沒 policy：預設 400k 觸發");
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 1, "讀數仍超過門檻、沒有新回合：不重送");

        let conv = db::conversation_id(&env.app.db, &bot.id).await.unwrap();
        sqlx::query(
            "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, prompt_text, created_at, completed_at)
             VALUES ('agy-t1', ?, ?, 'web', 'completed', 'ok', NULL, 'hi', ?, ?)",
        )
        .bind(&conv)
        .bind(&run_id)
        .bind(at(2, now))
        .bind(at(1, now))
        .execute(&env.app.db)
        .await
        .unwrap();
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 2, "新完成的回合之後可再壓一次");

        sqlx::query(
            "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at, completed_at)
             VALUES ('agy-kw', ?, ?, 'web', 'completed', 'ok', 'keep-warm:2026-11-22T10:00:00.000Z', ?, ?)",
        )
        .bind(&conv)
        .bind(&run_id)
        .bind(at(0, now))
        .bind(at(0, now))
        .execute(&env.app.db)
        .await
        .unwrap();
        sweep(&env, &turns, &notes, now).await;
        assert_eq!(turns.compacts.lock().unwrap().len(), 2, "保溫回合不算新回合");
        drop_window(&run_id);
    }

