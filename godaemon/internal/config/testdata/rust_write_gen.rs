use super::*;

fn bot(id: &str, name: &str) -> BotCfg {
    toml::from_str(&format!("id = \"{id}\"\nname = \"{name}\"\nkind = \"codex\"\n")).unwrap()
}

fn project(id: &str) -> ProjectCfg {
    ProjectCfg { id: Some(id.into()), path: format!("/{id}"), label: id.into(), ..Default::default() }
}

fn rich() -> serde_json::Value {
    serde_json::json!({"z": "字\"\\\n", "n": 7, "f": 1.5, "whole": 2.0, "b": true, "l": [1, 2], "mixed": [1, "a", {"k": 1}], "rows": [{"k": 1}, {"k": 2, "s": {"t": 1}}], "o": {"k": "v", "d.o t": {"e": {}}}, "e": {}, "el": []})
}

fn apply(c: &mut ConfigFile, op: &str) -> Result<()> {
    let first = |c: &mut ConfigFile| -> Result<usize> { if c.projects.is_empty() { anyhow::bail!("no project") } else { Ok(0) } };
    let first_bot = |c: &mut ConfigFile| -> Result<()> { if c.projects.first().is_none_or(|p| p.bots.is_empty()) { anyhow::bail!("no bot") } else { Ok(()) } };
    match op {
        "noop" => {}
        "herdr" => c.server.herdr_session = "a \"b\"\\c".into(),
        "listen" => c.server.listen = "0.0.0.0:1".into(),
        "external" => c.server.external_access = Some(false),
        "external_clear" => c.server.external_access = None,
        "label" => { first(c)?; c.projects[0].label = "多行\n標籤".into() }
        "handed" => { first(c)?; c.projects[0].handed_off_to = Some("x".into()) }
        "dispatch_off" => { first(c)?; c.projects[0].specialist_dispatch = false }
        "dispatch_on" => { first(c)?; c.projects[0].specialist_dispatch = true }
        "policy_set" => { first(c)?; c.projects[0].role_policy.insert("worker".into(), rich()); }
        "policy_scalar" => { first(c)?; c.projects[0].role_policy.insert("a key".into(), 3.into()); }
        "policy_del" => { first(c)?; c.projects[0].role_policy.remove("worker"); }
        "policy_clear" => { first(c)?; c.projects[0].role_policy.clear() }
        "override_set" => { first_bot(c)?; c.projects[0].bots[0].runtime_override = Some(rich()) }
        "override_empty" => { first_bot(c)?; c.projects[0].bots[0].runtime_override = Some(serde_json::json!({})) }
        "override_clear" => { first_bot(c)?; c.projects[0].bots[0].runtime_override = None }
        "model" => { first_bot(c)?; c.projects[0].bots[0].model = Some("m".into()) }
        "model_clear" => { first_bot(c)?; c.projects[0].bots[0].model = None }
        "args" => { first_bot(c)?; c.projects[0].bots[0].args = vec!["--x".into(), "a'b\"c".into()] }
        "env_set" => { first_bot(c)?; c.projects[0].bots[0].env.insert("K.x".into(), "v".into()); }
        "env_clear" => { first_bot(c)?; c.projects[0].bots[0].env.clear() }
        "bot_add" => { first(c)?; c.projects[0].bots.push(bot("bn", "new")) }
        "bot_front" => { first(c)?; c.projects[0].bots.insert(0, bot("bn", "new")) }
        "bot_del" => { first_bot(c)?; c.projects[0].bots.remove(0); }
        "bots_clear" => { first(c)?; c.projects[0].bots.clear() }
        "bots_swap" => { first(c)?; c.projects[0].bots.reverse() }
        "project_add" => c.projects.push(project("pn")),
        "project_add_bot" => { let mut p = project("pn"); p.bots = vec![bot("bn", "new")]; c.projects.push(p) }
        "project_front" => c.projects.insert(0, project("pn")),
        "project_del" => { first(c)?; c.projects.remove(0); }
        "projects_clear" => c.projects.clear(),
        "projects_swap" => c.projects.reverse(),
        "identity_add" => c.identities.push(IdentityCfg { name: "in".into(), kind: "claude".into(), host: None, env: [("CLAUDE_CONFIG_DIR".to_string(), "~/x".to_string())].into(), args: vec![] }),
        "identities_clear" => c.identities.clear(),
        "host_add" => c.hosts.push(HostCfg { name: "hn".into(), ssh: "u@h".into(), ssh_opts: vec!["-4".into()], ..Default::default() }),
        "hosts_clear" => c.hosts.clear(),
        "codex" => c.codex.instant_interrupt = true,
        "codex_reset" => c.codex = Default::default(),
        "updates" => c.updates.auto = vec!["codex".into()],
        "updates_reset" => c.updates = Default::default(),
        "tz" => c.agents.user_time_zone = Some("Asia/Tokyo".into()),
        "agents_reset" => c.agents = Default::default(),
        "build" => c.build.max_concurrent = 9,
        "everything" => {
            for op in ["herdr", "external", "project_add_bot", "identity_add", "host_add", "codex", "updates", "tz", "build"] { apply(c, op)?; }
        }
        other => panic!("unknown op {other}"),
    }
    Ok(())
}

#[tokio::test]
async fn print_write_golden() {
    let raw = std::fs::read_to_string(std::env::var("GOLDEN_CASES").unwrap()).unwrap();
    let cases: serde_json::Value = serde_json::from_str(&raw).unwrap();
    let dir = super::test_support::scratch_dir("am-config-golden");
    let mut out = String::new();
    for text in cases["texts"].as_array().unwrap() {
        for op in cases["ops"].as_array().unwrap() {
            let path = dir.join("config.toml");
            std::fs::write(&path, text[1].as_str().unwrap()).unwrap();
            let line = match ConfigStore::load(path.clone()).await {
                Err(_) => serde_json::json!("load_err"),
                Ok(store) => match store.update(|c| apply(c, op.as_str().unwrap())).await {
                    Err(_) => serde_json::json!("update_err"),
                    Ok(_) => serde_json::json!([std::fs::read_to_string(&path).unwrap()]),
                },
            };
            out.push_str(&format!("{line}\n"));
        }
    }
    std::fs::write(std::env::var("GOLDEN_OUT").unwrap(), out).unwrap();
}
