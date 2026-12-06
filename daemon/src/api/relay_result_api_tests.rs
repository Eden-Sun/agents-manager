use super::*;

#[tokio::test]
async fn explicit_bot_id_resolves_across_hosts_without_running_target() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "resolve-a").await;
    let project = db::ulid();
    sqlx::query("INSERT INTO projects(id,path,label,host,created_at) VALUES(?,?,'remote','mac_builder',?)")
        .bind(&project).bind(format!("/remote/{project}")).bind(db::now()).execute(&env.app.db).await.unwrap();
    let b = crate::testing::claude_bot(&env.app, &project, "resolve-b").await;
    let Json(result) = resolve_relay_target(State(env.app.clone()), Extension(RequestPrincipal::Bot(a.id)), Query(RelayResolveQuery { target: format!("bot:{}", b.id) })).await.unwrap();
    assert_eq!(result["to_bot_id"], b.id);
    assert!(result["to_run_id"].is_null());
}

#[tokio::test]
async fn stopped_project_member_names_resolve_and_duplicates_are_ambiguous() {
    let env = crate::testing::env().await;
    let sender = crate::testing::claude_bot(&env.app, &env.project_id, "name-sender").await;
    let first = crate::testing::claude_bot(&env.app, &env.project_id, "api").await;
    let resolve = || resolve_relay_target(State(env.app.clone()), Extension(RequestPrincipal::Bot(sender.id.clone())), Query(RelayResolveQuery { target: "api".into() }));
    let Json(result) = resolve().await.unwrap();
    assert_eq!(result["to_bot_id"], first.id);
    assert!(result["to_run_id"].is_null());
    let second = crate::testing::claude_bot(&env.app, &env.project_id, "api-two").await;
    sqlx::query("DROP INDEX bots_name_project_live").execute(&env.app.db).await.unwrap();
    sqlx::query("UPDATE bots SET name='api' WHERE id=?").bind(&second.id).execute(&env.app.db).await.unwrap();
    let LcError::Conflict(body) = resolve().await.unwrap_err() else { panic!("expected ambiguity") };
    let candidates = body["candidates"].as_array().unwrap();
    for id in [&first.id, &second.id] {
        assert!(candidates.iter().any(|c| c["name"] == "api" && c["bot_id"] == *id));
    }
}

async fn insert_remote_run(app: &Arc<App>, name: &str, agent_name: &str, pane_id: &str) -> (String, String) {
    let project = db::ulid();
    sqlx::query("INSERT INTO projects(id,path,label,host,created_at) VALUES(?,?,'remote','mac_builder',?)")
        .bind(&project).bind(format!("/remote/{project}")).bind(db::now()).execute(&app.db).await.unwrap();
    let bot = crate::testing::claude_bot(app, &project, name).await;
    let run = db::ulid();
    sqlx::query("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,started_at) VALUES(?,?,'running','idle',?,?,?)")
        .bind(&run).bind(&bot.id).bind(pane_id).bind(agent_name).bind(db::now()).execute(&app.db).await.unwrap();
    (bot.id, run)
}

#[tokio::test]
async fn agent_name_resolves_across_hosts() {
    let env = crate::testing::env().await;
    let sender = crate::testing::claude_bot(&env.app, &env.project_id, "xhost-sender").await;
    let (remote_bot, remote_run) = insert_remote_run(&env.app, "xhost-remote", "agents-manager-xhost-rly", "remote-pane").await;
    let Json(result) = resolve_relay_target(State(env.app.clone()), Extension(RequestPrincipal::Bot(sender.id.clone())), Query(RelayResolveQuery { target: "agents-manager-xhost-rly".into() })).await.unwrap();
    assert_eq!(result["to_bot_id"], remote_bot);
    assert_eq!(result["to_run_id"], remote_run);
    assert_eq!(result["to_agent"], "agents-manager-xhost-rly");
}

#[tokio::test]
async fn bot_name_and_pane_id_do_not_resolve_across_hosts() {
    let env = crate::testing::env().await;
    let sender = crate::testing::claude_bot(&env.app, &env.project_id, "xhost-clash-sender").await;
    let (_remote_bot, _run) = insert_remote_run(&env.app, "xhost-clash-name", "xhost-clash-agent", "pane-clash").await;
    for target in ["xhost-clash-name", "pane-clash"] {
        let error = resolve_relay_target(State(env.app.clone()), Extension(RequestPrincipal::Bot(sender.id.clone())), Query(RelayResolveQuery { target: target.into() })).await.unwrap_err();
        assert_eq!(error.into_response().status(), StatusCode::NOT_FOUND, "{target} must not match a remote-host bot");
    }
}

#[tokio::test]
async fn policy_blocked_candidate_resolves_to_403_with_reason() {
    let env = crate::testing::env().await;
    let sender = crate::testing::claude_bot(&env.app, &env.project_id, "blocked-sender").await;
    let (remote_bot, _) = insert_remote_run(&env.app, "blocked-remote", "agents-manager-blocked-rly", "pane-blocked").await;
    sqlx::query("UPDATE projects SET mode='expert' WHERE id=(SELECT project_id FROM bots WHERE id=?)").bind(&remote_bot).execute(&env.app.db).await.unwrap();
    sqlx::query("UPDATE bots SET role='executor' WHERE id=?").bind(&remote_bot).execute(&env.app.db).await.unwrap();
    let error = resolve_relay_target(State(env.app.clone()), Extension(RequestPrincipal::Bot(sender.id.clone())), Query(RelayResolveQuery { target: "agents-manager-blocked-rly".into() })).await.unwrap_err();
    let LcError::Forbidden(body) = error else { panic!("expected 403") };
    assert_eq!(body["reason"], "expert_cross_project");
    let missing = resolve_relay_target(State(env.app.clone()), Extension(RequestPrincipal::Bot(sender.id)), Query(RelayResolveQuery { target: "no-such-agent".into() })).await.unwrap_err();
    assert_eq!(missing.into_response().status(), StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn agent_name_on_two_hosts_is_ambiguous() {
    let env = crate::testing::env().await;
    let sender = crate::testing::claude_bot(&env.app, &env.project_id, "xhost-amb-sender").await;
    let (first, _) = insert_remote_run(&env.app, "xhost-amb-one", "agents-manager-xhost-amb", "pane-amb-1").await;
    let (second, _) = insert_remote_run(&env.app, "xhost-amb-two", "agents-manager-xhost-amb", "pane-amb-2").await;
    let error = resolve_relay_target(State(env.app.clone()), Extension(RequestPrincipal::Bot(sender.id.clone())), Query(RelayResolveQuery { target: "agents-manager-xhost-amb".into() })).await.unwrap_err();
    let LcError::Conflict(body) = error else { panic!("expected ambiguous conflict") };
    assert_eq!(body["error"], "ambiguous_relay_target");
    let candidates = body["candidates"].as_array().unwrap();
    assert!(candidates.iter().any(|c| c["bot_id"] == first) && candidates.iter().any(|c| c["bot_id"] == second));
}

#[tokio::test]
async fn result_request_requires_bot_principal() {
    let env = crate::testing::env().await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "requests-user-target").await;
    let body: PromptIn = serde_json::from_value(json!({"text":"hello","expect_result":true})).unwrap();
    let error = prompt_bot(State(env.app.clone()), Path(b.id), HeaderMap::new(), Extension(RequestPrincipal::User), Json(body)).await.unwrap_err();
    assert_eq!(error.into_response().status(), StatusCode::BAD_REQUEST);
    let count: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM relay_requests").fetch_one(&env.app.db).await.unwrap();
    assert_eq!(count, 0);
}

#[tokio::test]
async fn relay_request_query_only_shows_callers_participation() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "requests-a").await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "requests-b").await;
    let c = crate::testing::claude_bot(&env.app, &env.project_id, "requests-c").await;
    for (from,to) in [(&a.id,&b.id),(&b.id,&c.id)] {
        sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,'key','text','[]','pending',?)")
            .bind(db::ulid()).bind(from).bind(to).bind(db::now()).execute(&env.app.db).await.unwrap();
    }
    let Json(result) = list_relay_requests(State(env.app.clone()), Extension(RequestPrincipal::Bot(a.id.clone())), Query(RelayRequestsQuery { from: None, to: None, open: Some("1".into()), active: None })).await.unwrap();
    let rows = result["requests"].as_array().unwrap();
    assert_eq!(rows.len(), 1);
    assert_eq!(rows[0]["from_bot_id"], a.id);
    assert_eq!(rows[0]["to_bot_id"], b.id);
}

#[tokio::test]
async fn replay_notified_request_after_new_conversation_does_not_deliver_again() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "replay-source").await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "replay-target").await;
    let conv = db::conversation_id(&env.app.db, &b.id).await.unwrap();
    let turn = db::ulid();
    sqlx::query("INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,'web','completed','ok',?,?)").bind(&turn).bind(&conv).bind(db::now()).bind(db::now()).execute(&env.app.db).await.unwrap();
    let request = db::ulid();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES(?,?,?,'stable','please answer','[]',?,'notified',?)").bind(&request).bind(&a.id).bind(&b.id).bind(&turn).bind(db::now()).execute(&env.app.db).await.unwrap();
    let archived = db::ulid();
    sqlx::query("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES(?,?,?,'claude','archived',?)").bind(&archived).bind(&env.project_id).bind("archived-owner").bind(db::now()).execute(&env.app.db).await.unwrap();
    sqlx::query("UPDATE conversations SET bot_id=? WHERE id=?").bind(&archived).bind(&conv).execute(&env.app.db).await.unwrap();
    let new_conv = db::conversation_id(&env.app.db, &b.id).await.unwrap();
    assert_ne!(conv, new_conv);
    let mut headers = HeaderMap::new(); headers.insert("X-AM-Bot-Id", a.id.parse().unwrap()); headers.insert("X-AM-Bot-Token", "tok".parse().unwrap());
    let body: PromptIn = serde_json::from_value(json!({"text":"please answer","client_request_id":"stable","expect_result":true})).unwrap();
    let response = prompt_bot(State(env.app.clone()), Path(b.id.clone()), headers, Extension(RequestPrincipal::Bot(a.id)), Json(body)).await.unwrap();
    let value: Value = serde_json::from_slice(&axum::body::to_bytes(response.into_body(), 65536).await.unwrap()).unwrap();
    assert_eq!(value["request_id"], request); assert_eq!(value["state"], "notified"); assert_eq!(value["turn_id"], turn);
    let count: i64 = sqlx::query_scalar("SELECT count(*) FROM turns WHERE conversation_id=?").bind(new_conv).fetch_one(&env.app.db).await.unwrap();
    assert_eq!(count, 0);
}

#[tokio::test]
async fn first_request_holds_lock_during_sweep_and_respects_terminal_state() {
    for terminal in ["failed", "delivered"] {
        let env = crate::testing::env().await;
        let a = crate::testing::claude_bot(&env.app, &env.project_id, "race-source").await;
        let b = crate::testing::claude_bot(&env.app, &env.project_id, "race-target").await;
        let run = crate::testing::fake_run(&env.app, &b.id).await;
        sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(run).execute(&env.app.db).await.unwrap();
        let key = db::ulid();
        let turn = db::ulid();
        let conv = db::conversation_id(&env.app.db, &b.id).await.unwrap();
        let app = env.app.clone(); let key2 = key.clone(); let turn2 = turn.clone(); let conv2 = conv.clone();
        crate::race_point::arm("relay_request_after_insert", &key, move || async move {
            crate::runners::relay_requests::sweep(&app).await;
            let state: String = sqlx::query_scalar("SELECT state FROM relay_requests WHERE client_request_id=?").bind(&key2).fetch_one(&app.db).await.unwrap();
            assert_eq!(state, "pending", "sweep must skip the locked request");
            if terminal == "delivered" {
                sqlx::query("INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES(?,?,'web','in_flight','ok',?)").bind(&turn2).bind(&conv2).bind(db::now()).execute(&app.db).await.unwrap();
                sqlx::query("UPDATE relay_requests SET state='delivered',to_turn_id=? WHERE client_request_id=?").bind(&turn2).bind(&key2).execute(&app.db).await.unwrap();
            } else {
                sqlx::query("UPDATE relay_requests SET state='failed' WHERE client_request_id=?").bind(&key2).execute(&app.db).await.unwrap();
            }
        });
        let mut headers = HeaderMap::new(); headers.insert("X-AM-Bot-Id", a.id.parse().unwrap()); headers.insert("X-AM-Bot-Token", "tok".parse().unwrap());
        let body = serde_json::from_value(json!({"text":"work","client_request_id":key,"expect_result":true})).unwrap();
        let response = prompt_bot(State(env.app.clone()), Path(b.id.clone()), headers, Extension(RequestPrincipal::Bot(a.id)), Json(body)).await.unwrap();
        let value: Value = serde_json::from_slice(&axum::body::to_bytes(response.into_body(), 65536).await.unwrap()).unwrap();
        assert_eq!(value["state"], terminal);
        let count: i64 = sqlx::query_scalar("SELECT count(*) FROM turns WHERE conversation_id=?").bind(&conv).fetch_one(&env.app.db).await.unwrap();
        assert_eq!(count, if terminal == "delivered" { 1 } else { 0 });
        if terminal == "delivered" { assert_eq!(value["turn_id"], turn); } else { assert!(value["turn_id"].is_null()); }
    }
}

#[tokio::test]
async fn same_authenticated_request_id_queues_only_once() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "relay-idempotent-a").await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "relay-idempotent-b").await;
    let run = crate::testing::fake_run(&env.app, &b.id).await;
    sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(&run).execute(&env.app.db).await.unwrap();
    let mut h = HeaderMap::new();
    h.insert("X-AM-Bot-Id", a.id.parse().unwrap());
    h.insert("X-AM-Bot-Token", "tok".parse().unwrap());
    let body = json!({"text":"please answer","client_request_id":"stable-key","expect_result":true,"queue_if_busy":true});
    let mut ids = Vec::new();
    for _ in 0..2 {
        let response = prompt_bot(State(env.app.clone()), Path(b.id.clone()), h.clone(), Extension(RequestPrincipal::Bot(a.id.clone())), Json(serde_json::from_value(body.clone()).unwrap())).await.unwrap();
        let bytes = axum::body::to_bytes(response.into_body(), 1024 * 1024).await.unwrap();
        let value: Value = serde_json::from_slice(&bytes).unwrap();
        ids.push(value["request_id"].as_str().unwrap().to_string());
    }
    assert_eq!(ids[0], ids[1]);
    let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM relay_requests WHERE from_bot_id=? AND to_bot_id=?")
        .bind(&a.id).bind(&b.id).fetch_one(&env.app.db).await.unwrap();
    assert_eq!(n, 1);
    let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=?")
        .bind(&b.id).fetch_one(&env.app.db).await.unwrap();
    assert_eq!(n, 1);
}

/// #2069：群集請求被改派（`claim_target` 改 `to_bot_id`）之後，呼叫端照原樣重送給原目標，
/// 只能拿回原本那筆 request，不能再建一筆新的派工；不論它還在 pending 或已送達、已回覆。內容不符仍 409。
#[tokio::test]
async fn retrying_a_cluster_request_after_it_moved_returns_the_original() {
    let env = crate::testing::env().await;
    sqlx::query("UPDATE projects SET mode='expert' WHERE id=?").bind(&env.project_id).execute(&env.app.db).await.unwrap();
    let mut members = Vec::new();
    for (name, role) in [("mgr", "manager"), ("w1", "executor"), ("w2", "executor")] {
        let bot = crate::testing::claude_bot(&env.app, &env.project_id, name).await;
        sqlx::query("UPDATE bots SET role=?, model='claude-haiku-5-5' WHERE id=?").bind(role).bind(&bot.id).execute(&env.app.db).await.unwrap();
        let run = crate::testing::fake_run(&env.app, &bot.id).await;
        sqlx::query("UPDATE runs SET state='running', agent_status=?, runtime_role_policy=? WHERE id=?")
            .bind(if role == "manager" { "idle" } else { "working" }).bind(format!("{}:local:expert:{role}", env.project_id)).bind(run).execute(&env.app.db).await.unwrap();
        members.push(bot);
    }
    let (manager, a, b) = (&members[0], &members[1], &members[2]);
    let mut h = HeaderMap::new();
    h.insert("X-AM-Bot-Id", manager.id.parse().unwrap());
    h.insert("X-AM-Bot-Token", "tok".parse().unwrap());
    let send = |text: &'static str| {
        let (app, h, to, from) = (env.app.clone(), h.clone(), a.id.clone(), manager.id.clone());
        async move {
            let body = json!({"text":text,"client_request_id":"stable-key","expect_result":true,"cluster":"haiku"});
            prompt_bot(State(app), Path(to), h, Extension(RequestPrincipal::Bot(from)), Json(serde_json::from_value(body).unwrap())).await
        }
    };
    let first = send("work").await.unwrap();
    let first: Value = serde_json::from_slice(&axum::body::to_bytes(first.into_body(), 65536).await.unwrap()).unwrap();
    assert_eq!(first["delivery"], "pending", "{first}");
    let request = first["request_id"].as_str().unwrap().to_string();
    sqlx::query("UPDATE runs SET agent_status='idle' WHERE bot_id=?").bind(&b.id).execute(&env.app.db).await.unwrap();
    assert_eq!(crate::expert_cluster::claim_target(&env.app, &request, &a.id, "haiku").await.unwrap(), Some(b.id.clone()));
    sqlx::query("UPDATE runs SET agent_status='working' WHERE bot_id=?").bind(&b.id).execute(&env.app.db).await.unwrap();
    for state in ["pending", "delivered", "answered"] {
        sqlx::query("UPDATE relay_requests SET state=? WHERE id=?").bind(state).bind(&request).execute(&env.app.db).await.unwrap();
        let again = send("work").await.unwrap();
        let again: Value = serde_json::from_slice(&axum::body::to_bytes(again.into_body(), 65536).await.unwrap()).unwrap();
        assert_eq!(again["request_id"], request, "{state}: {again}");
        assert_eq!(again["state"], state, "{again}");
        let n: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM relay_requests WHERE from_bot_id=?").bind(&manager.id).fetch_one(&env.app.db).await.unwrap();
        assert_eq!(n, 1, "{state}: an identical retry must not create a second request");
    }
    let turns: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id IN (?,?)")
        .bind(&a.id).bind(&b.id).fetch_one(&env.app.db).await.unwrap();
    assert_eq!(turns, 0);
    assert!(matches!(send("different").await, Err(LcError::Conflict(_))), "same key with different text stays a conflict");
}

#[tokio::test]
async fn a_just_started_child_resolves_on_the_first_prompt() {
    let env = crate::testing::env().await;
    let app = env.app.clone();
    let client = crate::herdr::HerdrClient::new(env.dir.join("data/herdr.sock"));
    let (ws, root) = client.workspace_create("/tmp/p", "proj", json!({})).await.unwrap();
    let kid_pane = client.pane_split(&root.pane_id, "right", "/tmp/p", json!({})).await.unwrap();
    let parent = crate::testing::claude_bot(&app, &env.project_id, "relay-parent").await;
    let parent_agent = "am-relay-parent";
    let kid_agent = format!("{parent_agent}-lastq");
    sqlx::query("INSERT INTO runs(id,bot_id,state,agent_status,workspace_id,pane_id,agent_name,herdr_session,started_at) VALUES(?,?,'running','idle',?,?,?,'test',?)")
        .bind(db::ulid()).bind(&parent.id).bind(&ws.workspace_id).bind(&root.pane_id).bind(parent_agent).bind(db::now())
        .execute(&app.db).await.unwrap();
    *env.herdr.agents.lock().unwrap() = vec![
        json!({"name": parent_agent, "agent": "claude", "agent_status": "idle",
               "workspace_id": ws.workspace_id, "tab_id": root.tab_id, "pane_id": root.pane_id, "cwd": "/tmp/p"}),
        json!({"name": kid_agent, "agent": "claude", "agent_status": "idle",
               "workspace_id": ws.workspace_id, "tab_id": kid_pane.tab_id, "pane_id": kid_pane.pane_id, "cwd": "/tmp/p"}),
    ];
    crate::spawn_hints::claim(&app, &parent.id, &kid_pane.pane_id).await.unwrap();
    let adopted = || async { sqlx::query_scalar::<_, i64>("SELECT COUNT(*) FROM bots WHERE parent_bot_id = ?").bind(&parent.id).fetch_one(&app.db).await.unwrap() };
    assert_eq!(adopted().await, 0, "not yet adopted: the periodic reconcile has not run");
    let Json(result) = resolve_relay_target(State(app.clone()), Extension(RequestPrincipal::Bot(parent.id.clone())), Query(RelayResolveQuery { target: kid_agent.clone() })).await.unwrap();
    assert_eq!(adopted().await, 1);
    let kid = db::bot(&app.db, result["to_bot_id"].as_str().unwrap()).await.unwrap().unwrap();
    assert_eq!(kid.parent_bot_id.as_deref(), Some(parent.id.as_str()));
}

fn active_query(from: &str) -> RelayRequestsQuery {
    RelayRequestsQuery { from: Some(from.into()), to: None, open: None, active: Some("1".into()) }
}

#[test]
fn active_phase_follows_the_target_lamp_and_turn_queue() {
    assert_eq!(active_phase("pending", None, None, false), Some("queued"));
    assert_eq!(active_phase("delivered", Some("queued"), Some("idle"), false), Some("queued"));
    assert_eq!(active_phase("delivered", Some("queued"), Some("blocked"), false), Some("queued"));
    assert_eq!(active_phase("delivered", Some("in_flight"), Some("blocked"), false), Some("blocked"));
    assert_eq!(active_phase("delivered", Some("in_flight"), Some("working"), false), Some("running"));
    assert_eq!(active_phase("delivered", Some("in_flight"), Some("idle"), false), Some("running"));
    assert_eq!(active_phase("notified", Some("completed"), Some("working"), true), Some("running"));
    assert_eq!(active_phase("notified", Some("completed"), Some("idle"), true), None);
    assert_eq!(active_phase("notified", Some("completed"), Some("working"), false), None);
    assert_eq!(active_phase("answered", None, None, false), None);
}

#[tokio::test]
async fn active_list_needs_from_and_only_shows_the_senders_open_work() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "active-a").await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "active-b").await;
    let err = list_relay_requests(State(env.app.clone()), Extension(RequestPrincipal::Bot(a.id.clone())), Query(RelayRequestsQuery { from: None, to: None, open: None, active: Some("1".into()) })).await.unwrap_err();
    assert_eq!(err.into_response().status(), StatusCode::BAD_REQUEST);
    let pending = db::ulid();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,'k1','你是 X 的執行者。#2309 接著做 /home/u/wt/task.md','[]','pending',?)")
        .bind(&pending).bind(&a.id).bind(&b.id).bind(db::now()).execute(&env.app.db).await.unwrap();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,answered_at) VALUES(?,?,?,'k2','done','[]','answered',?,?)")
        .bind(db::ulid()).bind(&a.id).bind(&b.id).bind(db::now()).bind(db::now()).execute(&env.app.db).await.unwrap();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,'k3','other','[]','pending',?)")
        .bind(db::ulid()).bind(&b.id).bind(&a.id).bind(db::now()).execute(&env.app.db).await.unwrap();
    let Json(result) = list_relay_requests(State(env.app.clone()), Extension(RequestPrincipal::Bot(a.id.clone())), Query(active_query(&a.id))).await.unwrap();
    let rows = result["requests"].as_array().unwrap();
    assert_eq!(rows.len(), 1, "{result}");
    assert_eq!(rows[0]["id"], pending);
    assert_eq!(rows[0]["phase"], "queued");
    assert_eq!(rows[0]["title"], "#2309 接著做 task.md");
    assert!(rows[0].get("prompt_text").is_none());
    assert!(rows[0]["work_started_at"].is_null());
}

#[tokio::test]
async fn active_list_hides_rows_the_caller_is_not_part_of() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "perm-a").await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "perm-b").await;
    let c = crate::testing::claude_bot(&env.app, &env.project_id, "perm-c").await;
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,'kp','x','[]','pending',?)")
        .bind(db::ulid()).bind(&a.id).bind(&b.id).bind(db::now()).execute(&env.app.db).await.unwrap();
    let Json(by_stranger) = list_relay_requests(State(env.app.clone()), Extension(RequestPrincipal::Bot(c.id.clone())), Query(active_query(&a.id))).await.unwrap();
    assert_eq!(by_stranger["requests"].as_array().unwrap().len(), 0, "{by_stranger}");
    let Json(by_target) = list_relay_requests(State(env.app.clone()), Extension(RequestPrincipal::Bot(b.id.clone())), Query(active_query(&a.id))).await.unwrap();
    assert_eq!(by_target["requests"].as_array().unwrap().len(), 1, "{by_target}");
}

#[tokio::test]
async fn active_list_lamps_a_delivered_request_by_the_target_run() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "lamp-a").await;
    let cases = [("in_flight", "blocked", "2026-12-05T01:00:00.000Z", "blocked"), ("in_flight", "working", "2026-12-05T02:00:00.000Z", "running"), ("queued", "idle", "2026-12-05T03:00:00.000Z", "queued")];
    let mut expected = Vec::new();
    for (i, (turn_status, agent, created, phase)) in cases.into_iter().enumerate() {
        let b = crate::testing::claude_bot(&env.app, &env.project_id, &format!("lamp-b{i}")).await;
        let conv = db::conversation_id(&env.app.db, &b.id).await.unwrap();
        let run = db::ulid();
        sqlx::query("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,started_at) VALUES(?,?,'running',?,?,?,?)")
            .bind(&run).bind(&b.id).bind(agent).bind(format!("pane-{run}")).bind(format!("lamp-{run}")).bind(db::now()).execute(&env.app.db).await.unwrap();
        let turn = db::ulid();
        sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'external',?,'pending',?)")
            .bind(&turn).bind(&conv).bind(&run).bind(turn_status).bind(created).execute(&env.app.db).await.unwrap();
        let request = db::ulid();
        sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_run_id,to_turn_id,state,created_at) VALUES(?,?,?,?,'x','[]',?,?,'delivered',?)")
            .bind(&request).bind(&a.id).bind(&b.id).bind(format!("k-{request}")).bind(&run).bind(&turn).bind(db::now()).execute(&env.app.db).await.unwrap();
        expected.push((request, phase, created));
    }
    let Json(result) = list_relay_requests(State(env.app.clone()), Extension(RequestPrincipal::Bot(a.id.clone())), Query(active_query(&a.id))).await.unwrap();
    let rows = result["requests"].as_array().unwrap();
    assert_eq!(rows.len(), 3, "{result}");
    for (id, phase, created) in &expected {
        let row = rows.iter().find(|r| r["id"] == id.as_str()).unwrap_or_else(|| panic!("{id} missing: {result}"));
        assert_eq!(row["phase"], *phase, "{row}");
        assert_eq!(row["work_started_at"], *created);
    }
}

#[tokio::test]
async fn active_rows_leave_out_notified_past_the_followup_window() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "window-a").await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "window-b").await;
    let old = (chrono::Utc::now() - chrono::Duration::hours(3)).to_rfc3339_opts(chrono::SecondsFormat::Millis, true);
    for i in 0..1000 {
        sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,notified_at) VALUES(?,?,?,?,'old','[]','notified',?,?)")
            .bind(db::ulid()).bind(&a.id).bind(&b.id).bind(format!("old-{i}")).bind(&old).bind(&old).execute(&env.app.db).await.unwrap();
    }
    let pending = db::ulid();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,'fresh','x','[]','pending',?)")
        .bind(&pending).bind(&a.id).bind(&b.id).bind(db::now()).execute(&env.app.db).await.unwrap();
    let cutoff = (chrono::Utc::now() - chrono::Duration::seconds(7200)).to_rfc3339_opts(chrono::SecondsFormat::Millis, true);
    let rows = relay_request_rows(&env.app, Some(&a.id), &active_query(&a.id), &cutoff).await.unwrap();
    let ids: Vec<&str> = rows.iter().map(|r| r.id.as_str()).collect();
    assert_eq!(ids, vec![pending.as_str()]);
}

#[tokio::test]
async fn active_list_keeps_a_notified_request_whose_target_is_still_working() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "keep-a").await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "keep-b").await;
    let conv = db::conversation_id(&env.app.db, &b.id).await.unwrap();
    let ago = |secs: i64| (chrono::Utc::now() - chrono::Duration::seconds(secs)).to_rfc3339_opts(chrono::SecondsFormat::Millis, true);
    let run = db::ulid();
    sqlx::query("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,started_at) VALUES(?,?,'running','working',?,?,?)")
        .bind(&run).bind(&b.id).bind(format!("pane-{run}")).bind(format!("keep-{run}")).bind(db::now()).execute(&env.app.db).await.unwrap();
    let turn = db::ulid();
    sqlx::query("INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,'web','completed','ok',?,?)")
        .bind(&turn).bind(&conv).bind(ago(700)).bind(ago(700)).execute(&env.app.db).await.unwrap();
    let continued = db::ulid();
    sqlx::query("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'external','in_flight','pending',?)")
        .bind(&continued).bind(&conv).bind(&run).bind(ago(300)).execute(&env.app.db).await.unwrap();
    let request = db::ulid();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_run_id,to_turn_id,state,created_at,notified_at) VALUES(?,?,?,?,'x','[]',?,?,'notified',?,?)")
        .bind(&request).bind(&a.id).bind(&b.id).bind(format!("k-{request}")).bind(&run).bind(&turn).bind(ago(900)).bind(ago(600)).execute(&env.app.db).await.unwrap();
    let Json(result) = list_relay_requests(State(env.app.clone()), Extension(RequestPrincipal::Bot(a.id.clone())), Query(active_query(&a.id))).await.unwrap();
    let rows = result["requests"].as_array().unwrap();
    assert_eq!(rows.len(), 1, "{result}");
    assert_eq!(rows[0]["id"], request);
    assert_eq!(rows[0]["phase"], "running", "{result}");
    assert_eq!(rows[0]["followup"]["state"], "waiting", "{result}");
}

#[tokio::test]
async fn origin_is_the_relay_request_whose_turn_the_sender_is_running() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "origin-a").await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "origin-b").await;
    let c = crate::testing::claude_bot(&env.app, &env.project_id, "origin-c").await;
    let conv = db::conversation_id(&env.app.db, &b.id).await.unwrap();
    let turn = db::ulid();
    sqlx::query("INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES(?,?,'web','in_flight','ok',?)")
        .bind(&turn).bind(&conv).bind(db::now()).execute(&env.app.db).await.unwrap();
    let relay = db::ulid();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES(?,?,?,'o1','x','[]',?,'delivered',?)")
        .bind(&relay).bind(&a.id).bind(&b.id).bind(&turn).bind(db::now()).execute(&env.app.db).await.unwrap();
    use crate::runners::relay_requests::origin_request_for;
    assert_eq!(origin_request_for(&env.app.db, &b.id).await.unwrap(), Some(relay.clone()));
    assert_eq!(origin_request_for(&env.app.db, &a.id).await.unwrap(), None);
    assert_eq!(origin_request_for(&env.app.db, &c.id).await.unwrap(), None);
    sqlx::query("UPDATE turns SET status='completed' WHERE id=?").bind(&turn).execute(&env.app.db).await.unwrap();
    assert_eq!(origin_request_for(&env.app.db, &b.id).await.unwrap(), None, "turn 已完成，不是處理轉達的回合");
}

#[tokio::test]
async fn relay_made_during_a_relayed_turn_records_its_origin_and_shows_for_the_first_sender() {
    let env = crate::testing::env().await;
    let a = crate::testing::claude_bot(&env.app, &env.project_id, "chain-a").await;
    let b = crate::testing::claude_bot(&env.app, &env.project_id, "chain-b").await;
    let c = crate::testing::claude_bot(&env.app, &env.project_id, "chain-c").await;
    let conv = db::conversation_id(&env.app.db, &b.id).await.unwrap();
    let turn = db::ulid();
    sqlx::query("INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES(?,?,'web','in_flight','ok',?)")
        .bind(&turn).bind(&conv).bind(db::now()).execute(&env.app.db).await.unwrap();
    let first = db::ulid();
    sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES(?,?,?,'o1','第一棒','[]',?,'delivered',?)")
        .bind(&first).bind(&a.id).bind(&b.id).bind(&turn).bind(db::now()).execute(&env.app.db).await.unwrap();
    let run = crate::testing::fake_run(&env.app, &c.id).await;
    sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(&run).execute(&env.app.db).await.unwrap();
    let mut h = HeaderMap::new();
    h.insert("X-AM-Bot-Id", b.id.parse().unwrap());
    h.insert("X-AM-Bot-Token", "tok".parse().unwrap());
    let body = json!({"text":"轉給 C","client_request_id":"hop-c","expect_result":true,"queue_if_busy":true});
    let response = prompt_bot(State(env.app.clone()), Path(c.id.clone()), h, Extension(RequestPrincipal::Bot(b.id.clone())), Json(serde_json::from_value(body).unwrap())).await.unwrap();
    let bytes = axum::body::to_bytes(response.into_body(), 1024 * 1024).await.unwrap();
    let value: Value = serde_json::from_slice(&bytes).unwrap();
    let second = value["request_id"].as_str().unwrap().to_string();
    let origin: Option<String> = sqlx::query_scalar("SELECT origin_request_id FROM relay_requests WHERE id=?").bind(&second).fetch_one(&env.app.db).await.unwrap();
    assert_eq!(origin.as_deref(), Some(first.as_str()));
    let Json(listed) = list_relay_requests(State(env.app.clone()), Extension(RequestPrincipal::Bot(a.id.clone())), Query(active_query(&a.id))).await.unwrap();
    let rows = listed["requests"].as_array().unwrap();
    let hop = rows.iter().find(|r| r["id"] == second).expect("A 要看得到 B 轉給 C 的那筆");
    assert_eq!(hop["from_bot_id"], b.id);
    assert_eq!(hop["origin_from_bot_id"], a.id);
    let own = rows.iter().find(|r| r["id"] == first).expect("A 自己的那筆照舊");
    assert!(own["origin_from_bot_id"].is_null());

    sqlx::query("UPDATE turns SET status='completed' WHERE id=?").bind(&turn).execute(&env.app.db).await.unwrap();
    let other = crate::testing::claude_bot(&env.app, &env.project_id, "chain-other").await;
    let other_run = crate::testing::fake_run(&env.app, &other.id).await;
    sqlx::query("UPDATE runs SET agent_status='working' WHERE id=?").bind(&other_run).execute(&env.app.db).await.unwrap();
    let body = json!({"text":"B 自己的事","client_request_id":"own-d","expect_result":true,"queue_if_busy":true});
    let mut h = HeaderMap::new();
    h.insert("X-AM-Bot-Id", b.id.parse().unwrap());
    h.insert("X-AM-Bot-Token", "tok".parse().unwrap());
    prompt_bot(State(env.app.clone()), Path(other.id.clone()), h, Extension(RequestPrincipal::Bot(b.id.clone())), Json(serde_json::from_value(body).unwrap())).await.unwrap();
    let none: Option<String> = sqlx::query_scalar("SELECT origin_request_id FROM relay_requests WHERE from_bot_id=? AND to_bot_id=? AND client_request_id='own-d'").bind(&b.id).bind(&other.id).fetch_one(&env.app.db).await.unwrap();
    assert_eq!(none, None, "B 不在處理轉達的回合時派工，不記來源");
}

#[tokio::test]
async fn active_chain_reaches_the_original_sender_within_three_hops() {
    let env = crate::testing::env().await;
    let mut ids = Vec::new();
    for name in ["hop-a", "hop-b", "hop-c", "hop-d", "hop-e", "hop-f"] {
        ids.push(crate::testing::claude_bot(&env.app, &env.project_id, name).await.id);
    }
    let mut requests: Vec<String> = Vec::new();
    let mut origin: Option<String> = None;
    for i in 0..5 {
        let id = db::ulid();
        sqlx::query("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,origin_request_id) VALUES(?,?,?,?,'x','[]','pending',?,?)")
            .bind(&id).bind(&ids[i]).bind(&ids[i + 1]).bind(format!("chain-{i}")).bind(db::now()).bind(&origin).execute(&env.app.db).await.unwrap();
        requests.push(id.clone());
        origin = Some(id);
    }
    let Json(listed) = list_relay_requests(State(env.app.clone()), Extension(RequestPrincipal::Bot(ids[0].clone())), Query(active_query(&ids[0]))).await.unwrap();
    let rows = listed["requests"].as_array().unwrap();
    let mut got: Vec<&str> = rows.iter().map(|r| r["id"].as_str().unwrap()).collect();
    got.sort();
    let mut want: Vec<&str> = requests[..4].iter().map(String::as_str).collect();
    want.sort();
    assert_eq!(got, want, "A 看得到自己與往下 3 層以內的轉達，第 4 層以後不看");
    let origin_of = |id: &str| rows.iter().find(|r| r["id"] == id).unwrap()["origin_from_bot_id"].clone();
    assert!(origin_of(&requests[0]).is_null());
    assert_eq!(origin_of(&requests[1]), ids[0].as_str());
    assert_eq!(origin_of(&requests[2]), ids[1].as_str());
    assert_eq!(origin_of(&requests[3]), ids[2].as_str());
}
