
    use super::*;
    use crate::testing as tt;
    use std::sync::atomic::{AtomicU64, Ordering};

    fn tmp(tag: &str) -> PathBuf {
        static N: AtomicU64 = AtomicU64::new(0);
        let d = tt::track(std::env::temp_dir().join(format!("am-test-tx-{tag}-{}-{}", std::process::id(), N.fetch_add(1, Ordering::SeqCst))));
        std::fs::create_dir_all(&d).unwrap();
        d
    }

    /// root 底下放一條指到外面的符號連結：字面上在 root 裡、實際上在別處，不收。
    #[test]
    fn a_symlink_out_of_the_root_is_not_inside_it() {
        let root = tmp("symroot");
        let outside = tmp("symout");
        std::fs::write(outside.join("s.jsonl"), "{}\n").unwrap();
        std::fs::create_dir_all(root.join("projects")).unwrap();
        std::os::unix::fs::symlink(&outside, root.join("projects/-work")).unwrap();
        std::os::unix::fs::symlink(outside.join("s.jsonl"), root.join("projects/link.jsonl")).unwrap();
        let roots = vec![root.join("projects")];
        for p in ["projects/-work/s.jsonl", "projects/link.jsonl", "projects/-work/new.jsonl"] {
            assert!(!path_within_roots(&root.join(p).to_string_lossy(), &roots), "{p} 解開符號連結後在 root 外面");
        }
        std::fs::create_dir_all(root.join("projects/-real")).unwrap();
        assert!(path_within_roots(&root.join("projects/-real/not-yet-written.jsonl").to_string_lossy(), &roots), "還沒寫出來的檔、目錄在 root 裡：收");
    }

    #[test]
    fn preserved_names_require_a_nonempty_original_and_a_complete_crockford_ulid() {
        let tail = "1ARZ3NDEKTSV4RRFFQ69G5FAV";
        let valid = format!("session.preserved-7{tail}");
        assert!(is_preserved_path(&Path::new("project").join(&valid).join("nested/live.jsonl")));
        assert!(is_preserved_name(std::ffi::OsStr::new(&valid.to_ascii_lowercase())));

        for name in [
            format!("session.preserved-8{tail}"),
            format!("session.preserved-Z{tail}"),
            format!(".preserved-0{tail}"),
            format!("session.PRESERVED-0{tail}"),
            format!("session.preserved-0{tail}0"),
            format!("session.preserved-0{tail}\n"),
            format!("session.preserved-0{}", &tail[1..]),
            format!("session.preserved-0O{}", &tail[1..]),
            format!("session.preserved-0K{}", &tail[1..]),
        ] {
            assert!(!is_preserved_name(std::ffi::OsStr::new(&name)), "{name:?}");
            assert!(!is_preserved_path(&Path::new("project").join(name).join("nested/live.jsonl")));
        }
    }

    #[test]
    fn preserved_transcripts_and_nested_jsonl_are_excluded() {
        let root = tmp("preserved");
        let projects = root.join("projects");
        let cwd = projects.join("-work");
        let suffix = "01ARZ3NDEKTSV4RRFFQ69G5FAV";
        let archived = cwd.join(format!("session.preserved-{suffix}/subagents"));
        std::fs::create_dir_all(&archived).unwrap();
        let current = cwd.join("live.jsonl");
        let backup = cwd.join(format!("session.jsonl.preserved-{suffix}"));
        let nested = archived.join("agent.jsonl");
        for file in [&current, &backup, &nested] {
            std::fs::write(file, b"{}\n").unwrap();
        }
        let alias = cwd.join("alias.jsonl");
        std::os::unix::fs::symlink(&nested, &alias).unwrap();
        for file in [&backup, &nested, &alias] {
            assert!(!path_within_roots(&file.to_string_lossy(), std::slice::from_ref(&projects)));
            assert!(open_regular(file).is_err());
        }
        assert!(path_within_roots(&current.to_string_lossy(), &[projects]));
        assert!(open_regular(&current).is_ok());
    }

    #[test]
    fn a_symlinked_projects_root_cannot_expand_the_trusted_boundary() {
        let base = tmp("root-link");
        let config = base.join(".claude-own");
        let other = base.join(".claude-other");
        std::fs::create_dir_all(other.join("projects/-work")).unwrap();
        std::fs::write(other.join("projects/-work/foreign.jsonl"), "secret\n").unwrap();
        std::fs::create_dir_all(&config).unwrap();
        std::os::unix::fs::symlink(other.join("projects"), config.join("projects")).unwrap();
        let forged = config.join("projects/-work/foreign.jsonl");
        assert!(!path_within_roots(&forged.to_string_lossy(), &[config.join("projects")]), "projects 根 symlink 不能擴張 trusted root");
    }

    #[test]
    fn a_symlinked_sessions_root_cannot_expand_promote_identity_lookup() {
        let base = tmp("session-root-link");
        let config = base.join(".claude-own");
        let other = base.join(".claude-other");
        std::fs::create_dir_all(other.join("sessions")).unwrap();
        std::fs::write(other.join("sessions/123.json"), r#"{"pid":123,"sessionId":"foreign","cwd":"/work"}"#).unwrap();
        std::fs::create_dir_all(&config).unwrap();
        std::os::unix::fs::symlink(other.join("sessions"), config.join("sessions")).unwrap();
        assert!(open_regular(&config.join("sessions/123.json")).is_err(), "promote must not read session metadata through another identity's root");
    }

    #[test]
    fn transcript_reader_refuses_final_symlinks_and_hard_links() {
        let dir = tmp("aliases");
        let source = dir.join("source.jsonl");
        std::fs::write(&source, "private transcript\n").unwrap();
        let symlink = dir.join("symlink.jsonl");
        std::os::unix::fs::symlink(&source, &symlink).unwrap();
        let hardlink = dir.join("hardlink.jsonl");
        std::fs::hard_link(&source, &hardlink).unwrap();
        assert!(open_regular(&symlink).is_err(), "一般檔讀取不能跟最終 symlink");
        assert!(open_regular(&hardlink).is_err(), "transcript 不能以 hard link 跨身份別名進來");
    }

    /// 裝置檔（`/dev/zero`）的長度是 0、讀不完：不是一般檔就不讀。尾端讀取半行、壞 JSON 照舊由解析端跳過。
    #[test]
    fn a_device_is_not_read_and_a_cut_first_line_is_tolerated() {
        assert_eq!(read_tail(std::path::Path::new("/dev/zero"), 4096), None);
        let dir = tmp("tail");
        let p = dir.join("t.jsonl");
        let body = format!("{}\n{{\"a\":1}}\n{{\"b\":", "x".repeat(10_000));
        std::fs::write(&p, &body).unwrap();
        let got = read_tail(&p, 64).unwrap();
        assert!(got.len() <= 64 && got.ends_with("{\"b\":"));
    }


    /// 單顆 bot 的假來源：每個事實都由測試給定，證明授權規則不需要 `App`／DB。
    struct Fake {
        kind: &'static str,
        local: Option<bool>,
        claude: Option<PathBuf>,
        codex: Option<PathBuf>,
        agy: Option<PathBuf>,
    }

    impl TranscriptRoots for Fake {
        fn kind(&self) -> &str {
            self.kind
        }
        fn is_local(&self) -> impl Future<Output = Option<bool>> + Send + '_ {
            async move { self.local }
        }
        fn claude_config_dir(&self) -> impl Future<Output = Option<String>> + Send + '_ {
            async move { self.claude.as_ref().map(|p| p.to_string_lossy().into_owned()) }
        }
        fn codex_home(&self) -> impl Future<Output = Option<PathBuf>> + Send + '_ {
            async move { self.codex.clone() }
        }
        fn agy_home(&self) -> impl Future<Output = Option<PathBuf>> + Send + '_ {
            async move { self.agy.clone() }
        }
    }

    fn fake(kind: &'static str) -> Fake {
        Fake { kind, local: Some(true), claude: None, codex: None, agy: None }
    }

    #[tokio::test]
    async fn roots_follow_the_kind_and_a_missing_fact_means_no_root() {
        let base = tmp("roots");
        let mut f = fake("claude");
        assert!(trusted_roots_for(&f).await.is_empty(), "claude 設定目錄查不到就沒有 root");
        f.claude = Some(base.join(".claude-own"));
        assert_eq!(trusted_roots_for(&f).await, vec![base.join(".claude-own/projects")]);
        let mut f = fake("codex");
        f.codex = Some(base.join(".codex"));
        assert_eq!(trusted_roots_for(&f).await, vec![base.join(".codex/sessions")]);
        let mut f = fake("agy");
        assert!(trusted_roots_for(&f).await.is_empty());
        f.agy = Some(base.clone());
        assert_eq!(trusted_roots_for(&f).await, vec![base.join(".gemini/antigravity-cli/brain")]);
        assert!(trusted_roots_for(&fake("grok")).await.is_empty(), "grok 沒有 transcript root");
    }

    #[tokio::test]
    async fn a_local_bot_reads_only_under_its_own_root_and_an_unknown_host_reads_nothing() {
        let cfg = tmp("auth-cfg");
        let other = tmp("auth-other");
        std::fs::create_dir_all(cfg.join("projects/-w")).unwrap();
        std::fs::create_dir_all(other.join("projects/-w")).unwrap();
        let own = cfg.join("projects/-w/s.jsonl");
        let foreign = other.join("projects/-w/s.jsonl");
        let (own_s, foreign_s) = (own.to_string_lossy().into_owned(), foreign.to_string_lossy().into_owned());

        let mut f = fake("claude");
        f.claude = Some(cfg.clone());
        assert!(transcript_allowed_for(&f, &own_s).await && local_transcript_allowed_for(&f, &own_s).await);
        assert!(!transcript_allowed_for(&f, &foreign_s).await && !local_transcript_allowed_for(&f, &foreign_s).await);

        f.local = None;
        assert!(!transcript_allowed_for(&f, &own_s).await, "主機查不到：沒有依據，不收");
        assert!(!local_transcript_allowed_for(&f, &own_s).await);
    }

    /// 遠端 bot 的檔案在那台：能留下路徑（只擋形狀），但這台 daemon 絕不開它。
    #[tokio::test]
    async fn a_remote_bot_keeps_a_well_shaped_path_but_is_never_opened_locally() {
        let mut f = fake("claude");
        f.local = Some(false);
        for ok in ["/remote/home/.claude/projects/-w/s.jsonl"] {
            assert!(transcript_allowed_for(&f, ok).await, "{ok}");
            assert!(!local_transcript_allowed_for(&f, ok).await, "{ok}");
        }
        for bad in ["relative/s.jsonl", "/a/../b/s.jsonl", "/a/b/s.txt", "/a/b\u{7}/s.jsonl"] {
            assert!(!transcript_allowed_for(&f, bad).await, "{bad:?}");
        }
    
    /// agy 有效 HOME 的決定：bot env 蓋身份 env；`$HOME`／`~` 以 daemon 家目錄展開；空白的 bot env 不蓋身份；都沒設＝daemon 家目錄。
    #[test]
    fn agy_home_is_the_bot_env_over_the_identity_env_over_the_host_home() {
        let d = tmp("agy-home");
        let h = Some(d.as_path());
        assert_eq!(agy_home_from(h, None, None), Some(d.clone()));
        assert_eq!(agy_home_from(h, Some("$HOME/.agy-"), None), Some(d.join(".agy-")));
        assert_eq!(agy_home_from(h, Some("${HOME}/.agy-a"), None), Some(d.join(".agy-a")));
        assert_eq!(agy_home_from(h, Some("$HOME/.agy-a"), Some("$HOME/.agy-b")), Some(d.join(".agy-b")), "bot env 蓋身份");
        assert_eq!(agy_home_from(h, Some("$HOME/.agy-a"), Some("  ")), Some(d.join(".agy-a")), "空白的 bot env 不蓋");
        assert_eq!(agy_home_from(h, None, Some("~/.agy-c")), Some(d.join(".agy-c")), "~ 展開");
        assert_eq!(agy_home_from(h, Some("/srv/agy"), None), Some(PathBuf::from("/srv/agy")), "絕對路徑照用");
    }

    /// 遠端主機的 agy bot：`$HOME` 展開的基準是**那台**的家目錄（/Users/…），不是 daemon 的；那台的家目錄還沒快取＝拒絕（`None`），不放寬成 daemon 的。
    #[test]
    fn a_remote_agy_home_expands_against_that_host_and_refuses_without_its_home() {
        let remote = Path::new("/Users/m4p");
        assert_eq!(agy_home_from(Some(remote), None, Some("$HOME/.agy-")), Some(PathBuf::from("/Users/m4p/.agy-")));
        assert_eq!(agy_home_from(Some(remote), Some("$HOME/.agy-a"), None), Some(PathBuf::from("/Users/m4p/.agy-a")));
        assert_eq!(agy_home_from(Some(remote), None, Some("~/.agy-c")), Some(PathBuf::from("/Users/m4p/.agy-c")));
        assert_eq!(agy_home_from(None, None, Some("$HOME/.agy-")), None, "遠端 HOME 未快取：拒絕");
        assert_eq!(agy_home_from(None, Some("~/.agy-a"), None), None, "遠端 HOME 未快取：identity 的 ~ 也拒絕");
        assert_eq!(agy_home_from(None, None, None), None, "沒設、也沒有家目錄＝拒絕");
        assert_eq!(agy_home_from(None, Some("/srv/agy"), None), Some(PathBuf::from("/srv/agy")), "絕對路徑不需要家目錄");
    }

    /// 遠端 agy bot 的 transcript：路徑在那台，daemon 只收形狀（不在本機讀）；本機讀取的入口一律拒絕；root 查不到時形狀也照樣要過。
    #[tokio::test]
    async fn a_remote_agy_bot_is_accepted_by_shape_and_never_read_locally() {
        let mut f = fake("agy");
        f.local = Some(false);
        f.agy = Some(PathBuf::from("/Users/m4p/.agy-"));
        let p = "/Users/m4p/.agy-/.gemini/antigravity-cli/brain/u1/.system_generated/logs/s.jsonl";
        assert!(transcript_allowed_for(&f, p).await, "遠端：形狀過就收");
        assert!(!transcript_allowed_for(&f, "/Users/m4p/../x.jsonl").await, "遠端：仍擋 .. ");
        assert!(!local_transcript_allowed_for(&f, p).await, "遠端：本機不讀");
        f.agy = None;
        assert!(transcript_allowed_for(&f, p).await, "遠端 root 查不到不影響形狀判斷");
        assert!(!local_transcript_allowed_for(&f, p).await);
    }

    /// 身份自訂 HOME 的 agy：自己的 brain 收、別的身份（或預設家目錄）的 brain 拒；symlink 指到 root 外面也拒。
    #[tokio::test]
    async fn an_agy_identity_reads_only_under_its_own_home_brain() {
        let base = tmp("agy-iso");
        let own = base.join(".agy-a/.gemini/antigravity-cli/brain");
        let other = base.join(".agy-b/.gemini/antigravity-cli/brain");
        let plain = base.join(".gemini/antigravity-cli/brain");
        let outside = tmp("agy-outside");
        for b in [&own, &other, &plain] {
            std::fs::create_dir_all(b.join("u1/.system_generated/logs")).unwrap();
            std::fs::write(b.join("u1/.system_generated/logs/s.jsonl"), "{}\n").unwrap();
        }
        std::fs::write(outside.join("s.jsonl"), "{}\n").unwrap();
        std::os::unix::fs::symlink(&outside, own.join("u2")).unwrap();
        let s = |p: PathBuf| p.to_string_lossy().into_owned();

        let mut f = fake("agy");
        f.agy = Some(base.join(".agy-a"));
        assert!(transcript_allowed_for(&f, &s(own.join("u1/.system_generated/logs/s.jsonl"))).await, "自己的身份 HOME 收");
        assert!(!transcript_allowed_for(&f, &s(other.join("u1/.system_generated/logs/s.jsonl"))).await, "別的身份的路徑拒");
        assert!(!transcript_allowed_for(&f, &s(plain.join("u1/.system_generated/logs/s.jsonl"))).await, "預設家目錄的路徑拒");
        assert!(!transcript_allowed_for(&f, &s(own.join("u2/s.jsonl"))).await, "symlink 指到 root 外面拒");
        assert!(!local_transcript_allowed_for(&f, &s(other.join("u1/.system_generated/logs/s.jsonl"))).await);
    }
}
