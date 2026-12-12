use crate::config::LOCAL_HOST;
use crate::testing as tt;
use std::sync::Arc;

const USAGE_OK: &str = r#"#!/bin/sh
if [ "$*" = "exec --list-models" ]; then
  echo "muse: local session messaging disabled: session logging is required" >&2
  printf 'muse-test-9.9\nmuse-test-9.8\n'
  exit 0
fi
case "${XDG_CONFIG_HOME:-}" in
  */mu1) used=42 ;;
  *) used=7 ;;
esac
printf '{"allowance":{"asOfMs":1797005202232,"tier":"Fake Tier","weekly":{"resetsAtMs":1797206400000,"usedPercent":1},"window":{"resetsAtMs":1797022653000,"usedPercent":%s}},"schemaVersion":1}\n' "$used"
"#;

const LOGGED_OUT: &str = "#!/bin/sh\necho \"muse $1: not logged in: run \\`muse login\\` first\" >&2\nexit 1\n";

async fn set_muse(app: &Arc<crate::state::App>, path: Option<String>) {
    let mut tools = std::collections::BTreeMap::new();
    if let Some(path) = path {
        tools.insert("muse".to_string(), crate::tools::ToolInfo { installed: true, path: Some(path), version: None, logged_in: Some(true) });
    }
    app.tools.lock().await.insert(
        LOCAL_HOST.into(),
        crate::tools::HostTools { tools, identities: Default::default(), unsyncable_aliases: Vec::new(), shell_identities: vec![], utc_offset_secs: None, herdr_cli: None, checked_at: crate::db::now() },
    );
}

fn fake_muse(content: &str) -> String {
    let exe = tt::scratch_dir("am-muse").join("muse");
    tt::write_exec(&exe, content);
    exe.display().to_string()
}

async fn used(app: &Arc<crate::state::App>, key: &str) -> Option<f64> {
    app.quotas.lock().await.get(key).and_then(|q| q.five_hour.as_ref()).map(|w| w.used_pct)
}

#[tokio::test]
async fn a_host_without_muse_or_with_muse_disabled_is_not_probed() {
    let e = tt::env().await;
    let app = e.app.clone();
    set_muse(&app, None).await;
    assert!(!super::quota_muse::refresh_muse(&app, LOCAL_HOST).await.unwrap());
    set_muse(&app, Some(fake_muse(USAGE_OK))).await;
    sqlx::query("INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES (?, 'muse', 1, ?)").bind(LOCAL_HOST).bind(crate::db::now()).execute(&app.db).await.unwrap();
    assert!(!super::quota_muse::refresh_muse(&app, LOCAL_HOST).await.unwrap());
    assert!(app.quotas.lock().await.get("muse").is_none());
}

#[tokio::test]
async fn the_default_account_and_an_identity_with_its_own_config_home_land_on_their_own_keys() {
    let e = tt::env().await;
    let app = e.app.clone();
    set_muse(&app, Some(fake_muse(USAGE_OK))).await;
    let home = tt::scratch_dir("am-muse-ids");
    app.cfg
        .update(|cfg| {
            cfg.identities.push(crate::config::IdentityCfg {
                name: "mu1".into(),
                kind: "muse".into(),
                host: None,
                env: [("XDG_CONFIG_HOME".into(), home.join("mu1").display().to_string())].into(),
                args: vec![],
            });
            cfg.identities.push(crate::config::IdentityCfg { name: "mu0".into(), kind: "muse".into(), host: None, env: [("FOO".into(), "1".into())].into(), args: vec![] });
            Ok(())
        })
        .await
        .unwrap();
    assert!(super::quota_muse::refresh_muse(&app, LOCAL_HOST).await.unwrap());
    assert_eq!(used(&app, "muse").await, Some(7.0));
    assert_eq!(used(&app, "muse:mu1").await, Some(42.0));
    assert!(app.quotas.lock().await.get("muse:mu0").is_none());
    let q = app.quotas.lock().await.get("muse").cloned().unwrap();
    assert_eq!(q.source, "muse-usage");
    assert_eq!(q.plan.as_deref(), Some("Fake Tier"));
    assert_eq!(q.seven_day.unwrap().used_pct, 1.0);
}

#[tokio::test]
async fn a_logged_out_muse_writes_nothing_and_keeps_the_last_reading() {
    let e = tt::env().await;
    let app = e.app.clone();
    set_muse(&app, Some(fake_muse(USAGE_OK))).await;
    assert!(super::quota_muse::refresh_muse(&app, LOCAL_HOST).await.unwrap());
    set_muse(&app, Some(fake_muse(LOGGED_OUT))).await;
    let err = super::quota_muse::refresh_muse(&app, LOCAL_HOST).await.unwrap_err();
    assert!(err.to_string().contains("not logged in"), "{err}");
    assert_eq!(used(&app, "muse").await, Some(7.0));
}

#[tokio::test]
async fn a_failed_probe_parks_the_host_until_the_retry_time() {
    let e = tt::env().await;
    let app = e.app.clone();
    let key = super::quota_muse::park_key(&app, LOCAL_HOST);
    set_muse(&app, Some(fake_muse(LOGGED_OUT))).await;
    assert!(!super::quota_muse::parked(&key));
    assert!(super::quota_muse::refresh_muse_if_due(&app, LOCAL_HOST).await.is_err());
    assert!(super::quota_muse::parked(&key));
    set_muse(&app, Some(fake_muse(USAGE_OK))).await;
    assert_eq!(super::quota_muse::refresh_muse_if_due(&app, LOCAL_HOST).await.unwrap(), None);
    super::quota_muse::unpark(&key);
    assert_eq!(super::quota_muse::refresh_muse_if_due(&app, LOCAL_HOST).await.unwrap(), Some(true));
}

#[tokio::test]
async fn the_model_list_comes_from_the_cli_and_a_logged_out_cli_is_an_error() {
    let e = tt::env().await;
    let app = e.app.clone();
    set_muse(&app, Some(fake_muse(USAGE_OK))).await;
    let v = super::models::fetch(&app, LOCAL_HOST, "muse", None).await.unwrap();
    assert_eq!(v["source"], "muse-cli");
    assert_eq!(v["kind"], "muse");
    let ids: Vec<&str> = v["models"].as_array().unwrap().iter().map(|m| m["id"].as_str().unwrap()).collect();
    assert_eq!(ids, ["muse-test-9.9", "muse-test-9.8"]);
    set_muse(&app, Some(fake_muse(LOGGED_OUT))).await;
    let err = super::models::fetch(&app, LOCAL_HOST, "muse", None).await.unwrap_err();
    assert!(err.to_string().contains("not logged in"), "{err}");
}
