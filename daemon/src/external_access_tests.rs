use super::*;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

const PROXY_HOST: &str = "device.tail123.ts.net";

async fn local_listener() -> TcpListener {
    TcpListener::bind("127.0.0.1:0").await.unwrap()
}

fn external_ipv4() -> IpAddr {
    addresses()
        .unwrap()
        .into_iter()
        .find(IpAddr::is_ipv4)
        .expect("network interface with an IPv4 address")
}

fn management(listener: TcpListener, app: &Arc<App>) -> JoinHandle<io::Result<()>> {
    let router =
        crate::api::router(app.clone()).into_make_service_with_connect_info::<SocketAddr>();
    let shutdown = app.shutdown.clone();
    tokio::spawn(async move {
        axum::serve(listener, router)
            .with_graceful_shutdown(async move { shutdown.cancelled().await })
            .await
    })
}

async fn websocket(addr: SocketAddr, host: &str) -> TcpStream {
    let mut conn = TcpStream::connect(addr).await.unwrap();
    conn.write_all(format!(
        "GET /ws?token=test-token HTTP/1.1\r\nHost: {host}\r\nOrigin: http://{host}\r\nUpgrade: websocket\r\nConnection: upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
    ).as_bytes()).await.unwrap();
    let mut head = Vec::new();
    tokio::time::timeout(Duration::from_secs(3), async {
        while !head.ends_with(b"\r\n\r\n") {
            head.push(conn.read_u8().await.unwrap());
        }
    })
    .await
    .unwrap();
    assert!(
        head.starts_with(b"HTTP/1.1 101"),
        "{}",
        String::from_utf8_lossy(&head)
    );
    conn
}

async fn disconnected_websocket(conn: &mut TcpStream) {
    let mut buf = [0_u8; 4096];
    tokio::time::timeout(Duration::from_secs(3), async {
        while let Ok(1..) = conn.read(&mut buf).await {}
    })
    .await
    .expect("external websocket was not disconnected");
}

fn client() -> reqwest::Client {
    reqwest::Client::builder()
        .no_proxy()
        .timeout(Duration::from_secs(4))
        .build()
        .unwrap()
}

async fn set(client: &reqwest::Client, addr: SocketAddr, enabled: bool) -> reqwest::Response {
    client
        .put(format!("http://{addr}/api/settings/external-access"))
        .header("X-AM-Token", "test-token")
        .header(header::ORIGIN, format!("http://{addr}"))
        .json(&if enabled { json!({"enabled":true,"require_password":false}) } else { json!({"enabled":false}) })
        .send()
        .await
        .unwrap()
}

async fn post_hook(client: &reqwest::Client, addr: SocketAddr, bot: &crate::db::Bot, event: &str) {
    let reply = client
        .post(format!("http://{addr}/hook/claude"))
        .header("X-AM-Bot-Token", &bot.hook_token)
        .json(&json!({"bot_id": bot.id, "payload": {"hook_event_name": event}}))
        .send()
        .await
        .unwrap();
    assert_eq!(reply.status(), StatusCode::OK);
}

async fn settings_rig() -> (
    crate::testing::Env,
    TcpListener,
    SocketAddr,
    SocketAddr,
    u16,
) {
    let listener = local_listener().await;
    let local = listener.local_addr().unwrap();
    let external = SocketAddr::new(external_ipv4(), local.port());
    let preview = local_listener().await.local_addr().unwrap().port();
    let env = crate::testing::env_with_port(local.port()).await;
    env.app
        .cfg
        .update(|cfg| {
            cfg.preview.proxy_port = Some(preview);
            cfg.server.external_access = Some(false);
            Ok(())
        })
        .await
        .unwrap();
    (env, listener, local, external, preview)
}

#[tokio::test]
async fn macos_local_external_access_switches_real_sockets_and_drains_only_external_connections() {
    let (env, listener, local, external, preview) = settings_rig().await;
    let app = &env.app;
    let tcp_preview = SocketAddr::new(external.ip(), preview);
    let loopback_preview = SocketAddr::new(local.ip(), preview);
    let server = management(listener, app);
    start(app, false).await;
    let client = client();
    let local_session = format!("http://{local}/api/session");
    assert!(TcpStream::connect(external).await.is_err());
    assert!(TcpStream::connect(tcp_preview).await.is_err());
    assert_eq!(
        client
            .get(&local_session)
            .header(header::HOST, PROXY_HOST)
            .header(header::ORIGIN, format!("http://{PROXY_HOST}"))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        client
            .put(format!("http://{local}/api/settings/external-access"))
            .header(header::HOST, PROXY_HOST)
            .header("X-AM-Token", "test-token")
            .json(&json!({"enabled": true}))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    let mut local_ws = websocket(local, &local.to_string()).await;
    let bot = crate::testing::claude_bot(app, &env.project_id, "m4p").await;
    post_hook(&client, local, &bot, "SessionStart").await;

    let enabled = set(&client, local, true)
        .await
        .error_for_status()
        .unwrap()
        .json::<serde_json::Value>()
        .await
        .unwrap();
    assert_eq!(enabled["enabled"], true);
    assert!(enabled["urls"]
        .as_array()
        .unwrap()
        .contains(&json!(format!("http://{external}"))));
    assert_eq!(
        client
            .get(&local_session)
            .header(header::HOST, PROXY_HOST)
            .header(header::ORIGIN, format!("http://{PROXY_HOST}"))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::OK
    );
    assert_eq!(
        client
            .get(format!("http://{external}/api/session"))
            .header(header::ORIGIN, format!("http://{external}"))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::OK
    );
    assert_eq!(
        client
            .get(format!("http://{tcp_preview}/"))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::UNAUTHORIZED
    );
    assert_eq!(
        client
            .get(format!("http://{loopback_preview}/"))
            .header(header::HOST, PROXY_HOST)
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::UNAUTHORIZED
    );
    assert_eq!(
        client
            .put(format!("http://{external}/api/settings/external-access"))
            .header("X-AM-Bot-Id", &bot.id)
            .header("X-AM-Bot-Token", &bot.hook_token)
            .json(&json!({"enabled": false}))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    let mut external_ws = websocket(external, &external.to_string()).await;
    let mut proxied_ws = websocket(local, PROXY_HOST).await;
    let mut idle_tcp = TcpStream::connect(external).await.unwrap();

    let config_path = app.data_dir.join("config.toml");
    let reopened = crate::runners::app_ports_p2::load_config(config_path)
        .await
        .unwrap();
    assert_eq!(reopened.get().await.server.external_access, Some(true));

    assert_eq!(
        set(&client, local, false)
            .await
            .error_for_status()
            .unwrap()
            .json::<serde_json::Value>()
            .await
            .unwrap(),
        json!({"enabled":false,"available":false,"urls":[],"require_password":false,"password_set":false,"can_manage_password":true})
    );
    disconnected_websocket(&mut external_ws).await;
    disconnected_websocket(&mut proxied_ws).await;
    disconnected_websocket(&mut idle_tcp).await;
    assert!(TcpStream::connect(external).await.is_err());
    assert!(TcpStream::connect(tcp_preview).await.is_err());
    assert_eq!(
        client
            .get(format!("http://{loopback_preview}/"))
            .header(header::HOST, PROXY_HOST)
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        client.get(&local_session).header(header::ORIGIN, format!("http://{local}")).send().await.unwrap().status(),
        StatusCode::OK
    );
    post_hook(&client, local, &bot, "Stop").await;
    local_ws.write_all(&[0x89, 0x80, 0, 0, 0, 0]).await.unwrap();
    tokio::time::timeout(Duration::from_secs(3), async {
        loop {
            let opcode = local_ws.read_u8().await.unwrap();
            let len = local_ws.read_u8().await.unwrap() & 0x7f;
            let len = match len {
                126 => local_ws.read_u16().await.unwrap() as usize,
                127 => local_ws.read_u64().await.unwrap() as usize,
                len => len as usize,
            };
            local_ws.read_exact(&mut vec![0; len]).await.unwrap();
            if opcode == 0x8a {
                break;
            }
        }
    })
    .await
    .expect("local websocket must still answer a ping");
    app.shutdown.cancel();
    server.await.unwrap().unwrap();
}

#[tokio::test]
async fn external_access_rolls_back_all_listeners_when_the_preview_port_is_taken() {
    let (env, listener, local, external, preview) = settings_rig().await;
    let app = &env.app;
    let busy = TcpListener::bind(SocketAddr::new(external.ip(), preview))
        .await
        .unwrap();
    let server = management(listener, app);
    start(app, false).await;
    let reply = set(&client(), local, true).await;
    assert_eq!(reply.status(), StatusCode::CONFLICT);
    let reply = reply.json::<serde_json::Value>().await.unwrap();
    assert_eq!(reply["enabled"], false);
    assert_eq!(reply["available"], false);
    assert_eq!(reply["urls"], json!([]));
    assert!(reply["message"]
        .as_str()
        .unwrap()
        .contains(&format!(":{}", preview)));
    assert!(!app.allow_lan());
    assert_eq!(app.cfg.get().await.server.external_access, Some(false));
    assert!(TcpStream::connect(external).await.is_err());
    drop(busy);
    let reply = set(&client(), local, true).await;
    let status = reply.status();
    assert_eq!(status, StatusCode::OK, "{}", reply.text().await.unwrap());
    assert_eq!(set(&client(), local, false).await.status(), StatusCode::OK);
    app.shutdown.cancel();
    server.await.unwrap().unwrap();
}

#[cfg(target_os = "macos")]
#[tokio::test(start_paused = true)]
async fn macos_local_external_access_retries_a_transient_bind_conflict() {
    let busy = local_listener().await;
    let addr = busy.local_addr().unwrap();
    let mut binding = std::pin::pin!(bind_external_listener(addr, true));
    assert!(futures::poll!(&mut binding).is_pending());
    drop(busy);
    assert_eq!(binding.await.unwrap().local_addr().unwrap(), addr);
}

#[tokio::test]
async fn refresh_recovers_from_failed_startup_interface_enumeration() {
    let (env, listener, local, external, _) = settings_rig().await;
    let app = &env.app;
    app.cfg.update(|cfg| {
        cfg.server.external_access = Some(true);
        Ok(())
    }).await.unwrap();
    start_listeners(app, true, || Err(io::Error::other("test interface enumeration failure"))).await;
    assert!(!app.allow_lan());
    assert!(TcpStream::connect(external).await.is_err());

    refresh_interfaces(app, || Ok(BTreeSet::from([external.ip()]))).await;

    assert!(app.allow_lan());
    assert!(TcpStream::connect(external).await.is_ok());
    let server = management(listener, app);
    let active: serde_json::Value = client()
        .get(format!("http://{local}/api/settings/external-access"))
        .header("X-AM-Token", "test-token")
        .send().await.unwrap().json().await.unwrap();
    assert_eq!(active, json!({"enabled":true,"available":true,"urls":[format!("http://{external}")],"require_password":false,"password_set":false,"can_manage_password":true}));
    app.shutdown.cancel();
    server.await.unwrap().unwrap();
}

#[tokio::test]
async fn manual_disable_cancels_startup_interface_recovery() {
    let (env, listener, local, external, preview) = settings_rig().await;
    let app = &env.app;
    app.cfg.update(|cfg| {
        cfg.server.external_access = Some(true);
        Ok(())
    }).await.unwrap();
    let server = management(listener, app);
    start_listeners(app, true, || Err(io::Error::other("test interface enumeration failure"))).await;
    let pending: serde_json::Value = client()
        .get(format!("http://{local}/api/settings/external-access"))
        .header("X-AM-Token", "test-token")
        .send().await.unwrap().json().await.unwrap();
    assert_eq!(pending, json!({"enabled":true,"available":false,"urls":[],"require_password":false,"password_set":false,"can_manage_password":true}));
    let busy = TcpListener::bind(SocketAddr::new(external.ip(), preview)).await.unwrap();
    let conflict = set(&client(), local, true).await;
    assert_eq!(conflict.status(), StatusCode::CONFLICT);
    let conflict: serde_json::Value = conflict.json().await.unwrap();
    assert_eq!(conflict["enabled"], pending["enabled"]);
    assert_eq!(conflict["available"], pending["available"]);
    assert_eq!(conflict["urls"], pending["urls"]);
    drop(busy);
    assert_eq!(set(&client(), local, false).await.status(), StatusCode::OK);

    refresh_interfaces(app, || panic!("external refresh should no longer enumerate interfaces")).await;

    assert!(!app.allow_lan());
    assert_eq!(app.cfg.get().await.server.external_access, Some(false));
    assert!(TcpStream::connect(external).await.is_err());
    app.shutdown.cancel();
    server.await.unwrap().unwrap();
}

#[tokio::test]
async fn refresh_does_not_enable_a_daemon_that_started_with_external_access_off() {
    let (env, _listener, _, _, _) = settings_rig().await;
    let app = &env.app;
    start_listeners(app, false, || panic!("disabled startup should not enumerate interfaces")).await;
    app.cfg.update(|cfg| {
        cfg.server.external_access = Some(true);
        Ok(())
    }).await.unwrap();

    refresh_interfaces(app, || panic!("external refresh only retries an attempted startup")).await;

    assert!(!app.allow_lan());
    app.shutdown.cancel();
}

#[tokio::test]
async fn refresh_rebinds_the_preview_listener_after_the_startup_conflict_clears() {
    let (env, _listener, local, external, _) = settings_rig().await;
    let app = &env.app;
    let busy = local_listener().await;
    let port = busy.local_addr().unwrap().port();
    app.cfg.update(|cfg| {
        cfg.preview.proxy_port = Some(port);
        cfg.server.external_access = Some(true);
        Ok(())
    }).await.unwrap();
    let loopback_preview = SocketAddr::new(local.ip(), port);
    let external_preview = SocketAddr::new(external.ip(), port);
    let interfaces = || Ok(BTreeSet::from([external.ip()]));
    start_listeners(app, true, interfaces).await;
    assert!(app.allow_lan());
    assert!(TcpStream::connect(external_preview).await.is_err());
    drop(busy);

    refresh_interfaces(app, interfaces).await;

    assert!(TcpStream::connect(loopback_preview).await.is_ok());
    assert!(TcpStream::connect(external_preview).await.is_ok());
    app.shutdown.cancel();
}

#[tokio::test]
async fn external_access_migration_distinguishes_old_installations_from_first_launch() {
    let direct = Path::new("/usr/local/bin/agents-managerd");
    let bundle = Path::new("/Applications/AG Man.app/Contents/MacOS/agents-managerd");
    for (existing, windows, executable, expected) in [
        (false, false, direct, false),
        (false, false, bundle, false),
        (false, true, direct, false),
        (true, false, direct, true),
        (true, false, bundle, false),
        (true, true, direct, false),
    ] {
        let dir = crate::testing::scratch_dir("external-access-migration");
        let file = dir.join("config.toml");
        if existing {
            std::fs::write(&file, "[server]\nlisten = \"0.0.0.0:7788\"\n").unwrap();
            std::fs::File::create(dir.join("agents-manager.sqlite3")).unwrap();
        }
        let prepared = crate::startup::prepare(Some(file.clone()), None, Duration::ZERO).unwrap();
        assert_eq!(prepared.existing_install, existing);
        let store = crate::runners::app_ports_p2::load_config(file.clone())
            .await
            .unwrap();
        assert_eq!(
            initialize_config(&store, prepared.existing_install, windows, executable)
                .await
                .unwrap(),
            expected
        );
        assert_eq!(
            initialize_config(&store, true, !windows, direct)
                .await
                .unwrap(),
            expected
        );
        let reopened = crate::runners::app_ports_p2::load_config(file)
            .await
            .unwrap();
        assert_eq!(reopened.get().await.server.external_access, Some(expected));
        drop(prepared);
        drop(store);
        drop(reopened);
        std::fs::remove_dir_all(dir).unwrap();
    }
}

#[tokio::test]
async fn macos_local_existing_installation_keeps_direct_and_proxied_access_at_startup() {
    let (env, listener, local, external, _) = settings_rig().await;
    let app = &env.app;
    app.cfg
        .update(|cfg| {
            cfg.server.external_access = None;
            Ok(())
        })
        .await
        .unwrap();
    let persisted = initialize_config(
        &app.cfg,
        true,
        false,
        Path::new("/usr/local/bin/agents-managerd"),
    )
    .await
    .unwrap();
    let server = management(listener, app);
    start(app, persisted).await;
    let client = client();
    assert_eq!(
        client
            .get(format!("http://{external}/api/session"))
            .header(header::ORIGIN, format!("http://{external}"))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::OK
    );
    assert_eq!(
        client
            .get(format!("http://{local}/api/session"))
            .header(header::HOST, PROXY_HOST)
            .header(header::ORIGIN, format!("http://{PROXY_HOST}"))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::OK
    );
    let bot = crate::testing::claude_bot(app, &env.project_id, "remote").await;
    assert_eq!(
        client
            .get(format!("http://{external}/api/state"))
            .header("X-AM-Bot-Id", bot.id)
            .header("X-AM-Bot-Token", bot.hook_token)
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::OK
    );
    assert_eq!(app.cfg.get().await.server.external_access, Some(true));
    assert_eq!(set(&client, local, false).await.status(), StatusCode::OK);
    app.shutdown.cancel();
    server.await.unwrap().unwrap();
}

async fn device_socket(addr: SocketAddr, path: &str, origin: &str, ticket: Option<&str>) -> (String, TcpStream) {
    device_socket_with_host(addr, &addr.to_string(), path, origin, ticket).await
}

async fn device_socket_with_host(addr: SocketAddr, host: &str, path: &str, origin: &str, ticket: Option<&str>) -> (String, TcpStream) {
    let mut stream = TcpStream::connect(addr).await.unwrap();
    let protocols = ticket.map_or_else(String::new, |ticket| format!("Sec-WebSocket-Protocol: agm.v1, agm.ticket.{ticket}\r\n"));
    stream.write_all(format!(
        "GET {path} HTTP/1.1\r\nHost: {host}\r\nOrigin: {origin}\r\nUpgrade: websocket\r\nConnection: upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n{protocols}\r\n"
    ).as_bytes()).await.unwrap();
    let head = tokio::time::timeout(Duration::from_secs(3), async {
        let mut head = Vec::new();
        while !head.ends_with(b"\r\n\r\n") {
            head.push(stream.read_u8().await.unwrap());
        }
        String::from_utf8(head).unwrap()
    }).await.unwrap();
    (head, stream)
}

async fn change_password(client: &reqwest::Client, addr: SocketAddr, settings: serde_json::Value) -> reqwest::Response {
    client.put(format!("http://{addr}/api/settings/external-access"))
        .header(header::ORIGIN, format!("http://{addr}"))
        .header("X-AM-Token", "test-token")
        .json(&settings)
        .send().await.unwrap()
}

async fn device_login(client: &reqwest::Client, base: &str, password: &str) -> reqwest::Response {
    client.post(format!("{base}/api/auth/login"))
        .header(header::ORIGIN, base)
        .json(&json!({"password":password}))
        .send().await.unwrap()
}

async fn device_ticket(client: &reqwest::Client, base: &str, token: &str, path: &str) -> String {
    let response: serde_json::Value = client.post(format!("{base}/api/auth/ws-ticket"))
        .bearer_auth(token)
        .header(header::ORIGIN, base)
        .json(&json!({"path":path}))
        .send().await.unwrap().error_for_status().unwrap().json().await.unwrap();
    response["ticket"].as_str().unwrap().to_owned()
}

#[tokio::test]
async fn macos_local_external_password_controls_management_and_scopes_live_credentials() {
    let (env, listener, local, external, preview) = settings_rig().await;
    let app = &env.app;
    let local_base = format!("http://{local}");
    let base = format!("http://{external}");
    let preview_addr = SocketAddr::new(external.ip(), preview);
    let preview_origin = format!("http://{preview_addr}");
    let server = management(listener, app);
    crate::external_auth::initialize(app, false).await.unwrap();
    start(app, false).await;
    let client = client();

    let missing = change_password(&client, local, json!({"enabled":true})).await;
    assert_eq!(missing.status(), StatusCode::CONFLICT);
    assert!(!app.allow_lan());
    let configured = change_password(&client, local, json!({"enabled":true,"password":"isolated test password"})).await;
    assert_eq!(configured.status(), StatusCode::OK);
    let settings: serde_json::Value = configured.json().await.unwrap();
    assert_eq!(settings["require_password"], true);
    assert_eq!(settings["password_set"], true);
    assert!(!settings.to_string().contains("isolated test password"));
    let config = std::fs::read_to_string(app.data_dir.join("config.toml")).unwrap();
    assert!(config.contains("$argon2id$"));
    assert!(!config.contains("isolated test password"));

    for path in ["/api/session", "/api/state", "/api/healthz", "/api/attachments/missing", "/api/bots/missing/outbox/file?path=sample.txt"] {
        let response = client.get(format!("{base}{path}")).header(header::ORIGIN, &base).header("X-AM-Token", "test-token").send().await.unwrap();
        assert_eq!(response.status(), StatusCode::UNAUTHORIZED, "{path}");
        assert!(!response.text().await.unwrap().contains("test-token"));
    }
    assert_eq!(client.post(format!("{base}/api/bots/missing/attachments")).header(header::ORIGIN, &base).body("test file").send().await.unwrap().status(), StatusCode::UNAUTHORIZED);
    assert_eq!(client.get(format!("{local_base}/api/session")).header(header::ORIGIN, &local_base).send().await.unwrap().status(), StatusCode::OK);
    assert_eq!(client.get(format!("{local_base}/api/session")).header(header::HOST, PROXY_HOST).header("x-forwarded-proto", "https").send().await.unwrap().status(), StatusCode::UNAUTHORIZED);
    let proxy_origin = format!("https://{PROXY_HOST}");
    let proxied_login = client.post(format!("{local_base}/api/auth/login"))
        .header(header::HOST, PROXY_HOST).header(header::ORIGIN, &proxy_origin)
        .header("x-forwarded-proto", "https").json(&json!({"password":"isolated test password"}))
        .send().await.unwrap().error_for_status().unwrap().json::<serde_json::Value>().await.unwrap();
    let https_token = proxied_login["access_token"].as_str().unwrap();
    let proxied_state = || client.get(format!("{local_base}/api/state")).header(header::HOST, PROXY_HOST).bearer_auth(https_token);
    assert_eq!(proxied_state().header("x-forwarded-proto", "https").send().await.unwrap().status(), StatusCode::OK);
    assert_eq!(proxied_state().send().await.unwrap().status(), StatusCode::UNAUTHORIZED);
    let device_url = format!("{local_base}/api/settings/external-access/devices");
    let proxied_id: String = sqlx::query_scalar("SELECT id FROM external_device_sessions WHERE origin = ?")
        .bind(&proxy_origin).fetch_one(&app.db).await.unwrap();
    assert_eq!(client.delete(format!("{device_url}/{proxied_id}")).header("X-AM-Token", "test-token")
        .header(header::ORIGIN, &local_base).send().await.unwrap().status(), StatusCode::NO_CONTENT);
    assert_eq!(client.get(format!("{preview_origin}/")).send().await.unwrap().status(), StatusCode::UNAUTHORIZED);
    assert!(device_socket(external, "/ws?token=test-token", &base, None).await.0.starts_with("HTTP/1.1 401"));

    let bad = device_login(&client, &base, "wrong password").await;
    assert_eq!(bad.status(), StatusCode::UNAUTHORIZED);
    let body: serde_json::Value = device_login(&client, &base, "isolated test password").await.error_for_status().unwrap().json().await.unwrap();
    let token = body["access_token"].as_str().unwrap();
    let second: serde_json::Value = device_login(&client, &base, "isolated test password").await.error_for_status().unwrap().json().await.unwrap();
    let second_token = second["access_token"].as_str().unwrap();

    let state = || client.get(format!("{base}/api/state")).bearer_auth(token);
    let session = client.post(format!("{base}/api/session")).bearer_auth(token).header(header::ORIGIN, &base).send().await.unwrap();
    assert_eq!(session.status(), StatusCode::OK);
    assert!(session.headers().get(header::SET_COOKIE).is_none());
    let session: serde_json::Value = session.json().await.unwrap();
    assert_eq!(session["mode"], "device");
    assert!(session.get("token").is_none());
    assert_eq!(state().send().await.unwrap().status(), StatusCode::OK);
    assert_eq!(state().header(header::ORIGIN, &preview_origin).send().await.unwrap().status(), StatusCode::FORBIDDEN);
    assert_eq!(client.get(format!("{local_base}/api/state")).header(header::HOST, PROXY_HOST).header("x-forwarded-proto", "https").bearer_auth(token).send().await.unwrap().status(), StatusCode::UNAUTHORIZED);

    for content_type in ["text/plain", "application/x-www-form-urlencoded"] {
        let response = client.post(format!("{base}/api/settings/external-access/revoke-all"))
            .header(header::ORIGIN, &preview_origin)
            .header(header::CONTENT_TYPE, content_type)
            .body("fixture=true").send().await.unwrap();
        assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
    }
    assert_eq!(client.get(&base).send().await.unwrap().headers()[header::CONTENT_SECURITY_POLICY], "frame-ancestors 'self'");

    let shell = "/api/hosts/local/shells/w1%3Ap2/stream";
    let ws_token = device_ticket(&client, &base, token, "/ws").await;
    assert!(device_socket(external, "/ws", &preview_origin, Some(&ws_token)).await.0.starts_with("HTTP/1.1 403"));
    assert!(device_socket(external, shell, &base, Some(&ws_token)).await.0.starts_with("HTTP/1.1 401"));
    let (head, mut socket) = device_socket(external, "/ws", &base, Some(&ws_token)).await;
    assert!(head.starts_with("HTTP/1.1 101") && head.contains("sec-websocket-protocol: agm.v1"), "{head}");
    assert!(!head.contains(&ws_token));
    assert!(device_socket(external, "/ws", &base, Some(&ws_token)).await.0.starts_with("HTTP/1.1 401"));

    let devices: Vec<serde_json::Value> = client.get(&device_url).header("X-AM-Token", "test-token").send().await.unwrap().error_for_status().unwrap().json().await.unwrap();
    assert_eq!(devices.len(), 2);
    let second_id: String = sqlx::query_scalar("SELECT id FROM external_device_sessions ORDER BY id DESC LIMIT 1").fetch_one(&app.db).await.unwrap();
    assert_eq!(client.delete(format!("{device_url}/{second_id}")).header("X-AM-Token", "test-token").header(header::ORIGIN, &local_base).send().await.unwrap().status(), StatusCode::NO_CONTENT);
    assert_eq!(client.get(format!("{base}/api/state")).bearer_auth(second_token).send().await.unwrap().status(), StatusCode::UNAUTHORIZED);
    assert_eq!(state().send().await.unwrap().status(), StatusCode::OK);

    assert_eq!(change_password(&client, local, json!({"password":"replacement test password"})).await.status(), StatusCode::OK);
    disconnected_websocket(&mut socket).await;
    assert_eq!(state().send().await.unwrap().status(), StatusCode::UNAUTHORIZED);
    assert_eq!(device_login(&client, &base, "isolated test password").await.status(), StatusCode::UNAUTHORIZED);
    let fresh: serde_json::Value = device_login(&client, &base, "replacement test password").await.error_for_status().unwrap().json().await.unwrap();
    let fresh = fresh["access_token"].as_str().unwrap();
    let ticket = device_ticket(&client, &base, fresh, "/ws").await;
    let (_, mut fresh_socket) = device_socket(external, "/ws", &base, Some(&ticket)).await;
    assert_eq!(client.post(format!("{local_base}/api/settings/external-access/revoke-all"))
        .header("X-AM-Token", "test-token").header(header::ORIGIN, &local_base)
        .send().await.unwrap().status(), StatusCode::NO_CONTENT);
    disconnected_websocket(&mut fresh_socket).await;
    assert_eq!(client.get(format!("{base}/api/state")).bearer_auth(fresh).send().await.unwrap().status(), StatusCode::UNAUTHORIZED);

    assert_eq!(device_login(&client, &base, "replacement test password").await.status(), StatusCode::TOO_MANY_REQUESTS);

    assert_eq!(change_password(&client, local, json!({"require_password":false})).await.status(), StatusCode::OK);
    assert_eq!(client.get(format!("{base}/api/session")).header(header::ORIGIN, &base).send().await.unwrap().status(), StatusCode::OK);
    assert_eq!(set(&client, local, false).await.status(), StatusCode::OK);
    app.shutdown.cancel();
    server.await.unwrap().unwrap();
}


#[tokio::test]
async fn macos_local_vite_proxy_requests_require_origin_bound_device_credentials() {
    let (env, listener, local, _, _) = settings_rig().await;
    let app = &env.app;
    let server = management(listener, app);
    crate::external_auth::initialize(app, false).await.unwrap();
    start(app, false).await;
    let client = client();
    let local_base = format!("http://{local}");
    let vite_host = "agm:5173";
    let vite_origin = format!("http://{vite_host}");

    assert_eq!(change_password(&client, local, json!({"enabled":true,"password":"isolated proxy password"})).await.status(), StatusCode::OK);

    let session = || client.get(format!("{local_base}/api/session")).header(header::HOST, vite_host);
    let denied = session().header(header::ORIGIN, &vite_origin).header("X-AM-Token", "test-token").send().await.unwrap();
    assert_eq!(denied.status(), StatusCode::UNAUTHORIZED);
    assert!(!denied.text().await.unwrap().contains("test-token"));

    for path in ["/ws", "/api/hosts/local/shells/w1%3Ap2/stream"] {
        let (head, _) = device_socket_with_host(local, vite_host, path, &vite_origin, None).await;
        assert!(head.starts_with("HTTP/1.1 401"), "{path}: {head}");
    }

    let login = client.post(format!("{local_base}/api/auth/login"))
        .header(header::HOST, vite_host).header(header::ORIGIN, &vite_origin)
        .json(&json!({"password":"isolated proxy password"}))
        .send().await.unwrap().error_for_status().unwrap().json::<serde_json::Value>().await.unwrap();
    let token = login["access_token"].as_str().unwrap();
    assert_eq!(session().bearer_auth(token).header(header::ORIGIN, &vite_origin).send().await.unwrap().status(), StatusCode::OK);
    assert_eq!(session().bearer_auth(token).header(header::ORIGIN, "http://agm:7800").send().await.unwrap().status(), StatusCode::FORBIDDEN);
    let other_port = client.get(format!("{local_base}/api/session"))
        .header(header::HOST, "agm:7788").header(header::ORIGIN, "http://agm:7788")
        .bearer_auth(token).send().await.unwrap();
    assert_eq!(other_port.status(), StatusCode::UNAUTHORIZED);

    let ticket = client.post(format!("{local_base}/api/auth/ws-ticket"))
        .header(header::HOST, vite_host).header(header::ORIGIN, &vite_origin)
        .bearer_auth(token).json(&json!({"path":"/ws"}))
        .send().await.unwrap().error_for_status().unwrap().json::<serde_json::Value>().await.unwrap();
    let (head, mut socket) = device_socket_with_host(local, vite_host, "/ws", &vite_origin, ticket["ticket"].as_str()).await;
    assert!(head.starts_with("HTTP/1.1 101"), "{head}");
    assert_eq!(set(&client, local, false).await.status(), StatusCode::OK);
    disconnected_websocket(&mut socket).await;
    assert_eq!(session().bearer_auth(token).send().await.unwrap().status(), StatusCode::FORBIDDEN);
    app.shutdown.cancel();
    server.await.unwrap().unwrap();
}

#[test]
fn the_qr_uses_https_serve_handlers_that_actually_forward_to_management() {
    let status = json!({
        "TCP": {"443":{"HTTPS":true}, "9443":{"HTTPS":true}, "8080":{"HTTP":true}},
        "Web": {
            "host.test.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:7788"}}},
            "host.test.ts.net:9443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:7800"}}},
            "host.test.ts.net:8080":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:7788"}}}
        }
    });
    assert_eq!(tailscale_https_urls(&status, 7788), ["https://host.test.ts.net"]);
}
