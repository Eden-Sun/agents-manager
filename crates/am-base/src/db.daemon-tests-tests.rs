
    /// 同一毫秒內 `db::ulid()` 要照產生順序遞增（行程內、跨執行緒也一樣），`ORDER BY created_at, id` 與前端的 `(created_at, id)`
    /// 才不會把同毫秒的兩列排反。`Ulid::new()` 做不到：同一毫秒內的隨機段是亂的。
    #[test]
    fn ulids_from_one_process_ascend_within_a_millisecond() {
        let batches: Vec<Vec<String>> = std::thread::scope(|s| {
            let hs: Vec<_> = (0..4).map(|_| s.spawn(|| (0..5000).map(|_| ulid()).collect::<Vec<_>>())).collect();
            hs.into_iter().map(|h| h.join().unwrap()).collect()
        });
        for b in &batches {
            assert!(b.windows(2).all(|w| w[0] < w[1]), "同一個執行緒產生的 id 必須嚴格遞增");
        }
        let mut all: Vec<&String> = batches.iter().flatten().collect();
        let n = all.len();
        all.sort();
        all.dedup();
        assert_eq!(all.len(), n, "跨執行緒也不能重複");
        let plain: Vec<String> = (0..5000).map(|_| ulid::Ulid::new().to_string()).collect();
        assert!(plain.windows(2).any(|w| w[0][..10] == w[1][..10] && w[0] > w[1]), "前提：Ulid::new() 在同一毫秒內會降序");
    }

    /// issue #101：時間戳只有**一種**格式，而且那個格式必須讓「字典序＝時間序」。
    ///
    /// 很多判斷是拿這些字串在 SQL 裡直接比大小的，所以這不是風格問題：
    /// 寬度一變（秒 vs 毫秒）同一秒內就會比錯，格式一變成帶位移（`+08:00`）會差到**幾小時**。
    #[test]
    fn every_timestamp_has_the_one_canonical_shape() {
        let samples = [now(), iso_in(0), iso_in(60), iso_in(-60), iso_at(chrono::Utc::now())];
        for s in &samples {
            assert_eq!(s.len(), 24, "固定寬度才能比字串：{s}");
            assert!(s.ends_with('Z'), "一律 UTC 的 Z，不可以是 +08:00 這種：{s}");
            assert_eq!(&s[10..11], "T", "{s}");
            assert_eq!(&s[19..20], ".", "到毫秒：{s}");
            chrono::DateTime::parse_from_rfc3339(s).unwrap_or_else(|e| panic!("{s} 解不開：{e}"));
        }
    }

    /// 生產程式碼**只准**在 `db.rs` 決定時間戳格式（issue #101）。
    ///
    /// 上面兩條只證明 `db::` 這幾支對；要是別的模組自己 `to_rfc3339_opts(Secs)`，那兩條照樣綠。
    /// 這一條掃原始碼把那條路堵死——今晚的教訓：守衛沒被測到，跟沒有守衛是一樣的。
    /// `#[cfg(test)]` 之後的不算：測試本來就要造舊格式的資料（`roles.rs` 那條混存測試就是）。
    #[test]
    fn only_db_rs_decides_the_timestamp_format() {
        fn walk(dir: &std::path::Path, out: &mut Vec<std::path::PathBuf>) {
            for e in std::fs::read_dir(dir).unwrap().flatten() {
                let p = e.path();
                if p.is_dir() {
                    walk(&p, out);
                } else if p.extension().is_some_and(|x| x == "rs") {
                    out.push(p);
                }
            }
        }
        let root = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("src");
        let mut files = Vec::new();
        walk(&root, &mut files);
        let mut strays: Vec<String> = Vec::new();
        for f in files {
            let at = f.strip_prefix(&root).unwrap().display().to_string();
            if at == "db.rs" {
                continue;
            }
            if f.strip_prefix(&root).unwrap().components().any(|c| c.as_os_str().to_str().is_some_and(|s| s.ends_with("_tests") || s.ends_with("_tests.rs"))) {
                continue;
            }
            let src = std::fs::read_to_string(&f).unwrap();
            let prod = src.split("#[cfg(test)]").next().unwrap_or("");
            for (i, line) in prod.lines().enumerate() {
                let bad = line.contains("SecondsFormat::Secs")
                    || (line.contains("to_rfc3339()") && !line.contains("to_rfc3339_opts"));
                if bad {
                    strays.push(format!("{at}:{}: {}", i + 1, line.trim()));
                }
            }
        }
        assert!(
            strays.is_empty(),
            "時間戳一律用 db::now()／db::iso_in()／db::iso_at()（固定寬度、以 Z 結尾）。\n\
             `SecondsFormat::Secs` 同一秒內會判錯；裸的 `to_rfc3339()` 產出 +00:00，字典序會差到幾小時：\n{}",
            strays.join("\n")
        );
    }

    /// 字典序要等於時間序——這是所有 `WHERE ... <= ?` 成立的前提。
    #[test]
    fn lexicographic_order_is_chronological_order() {
        let base = chrono::DateTime::parse_from_rfc3339("2026-09-18T07:00:00Z").unwrap().with_timezone(&chrono::Utc);
        let mut prev = iso_at(base - chrono::Duration::days(400));
        for ms in [1i64, 999, 1_000, 60_000, 3_600_000, 86_400_000] {
            let cur = iso_at(base + chrono::Duration::milliseconds(ms));
            assert!(prev < cur, "{prev} 應該排在 {cur} 前面");
            prev = cur;
        }
        assert!(iso_at(base) < iso_at(base + chrono::Duration::days(200)));
    }

    use super::*;

    fn tmp_dir() -> std::path::PathBuf {
        let d = crate::testing::track(std::env::temp_dir().join(format!("am-db-test-{}", ulid())));
        std::fs::create_dir_all(&d).unwrap();
        d
    }

    /// 還沒 migrate 的 WAL 檔（跟 [`open`] 同樣的連線設定），連同它的 race point 鑰匙。
    async fn bare_wal_pool() -> (SqlitePool, String) {
        let file = tmp_dir().join("t.sqlite3");
        let opts = SqliteConnectOptions::from_str(&format!("sqlite://{}", file.display()))
            .unwrap()
            .create_if_missing(true)
            .foreign_keys(true)
            .journal_mode(sqlx::sqlite::SqliteJournalMode::Wal)
            .busy_timeout(std::time::Duration::from_secs(10));
        let pool = SqlitePoolOptions::new().max_connections(1).connect_with(opts).await.unwrap();
        let key = file_key(&mut *pool.acquire().await.unwrap()).await;
        (pool, key)
    }

    /// #831：migrate 讀完 `user_version`、還沒套 schema 的那一瞬，另一個 writer（換版時還沒收完的舊 daemon）commit 了一筆。
    /// deferred 交易這時第一句 DDL 直接 517，daemon 起不來；寫鎖從讀之前就拿著，對方等，migrate 照樣套完。
    #[tokio::test]
    async fn an_unrelated_writer_between_the_version_read_and_the_schema_does_not_fail_the_migration() {
        let (pool, key) = bare_wal_pool().await;
        let other = crate::testing::arm_foreign_writer(Path::new(&key), "schema_after_version_read", &key);
        apply_migrations(&pool).await.expect("an unrelated writer must not fail the migration");
        assert_eq!(*other.lock().unwrap(), Some(false), "the migration holds the write lock from its version read on; the other writer waits");
        assert!(columns(&pool, "turns").await.contains(&"awaits_idle".to_string()));
        pool.close().await;
    }

    /// #1685：從目前 v62 schema 升級時既有 queued turn 不因索引拆 lane 而令 migration 失敗；使用者選的通知前綴也不能變成 daemon lane。
    #[tokio::test]
    async fn pre_queue_class_queued_turns_migrate_to_writer_classes_without_using_user_prefixes() {
        let (pool, _) = bare_wal_pool().await;
        let old_schema = SCHEMA.replace(
            "  queue_class TEXT NOT NULL DEFAULT 'user' CHECK (queue_class IN ('user','relay','daemon')),\n",
            "",
        );
        for stmt in old_schema.split(";\n") {
            let stmt = stmt.trim();
            if !stmt.is_empty() {
                sqlx::query(stmt).execute(&pool).await.unwrap();
            }
        }
        sqlx::query("CREATE UNIQUE INDEX turns_one_queued ON turns(conversation_id) WHERE status='queued'")
            .execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/tmp/p','p','local','2026-10-01T00:00:00.000Z')")
            .execute(&pool).await.unwrap();
        for (bot, conv) in [("b1", "c1"), ("b2", "c2"), ("b3", "c3")] {
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?, 'p', ?, 'claude', 'tok', '2026-10-01T00:00:00.000Z')")
                .bind(bot).bind(bot).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO conversations (id,bot_id,created_at) VALUES (?,?,'2026-10-01T00:00:00.000Z')")
                .bind(conv).bind(bot).execute(&pool).await.unwrap();
        }
        for (turn, conv, crid) in [
            ("t-user", "c1", "child-done:user-controlled"),
            ("t-relay", "c2", "child-done:external-bot"),
            ("t-notice", "c3", "child-done:daemon-generated"),
        ] {
            sqlx::query("INSERT INTO turns (id,conversation_id,origin,status,delivery,client_request_id,created_at) VALUES (?,?,'web','queued','pending',?,'2026-10-01T00:00:00.000Z')")
                .bind(turn).bind(conv).bind(crid).execute(&pool).await.unwrap();
        }
        for (turn, conv, relay_from) in [
            ("t-relay", "c2", Some("b1")),
            ("t-notice", "c3", Some("daemon")),
        ] {
            sqlx::query("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES (?, ?, ?, 'user', 'x', 'web', ?, '2026-10-01T00:00:00.000Z')")
                .bind(format!("m-{turn}")).bind(conv).bind(turn).bind(relay_from).execute(&pool).await.unwrap();
        }
        sqlx::query("PRAGMA user_version = 62").execute(&pool).await.unwrap();

        crate::runners::am_base_tests::migrate(&pool).await.expect("pre-queue-class database with queued turns must migrate");
        let classes: Vec<(String, String)> = sqlx::query_as("SELECT id, queue_class FROM turns WHERE status='queued' ORDER BY id")
            .fetch_all(&pool).await.unwrap();
        assert_eq!(classes, [("t-notice".into(), "daemon".into()), ("t-relay".into(), "relay".into()), ("t-user".into(), "user".into())]);
        let old_index: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='turns_one_queued'")
            .fetch_one(&pool).await.unwrap();
        assert_eq!(old_index, 0, "the v60 single-slot index is replaced");
        let version: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(version, SCHEMA_VERSION);
        pool.close().await;
    }

    async fn columns(pool: &SqlitePool, table: &str) -> Vec<String> {
        sqlx::query_scalar::<_, String>(&format!("SELECT name FROM pragma_table_info('{table}')"))
            .fetch_all(pool)
            .await
            .unwrap()
    }

    #[tokio::test]
    async fn opening_a_v123_db_widens_the_bots_kind_check_to_muse_once() {
        const V123: &str = "CHECK (kind IN ('claude','codex','grok','agy','claude-api','openai-api'))";
        const V124: &str = "CHECK (kind IN ('claude','codex','grok','agy','muse','claude-api','openai-api'))";
        let dir = tmp_dir();
        let path = dir.join("v123.sqlite3");
        let opts = SqliteConnectOptions::from_str(&format!("sqlite://{}", path.display()))
            .unwrap()
            .create_if_missing(true)
            .foreign_keys(true)
            .journal_mode(sqlx::sqlite::SqliteJournalMode::Wal);
        let old = SqlitePoolOptions::new().max_connections(1).connect_with(opts).await.unwrap();
        assert!(SCHEMA.contains(V124));
        for stmt in SCHEMA.replace(V124, V123).split(";\n") {
            let s = stmt.trim();
            if !s.is_empty() {
                sqlx::query(s).execute(&old).await.unwrap();
            }
        }
        sqlx::query("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/tmp/p','p','local','2026-12-01T00:00:00Z')").execute(&old).await.unwrap();
        sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','old','openai-api','tok','2026-12-01T00:00:00Z')").execute(&old).await.unwrap();
        assert!(
            sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','x','muse','tok','2026-12-01T00:00:00Z')").execute(&old).await.is_err(),
            "the v123 CHECK refuses muse"
        );
        sqlx::query("PRAGMA user_version = 123").execute(&old).await.unwrap();
        old.close().await;

        let current = open(&path).await.expect("a v123 DB must open");
        sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','new','muse','tok','2026-12-01T00:00:00Z')")
            .execute(&current)
            .await
            .expect("the widened CHECK accepts muse");
        let kept: Vec<(String, String)> = sqlx::query_as("SELECT id, kind FROM bots ORDER BY id").fetch_all(&current).await.unwrap();
        assert_eq!(kept, [("b1".into(), "openai-api".into()), ("b2".into(), "muse".into())]);
        assert_eq!(sqlx::query_scalar::<_, i64>("PRAGMA user_version").fetch_one(&current).await.unwrap(), SCHEMA_VERSION);
        crate::runners::am_base_tests::check_drift(&current).await.expect("the widened table must match schema_guard");
        let bots_sql = |pool: SqlitePool| async move { sqlx::query_scalar::<_, String>("SELECT sql FROM sqlite_master WHERE type='table' AND name='bots'").fetch_one(&pool).await.unwrap() };
        let first = bots_sql(current.clone()).await;
        assert_eq!(first.matches("'muse'").count(), 1, "{first}");
        current.close().await;

        let again = open(&path).await.expect("the widened DB reopens");
        assert_eq!(bots_sql(again.clone()).await, first, "a second open leaves the table definition alone");
        assert_eq!(sqlx::query_scalar::<_, i64>("SELECT COUNT(*) FROM bots").fetch_one(&again).await.unwrap(), 2);
    }

    /// A three-kind pre-agy DB widens in place to the current CHECK without cascading rows.
    /// Both agy and claude-api become storable; integrity/FKs and the schema pin stay valid on reopen.
    #[tokio::test]
    async fn opening_a_pre_agy_db_widens_the_bots_kind_check_in_place() {
        let dir = tmp_dir();
        let path = dir.join("pre-agy.sqlite3");
        let opts = SqliteConnectOptions::from_str(&format!("sqlite://{}", path.display()))
            .unwrap()
            .create_if_missing(true)
            .foreign_keys(true)
            .journal_mode(sqlx::sqlite::SqliteJournalMode::Wal);
        let old = SqlitePoolOptions::new().max_connections(1).connect_with(opts).await.unwrap();
        for stmt in SCHEMA.replace("CHECK (kind IN ('claude','codex','grok','agy','muse','claude-api','openai-api'))", "CHECK (kind IN ('claude','codex','grok'))").split(";\n") {
            let s = stmt.trim();
            if !s.is_empty() {
                sqlx::query(s).execute(&old).await.unwrap();
            }
        }
        sqlx::query("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/tmp/p','p','local','2026-10-01T00:00:00Z')").execute(&old).await.unwrap();
        sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','old','grok','tok','2026-10-01T00:00:00Z')").execute(&old).await.unwrap();
        sqlx::query("INSERT INTO runs (id, bot_id, state, started_at) VALUES ('r1','b1','stopped','2026-10-01T00:00:00Z')").execute(&old).await.unwrap();
        assert!(
            sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','x','agy','tok','2026-10-01T00:00:00Z')").execute(&old).await.is_err(),
            "the old CHECK refuses agy"
        );
        sqlx::query("PRAGMA user_version = 41").execute(&old).await.unwrap();
        old.close().await;

        let current = open(&path).await.expect("a pre-agy DB must open");
        sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','new','agy','tok','2026-10-01T00:00:00Z')")
            .execute(&current)
            .await
            .expect("the widened CHECK accepts agy");
        assert!(
            sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b3','p1','bad','gemini','tok','2026-10-01T00:00:00Z')").execute(&current).await.is_err(),
            "unknown kinds are still refused"
        );
        let kept: Vec<(String, String)> = sqlx::query_as("SELECT id, kind FROM bots ORDER BY id").fetch_all(&current).await.unwrap();
        assert_eq!(kept, [("b1".into(), "grok".into()), ("b2".into(), "agy".into())]);
        let runs: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM runs WHERE bot_id = 'b1'").fetch_one(&current).await.unwrap();
        assert_eq!(runs, 1, "the child table still points at bots");
        sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b-api','p1','api','claude-api','tok','2026-10-01T00:00:00Z')")
            .execute(&current).await.expect("the three-kind DB widens through the current API kind");
        assert_eq!(sqlx::query_scalar::<_, String>("PRAGMA integrity_check").fetch_one(&current).await.unwrap(), "ok");
        let violations: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM pragma_foreign_key_check").fetch_one(&current).await.unwrap();
        assert_eq!(violations, 0);
        let version: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&current).await.unwrap();
        assert_eq!(version, SCHEMA_VERSION);
        crate::runners::am_base_tests::check_drift(&current).await.expect("the widened table must match schema_guard");
        current.close().await;
        let again = open(&path).await.expect("reopen");
        let sql: String = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE name = 'bots'").fetch_one(&again).await.unwrap();
        assert_eq!(sql.matches("'agy'").count(), 1);
        again.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// issue #635: migrate the official v29 DDL, including its bots foreign key, rows and
    /// explicit sqlite_master objects, to a host-scoped key.
    #[tokio::test]
    async fn opening_v29_rebuilds_spawn_hints_key_with_host_scope() {
        let dir = tmp_dir();
        let path = dir.join("spawn-hints.sqlite3");
        let old = open(&path).await.unwrap();
        sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','p',?)")
            .bind(now())
            .execute(&old)
            .await
            .unwrap();
        sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','t',?)")
            .bind(now())
            .execute(&old)
            .await
            .unwrap();
        sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b2','p','b2','claude','t2',?)")
            .bind(now())
            .execute(&old)
            .await
            .unwrap();

        sqlx::query("DROP TABLE spawn_hints").execute(&old).await.unwrap();
        sqlx::query(
            "CREATE TABLE spawn_hints (pane_id TEXT PRIMARY KEY, host TEXT NOT NULL, bot_id TEXT NOT NULL REFERENCES bots(id), created_at TEXT NOT NULL)",
        )
        .execute(&old)
        .await
        .unwrap();
        let rows = [
            ("w1:p2", "local", "b", "2026-09-20T10:00:00.000Z"),
            ("w2:p2", "remote-a", "b2", "2026-09-20T10:01:00.000Z"),
            ("w3:p3", "remote-b", "b", "2026-09-20T10:02:00.000Z"),
        ];
        for (pane_id, host, bot_id, created_at) in rows {
            sqlx::query("INSERT INTO spawn_hints (pane_id, host, bot_id, created_at) VALUES (?, ?, ?, ?)")
                .bind(pane_id)
                .bind(host)
                .bind(bot_id)
                .bind(created_at)
                .execute(&old)
                .await
                .unwrap();
        }
        sqlx::query("CREATE INDEX spawn_hints_test_host_created ON spawn_hints(host, created_at)")
            .execute(&old)
            .await
            .unwrap();
        sqlx::query(
            "CREATE TRIGGER spawn_hints_test_insert AFTER INSERT ON spawn_hints BEGIN SELECT 1; END",
        )
        .execute(&old)
        .await
        .unwrap();
        sqlx::query("PRAGMA user_version = 29").execute(&old).await.unwrap();

        let err = apply_migrations_failing_after_spawn_hints_drop(&old).await.expect_err("injected failure should abort migration");
        assert!(err.to_string().contains("injected failure after dropping old spawn_hints table"), "{err}");
        old.close().await;

        let inspect_opts = SqliteConnectOptions::from_str(&format!("sqlite://{}", path.display())).unwrap()
            .create_if_missing(false)
            .foreign_keys(true);
        let inspect = SqlitePoolOptions::new().max_connections(1).connect_with(inspect_opts).await.unwrap();
        let old_ddl: String = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE type='table' AND name='spawn_hints'")
            .fetch_one(&inspect)
            .await
            .unwrap();
        assert_eq!(
            old_ddl,
            "CREATE TABLE spawn_hints (pane_id TEXT PRIMARY KEY, host TEXT NOT NULL, bot_id TEXT NOT NULL REFERENCES bots(id), created_at TEXT NOT NULL)"
        );
        let rollback_rows: Vec<(String, String, String, String)> = sqlx::query_as(
            "SELECT pane_id, host, bot_id, created_at FROM spawn_hints ORDER BY pane_id",
        )
        .fetch_all(&inspect)
        .await
        .unwrap();
        assert_eq!(rollback_rows, rows.map(|(pane_id, host, bot_id, created_at)| {
            (pane_id.into(), host.into(), bot_id.into(), created_at.into())
        }));
        let rollback_objects: Vec<(String, String)> = sqlx::query_as(
            "SELECT type, name FROM sqlite_master WHERE tbl_name='spawn_hints' AND type IN ('index','trigger') ORDER BY type, name",
        )
        .fetch_all(&inspect)
        .await
        .unwrap();
        assert_eq!(
            rollback_objects,
            [
                ("index".into(), "spawn_hints_test_host_created".into()),
                ("index".into(), "sqlite_autoindex_spawn_hints_1".into()),
                ("trigger".into(), "spawn_hints_test_insert".into()),
            ]
        );
        let rollback_fk: Vec<(String, String, String)> = sqlx::query_as(
            "SELECT \"table\", \"from\", \"to\" FROM pragma_foreign_key_list('spawn_hints')",
        )
        .fetch_all(&inspect)
        .await
        .unwrap();
        assert_eq!(rollback_fk, [("bots".into(), "bot_id".into(), "id".into())]);
        let leftover_new_table: i64 = sqlx::query_scalar(
            "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='spawn_hints_new'",
        )
        .fetch_one(&inspect)
        .await
        .unwrap();
        assert_eq!(leftover_new_table, 0);
        let rollback_version: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&inspect).await.unwrap();
        assert_eq!(rollback_version, 29);
        inspect.close().await;

        let current = open(&path).await.expect("v29 DB should migrate on open");
        let pk: Vec<(String, i64)> = sqlx::query_as("SELECT name, pk FROM pragma_table_info('spawn_hints') WHERE pk > 0 ORDER BY pk")
            .fetch_all(&current)
            .await
            .unwrap();
        assert_eq!(pk, [("host".into(), 1), ("pane_id".into(), 2)]);
        let actual_rows: Vec<(String, String, String, String)> = sqlx::query_as(
            "SELECT pane_id, host, bot_id, created_at FROM spawn_hints ORDER BY pane_id",
        )
            .fetch_all(&current)
            .await
            .unwrap();
        assert_eq!(actual_rows, rows.map(|(pane_id, host, bot_id, created_at)| {
            (pane_id.into(), host.into(), bot_id.into(), created_at.into())
        }));
        let fks: Vec<(String, String, String)> = sqlx::query_as(
            "SELECT \"table\", \"from\", \"to\" FROM pragma_foreign_key_list('spawn_hints')",
        )
        .fetch_all(&current)
        .await
        .unwrap();
        assert_eq!(fks, [("bots".into(), "bot_id".into(), "id".into())]);
        let objects: Vec<(String, String)> = sqlx::query_as(
            "SELECT type, name FROM sqlite_master WHERE tbl_name='spawn_hints' AND type IN ('index','trigger') ORDER BY type, name",
        )
        .fetch_all(&current)
        .await
        .unwrap();
        assert_eq!(
            objects,
            [
                ("index".into(), "spawn_hints_test_host_created".into()),
                ("index".into(), "sqlite_autoindex_spawn_hints_1".into()),
                ("trigger".into(), "spawn_hints_test_insert".into()),
            ]
        );

        for (host, bot_id) in [("local", "b2"), ("remote-a", "b")] {
            sqlx::query("INSERT INTO spawn_hints (pane_id, host, bot_id, created_at) VALUES ('same:pane', ?, ?, ?)")
                .bind(host)
                .bind(bot_id)
                .bind("2026-09-20T11:00:00.000Z")
                .execute(&current)
                .await
                .unwrap();
        }
        let cross_host_rows: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM spawn_hints WHERE pane_id='same:pane'")
            .fetch_one(&current)
            .await
            .unwrap();
        assert_eq!(cross_host_rows, 2);

        let version: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&current).await.unwrap();
        assert_eq!(version, SCHEMA_VERSION, "migrated v29 DB must be stamped with the current version");
        crate::runners::am_base_tests::check_drift(&current).await.expect("migrated v29 DB must match schema_guard");
        current.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// The official v29 PK prevents duplicate pane ids, but salvage duplicate-shaped legacy data
    /// defensively: retain the newest row per (host, pane_id), while preserving same ids on other hosts.
    #[tokio::test]
    async fn opening_unconstrained_v29_spawn_hints_deduplicates_by_host_and_keeps_newest() {
        let dir = tmp_dir();
        let path = dir.join("spawn-hints-duplicates.sqlite3");
        let old = open(&path).await.unwrap();
        sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','p',?)")
            .bind(now())
            .execute(&old)
            .await
            .unwrap();
        for (id, token) in [("b", "t"), ("b2", "t2")] {
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?, 'p', ?, 'claude', ?, ?)")
                .bind(id)
                .bind(id)
                .bind(token)
                .bind(now())
                .execute(&old)
                .await
                .unwrap();
        }
        sqlx::query("DROP TABLE spawn_hints").execute(&old).await.unwrap();
        sqlx::query(
            "CREATE TABLE spawn_hints (pane_id TEXT NOT NULL, host TEXT NOT NULL, bot_id TEXT NOT NULL REFERENCES bots(id), created_at TEXT NOT NULL)",
        )
        .execute(&old)
        .await
        .unwrap();
        for (pane_id, host, bot_id, created_at) in [
            ("same:pane", "local", "b", "2026-09-20T10:00:00.000Z"),
            ("same:pane", "local", "b2", "2026-09-20T10:02:00.000Z"),
            ("same:pane", "remote-a", "b", "2026-09-20T10:01:00.000Z"),
        ] {
            sqlx::query("INSERT INTO spawn_hints (pane_id, host, bot_id, created_at) VALUES (?, ?, ?, ?)")
                .bind(pane_id)
                .bind(host)
                .bind(bot_id)
                .bind(created_at)
                .execute(&old)
                .await
                .unwrap();
        }
        sqlx::query("PRAGMA user_version = 29").execute(&old).await.unwrap();
        old.close().await;

        let current = open(&path).await.expect("duplicate rows must be deduplicated, not abort migration");
        let rows: Vec<(String, String, String, String)> = sqlx::query_as(
            "SELECT pane_id, host, bot_id, created_at FROM spawn_hints ORDER BY host",
        )
        .fetch_all(&current)
        .await
        .unwrap();
        assert_eq!(
            rows,
            [
                ("same:pane".into(), "local".into(), "b2".into(), "2026-09-20T10:02:00.000Z".into()),
                ("same:pane".into(), "remote-a".into(), "b".into(), "2026-09-20T10:01:00.000Z".into()),
            ]
        );
        crate::runners::am_base_tests::check_drift(&current).await.expect("deduplicated migration must match schema_guard");
        current.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// 往 `SCHEMA` 加欄位卻忘了補 ALTER 名單：以前在開發者機器上一律是綠的（每個測試都開新 DB），
    /// 到使用者那裡才炸成 `SELECT *` 的 FromRow 失敗、daemon 起不來。現在 migrate 自己對帳。
    #[tokio::test]
    async fn a_column_the_alter_list_forgot_is_caught_before_the_user_sees_it() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-drift-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("old.sqlite3");
        {
            let old = sqlx::sqlite::SqlitePoolOptions::new()
                .max_connections(1)
                .connect(&format!("sqlite://{}?mode=rwc", path.display()))
                .await
                .unwrap();
            sqlx::query(
                "CREATE TABLE bots (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, name TEXT NOT NULL,
                   kind TEXT NOT NULL, model TEXT, effort TEXT, fast INTEGER NOT NULL DEFAULT 0, persona TEXT,
                   args_json TEXT NOT NULL DEFAULT '[]', autostart INTEGER NOT NULL DEFAULT 0,
                   inject_hooks INTEGER NOT NULL DEFAULT 1, auto_approve INTEGER NOT NULL DEFAULT 1,
                   identity TEXT, managed_by TEXT NOT NULL DEFAULT 'user', cwd TEXT, herdr_session TEXT,
                   parent_bot_id TEXT, hook_token TEXT NOT NULL, deleted_at TEXT, created_at TEXT NOT NULL,
                   is_primary INTEGER NOT NULL DEFAULT 0, position INTEGER NOT NULL DEFAULT 0)",
            )
            .execute(&old)
            .await
            .unwrap();
            old.close().await;
        }
        let err = open(&path).await.expect_err("少欄位的舊 DB 不該靜靜開起來").to_string();
        assert!(err.contains("schema drift"), "{err}");
        assert!(err.contains("bots."), "錯誤訊息要指名是哪張表：{err}");
        assert!(err.contains("ALTER TABLE"), "要告訴人怎麼修：{err}");
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 一個字都沒寫進去的那次重送要退還額度：`MAX_PROMPT_RESENDS` 是 1，
    /// 被「框裡剛好有字」這種兩秒後就消失的原因吃掉，等於永遠補救不了。
    #[tokio::test]
    async fn a_resend_that_wrote_nothing_gives_the_budget_back() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-refund-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let pool = open(&dir.join("t.sqlite3")).await.unwrap();
        sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','t',?)").bind(now()).execute(&pool).await.unwrap();
        let conv = conversation_id(&pool, "b").await.unwrap();
        sqlx::query("INSERT INTO turns (id,conversation_id,origin,status,delivery,created_at) VALUES ('t',?,'web','in_flight','ok',?)")
            .bind(&conv).bind(now()).execute(&pool).await.unwrap();

        assert!(claim_resend(&pool, "t", 1).await.unwrap(), "第一次拿得到");
        assert!(!claim_resend(&pool, "t", 1).await.unwrap(), "額度只有一次");
        refund_resend(&pool, "t").await.unwrap();
        assert!(claim_resend(&pool, "t", 1).await.unwrap(), "退還之後還有一次");
        refund_resend(&pool, "t").await.unwrap();
        refund_resend(&pool, "t").await.unwrap();
        let n: i64 = sqlx::query_scalar("SELECT resend_count FROM turns WHERE id='t'").fetch_one(&pool).await.unwrap();
        assert_eq!(n, 0, "退還不會退成負數");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// issue #93：前端算「跑了多久」的起點要用這一欄，不能自己用瀏覽器時鐘瞎猜。重複寫同一個值
    /// （pane 又印了一行一樣的狀態）不能推遲起點；真的變了（包含繞了一圈回到原值）才推進。
    #[tokio::test]
    async fn agent_status_since_only_moves_when_the_status_actually_changes() {
        let dir = tmp_dir();
        let pool = open(&dir.join("t.sqlite3")).await.unwrap();
        sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','t',?)").bind(now()).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO runs (id,bot_id,state,started_at) VALUES ('r','b','running',?)").bind(now()).execute(&pool).await.unwrap();
        let since0: Option<String> = sqlx::query_scalar("SELECT agent_status_since FROM runs WHERE id='r'").fetch_one(&pool).await.unwrap();
        assert_eq!(since0, None, "剛建的 run 還沒真的變過狀態");

        sqlx::query("UPDATE runs SET agent_status='working' WHERE id='r'").execute(&pool).await.unwrap();
        let since1: String = sqlx::query_scalar("SELECT agent_status_since FROM runs WHERE id='r'").fetch_one(&pool).await.unwrap();
        assert!(!since1.is_empty());

        tokio::time::sleep(std::time::Duration::from_millis(20)).await;
        sqlx::query("UPDATE runs SET agent_status='working' WHERE id='r'").execute(&pool).await.unwrap();
        let since2: String = sqlx::query_scalar("SELECT agent_status_since FROM runs WHERE id='r'").fetch_one(&pool).await.unwrap();
        assert_eq!(since1, since2, "同值重寫（重複的 pane 狀態行）不算改變，起點不動");

        sqlx::query("UPDATE runs SET agent_status='idle' WHERE id='r'").execute(&pool).await.unwrap();
        tokio::time::sleep(std::time::Duration::from_millis(20)).await;
        sqlx::query("UPDATE runs SET agent_status='working' WHERE id='r'").execute(&pool).await.unwrap();
        let since3: String = sqlx::query_scalar("SELECT agent_status_since FROM runs WHERE id='r'").fetch_one(&pool).await.unwrap();
        assert_ne!(since1, since3, "又轉回 working：這是新的一段連續 working，起點要跟著換");

        let r = sqlx::query_as::<_, Run>("SELECT * FROM runs WHERE id='r'").fetch_one(&pool).await.unwrap();
        assert_eq!(r.agent_status_since.as_deref(), Some(since3.as_str()), "FromRow 讀得到新欄位");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// issue #88：`attachments.state` 是後補的欄位，舊 DB（沒有這一欄）打開時要補上，而且舊列（都是
    /// 舊流程「檔案寫完才 insert」留下來的，insert 成功就代表已經完整）一律回填成 `'ready'`，不能變成
    /// `NULL` 或別的預設值被 `resolve`/`read`/`bind` 擋掉。
    #[tokio::test]
    async fn an_old_database_gains_attachments_state_and_backfills_ready() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-attach-state-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("old.sqlite3");
        {
            let pool = open(&path).await.unwrap();
            sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','t',?)")
                .bind(now())
                .execute(&pool)
                .await
                .unwrap();
            sqlx::query(
                "INSERT INTO attachments (id,bot_id,name,mime,size,local_path,agent_path,host,created_at)
                 VALUES ('a','b','n','image/png',1,'/l','/r','local',?)",
            )
            .bind(now())
            .execute(&pool)
            .await
            .unwrap();
            sqlx::query("ALTER TABLE attachments DROP COLUMN state").execute(&pool).await.unwrap();
            assert!(!has_column(&pool, "attachments", "state").await.unwrap());
            pool.close().await;
        }
        let pool = open(&path).await.expect("舊 DB 照常開起來");
        assert!(has_column(&pool, "attachments", "state").await.unwrap(), "開的時候補上");
        let state: String = sqlx::query_scalar("SELECT state FROM attachments WHERE id='a'").fetch_one(&pool).await.unwrap();
        assert_eq!(state, "ready", "舊流程 insert 成功就代表檔案已經寫完，回填成 ready 而不是留白");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 升級路徑：trigger 是在 ALTER 名單補完欄位之後才建的，不能反過來（trigger body 引用一個舊
    /// DB 當下還沒有的欄位）。
    #[tokio::test]
    async fn an_old_database_without_the_column_still_gets_a_working_trigger() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-status-since-upgrade-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("old.sqlite3");
        {
            let pool = open(&path).await.unwrap();
            sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','t',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO runs (id,bot_id,state,started_at) VALUES ('r','b','running',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("DROP TRIGGER IF EXISTS runs_agent_status_since").execute(&pool).await.unwrap();
            sqlx::query("ALTER TABLE runs DROP COLUMN agent_status_since").execute(&pool).await.unwrap();
            assert!(!has_column(&pool, "runs", "agent_status_since").await.unwrap());
            pool.close().await;
        }
        let pool = open(&path).await.expect("舊 DB（缺欄位也缺 trigger）照常開起來");
        assert!(has_column(&pool, "runs", "agent_status_since").await.unwrap(), "開的時候補上欄位");
        sqlx::query("UPDATE runs SET agent_status='working' WHERE id='r'").execute(&pool).await.unwrap();
        let since: Option<String> = sqlx::query_scalar("SELECT agent_status_since FROM runs WHERE id='r'").fetch_one(&pool).await.unwrap();
        assert!(since.is_some(), "trigger 也補上了，不是只有欄位");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// schema 變更（additive）`turns.delivered_at`：沒有這一欄的舊 DB 開起來會補上，舊列是 NULL，`SELECT *` 照樣讀得進 `Turn`。
    #[tokio::test]
    async fn an_old_database_gains_turns_delivered_at_on_open() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-delivered-at-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("old.sqlite3");
        {
            let pool = open(&path).await.unwrap();
            sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','t',?)").bind(now()).execute(&pool).await.unwrap();
            let conv = conversation_id(&pool, "b").await.unwrap();
            sqlx::query("INSERT INTO turns (id,conversation_id,origin,status,delivery,created_at) VALUES ('t',?,'web','completed','ok',?)")
                .bind(&conv).bind(now()).execute(&pool).await.unwrap();
            sqlx::query("ALTER TABLE turns DROP COLUMN delivered_at").execute(&pool).await.unwrap();
            assert!(!has_column(&pool, "turns", "delivered_at").await.unwrap());
            pool.close().await;
        }
        let pool = open(&path).await.expect("舊 DB 照常開起來");
        assert!(has_column(&pool, "turns", "delivered_at").await.unwrap(), "開的時候補上");
        let t = sqlx::query_as::<_, Turn>("SELECT * FROM turns WHERE id='t'").fetch_one(&pool).await.unwrap();
        assert_eq!(t.delivered_at, None, "舊列沒有送出時間：重啟補 watchdog 退回看 created_at");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// issue #1471 回填：hook 收掉的回合（`completed`、有 native turn id、有收件匣 event id）是事後證據，
    /// 舊 daemon 留下的 `delivery_verified=0` 開 DB 時補成 1。沒有 hook 證據的（備援收尾、沒綁 native turn id、
    /// 還在飛、沒有 event id）一個都不動。可重入。
    #[tokio::test]
    async fn opening_backfills_delivery_verified_for_turns_a_hook_completed() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-verified-backfill-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("old.sqlite3");
        let pool = open(&path).await.unwrap();
        sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','t',?)").bind(now()).execute(&pool).await.unwrap();
        let conv = conversation_id(&pool, "b").await.unwrap();
        for (id, status, native, event) in [
            ("hooked", "completed", Some("n1"), Some("e1")),
            ("fallback", "completed_fallback", None, None),
            ("no-native", "completed", None, Some("e2")),
            ("no-event", "completed", Some("n2"), None),
            ("flying", "in_flight", Some("n3"), Some("e3")),
        ] {
            sqlx::query(
                "INSERT INTO turns (id,conversation_id,origin,status,delivery,delivery_verified,auto_resend,native_turn_id,source_event_id,created_at)
                 VALUES (?,?,'web',?,'ok',0,0,?,?,?)",
            )
            .bind(id).bind(&conv).bind(status).bind(native).bind(event).bind(now())
            .execute(&pool).await.unwrap();
        }
        pool.close().await;

        for _ in 0..2 {
            let pool = open(&path).await.unwrap();
            let rows: Vec<(String, i64)> = sqlx::query_as("SELECT id, delivery_verified FROM turns ORDER BY id").fetch_all(&pool).await.unwrap();
            assert_eq!(
                rows,
                vec![
                    ("fallback".to_string(), 0),
                    ("flying".to_string(), 0),
                    ("hooked".to_string(), 1),
                    ("no-event".to_string(), 0),
                    ("no-native".to_string(), 0),
                ]
            );
            pool.close().await;
        }
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// schema 變更（additive）`bots.instruction_files`（issue #213，已棄用不再讀寫）：沒有這一欄的舊 DB 開起來仍會補上，
    /// `SELECT *` 照樣讀得進 `Bot`。少了這條 ALTER，`check_schema_drift` 會讓 daemon 起不來。
    #[tokio::test]
    async fn an_old_database_gains_bots_instruction_files_on_open() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-instruction-files-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("old.sqlite3");
        {
            let pool = open(&path).await.unwrap();
            sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','t',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("ALTER TABLE bots DROP COLUMN instruction_files").execute(&pool).await.unwrap();
            assert!(!has_column(&pool, "bots", "instruction_files").await.unwrap());
            pool.close().await;
        }
        let pool = open(&path).await.expect("舊 DB 照常開起來");
        assert!(has_column(&pool, "bots", "instruction_files").await.unwrap(), "開的時候補上");
        let b = bot(&pool, "b").await.unwrap().expect("舊列還在");
        assert_eq!(b.name, "b");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// schema 變更（additive）`runs.runtime_identity`（issue #238）：沒有這一欄的舊 DB 開起來會補上，舊列是 NULL
    /// （＝沒記，額度照 bot 設定的身份算，跟加這一欄之前一樣），`SELECT *` 照樣讀得進 `Run`。
    #[tokio::test]
    async fn an_old_database_gains_runs_runtime_identity_on_open() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-runtime-identity-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("old.sqlite3");
        {
            let pool = open(&path).await.unwrap();
            sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,identity,created_at) VALUES ('b','p','b','claude','t','cc1',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO runs (id,bot_id,state,started_at) VALUES ('r','b','running',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("ALTER TABLE runs DROP COLUMN runtime_identity").execute(&pool).await.unwrap();
            assert!(!has_column(&pool, "runs", "runtime_identity").await.unwrap());
            pool.close().await;
        }
        let pool = open(&path).await.expect("舊 DB 照常開起來");
        assert!(has_column(&pool, "runs", "runtime_identity").await.unwrap(), "開的時候補上");
        let r = active_run(&pool, "b").await.unwrap().expect("舊列還在");
        assert_eq!((r.runtime_identity.clone(), r.started_identity()), (None, None), "舊列沒記：照 bot 設定的身份算");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// issue #748：v67 的 DB（還沒有 `runs.codex_instant_interrupt`）開起來補上這一欄，舊列是 NULL（＝沒記），其他資料不丟。
    /// fixture 是這裡新造的 DB（不是正式 DB 的複本），測完整個目錄刪掉。
    #[tokio::test]
    async fn a_v67_database_gains_runs_codex_instant_interrupt_as_null() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-codex-ii-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("v67.sqlite3");
        {
            let pool = open(&path).await.unwrap();
            sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','codex','t',?)").bind(now()).execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO runs (id,bot_id,state,agent_status,native_session_id,launch_rev,started_at) VALUES ('r','b','running','working','sid-1','rev-1',?)")
                .bind(now())
                .execute(&pool)
                .await
                .unwrap();
            sqlx::query("ALTER TABLE runs DROP COLUMN codex_instant_interrupt").execute(&pool).await.unwrap();
            sqlx::query("PRAGMA user_version = 67").execute(&pool).await.unwrap();
            assert!(!has_column(&pool, "runs", "codex_instant_interrupt").await.unwrap());
            pool.close().await;
        }
        let pool = open(&path).await.expect("v67 的 DB 照常開起來");
        assert!(has_column(&pool, "runs", "codex_instant_interrupt").await.unwrap(), "開的時候補上");
        let version: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(version, SCHEMA_VERSION);
        let r = active_run(&pool, "b").await.unwrap().expect("舊列還在");
        assert_eq!(r.codex_instant_interrupt, None, "舊列沒記＝NULL");
        assert_eq!(
            (r.state.as_str(), r.agent_status.as_str(), r.native_session_id.as_deref(), r.launch_rev.as_deref()),
            ("running", "working", Some("sid-1"), Some("rev-1")),
            "舊資料不丟"
        );
        assert_eq!(bot(&pool, "b").await.unwrap().expect("bot 還在").kind, "codex");
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// 「這台有哪些身份在跑」（claude 探測拿它當登入證據）看的是 run 實際的身份（#238）：改了設定還沒重啟的是舊的那個；
    /// run 沒記的照 bot 設定的；起來時沒有身份的不算。
    #[tokio::test]
    async fn live_identities_are_the_ones_the_runs_started_with() {
        let dir = crate::testing::track(std::env::temp_dir().join(format!("am-live-identities-{}", ulid())));
        std::fs::create_dir_all(&dir).unwrap();
        let pool = open(&dir.join("db.sqlite3")).await.unwrap();
        sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
        for (bot, identity, run_identity) in [("a", Some("cc2"), Some("cc1")), ("b", Some("cc3"), None), ("c", Some("cc4"), Some(""))] {
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,identity,created_at) VALUES (?,'p',?,'claude','t',?,?)")
                .bind(bot)
                .bind(bot)
                .bind(identity)
                .bind(now())
                .execute(&pool)
                .await
                .unwrap();
            sqlx::query("INSERT INTO runs (id,bot_id,state,runtime_identity,started_at) VALUES (?,?,'running',?,?)")
                .bind(format!("r-{bot}"))
                .bind(bot)
                .bind(run_identity)
                .bind(now())
                .execute(&pool)
                .await
                .unwrap();
        }
        let live: Vec<String> = live_identities_on_host(&pool, crate::config::LOCAL_HOST).await.unwrap().into_iter().collect();
        assert_eq!(live, vec!["cc1".to_string(), "cc3".to_string()]);
        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[tokio::test]
    async fn open_is_idempotent() {
        let dir = tmp_dir();
        let file = dir.join("new.sqlite3");
        let p1 = open(&file).await.unwrap();
        let before = columns(&p1, "bots").await;
        p1.close().await;
        let p2 = open(&file).await.unwrap();
        assert_eq!(columns(&p2, "bots").await, before);
        p2.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// issue #474：pre-v2 的 `bot_previews` 沒有 `REFERENCES bots(id)`，外鍵又不能用 ALTER 加回去。
    /// migrate 要重建表補上，而且**不能把資料洗掉**——除了指不到 bot 的孤兒列（新表帶 FK、
    /// `foreign_keys` 開著，不濾掉的話 `INSERT … SELECT` 會整批失敗、整個 migrate 回滾）。
    ///
    /// 連同這張表自己的索引與 trigger 也要活下來：`DROP TABLE` 會一起帶走它們、`RENAME` 不會還回來
    /// （i406 在 #474 提的前瞻陷阱）。今天的 `bot_previews` 一個都沒有，所以測試自己造兩個。
    #[tokio::test]
    async fn v19_rebuilds_a_pre_v2_bot_previews_to_restore_its_foreign_key() {
        let dir = tmp_dir();
        let file = dir.join("pre-v2.sqlite3");
        {
            let pool = open(&file).await.unwrap();
            for stmt in [
                "INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p','2026-01-01T00:00:00.000Z')",
                "INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b1','p','one','claude','t','2026-01-01T00:00:00.000Z')",
                "DROP TABLE bot_previews",
                "CREATE TABLE bot_previews (bot_id TEXT PRIMARY KEY, host TEXT NOT NULL, pane_id TEXT, port INTEGER, dir TEXT,
                   status TEXT NOT NULL, error TEXT, started_at TEXT, updated_at TEXT NOT NULL)",
                "INSERT INTO bot_previews (bot_id,host,pane_id,port,dir,status,error,started_at,updated_at)
                   VALUES ('b1','local','w1:p1',5173,'/tmp/x','running',NULL,'2026-01-01T00:00:00.000Z','2026-01-02T00:00:00.000Z')",
                "INSERT INTO bot_previews (bot_id,host,pane_id,port,dir,status,error,started_at,updated_at)
                   VALUES ('gone','local','w1:p9',5174,'/tmp/y','off',NULL,NULL,'2026-01-02T00:00:00.000Z')",
                "CREATE INDEX bot_previews_by_host ON bot_previews(host)",
                "CREATE TRIGGER bot_previews_touch AFTER UPDATE ON bot_previews
                   BEGIN UPDATE bot_previews SET updated_at = updated_at WHERE bot_id = NEW.bot_id; END",
            ] {
                sqlx::query(stmt).execute(&pool).await.unwrap_or_else(|e| panic!("{stmt}: {e}"));
            }
            let fks: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM pragma_foreign_key_list('bot_previews')").fetch_one(&pool).await.unwrap();
            assert_eq!(fks, 0, "前提：這時的 bot_previews 沒有外鍵");
            pool.close().await;
        }
        let pool = open(&file).await.expect("pre-v2 形狀的 bot_previews 要開得起來並且自己補好");
        let fks: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM pragma_foreign_key_list('bot_previews')").fetch_one(&pool).await.unwrap();
        assert_eq!(fks, 1, "重建之後要有 bots(id) 那個外鍵");
        let row: (String, String, Option<i64>, String, String, String) = sqlx::query_as(
            "SELECT bot_id, host, port, status, updated_at, source FROM bot_previews",
        )
        .fetch_one(&pool)
        .await
        .expect("只該剩一列");
        assert_eq!(row.0, "b1");
        assert_eq!(row.1, "local");
        assert_eq!(row.2, Some(5173), "資料不能在重建時掉字");
        assert_eq!(row.3, "running");
        assert_eq!(row.4, "2026-01-02T00:00:00.000Z");
        assert_eq!(row.5, "spawned", "ALTER 補的欄位照樣拿到預設值");
        let extras: Vec<(String, String)> = sqlx::query_as(
            "SELECT type, name FROM sqlite_master
              WHERE tbl_name='bot_previews' AND type IN ('index','trigger') AND sql IS NOT NULL ORDER BY name",
        )
        .fetch_all(&pool)
        .await
        .unwrap();
        assert_eq!(
            extras,
            vec![("index".to_string(), "bot_previews_by_host".to_string()), ("trigger".to_string(), "bot_previews_touch".to_string())],
            "重建前有的索引與 trigger 要一個不少"
        );
        pool.close().await;
        let pool = open(&file).await.unwrap();
        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM bot_previews").fetch_one(&pool).await.unwrap();
        assert_eq!(n, 1, "第二次開不該再動它");
        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn v15_remaps_deprecated_models_including_soft_deleted_bots_idempotently() {
        let dir = tmp_dir();
        let pool = open(&dir.join("model-remap.sqlite3")).await.unwrap();
        sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
        for (id, kind, model, deleted) in [
            ("c1", "codex", "gpt-5.6-sol", None),
            ("c2", "codex", "gpt-5.6-terra", Some(now())),
            ("c3", "codex", "gpt-5.6-luna", None),
            ("a1", "claude", "opus", None),
            ("a2", "claude", "claude-opus-4-1", None),
        ] {
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,model,hook_token,deleted_at,created_at) VALUES (?,'p',?,?,?,'t',?,?)")
                .bind(id).bind(id).bind(kind).bind(model).bind(deleted).bind(now()).execute(&pool).await.unwrap();
        }
        sqlx::query("PRAGMA user_version = 14").execute(&pool).await.unwrap();
        migrate(&pool).await.unwrap();
        let values: Vec<(String, Option<String>)> = sqlx::query_as("SELECT id,model FROM bots ORDER BY id").fetch_all(&pool).await.unwrap();
        assert_eq!(values, vec![
            ("a1".into(), Some("claude-opus-5-5".into())),
            ("a2".into(), Some("claude-opus-4-1".into())),
            ("c1".into(), Some("gpt-6-sol".into())),
            ("c2".into(), Some("gpt-6-sol".into())),
            ("c3".into(), Some("gpt-6-luna".into())),
        ]);
        let version: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(version, SCHEMA_VERSION);
        migrate(&pool).await.unwrap();
        let again: Vec<(String, Option<String>)> = sqlx::query_as("SELECT id,model FROM bots ORDER BY id").fetch_all(&pool).await.unwrap();
        assert_eq!(again, values);
        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// 版本戳記要在子模組 migrate 與漂移核對之後才蓋：主交易 commit 了、子模組才失敗，DB 不能已經是新版
    /// （否則回滾用的舊 binary 被版本閘擋住）。
    #[tokio::test]
    async fn a_failed_submodule_migrate_leaves_the_version_unstamped() {
        let dir = tmp_dir();
        let pool = sqlx::sqlite::SqlitePoolOptions::new().max_connections(1).connect(&format!("sqlite://{}?mode=rwc", dir.join("db.sqlite3").display())).await.unwrap();
        sqlx::query("CREATE TABLE hook_events_dedupe (x INTEGER)").execute(&pool).await.unwrap();
        assert!(migrate(&pool).await.is_err());
        let v: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(v, 0, "子模組沒 migrate 成功，版本戳記不能已經蓋上");
        sqlx::query("DROP TABLE hook_events_dedupe").execute(&pool).await.unwrap();
        migrate(&pool).await.unwrap();
        let v: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(v, SCHEMA_VERSION);
        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// #58：SCHEMA／additive ALTER 中途失敗要整批回滾，不能留下「有些表建了、有些沒有」的半套
    /// schema——不然重跑會在同一個位置一直卡住，中途也不該讓任何讀者看到不一致的畫面。
    #[tokio::test]
    async fn a_failed_schema_migration_rolls_back_instead_of_leaving_half_a_schema() {
        let dir = tmp_dir();
        let path = dir.join("db.sqlite3");
        let pool = sqlx::sqlite::SqlitePoolOptions::new()
            .max_connections(1)
            .connect(&format!("sqlite://{}?mode=rwc", path.display()))
            .await
            .unwrap();
        sqlx::query("CREATE TABLE runs_pane (x INTEGER)").execute(&pool).await.unwrap();

        let err = migrate(&pool).await.expect_err("撞到命名衝突要失敗，不能靜靜吞掉");
        assert!(err.to_string().contains("runs_pane"), "錯誤要指名是哪句 DDL：{err}");

        for table in ["projects", "bots", "runs"] {
            let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?")
                .bind(table)
                .fetch_one(&pool)
                .await
                .unwrap();
            assert_eq!(n, 0, "{table} 在失敗的這次呼叫裡新建，沒有 transaction 的話會留下來；有了就該跟著回滾");
        }
        let v: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(v, 0, "schema 沒套用成功，版本戳記要跟著回滾，不能宣稱已經是這個版本");

        sqlx::query("DROP TABLE runs_pane").execute(&pool).await.unwrap();
        migrate(&pool).await.expect("修好之後重跑要成功");
        let integrity: String = sqlx::query_scalar("PRAGMA integrity_check").fetch_one(&pool).await.unwrap();
        assert_eq!(integrity, "ok");
        let v: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(v, SCHEMA_VERSION, "這次真的套用成功了，版本戳記要跟著更新");

        let cols_before = columns(&pool, "bots").await;
        migrate(&pool).await.expect("再跑一次也要成功（可重入）");
        assert_eq!(columns(&pool, "bots").await, cols_before);

        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// issue #72：舊 binary 開到被更新版動過的 DB 要拒絕啟動，不能拿舊的欄位假設去讀一個看不懂
    /// 的資料庫——這是目前 `CREATE TABLE IF NOT EXISTS` 完全偵測不到的一種壞情況。
    #[tokio::test]
    async fn a_db_stamped_by_a_newer_binary_refuses_an_older_one() {
        let dir = tmp_dir();
        let path = dir.join("db.sqlite3");
        let pool = sqlx::sqlite::SqlitePoolOptions::new()
            .max_connections(1)
            .connect(&format!("sqlite://{}?mode=rwc", path.display()))
            .await
            .unwrap();
        migrate(&pool).await.unwrap();
        let future = SCHEMA_VERSION + 1;
        sqlx::query(&format!("PRAGMA user_version = {future}")).execute(&pool).await.unwrap();

        let err = migrate(&pool).await.expect_err("DB 比這顆 binary 認得的新，要拒絕啟動");
        assert!(err.to_string().contains(&future.to_string()) && err.to_string().contains(&SCHEMA_VERSION.to_string()), "錯誤要講清楚兩個版本號：{err}");

        let v: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(v, future);

        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// 回滾的真實情形：新版 binary 升了 schema（多一張舊 binary 不認得的表、版本號比較大）之後被換回舊 binary，
    /// 走的是真的 `open`（不是只呼叫 `migrate`）。舊 binary 要拒絕啟動，而且**一個位元組的資料都不能動**：
    /// 不能刪掉不認得的表、不能把版本號蓋回去、不能少任何一列——回滾的人還要靠這份 DB 往前修。
    #[tokio::test]
    async fn a_rolled_back_binary_opening_a_newer_db_refuses_and_changes_nothing() {
        let dir = tmp_dir();
        let path = dir.join("db.sqlite3");
        drop(open(&path).await.unwrap());
        let raw = sqlx::sqlite::SqlitePoolOptions::new().max_connections(1).connect(&format!("sqlite://{}?mode=rwc", path.display())).await.unwrap();
        let future = SCHEMA_VERSION + 2;
        sqlx::query("CREATE TABLE from_the_future (id INTEGER PRIMARY KEY, note TEXT)").execute(&raw).await.unwrap();
        sqlx::query("INSERT INTO from_the_future (note) VALUES ('only the new binary understands this')").execute(&raw).await.unwrap();
        sqlx::query(&format!("PRAGMA user_version = {future}")).execute(&raw).await.unwrap();
        let before: Vec<(String, String)> = sqlx::query_as("SELECT name, sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY name").fetch_all(&raw).await.unwrap();
        raw.close().await;

        for attempt in 0..2 {
            let err = open(&path).await.expect_err("舊 binary 開比它新的 DB 要拒絕啟動");
            let msg = format!("{err:#}");
            assert!(msg.contains(&future.to_string()) && msg.contains(&SCHEMA_VERSION.to_string()), "第 {attempt} 次：要講清楚兩個版本號：{msg}");
        }

        let raw = sqlx::sqlite::SqlitePoolOptions::new().max_connections(1).connect(&format!("sqlite://{}", path.display())).await.unwrap();
        let after: Vec<(String, String)> = sqlx::query_as("SELECT name, sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY name").fetch_all(&raw).await.unwrap();
        assert_eq!(before, after, "拒絕啟動不能動任何 schema 物件（含不認得的表、trigger）");
        let v: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&raw).await.unwrap();
        assert_eq!(v, future, "版本號要留著，往前修的那顆才認得");
        let notes: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM from_the_future").fetch_one(&raw).await.unwrap();
        assert_eq!(notes, 1, "新版寫的資料一列都不能少");
        raw.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// 版本號功能上線前建立的舊資料庫（`user_version` 從沒被設過，SQLite 預設 0）一樣要能升上來，
    /// 而且升級之後可重入：同一版重跑版本號不變、不報錯（issue #72 驗收項）。
    #[tokio::test]
    async fn an_old_unversioned_db_upgrades_and_stays_reentrant() {
        let dir = tmp_dir();
        let path = dir.join("db.sqlite3");
        let pool = sqlx::sqlite::SqlitePoolOptions::new()
            .max_connections(1)
            .connect(&format!("sqlite://{}?mode=rwc", path.display()))
            .await
            .unwrap();
        let before: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(before, 0, "全新檔案／版本號功能上線前的舊 DB，SQLite 預設就是 0");

        migrate(&pool).await.unwrap();
        let after: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(after, SCHEMA_VERSION);

        migrate(&pool).await.expect("同一版重跑不該失敗");
        let again: i64 = sqlx::query_scalar("PRAGMA user_version").fetch_one(&pool).await.unwrap();
        assert_eq!(again, SCHEMA_VERSION);

        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[tokio::test]
    async fn conversation_id_is_race_safe() {
        let dir = tmp_dir();
        let pool = open(&dir.join("conversation-race.sqlite3")).await.unwrap();
        sqlx::query("INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/tmp/p','p',?)")
            .bind(now())
            .execute(&pool)
            .await
            .unwrap();
        sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','bot','claude','tok',?)")
            .bind(now())
            .execute(&pool)
            .await
            .unwrap();

        let mut calls = tokio::task::JoinSet::new();
        for _ in 0..20 {
            let pool = pool.clone();
            calls.spawn(async move { conversation_id(&pool, "b1").await });
        }

        let mut ids = Vec::new();
        while let Some(result) = calls.join_next().await {
            ids.push(result.unwrap().unwrap());
        }
        assert_eq!(ids.len(), 20);
        assert!(ids.iter().all(|id| id == &ids[0]));

        let count: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM conversations WHERE bot_id = 'b1'")
            .fetch_one(&pool)
            .await
            .unwrap();
        assert_eq!(count, 1);

        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// issue #461：同一毫秒的兩個 run，要接回的是**後寫進去的那一個**。
    ///
    /// `started_at` 只到毫秒（`now()`），而一顆 bot 快速重啟（stop 完馬上 start，
    /// `restart?resume=native` 就是這條路）會讓兩個 run 擠進同一毫秒。
    /// 那時 ULID 的亂數段不保證遞增，所以 `id` 的字典序跟寫入順序可能相反——
    /// 這裡故意把**後寫的那一筆給比較小的 id**，把那個情況釘死。
    ///
    /// 挑錯的後果不是少接回一次，是 `--resume` 進另一段對話，之後訊息都落在那段裡。
    #[tokio::test]
    async fn two_runs_in_the_same_millisecond_resume_the_one_written_last() {
        let dir = tmp_dir();
        let pool = open(&dir.join("samems.sqlite3")).await.unwrap();
        let at = now();
        sqlx::query("INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/tmp/p','p',?)")
            .bind(&at).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','pm','claude','tok',?)")
            .bind(&at).execute(&pool).await.unwrap();

        let same = "2026-09-07T05:00:00.123Z";
        for (id, native) in [("r-zzz", "native-earlier"), ("r-aaa", "native-latest")] {
            sqlx::query(
                "INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at)
                 VALUES (?, 'b1', 'exited', 'unknown', ?, '/tmp/t.jsonl', ?, ?)",
            )
            .bind(id).bind(native).bind(same).bind(same)
            .execute(&pool).await.unwrap();
        }

        let got = last_native_session(&pool, "b1").await.unwrap().map(|(sid, _)| sid);
        assert_eq!(got.as_deref(), Some("native-latest"), "同毫秒時要接回後寫進去的那一個 run");
        assert_eq!(last_native_session_id(&pool, "b1").await.unwrap().as_deref(), Some("native-latest"));

        let by_id: Option<String> = sqlx::query_scalar(
            "SELECT native_session_id FROM runs WHERE bot_id='b1' AND native_session_id IS NOT NULL
              ORDER BY started_at DESC, id DESC LIMIT 1",
        )
        .fetch_optional(&pool).await.unwrap();
        assert_eq!(by_id.as_deref(), Some("native-earlier"), "舊寫法（id DESC）挑到的正是錯的那一段");
        assert_ne!(by_id, got, "兩種寫法在這份資料上必須不同，否則這條測試證明不了任何事");

        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// Active runs and ended runs without an id must not steal the continuation slot.
    #[tokio::test]
    async fn last_native_session_id_uses_the_latest_ended_run() {
        let dir = tmp_dir();
        let pool = open(&dir.join("sessions.sqlite3")).await.unwrap();
        let at = now();
        sqlx::query("INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/tmp/p','p',?)")
            .bind(&at)
            .execute(&pool)
            .await
            .unwrap();
        sqlx::query("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','pm','claude','tok',?)")
            .bind(&at)
            .execute(&pool)
            .await
            .unwrap();
        for (id, state, native, started, ended) in [
            ("r-old", "stopped", Some("native-old"), "2026-09-07T00:00:00Z", Some("2026-09-07T00:01:00Z")),
            ("r-active", "running", Some("native-active"), "2026-09-07T02:00:00Z", None),
            ("r-new", "exited", Some("native-new"), "2026-09-07T03:00:00Z", Some("2026-09-07T03:01:00Z")),
            ("r-no-id", "stopped", None, "2026-09-07T04:00:00Z", Some("2026-09-07T04:01:00Z")),
        ] {
            sqlx::query(
                "INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at, ended_at)
                 VALUES (?,?, 'stopped', 'unknown', ?, ?, ?)",
            )
            .bind(id)
            .bind("b1")
            .bind(native)
            .bind(started)
            .bind(ended)
            .execute(&pool)
            .await
            .unwrap();
            if state != "stopped" {
                sqlx::query("UPDATE runs SET state=? WHERE id=?").bind(state).bind(id).execute(&pool).await.unwrap();
            }
        }
        assert_eq!(last_native_session_id(&pool, "b1").await.unwrap().as_deref(), Some("native-new"));
        assert_eq!(last_native_session_id(&pool, "missing").await.unwrap(), None);
        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// See `quota_claude::should_probe_identity`.
    #[tokio::test]
    async fn live_identities_are_per_host_and_only_count_active_runs() {
        let dir = tmp_dir();
        let pool = open(&dir.join("live.sqlite3")).await.unwrap();
        for (id, host) in [("pl", "local"), ("pm", "mac_builder")] {
            sqlx::query("INSERT INTO projects (id, path, label, host, created_at) VALUES (?,?,?,?,?)")
                .bind(id).bind(format!("/tmp/{id}")).bind(id).bind(host).bind(now())
                .execute(&pool).await.unwrap();
        }
        let bots = [
            ("b1", "pm", "cc1", "running"),
            ("b2", "pm", "cc2", "stopped"),
            ("b3", "pl", "cc3", "running"),
            ("b4", "pm", "", "running"),
            ("b5", "pm", "cc4", "starting"),
        ];
        for (b, p, ident, state) in bots {
            sqlx::query(
                "INSERT INTO bots (id, project_id, name, kind, hook_token, identity, created_at) VALUES (?,?,?,'claude','tok',?,?)",
            )
            .bind(b).bind(p).bind(b).bind(ident).bind(now())
            .execute(&pool).await.unwrap();
            sqlx::query("INSERT INTO runs (id, bot_id, state, started_at) VALUES (?,?,?,?)")
                .bind(format!("r{b}")).bind(b).bind(state).bind(now())
                .execute(&pool).await.unwrap();
        }
        let live = live_identities_on_host(&pool, "mac_builder").await.unwrap();
        assert_eq!(live, ["cc1".to_string(), "cc4".to_string()].into_iter().collect());
        assert_eq!(live_identities_on_host(&pool, "local").await.unwrap(), ["cc3".to_string()].into_iter().collect());

        sqlx::query("UPDATE bots SET deleted_at = ? WHERE id = 'b1'").bind(now()).execute(&pool).await.unwrap();
        assert_eq!(live_identities_on_host(&pool, "mac_builder").await.unwrap(), ["cc4".to_string()].into_iter().collect());

        pool.close().await;
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// #1653：以 run 找回合的查詢要走 `turns_run_time`：不掃 turns，`ORDER BY created_at DESC, rowid DESC` 直接照索引順序讀、
    /// 不開 temp b-tree；在飛的那一筆照舊走 partial 的 `turns_one_in_flight`。每一句都是正式程式碼裡那一句的形狀
    /// （註解指出處），改了索引或查詢寫法讓它退回全表掃就在這裡紅。查詢計畫是決定性的，不靠計時。
    #[tokio::test]
    async fn turns_looked_up_by_run_walk_the_run_time_index() {
        let pool = SqlitePoolOptions::new().max_connections(1).connect("sqlite::memory:").await.unwrap();
        apply_migrations(&pool).await.unwrap();
        for (name, sql, want) in [
            (
                "last_turn_of_run",
                "SELECT * FROM turns WHERE run_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1",
                "SEARCH turns USING INDEX turns_run_time (run_id=?)",
            ),
            (
                "fallback_of_run",
                "SELECT * FROM turns WHERE run_id=? AND status='completed_fallback' AND native_turn_id IS NULL AND completed_at > ? \
                 ORDER BY created_at DESC, rowid DESC LIMIT 1",
                "SEARCH turns USING INDEX turns_run_time (run_id=?)",
            ),
            (
                "newer_turn_in_run",
                "SELECT 1 FROM turns n WHERE n.run_id = ? AND n.id <> ? AND n.created_at > ? AND n.status <> 'queued'",
                "SEARCH n USING INDEX turns_run_time (run_id=? AND created_at>?)",
            ),
            ("count_of_run", "SELECT COUNT(*) FROM turns WHERE run_id = ?", "SEARCH turns USING COVERING INDEX turns_run_time (run_id=?)"),
            (
                "in_flight_of_run",
                "SELECT * FROM turns WHERE run_id = ? AND status = 'in_flight'",
                "SEARCH turns USING INDEX turns_one_in_flight (run_id=?)",
            ),
        ] {
            let plan: Vec<(i64, i64, i64, String)> = sqlx::query_as(&format!("EXPLAIN QUERY PLAN {sql}")).fetch_all(&pool).await.unwrap();
            let details: Vec<&str> = plan.iter().map(|r| r.3.as_str()).collect();
            assert!(details.iter().any(|d| *d == want), "{name}: want `{want}` in {details:#?}");
            assert!(!details.iter().any(|d| d.starts_with("SCAN")), "{name} must not scan turns: {details:#?}");
            assert!(!details.iter().any(|d| d.contains("TEMP B-TREE")), "{name} must read the index in order: {details:#?}");
        }
    }

    /// issue #1773：daemon 重啟後，還沒結束的遠端 run 改記這台主機目前的目標指紋（舊的連線世代對不上了）；
    /// 結束了的 run、別台主機的 run 一個欄位都不動。
    #[tokio::test]
    async fn rebase_moves_only_the_active_runs_of_that_host() {
        let dir = tmp_dir();
        let pool = open(&dir.join("t.sqlite3")).await.unwrap();
        sqlx::query("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)").bind(now()).execute(&pool).await.unwrap();
        for bot in ["b", "c"] {
            sqlx::query("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p',?,'claude','t',?)")
                .bind(bot)
                .bind(bot)
                .bind(now())
                .execute(&pool)
                .await
                .unwrap();
        }
        let gen = 16_777_216_i64;
        for (id, bot, state, host) in [("act", "b", "running", "mac_builder"), ("done", "b", "exited", "mac_builder"), ("other", "c", "running", "other")] {
            sqlx::query("INSERT INTO runs (id,bot_id,state,started_at,host,host_generation) VALUES (?,?,?,?,?,?)")
                .bind(id)
                .bind(bot)
                .bind(state)
                .bind(now())
                .bind(host)
                .bind(gen)
                .execute(&pool)
                .await
                .unwrap();
        }

        assert_eq!(rebase_active_run_host_epoch(&pool, "mac_builder", 42).await.unwrap(), 1);
        assert_eq!(run_host_generation(&pool, "act").await.unwrap(), Some(42));
        assert_eq!(run_host_generation(&pool, "done").await.unwrap(), Some(gen), "結束了的 run 不改");
        assert_eq!(run_host_generation(&pool, "other").await.unwrap(), Some(gen), "別台主機的 run 不改");

        pool.close().await;
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// Versions through 74 contained mission tables. Reconstruct them only in historical fixtures.
    /// SCHEMA 112（agy 產圖收集）才有的表：歷史 fixture 不該帶著它們。
    async fn drop_agy_image_tables(conn: &mut sqlx::SqliteConnection) {
        sqlx::query("DROP TABLE IF EXISTS agy_images").execute(&mut *conn).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS agy_image_marks").execute(&mut *conn).await.unwrap();
    }

    async fn restore_legacy_mission_schema(conn: &mut sqlx::SqliteConnection) {
        drop_agy_image_tables(&mut *conn).await;
        for stmt in include_str!("db/legacy_mission.sql").split(";\n").map(str::trim).filter(|s| !s.is_empty()) {
            sqlx::query(stmt).execute(&mut *conn).await.unwrap();
        }
    }

    /// 造一個全新的歷史 schema fixture（67 或 68）；從來不碰正式 DB 或複本，由呼叫端在測完後刪掉整個目錄。
    /// - 67：移除 #748 的 `runs.codex_instant_interrupt`（67 還沒有這一欄）。
    /// - 68：保留它，舊 run 記 1，驗證升到 69 不會丟掉、也不會改寫它。
    /// 兩者都移除 #1944 B 的 api_bot 表，並把 `bots.kind` CHECK 還原成四種（agy 之前不含 claude-api）。
    /// 最後以該版本的歷史 pin 核對，確定真的是那個版本的 schema，而不只是版本號。
    /// 試跑（v86）之前的排程表：去掉 `schedule_dry_run_requests`，`source` 的 CHECK 還原成沒有 'dry_run'。
    /// `turns`／`messages` 的 partial index（SCHEMA 111、112 才有）：歷史 fixture 不該帶著它們。
    async fn drop_turn_lane_indexes(conn: &mut sqlx::SqliteConnection) {
        sqlx::query("DROP INDEX IF EXISTS turns_queued_lane").execute(&mut *conn).await.unwrap();
        sqlx::query("DROP INDEX IF EXISTS turns_active_status").execute(&mut *conn).await.unwrap();
        sqlx::query("DROP INDEX IF EXISTS turns_keep_warm").execute(&mut *conn).await.unwrap();
        sqlx::query("DROP INDEX IF EXISTS messages_system_conv").execute(&mut *conn).await.unwrap();
    }

    async fn drop_claude_idle_receipt_schema(conn: &mut sqlx::SqliteConnection) {
        for sql in [
            "DROP TRIGGER claude_idle_receipt_on_work",
            "DROP TABLE claude_idle_receipts",
            "DROP INDEX turns_claude_submit_event",
            "ALTER TABLE turns DROP COLUMN claude_submit_event_id",
            "ALTER TABLE turns DROP COLUMN agy_not_idle_at",
        ] {
            sqlx::query(sql).execute(&mut *conn).await.unwrap();
        }
    }

    async fn drop_dry_run_schema(conn: &mut sqlx::SqliteConnection) {
        sqlx::query("DROP TABLE schedule_dry_run_requests").execute(&mut *conn).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS kind_prefs").execute(&mut *conn).await.unwrap();
        let sql: String = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE name='schedule_occurrences'").fetch_one(&mut *conn).await.unwrap();
        let old = sql.replace("CHECK (source IN ('scheduled','manual','dry_run'))", "CHECK (source IN ('scheduled','manual'))");
        assert_ne!(sql, old);
        sqlx::query("PRAGMA writable_schema=ON").execute(&mut *conn).await.unwrap();
        sqlx::query("UPDATE sqlite_master SET sql=?WHERE name='schedule_occurrences'").bind(old).execute(&mut *conn).await.unwrap();
        let schema_version: i64 = sqlx::query_scalar("PRAGMA schema_version").fetch_one(&mut *conn).await.unwrap();
        sqlx::query(&format!("PRAGMA schema_version={}", schema_version + 1)).execute(&mut *conn).await.unwrap();
        sqlx::query("PRAGMA writable_schema=OFF").execute(&mut *conn).await.unwrap();
    }

/// #2269 之前的遠端已刪 bot 記號表（`bot_id` 單一主鍵）與它的兩個搬家／刪專案 trigger：v119 以前的 fixture 要的就是這個樣子。
async fn restore_pre_2269_remote_purge(conn: &mut sqlx::SqliteConnection) {
    sqlx::query("DROP TRIGGER IF EXISTS remote_bot_dir_purge_owed_on_bot_delete").execute(&mut *conn).await.unwrap();
    sqlx::query("DROP TABLE IF EXISTS remote_bot_dir_purges").execute(&mut *conn).await.unwrap();
    sqlx::query("CREATE TABLE IF NOT EXISTS remote_bot_dir_purges (
           bot_id TEXT PRIMARY KEY,
           host TEXT NOT NULL,
           purged_at TEXT,
           attempts INTEGER NOT NULL DEFAULT 0,
           last_error TEXT,
           next_attempt_at TEXT,
           updated_at TEXT NOT NULL
         )").execute(&mut *conn).await.unwrap();
    sqlx::query("CREATE TRIGGER remote_bot_dir_purge_owed_on_host_move AFTER UPDATE OF host ON projects
  WHEN OLD.host IS NOT NEW.host AND OLD.host <> 'local'
BEGIN
  INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at)
  SELECT b.id, OLD.host, NULL, 0, NULL, NULL, strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
    FROM bots b
   WHERE b.project_id = NEW.id AND b.deleted_at IS NOT NULL
     AND NOT EXISTS (SELECT 1 FROM remote_bot_dir_purges r WHERE r.bot_id = b.id);
END").execute(&mut *conn).await.unwrap();
    sqlx::query("CREATE TRIGGER remote_bot_dir_purge_owed_on_project_delete AFTER UPDATE OF deleted_at ON projects
  WHEN OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL AND NEW.host <> 'local'
BEGIN
  INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, attempts, last_error, next_attempt_at, updated_at)
  SELECT b.id, NEW.host, NULL, 0, NULL, NULL, strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
    FROM bots b
   WHERE b.project_id = NEW.id AND b.deleted_at IS NOT NULL
     AND NOT EXISTS (SELECT 1 FROM remote_bot_dir_purges r WHERE r.bot_id = b.id);
END").execute(&mut *conn).await.unwrap();
}

    async fn nr1944_fixture(path: &Path, version: i64) {
        use std::os::unix::fs::PermissionsExt;
        assert!(version == 67 || version == 68, "fixture 只造 67 或 68");
        std::fs::set_permissions(path.parent().unwrap(), std::fs::Permissions::from_mode(0o700)).unwrap();
        let pool = open(path).await.unwrap();
        let mut tx = begin_write(&pool).await.unwrap();
        restore_legacy_mission_schema(&mut tx).await;
        drop_claude_idle_receipt_schema(&mut tx).await;
        sqlx::query("CREATE TABLE project_group_reads (project_id TEXT PRIMARY KEY, read_at TEXT NOT NULL, message_id TEXT NOT NULL DEFAULT '')").execute(&mut *tx).await.unwrap();
        for trigger in ["child_credential_run_closed", "child_credential_bot_unlinked", "child_credential_bot_deleted", "child_credential_run_deleted"] {
            sqlx::query(&format!("DROP TRIGGER {trigger}")).execute(&mut *tx).await.unwrap();
        }
        sqlx::query("DROP TABLE child_credentials").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE relay_requests").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE pane_aliases").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE bot_base_snapshots").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS agy_conversation_copies").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS agy_kickstarts").execute(&mut *tx).await.unwrap();
        sqlx::query("ALTER TABLE identity_prefs DROP COLUMN agy_kickstart_disabled").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE voice_transcription_requests").execute(&mut *tx).await.unwrap();
        for (table, col) in [("projects", "mode"), ("projects", "executor_pool_json"), ("projects", "role_policy_json"), ("projects", "deputy_bot_id"), ("projects", "deputy_after_sec"), ("projects", "executor_grants_json"), ("projects", "specialist_dispatch"), ("messages", "relay_auth"), ("bots", "role"), ("bots", "manager_use"), ("bots", "track"), ("bots", "runtime_override_json"), ("bots", "deleted_cfg_json"), ("turns", "cache_ttl_secs"), ("runs", "cli_version"), ("runs", "policy_rev"), ("runs", "runtime_role_policy"), ("runs", "daemon_url_injected")] {
            sqlx::query(&format!("ALTER TABLE {table} DROP COLUMN {col}")).execute(&mut *tx).await.unwrap();
        }
        sqlx::query("DROP TABLE child_done_sources").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE child_done_state").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS api_bot_rejected_responses").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS bot_update_restart").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS cli_update_chains").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS cli_update_chain_members").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS lineage_claims").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS lineage_sessions").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS ledger_events").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS ledger_items").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE api_bot_join_receipts").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE api_bot_attempts").execute(&mut *tx).await.unwrap();
        drop_turn_lane_indexes(&mut *tx).await;
        sqlx::query("DROP TABLE api_bot_sessions").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TRIGGER schedule_retry_deadline").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP INDEX schedule_occ_turn").execute(&mut *tx).await.unwrap();
        sqlx::query("DROP TABLE schedule_attempts").execute(&mut *tx).await.unwrap();
        for (table, col) in [("schedule_occurrences", "runner_json"), ("schedule_occurrences", "first_started_at"), ("schedule_occurrences", "attempt_started_at"), ("schedule_occurrences", "slot_label"), ("schedule_occurrences", "next_retry_at"), ("schedule_occurrences", "attempt_no"), ("schedule_occurrences", "reply_message_id"), ("schedule_occurrences", "outcome_summary"), ("schedule_occurrences", "outcome"), ("schedules", "code_no"), ("schedules", "from_base"), ("schedules", "retry_deadline_mins"), ("schedules", "retry_interval_mins"), ("schedules", "retry_count")] {
            sqlx::query(&format!("ALTER TABLE {table} DROP COLUMN {col}")).execute(&mut *tx).await.unwrap();
        }
        sqlx::query("ALTER TABLE turns DROP COLUMN stop_reason").execute(&mut *tx).await.unwrap();
        sqlx::query("ALTER TABLE messages DROP COLUMN reply_quote_json").execute(&mut *tx).await.unwrap();
        sqlx::query("ALTER TABLE runs DROP COLUMN agy_send_now").execute(&mut *tx).await.unwrap();
        drop_dry_run_schema(&mut *tx).await;
        if version == 67 {
            sqlx::query("ALTER TABLE runs DROP COLUMN codex_instant_interrupt").execute(&mut *tx).await.unwrap();
        }
        let sql: String = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE name='bots'").fetch_one(&mut *tx).await.unwrap();
        let old = sql.replace("CHECK (kind IN ('claude','codex','grok','agy','muse','claude-api','openai-api'))", "CHECK (kind IN ('claude','codex','grok','agy'))");
        assert_ne!(sql, old);
        sqlx::query("PRAGMA writable_schema=ON").execute(&mut *tx).await.unwrap();
        sqlx::query("UPDATE sqlite_master SET sql=?WHERE name='bots'").bind(old).execute(&mut *tx).await.unwrap();
        let schema_version: i64 = sqlx::query_scalar("PRAGMA schema_version").fetch_one(&mut *tx).await.unwrap();
        sqlx::query(&format!("PRAGMA schema_version={}", schema_version + 1)).execute(&mut *tx).await.unwrap();
        sqlx::query("PRAGMA writable_schema=OFF").execute(&mut *tx).await.unwrap();
        sqlx::query(&format!("PRAGMA user_version={version}")).execute(&mut *tx).await.unwrap();
        restore_pre_2269_remote_purge(&mut *tx).await;
        tx.commit().await.unwrap();
        pool.close().await;
        let raw = SqlitePoolOptions::new().max_connections(1).connect_with(SqliteConnectOptions::new().filename(path).foreign_keys(true)).await.unwrap();
        assert_eq!(
            schema_guard::fingerprint(&schema_guard::read_objects(&raw).await.unwrap()),
            pinned(version),
            "fixture must genuinely have the v{version} schema, not just its version number"
        );
        sqlx::query("INSERT INTO projects(id,path,label,created_at)VALUES('old-p','/fixture','old',?)").bind(now()).execute(&raw).await.unwrap();
        sqlx::query("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at)VALUES('old-b','old-p','old','agy','fixture',?)").bind(now()).execute(&raw).await.unwrap();
        if version == 68 {
            sqlx::query("INSERT INTO runs(id,bot_id,state,started_at,codex_instant_interrupt)VALUES('old-r','old-b','stopped',?,1)").bind(now()).execute(&raw).await.unwrap();
        } else {
            sqlx::query("INSERT INTO runs(id,bot_id,state,started_at)VALUES('old-r','old-b','stopped',?)").bind(now()).execute(&raw).await.unwrap();
        }
        sqlx::query("INSERT INTO conversations(id,bot_id,created_at)VALUES('old-c','old-b',?)").bind(now()).execute(&raw).await.unwrap();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,created_at)VALUES('old-t','old-c','old-r','web','completed',?)").bind(now()).execute(&raw).await.unwrap();
        raw.close().await;
    }

    /// 歷史 pin（`SCHEMA_HISTORY`）的指紋，依版本號取。
    fn pinned(version: i64) -> &'static str {
        SCHEMA_HISTORY.iter().find(|(v, _)| *v == version).unwrap().1
    }

    /// 真 `.bak` 還原：升版前把已關閉的整個 DB 檔複製成 `.bak`，升到目前版本後，核對 integrity／FK／pin，
    /// 再把 `.bak` 整檔覆蓋回去，必須逐位元組相同，且以原版本開得起來、pin 仍是原來的。
    /// 所有檔案都在 `tmp_dir()`（測完刪除）；`.bak` 由 RAII 在結束或 panic 時刪除，永遠不碰正式 DB 或複本。
    async fn assert_upgrade_and_backup_roundtrip(version: i64) {
        let dir = tmp_dir();
        let path = dir.join("fixture.sqlite3");
        let backup = dir.join("fixture.bak");
        nr1944_fixture(&path, version).await;
        struct Backup(std::path::PathBuf);
        impl Drop for Backup {
            fn drop(&mut self) {
                let _ = std::fs::remove_file(&self.0);
            }
        }
        let _backup_cleanup = Backup(backup.clone());
        std::fs::copy(&path, &backup).unwrap();
        let original = std::fs::read(&backup).unwrap();

        let pool = open(&path).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_, i64>("PRAGMA user_version").fetch_one(&pool).await.unwrap(), SCHEMA_VERSION);
        assert_eq!(sqlx::query_scalar::<_, i64>("SELECT COUNT(*) FROM sqlite_master WHERE name IN ('missions', 'mission_events')").fetch_one(&pool).await.unwrap(), 0);
        for (table, id) in [("bots", "old-b"), ("runs", "old-r"), ("turns", "old-t")] {
            assert_eq!(sqlx::query_scalar::<_, i64>(&format!("SELECT COUNT(*) FROM {table} WHERE id=?")).bind(id).fetch_one(&pool).await.unwrap(), 1);
        }
        let codex: Option<i64> = sqlx::query_scalar("SELECT codex_instant_interrupt FROM runs WHERE id='old-r'").fetch_one(&pool).await.unwrap();
        assert_eq!(codex, if version == 68 { Some(1) } else { None }, "舊列的 codex_instant_interrupt 升版後保留");
        sqlx::query("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at)VALUES('api-fixture','old-p','api','claude-api','fixture',?)").bind(now()).execute(&pool).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_, String>("PRAGMA integrity_check").fetch_one(&pool).await.unwrap(), "ok");
        assert!(sqlx::query("PRAGMA foreign_key_check").fetch_all(&pool).await.unwrap().is_empty());
        crate::runners::am_base_tests::check_drift(&pool).await.unwrap();
        pool.close().await;
        let again = open(&path).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_, i64>("SELECT COUNT(*) FROM bots").fetch_one(&again).await.unwrap(), 2);
        let checkpoint: (i64, i64, i64) = sqlx::query_as("PRAGMA wal_checkpoint(TRUNCATE)").fetch_one(&again).await.unwrap();
        assert_eq!(checkpoint, (0, 0, 0), "restore requires a complete WAL checkpoint");
        again.close().await;
        for suffix in ["-wal", "-shm"] {
            let sidecar = path.with_file_name(format!("fixture.sqlite3{suffix}"));
            match std::fs::remove_file(&sidecar) {
                Ok(()) => {},
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => {},
                Err(error) => panic!("cannot remove synthetic restore sidecar: {error}"),
            }
            assert!(!sidecar.exists(), "old sidecars cannot accompany the backup");
        }
        std::fs::copy(&backup, &path).unwrap();
        assert_eq!(std::fs::read(&path).unwrap(), original, "還原的必須是升版前的完整映像");
        std::fs::remove_file(&backup).unwrap();
        let restored = SqlitePoolOptions::new().max_connections(1).connect_with(SqliteConnectOptions::new().filename(&path).foreign_keys(true)).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_, i64>("PRAGMA user_version").fetch_one(&restored).await.unwrap(), version);
        assert_eq!(sqlx::query_scalar::<_, String>("PRAGMA integrity_check").fetch_one(&restored).await.unwrap(), "ok");
        assert!(sqlx::query("PRAGMA foreign_key_check").fetch_all(&restored).await.unwrap().is_empty());
        assert_eq!(schema_guard::fingerprint(&schema_guard::read_objects(&restored).await.unwrap()), pinned(version));
        assert!(sqlx::query("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at)VALUES('bad','old-p','bad','claude-api','fixture',?)").bind(now()).execute(&restored).await.is_err());
        restored.close().await;
        std::fs::remove_dir_all(dir).unwrap();
    }

    #[tokio::test]
    async fn nr1944_v67_upgrade_keeps_data_and_fk_and_backup_restores_the_complete_old_image() {
        assert_upgrade_and_backup_roundtrip(67).await;
    }

    #[tokio::test]
    async fn nr1944_v68_upgrade_keeps_codex_interrupt_flag_and_backup_restores_the_complete_old_image() {
        assert_upgrade_and_backup_roundtrip(68).await;
    }

    #[tokio::test]
    async fn nr1944_unknown_kind_check_rolls_back_the_new_tables_and_preserves_old_rows() {
        let dir=tmp_dir();let path=dir.join("fixture.sqlite3");nr1944_fixture(&path, 67).await;
        let raw=SqlitePoolOptions::new().max_connections(1).connect_with(SqliteConnectOptions::new().filename(&path)).await.unwrap();
        let mut tx=begin_write(&raw).await.unwrap();
        let sql:String=sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE name='bots'").fetch_one(&mut *tx).await.unwrap();
        sqlx::query("PRAGMA writable_schema=ON").execute(&mut *tx).await.unwrap();
        sqlx::query("UPDATE sqlite_master SET sql=?WHERE name='bots'").bind(sql.replace("'agy'))","'agy','unexpected'))")).execute(&mut *tx).await.unwrap();
        let version:i64=sqlx::query_scalar("PRAGMA schema_version").fetch_one(&mut *tx).await.unwrap();
        sqlx::query(&format!("PRAGMA schema_version={}",version+1)).execute(&mut *tx).await.unwrap();
        sqlx::query("PRAGMA writable_schema=OFF").execute(&mut *tx).await.unwrap();tx.commit().await.unwrap();raw.close().await;
        assert!(open(&path).await.is_err());
        let raw=SqlitePoolOptions::new().max_connections(1).connect_with(SqliteConnectOptions::new().filename(&path)).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_,i64>("PRAGMA user_version").fetch_one(&raw).await.unwrap(),67);
        assert_eq!(sqlx::query_scalar::<_,i64>("SELECT COUNT(*)FROM sqlite_master WHERE name IN('api_bot_sessions','api_bot_attempts','api_bot_join_receipts','api_bot_rejected_responses')").fetch_one(&raw).await.unwrap(),0);
        assert_eq!(sqlx::query_scalar::<_,i64>("SELECT COUNT(*)FROM bots WHERE id='old-b'").fetch_one(&raw).await.unwrap(),1);
        assert_eq!(sqlx::query_scalar::<_,i64>("PRAGMA writable_schema").fetch_one(&raw).await.unwrap(),0);
        raw.close().await;std::fs::remove_dir_all(dir).unwrap();
    }

    #[tokio::test]
    async fn nr1944_v69_receipt_additive_upgrade_backup_fence_and_private_rows() {
        let dir=tmp_dir(); let path=dir.join("receipt.sqlite3"); let backup=dir.join("receipt.bak");
        let pool=open(&path).await.unwrap();
        {
            let mut conn = pool.acquire().await.unwrap();
            restore_legacy_mission_schema(&mut conn).await;
            drop_claude_idle_receipt_schema(&mut conn).await;
        }
        sqlx::query("CREATE TABLE project_group_reads (project_id TEXT PRIMARY KEY, read_at TEXT NOT NULL, message_id TEXT NOT NULL DEFAULT '')").execute(&pool).await.unwrap();
        for trigger in ["child_credential_run_closed", "child_credential_bot_unlinked", "child_credential_bot_deleted", "child_credential_run_deleted"] {
            sqlx::query(&format!("DROP TRIGGER {trigger}")).execute(&pool).await.unwrap();
        }
        sqlx::query("DROP TABLE child_credentials").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE relay_requests").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE pane_aliases").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE bot_base_snapshots").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS agy_conversation_copies").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS agy_kickstarts").execute(&pool).await.unwrap();
        sqlx::query("ALTER TABLE identity_prefs DROP COLUMN agy_kickstart_disabled").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE voice_transcription_requests").execute(&pool).await.unwrap();
        for (table, col) in [("projects", "mode"), ("projects", "executor_pool_json"), ("projects", "role_policy_json"), ("projects", "deputy_bot_id"), ("projects", "deputy_after_sec"), ("projects", "executor_grants_json"), ("projects", "specialist_dispatch"), ("messages", "relay_auth"), ("bots", "role"), ("bots", "manager_use"), ("bots", "track"), ("bots", "runtime_override_json"), ("bots", "deleted_cfg_json"), ("turns", "cache_ttl_secs"), ("runs", "cli_version"), ("runs", "policy_rev"), ("runs", "runtime_role_policy"), ("runs", "daemon_url_injected")] {
            sqlx::query(&format!("ALTER TABLE {table} DROP COLUMN {col}")).execute(&pool).await.unwrap();
        }
        sqlx::query("DROP TABLE child_done_sources").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE child_done_state").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS api_bot_rejected_responses").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS bot_update_restart").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS cli_update_chains").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS cli_update_chain_members").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS lineage_claims").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS lineage_sessions").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS ledger_events").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE IF EXISTS ledger_items").execute(&pool).await.unwrap();
        for sql in ["DROP TRIGGER api_bot_attempts_provider_immutable", "DROP INDEX api_bot_attempts_provider_created", "ALTER TABLE api_bot_attempts DROP COLUMN provider", "ALTER TABLE api_bot_attempts DROP COLUMN service_tier"] {
            sqlx::query(sql).execute(&pool).await.unwrap();
        }
        sqlx::query("DROP TABLE api_bot_join_receipts").execute(&pool).await.unwrap();
        sqlx::query("DROP TRIGGER schedule_retry_deadline").execute(&pool).await.unwrap();
        sqlx::query("DROP INDEX schedule_occ_turn").execute(&pool).await.unwrap();
        sqlx::query("DROP TABLE schedule_attempts").execute(&pool).await.unwrap();
        for (table, col) in [("schedule_occurrences", "runner_json"), ("schedule_occurrences", "first_started_at"), ("schedule_occurrences", "attempt_started_at"), ("schedule_occurrences", "slot_label"), ("schedule_occurrences", "next_retry_at"), ("schedule_occurrences", "attempt_no"), ("schedule_occurrences", "reply_message_id"), ("schedule_occurrences", "outcome_summary"), ("schedule_occurrences", "outcome"), ("schedules", "code_no"), ("schedules", "from_base"), ("schedules", "retry_deadline_mins"), ("schedules", "retry_interval_mins"), ("schedules", "retry_count")] {
            sqlx::query(&format!("ALTER TABLE {table} DROP COLUMN {col}")).execute(&pool).await.unwrap();
        }
        sqlx::query("ALTER TABLE turns DROP COLUMN stop_reason").execute(&pool).await.unwrap();
        sqlx::query("ALTER TABLE messages DROP COLUMN reply_quote_json").execute(&pool).await.unwrap();
        sqlx::query("ALTER TABLE runs DROP COLUMN agy_send_now").execute(&pool).await.unwrap();
        drop_turn_lane_indexes(&mut *pool.acquire().await.unwrap()).await;
        drop_dry_run_schema(&mut *pool.acquire().await.unwrap()).await;
        {
            let mut conn = pool.acquire().await.unwrap();
            let sql: String = sqlx::query_scalar("SELECT sql FROM sqlite_master WHERE name='bots'").fetch_one(&mut *conn).await.unwrap();
            let old = sql.replace("CHECK (kind IN ('claude','codex','grok','agy','muse','claude-api','openai-api'))", "CHECK (kind IN ('claude','codex','grok','agy','claude-api'))");
            assert_ne!(sql, old);
            sqlx::query("PRAGMA writable_schema=ON").execute(&mut *conn).await.unwrap();
            sqlx::query("UPDATE sqlite_master SET sql=? WHERE name='bots'").bind(old).execute(&mut *conn).await.unwrap();
            let schema_version: i64 = sqlx::query_scalar("PRAGMA schema_version").fetch_one(&mut *conn).await.unwrap();
            sqlx::query(&format!("PRAGMA schema_version={}", schema_version + 1)).execute(&mut *conn).await.unwrap();
            sqlx::query("PRAGMA writable_schema=OFF").execute(&mut *conn).await.unwrap();
        }
        restore_pre_2269_remote_purge(&mut *pool.acquire().await.unwrap()).await;
        sqlx::query("PRAGMA user_version=69").execute(&pool).await.unwrap();
        assert_eq!(schema_guard::fingerprint(&schema_guard::read_objects(&pool).await.unwrap()),pinned(69));
        let now=now();
        sqlx::query("INSERT INTO projects(id,path,label,created_at)VALUES('rp','/synthetic','receipt',?)").bind(&now).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at)VALUES('rb','rp','receipt','claude-api','fake',?)").bind(&now).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO runs(id,bot_id,state,started_at)VALUES('rr','rb','running',?)").bind(&now).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO conversations(id,bot_id,created_at)VALUES('rc','rb',?)").bind(&now).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,created_at)VALUES('rt','rc','rr','web','in_flight',?)").bind(&now).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,checkpoint_json,created_at,updated_at,expires_at)VALUES('rs','rb','rr','rt',1,'{}',?,?,?)")
            .bind(&now).bind(&now).bind(iso_in(86400)).execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at)VALUES('ra','rs','rb','rr','rt',1,0,'hash','fast','unknown',123,'fixture',?)")
            .bind(&now).execute(&pool).await.unwrap();
        sqlx::query("VACUUM INTO ?").bind(backup.to_str().unwrap()).execute(&pool).await.unwrap();
        pool.close().await;
        struct Cleanup(std::path::PathBuf);
        impl Drop for Cleanup { fn drop(&mut self) {let _=std::fs::remove_dir_all(&self.0);} }
        let _cleanup=Cleanup(dir.clone());
        let bytes=std::fs::read(&backup).unwrap();
        assert_eq!(u32::from_be_bytes(bytes[60..64].try_into().unwrap()),69,"backup must itself contain the old version");
        let upgraded=open(&path).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_,i64>("PRAGMA user_version").fetch_one(&upgraded).await.unwrap(),SCHEMA_VERSION);
        assert_eq!(schema_guard::fingerprint(&schema_guard::read_objects(&upgraded).await.unwrap()),pinned(SCHEMA_VERSION));
        sqlx::query("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at)VALUES('ob','rp','openai','openai-api','fake',?)").bind(&now).execute(&upgraded).await.unwrap();
        assert!(sqlx::query("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at)VALUES('xb','rp','nope','gemini-api','fake',?)").bind(&now).execute(&upgraded).await.is_err());
        assert_eq!(sqlx::query_scalar::<_,String>("SELECT kind FROM bots WHERE id='rb'").fetch_one(&upgraded).await.unwrap(),"claude-api");
        sqlx::query("DELETE FROM bots WHERE id='ob'").execute(&upgraded).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_,i64>("SELECT count(*) FROM sqlite_master WHERE name IN('api_bot_join_receipts','api_bot_join_receipts_pending')").fetch_one(&upgraded).await.unwrap(),2);
        assert_eq!(sqlx::query_scalar::<_,i64>("SELECT count(*) FROM api_bot_join_receipts").fetch_one(&upgraded).await.unwrap(),0);
        migrate(&upgraded).await.unwrap();migrate(&upgraded).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_,String>("SELECT checkpoint_json FROM api_bot_sessions WHERE id='rs'").fetch_one(&upgraded).await.unwrap(),"{}");
        assert_eq!(sqlx::query_scalar::<_,i64>("SELECT reserved_microusd FROM api_bot_attempts WHERE id='ra'").fetch_one(&upgraded).await.unwrap(),123);
        sqlx::query("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,created_at)VALUES('rs','rb','rr','rt',1,0,'completed','PRIVATE_RECEIPT_SENTINEL',?)")
            .bind(&now).execute(&upgraded).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_,String>("PRAGMA integrity_check").fetch_one(&upgraded).await.unwrap(),"ok");
        assert!(sqlx::query("PRAGMA foreign_key_check").fetch_all(&upgraded).await.unwrap().is_empty());
        let restore_blocker=SqlitePoolOptions::new().max_connections(1).connect_with(SqliteConnectOptions::new().filename(&path)).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_,i64>("PRAGMA user_version").fetch_one(&restore_blocker).await.unwrap(),SCHEMA_VERSION);
        upgraded.close().await;
        let raw=SqlitePoolOptions::new().max_connections(1).connect_with(SqliteConnectOptions::new().filename(&path)).await.unwrap();
        assert!(sqlx::query_scalar::<_,i64>("PRAGMA user_version").fetch_one(&raw).await.unwrap()>69);
        sqlx::query(&format!("PRAGMA user_version={}",SCHEMA_VERSION+1)).execute(&raw).await.unwrap();
        restore_blocker.close().await;
        raw.close().await;
        assert!(open(&path).await.is_err());
        let fenced=SqlitePoolOptions::new().max_connections(1).connect_with(SqliteConnectOptions::new().filename(&path)).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_,String>("SELECT final_text FROM api_bot_join_receipts").fetch_one(&fenced).await.unwrap(),"PRIVATE_RECEIPT_SENTINEL");
        assert_eq!(sqlx::query_scalar::<_,i64>("PRAGMA user_version").fetch_one(&fenced).await.unwrap(),SCHEMA_VERSION+1);
        let checkpoint:(i64,i64,i64)=sqlx::query_as("PRAGMA wal_checkpoint(TRUNCATE)").fetch_one(&fenced).await.unwrap();
        assert_eq!(checkpoint,(0,0,0),"restore requires a complete WAL checkpoint");
        fenced.close().await;
        for suffix in ["-wal","-shm"] {
            let sidecar=path.with_file_name(format!("receipt.sqlite3{suffix}"));
            match std::fs::remove_file(&sidecar) {
                Ok(())=>{},
                Err(error) if error.kind()==std::io::ErrorKind::NotFound=>{},
                Err(error)=>panic!("cannot remove synthetic restore sidecar: {error}"),
            }
            assert!(!sidecar.exists(),"old sidecars cannot accompany the backup");
        }
        std::fs::copy(&backup,&path).unwrap();assert_eq!(std::fs::read(&path).unwrap(),bytes);
        let restored=SqlitePoolOptions::new().max_connections(1).connect_with(SqliteConnectOptions::new().filename(&path).foreign_keys(true)).await.unwrap();
        assert_eq!(sqlx::query_scalar::<_,i64>("PRAGMA user_version").fetch_one(&restored).await.unwrap(),69);
        assert_eq!(schema_guard::fingerprint(&schema_guard::read_objects(&restored).await.unwrap()),pinned(69));
        assert_eq!(sqlx::query_scalar::<_,i64>("SELECT reserved_microusd FROM api_bot_attempts WHERE id='ra'").fetch_one(&restored).await.unwrap(),123);
        assert!(sqlx::query("PRAGMA foreign_key_check").fetch_all(&restored).await.unwrap().is_empty());
        restored.close().await;
        static FAILED_POOL:std::sync::Mutex<Option<SqlitePool>>=std::sync::Mutex::new(None);
        fn failing_migration(pool:&SqlitePool)->am_base::db::MigrationFuture<'_> {
            *FAILED_POOL.lock().unwrap()=Some(pool.clone());
            Box::pin(async { anyhow::bail!("synthetic migration failure") })
        }
        let failure=am_base::db::open_with(&dir.join("failed.sqlite3"),&[("synthetic_failure",failing_migration)]).await.err().unwrap();
        assert!(failure.to_string().contains("synthetic migration failure"));
        let observed=FAILED_POOL.lock().unwrap().take().unwrap();
        let closed=observed.is_closed();
        observed.close().await;
        assert!(closed,"failed open must close its migration pool before returning");

    }

    async fn nr1944_http(router:axum::Router,method:&str,path:&str,body:String)->(axum::http::StatusCode,String) {
        use tower::ServiceExt;
        let request=axum::http::Request::builder().method(method).uri(path).header("host","127.0.0.1:7799").header("x-am-token","test-token").header("content-type","application/json")
            .extension(axum::extract::ConnectInfo(std::net::SocketAddr::from(([127,0,0,1],12345))))
            .body(axum::body::Body::from(body)).unwrap();
        let response=router.oneshot(request).await.unwrap();let status=response.status();
        let bytes=axum::body::to_bytes(response.into_body(),1024*1024).await.unwrap();
        (status,String::from_utf8(bytes.to_vec()).unwrap())
    }
    #[tokio::test]
    async fn nr1944_real_create_api_refuses_cli_fields_with_no_side_effects() {
        let e=crate::testing::env().await;let cfg=std::fs::read(e.dir.join("data/config.toml")).unwrap();let before=e.herdr.methods();
        let (status,body)=nr1944_http(crate::api::router(e.app.clone()),"POST",&format!("/api/projects/{}/bots",e.project_id),serde_json::json!({"name":"api-with-args","kind":"claude-api","args":["--x"]}).to_string()).await;
        assert_eq!(status,axum::http::StatusCode::BAD_REQUEST,"{body}");assert!(body.contains("api_bot_cli_fields_unsupported"),"{body}");
        assert_eq!(sqlx::query_scalar::<_,i64>("SELECT COUNT(*)FROM bots").fetch_one(&e.app.db).await.unwrap(),0);
        assert_eq!(std::fs::read(e.dir.join("data/config.toml")).unwrap(),cfg);assert_eq!(e.herdr.methods(),before);
        assert!(!crate::config::valid_kind("claude-api"));
    }
    #[tokio::test]
    async fn nr1944_private_checkpoints_are_absent_from_state_message_export_and_shared_messages() {
        let e=crate::testing::env().await;let bot=crate::testing::claude_bot(&e.app,&e.project_id,"privacy-fixture").await;
        let cid=conversation_id(&e.app.db,&bot.id).await.unwrap();
        sqlx::query("INSERT INTO messages(id,conversation_id,role,content,source,created_at)VALUES('public-visible',?,'assistant','PUBLIC-MESSAGE','hook',?)").bind(&cid).bind(now()).execute(&e.app.db).await.unwrap();
        let private="PRIVATE-STATE-THINKING-SIGNATURE-NEVER-EXPORT";
        sqlx::query("INSERT INTO api_bot_sessions(id,bot_id,generation,checkpoint_json,created_at,updated_at,expires_at)VALUES('private-session',?,1,?,?,?,?)")
            .bind(&bot.id).bind(serde_json::json!({"messages":[{"role":"user","content":private}],"responses":[],"api_pending":false,"tool_pending":null,"completed_tool_ids":[]}).to_string()).bind(now()).bind(now()).bind(iso_in(86400)).execute(&e.app.db).await.unwrap();
        let state=crate::api::state_json(&e.app).await.unwrap().to_string();assert!(!state.contains(private));assert!(!state.contains("checkpoint_json"));
        let (status,body)=nr1944_http(crate::api::router(e.app.clone()),"GET",&format!("/api/bots/{}/messages",bot.id),String::new()).await;
        assert_eq!(status,axum::http::StatusCode::OK);assert!(body.contains("PUBLIC-MESSAGE"));assert!(!body.contains(private));
        crate::share::store::insert_share_bot(&e.app.db,&bot.id,crate::share::store::PROFILE_TRUSTED,"fixture-workspace").await.unwrap();
        let token=crate::share::store::set_share_enabled(&e.app.db,&bot.id,None).await.unwrap().token.unwrap();
        let (status,body)=nr1944_http(crate::share::portal::router(e.app.clone()),"GET",&format!("/s/{token}/api/messages"),String::new()).await;
        assert_eq!(status,axum::http::StatusCode::OK);assert!(body.contains("PUBLIC-MESSAGE"));assert!(!body.contains(private));
    }

    #[tokio::test]
    async fn named_cluster_migration_does_not_guess_legacy_pending_identity() {
        let (pool, _) = bare_wal_pool().await;
        for stmt in SCHEMA.split(";\n") {
            if !stmt.trim().is_empty() { sqlx::query(stmt.trim()).execute(&pool).await.unwrap(); }
        }
        sqlx::query("ALTER TABLE relay_requests ADD COLUMN cluster TEXT").execute(&pool).await.unwrap();
        for sql in [
            "INSERT INTO projects(id,path,label,created_at) VALUES ('p','/tmp/p','p','now')",
            "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES ('sender','p','sender','claude','fixture','now')",
            "INSERT INTO bots(id,project_id,name,kind,model,hook_token,created_at) VALUES ('target','p','target','claude','new-model','fixture','now')",
            "INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,cluster) VALUES ('r','sender','target','key','fixture','[]','pending','now','old-cluster')",
        ] { sqlx::query(sql).execute(&pool).await.unwrap(); }
        apply_migrations(&pool).await.unwrap();
        let key: Option<String> = sqlx::query_scalar("SELECT cluster_key FROM relay_requests WHERE id='r'").fetch_one(&pool).await.unwrap();
        assert!(key.is_none(), "the current target cannot prove the original key");
        crate::runners::am_base_tests::check_drift(&pool).await.unwrap();
    }

    #[tokio::test]
    async fn schedule_dry_run_migration_preserves_occurrences_and_manual_keys() {
        let (pool, _) = bare_wal_pool().await;
        let old = SCHEMA.replace("source IN ('scheduled','manual','dry_run')", "source IN ('scheduled','manual')");
        for stmt in old.split(";\n") {
            if !stmt.trim().is_empty() { sqlx::query(stmt.trim()).execute(&pool).await.unwrap(); }
        }
        for sql in [
            "INSERT INTO projects(id,path,label,created_at) VALUES ('p','/tmp/p','p','now')",
            "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','fixture','now')",
            "INSERT INTO schedules(id,project_id,bot_id,name,prompt,mode,tz,spec_json,created_at,updated_at) VALUES ('s','p','b','s','x','daily','UTC','{}','now','now')",
            "INSERT INTO schedule_occurrences(id,schedule_id,source,scheduled_for,generation,bot_id,prompt,status,created_at,updated_at) VALUES ('o','s','manual','now',1,'b','x','done','now','now')",
            "INSERT INTO schedule_manual_requests VALUES ('s','same-key','o','now')",
        ] { sqlx::query(sql).execute(&pool).await.unwrap(); }
        apply_migrations(&pool).await.unwrap();
        apply_migrations(&pool).await.unwrap();
        let mapped: String = sqlx::query_scalar("SELECT occurrence_id FROM schedule_manual_requests WHERE schedule_id='s' AND client_request_id='same-key'").fetch_one(&pool).await.unwrap();
        assert_eq!(mapped, "o");
        sqlx::query("INSERT INTO schedule_occurrences(id,schedule_id,source,scheduled_for,generation,bot_id,prompt,status,created_at,updated_at) VALUES ('d','s','dry_run','now',1,'b','x','done','now','now')").execute(&pool).await.unwrap();
        sqlx::query("INSERT INTO schedule_dry_run_requests VALUES ('s','same-key','d','now')").execute(&pool).await.unwrap();
        let violations: Vec<(String, i64, String, i64)> = sqlx::query_as("PRAGMA foreign_key_check").fetch_all(&pool).await.unwrap();
        assert!(violations.is_empty());
        pool.close().await;
    }
