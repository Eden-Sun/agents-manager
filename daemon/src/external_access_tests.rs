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
        .json(&json!({"enabled": enabled}))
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
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::OK
    );
    assert_eq!(
        client
            .get(format!("http://{external}/api/session"))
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
        json!({"enabled":false,"available":false,"urls":[]})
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
        client.get(&local_session).send().await.unwrap().status(),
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

async fn enable_once_the_port_frees(local: SocketAddr) -> reqwest::Response {
    for _ in 0..50 {
        let reply = set(&client(), local, true).await;
        if reply.status() == StatusCode::OK {
            return reply;
        }
        let text = reply.text().await.unwrap();
        assert!(text.contains("Address already in use"), "{text}");
        tokio::time::sleep(std::time::Duration::from_millis(100)).await;
    }
    panic!("the preview port stayed taken for five seconds");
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
    let reply = enable_once_the_port_frees(local).await;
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
    assert_eq!(active, json!({"enabled":true,"available":true,"urls":[format!("http://{external}")]}));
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
    assert_eq!(pending, json!({"enabled":true,"available":false,"urls":[]}));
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

async fn occupied_on_both(external: IpAddr) -> (TcpListener, TcpListener) {
    for _ in 0..20 {
        let loopback = local_listener().await;
        let port = loopback.local_addr().unwrap().port();
        if let Ok(other) = TcpListener::bind(SocketAddr::new(external, port)).await {
            return (loopback, other);
        }
    }
    panic!("no port was free on both loopback and {external}");
}

async fn refresh_until_bound(app: &Arc<App>, ip: IpAddr, addr: SocketAddr) {
    for _ in 0..20 {
        refresh_interfaces(app, || Ok(BTreeSet::from([ip]))).await;
        let bound = if addr.ip().is_loopback() {
            app.external_access.preview.get().unwrap().ready.load(Ordering::Acquire)
        } else {
            app.external_access.listeners.lock().await.contains_key(&addr)
        };
        if bound {
            assert!(TcpStream::connect(addr).await.is_ok());
            return;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    panic!("refresh never bound {addr}");
}

#[tokio::test]
async fn refresh_rebinds_the_preview_listener_after_the_startup_conflict_clears() {
    let (env, _listener, local, external, _) = settings_rig().await;
    let app = &env.app;
    let (busy_loopback, busy_external) = occupied_on_both(external.ip()).await;
    let port = busy_loopback.local_addr().unwrap().port();
    app.cfg.update(|cfg| {
        cfg.preview.proxy_port = Some(port);
        cfg.server.external_access = Some(true);
        Ok(())
    }).await.unwrap();
    let loopback_preview = SocketAddr::new(local.ip(), port);
    let external_preview = SocketAddr::new(external.ip(), port);
    start_listeners(app, true, || Ok(BTreeSet::from([external.ip()]))).await;
    assert!(app.allow_lan());
    assert!(!app.external_access.listeners.lock().await.contains_key(&external_preview));
    drop(busy_loopback);

    refresh_until_bound(app, external.ip(), loopback_preview).await;
    assert!(!app.external_access.listeners.lock().await.contains_key(&external_preview));
    drop(busy_external);

    refresh_until_bound(app, external.ip(), external_preview).await;
    assert!(TcpStream::connect(loopback_preview).await.is_ok());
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

#[test]
fn a_forwarded_client_address_is_trusted_only_with_the_gateway_secret() {
    let connect: SocketAddr = "127.0.0.1:5555".parse().unwrap();
    let forwarded: SocketAddr = "100.80.47.75:40000".parse().unwrap();
    let mut headers = HeaderMap::new();
    headers.insert(GATEWAY_ADDR_HEADER, forwarded.to_string().parse().unwrap());
    assert_eq!(client_peer(&headers, connect, None), connect);
    headers.insert(GATEWAY_SECRET_HEADER, "wrong".parse().unwrap());
    assert_eq!(client_peer(&headers, connect, Some("s3cret")), connect);
    headers.insert(GATEWAY_SECRET_HEADER, "s3cret".parse().unwrap());
    assert_eq!(client_peer(&headers, connect, Some("s3cret")), forwarded);
    headers.insert(GATEWAY_ADDR_HEADER, "not-an-address".parse().unwrap());
    assert_eq!(client_peer(&headers, connect, Some("s3cret")), unroutable_peer());
    headers.remove(GATEWAY_ADDR_HEADER);
    assert_eq!(client_peer(&headers, connect, Some("s3cret")), unroutable_peer());
    let external: SocketAddr = "100.80.47.75:40000".parse().unwrap();
    headers.insert(GATEWAY_ADDR_HEADER, forwarded.to_string().parse().unwrap());
    assert_eq!(client_peer(&headers, external, Some("s3cret")), external);
    assert!(!unroutable_peer().ip().is_loopback());
}

#[test]
fn a_gateway_address_is_ignored_unless_the_connection_itself_is_loopback() {
    let external: SocketAddr = "100.80.47.75:40000".parse().unwrap();
    let mut headers = HeaderMap::new();
    headers.insert(GATEWAY_SECRET_HEADER, "s3cret".parse().unwrap());
    headers.insert(GATEWAY_ADDR_HEADER, "127.0.0.1:1".parse().unwrap());
    assert_eq!(client_peer(&headers, external, Some("s3cret")), external);
    let mapped: SocketAddr = "[::ffff:127.0.0.1]:5555".parse().unwrap();
    let expected: SocketAddr = "127.0.0.1:1".parse().unwrap();
    assert_eq!(client_peer(&headers, mapped, Some("s3cret")), expected);
}
