use crate::quota::Window;
use crate::{muse, muse_hook, muse_identity};
use serde_json::{json, Map, Value};
use std::collections::BTreeMap;
use std::path::Path;

fn run(name: &str, a: &[Option<String>]) -> Value {
    let opt = |i: usize| a[i].as_deref();
    let s = |i: usize| a[i].as_deref().unwrap();
    let env = |i: usize| serde_json::from_str::<BTreeMap<String, String>>(s(i)).unwrap();
    match name {
        "catalog_script" => json!(muse::catalog_script()),
        "settings_script" => json!(muse::settings_script(opt(0))),
        "cli_script" => json!(muse::cli_script(s(0), opt(1), s(2))),
        "not_logged_in" => json!(muse::not_logged_in(s(0))),
        "ids_from_text" => json!(muse::ids_from_text(s(0))),
        "models" => json!(muse::models(s(0), s(1), s(2))),
        "quota_from_usage" => muse::quota_from_usage(s(0)).map_or(Value::Null, |q| {
            let window = |w: &Option<Window>| w.as_ref().map(|w| json!([w.used_pct, w.resets_at, w.observed_at]));
            json!({"five_hour": window(&q.five_hour), "seven_day": window(&q.seven_day), "plan": q.plan, "updated_at": q.updated_at,
                "source": q.source, "host": q.host, "account": q.account, "limit_hit": q.limit_hit.is_some(), "fable": window(&q.fable)})
        }),
        "launch_args" => json!(muse_identity::launch_args()),
        "isolate_pane_env" => {
            let mut m: Map<String, Value> = serde_json::from_str(s(0)).unwrap();
            muse_identity::isolate_pane_env(&mut m);
            Value::Object(m)
        }
        "pane_unset_line" => json!(muse_identity::pane_unset_line()),
        "read_login_answer" => json!(muse_identity::read_login_answer(s(0))),
        "is_auth_failure_line" => json!(muse_identity::is_auth_failure_line(s(0))),
        "parse_login_screen" => {
            let p = muse_identity::parse_login_screen(s(0));
            json!({"url": p.url, "awaiting_code": p.awaiting_code, "failure": p.failure, "device_code": p.device_code})
        }
        "latest" => match muse_identity::latest(s(0)) {
            Ok(v) => json!({"ok": v}),
            Err(e) => json!({"err": e.to_string().split("失敗：").next()}),
        },
        "shadow_dirs" => json!(muse_identity::shadow_dirs(&env(0), s(1))),
        "shadow_sh" => json!(muse_identity::shadow_sh(&muse_identity::shadow_dirs(&env(0), s(1)))),
        "hook_args" => json!(muse_hook::hook_args(s(0), s(1) == "local")),
        "normalize" => {
            let mut v: Value = serde_json::from_str(s(0)).unwrap();
            muse_hook::normalize(&mut v);
            v
        }
        "is_background_thread" => json!(muse_hook::is_background_thread(opt(0), opt(1))),
        "is_oversized_llm_call" => json!(muse_hook::is_oversized_llm_call(s(0), s(1) == "truncated")),
        "data_dir" => json!(muse_hook::data_dir(opt(0), opt(1).map(Path::new))),
        "prompt_of_turn" => json!(muse_hook::prompt_of_turn(s(0), s(1))),
        other => panic!("unknown case {other}"),
    }
}

#[test]
fn print_go_muse_golden() {
    let cases: Vec<(String, Vec<Option<String>>)> = serde_json::from_str(include_str!("cases.json")).unwrap();
    for (name, args) in &cases {
        println!("GOLDEN {}", run(name, args));
    }
}
