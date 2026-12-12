//! Shared test fixtures: a mock herdr on a real unix socket, a daemon `App` over a throw-away
//! sqlite file and git repository, and a fake running `runs` row.
use crate::db;
use crate::state::App;
use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::sync::Arc;
use std::sync::Mutex as StdMutex;

/// Mock herdr on a real unix socket, one newline-JSON request per connection. Hook injection is
/// deliberately left to a live agent. `ensure_kind_installed` 不看機器的 PATH：測試 build 的
/// `App.kind_probe` 預設答「有」（`kind_probe.rs`；要走真的探測就自己 `set` 一個 runner）。
///
/// Knowingly differs from herdr 0.8.2: closing a tab's last pane does **not** reap the tab, so tests
/// can show the daemon tidies the tab up itself.
#[derive(Debug, Clone)]
pub struct MockTab {
    pub tab_id: String,
    pub workspace_id: String,
    pub label: String,
    pub panes: Vec<String>,
}

pub struct MockHerdr {
    pub workspaces: Arc<StdMutex<BTreeMap<String, String>>>,
    pub tabs: Arc<StdMutex<Vec<MockTab>>>,
    /// `pane.read` answers, per pane id.
    pub screens: Arc<StdMutex<BTreeMap<String, String>>>,
    /// `pane.read` revisions for static screens; race tests can bump a revision without changing text.
    screen_revisions: Arc<StdMutex<BTreeMap<String, u64>>>,
    /// `pane.process_info` argv, per pane id.
    pub argvs: Arc<StdMutex<BTreeMap<String, Vec<String>>>>,
    /// `pane.process_info` pid (default 1); only tests reading the process's account (SPEC §16.6) need it.
    pub pids: Arc<StdMutex<BTreeMap<String, i64>>>,
    /// `pane.process_info` 的 `shell_pid`，per pane id（沒設就不回，像讀不到的 herdr）。
    pub shell_pids: Arc<StdMutex<BTreeMap<String, i64>>>,
    pub default_shell_pid: Arc<StdMutex<Option<i64>>>,
    /// Every `(method, params)` sent, so a test can assert *how* the daemon asked.
    pub calls: Arc<StdMutex<Vec<(String, Value)>>>,
    /// Panes that behave like a TUI: typing lands in a composer, Enter moves it to the transcript.
    pub live: Arc<StdMutex<BTreeMap<String, LivePane>>>,
    /// Answer `pane.read` with `format: ansi` like a herdr that does not know the parameter.
    pub reject_ansi: Arc<std::sync::atomic::AtomicBool>,
    /// Accept `format: ansi` but answer `format: text`, like a herdr that ignores unknown params.
    pub ignore_ansi: Arc<std::sync::atomic::AtomicBool>,
    /// What `agent.list` and `agent.get` answer with.
    pub agents: Arc<StdMutex<Vec<Value>>>,
    /// 下一次（或下幾次）呼叫某個方法時要出的狀況，見 [`MockHerdr::fail_next`]。
    faults: Arc<StdMutex<Vec<(String, Fault)>>>,
    /// 先讓這個方法成功 `skip` 次，再套用 fault（#647 分段貼上的第 2 段）。
    defer: Arc<StdMutex<Vec<(String, usize, Fault)>>>,
    /// `agent.list` 回空陣列，但 `agent.get` 仍看得到 `agents`：模擬「清單暫時是空的、agent 其實還在」。
    pub hide_agent_list: Arc<std::sync::atomic::AtomicBool>,
    /// `pane.rename` 記下的標籤，per pane id（`pane.list` 與 `pane.get` 會帶出來）。
    pub labels: Arc<StdMutex<BTreeMap<String, String>>>,
    /// `events.subscribe` 回 ack 並把連線留著（不吐事件）。預設關：沒開時訂閱照舊回 `unsupported`，既有測試依賴它「訂閱不起來」。
    pub allow_subscribe: Arc<std::sync::atomic::AtomicBool>,
    pub cwds: Arc<StdMutex<BTreeMap<String, String>>>,
    pub foreground_cwds: Arc<StdMutex<BTreeMap<String, String>>>,
    /// `ping` 的回答 `(version, protocol)`；測 live-handoff 後版本變了（#254）。
    pub pong: Arc<StdMutex<(String, u32)>>,
    handle: tokio::task::JoinHandle<()>,
}

/// 一次 RPC 可以怎麼壞（#120／#147）：三種壞法對呼叫端意思不同——
/// herdr 明確拒絕＝什麼都沒做；連線斷了沒回＝不知道做了沒有，而且真的可能兩種都有。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Fault {
    /// herdr 回錯誤，什麼都不做（像 `pane_not_found`）。
    Refuse,
    /// 同 `Refuse`，但錯誤碼是指定的那個（像 `agent_blocked`，#149）。
    RefuseWith(&'static str),
    /// 收到請求就斷線，什麼都沒做、也沒回。
    DropBefore,
    /// 照做了（字進框、鍵按下去）才斷線，沒回。
    DropAfter,
}

impl Drop for MockHerdr {
    fn drop(&mut self) {
        self.handle.abort();
    }
}

/// A pane that reacts: `pane.send_text` fills the composer, Enter moves it into the transcript,
/// `ctrl+c` clears it, and every read redraws a spinner row so "the screen changed" is worthless
/// as evidence on its own (sol review 2026-09-14 #1).
#[derive(Clone, Default)]
pub struct LivePane {
    pub transcript: Vec<String>,
    pub composer: Vec<String>,
    pub reads: u32,
    /// Revision returned by fake `pane.read`; race tests can bump it without changing composer text.
    pub revision: u64,
    /// 像真的 herdr 0.9.5：`pane.read` 的 revision 恆為 0（#1909）。預設 false，其他測試維持 `revision.max(1)`。
    pub zero_revision: bool,
    /// 像真的 herdr 讀一顆歷史比要的列數還長的 pane：`pane.read` 回 `truncated: true`（截掉的是上面較舊的歷史，底部的框照樣完整）。
    pub long_history: bool,
    /// A TUI that eats the Enter: the text stays in the box.
    pub swallow_enter: bool,
    /// A TUI that throws the typed text away without submitting it (the 2026-09-14 incident).
    pub swallow_text: bool,
    /// Like claude's session transcript: every submitted message is appended as a user entry.
    pub transcript_file: Option<std::path::PathBuf>,
    /// Columns `pane.layout` reports for this pane; `None` answers like herdr without a layout.
    pub width: Option<u32>,
    /// Draw grok's boxed composer (`│ ❯ … │` over `╰── Grok 4.6 (low) ─╯`) instead of claude's.
    pub boxed: bool,
    /// Draw agy's screen (banner, rules, `> …` composer row) instead of claude's.
    pub agy: bool,
    /// Draw codex's unboxed `› …` composer and echo rows instead of claude's.
    pub codex: bool,
    /// claude's suggested next prompt: drawn dim in an empty composer, gone once anything is typed.
    pub suggestion: Option<String>,
    /// A TUI that ignores Tab: the dim suggestion stays where it was.
    pub swallow_tab: bool,
    /// claude 2.1.277+（#205）：Enter 時框裡有這些字就先拿掉、清過的字留在框裡，底下顯示 review 提示；再按一次才送出。
    pub strips_on_enter: Option<fn(char) -> bool>,
    /// 上面那個 review 提示（畫在框的下緣之後）。
    pub notice: Option<String>,
    /// 真的 herdr 0.9.1＋claude（2026-09-21 實測，#382）：一次 `pane.send_text` 超過這麼多位元組時，
    /// **最前面的這麼多位元組不見了**，只剩後面的進到框裡。`Some(1024)` 重現那個行為。
    pub send_text_drops_head_over: Option<usize>,
    /// 畫面列數（`pane.get` 的 `scroll.viewport_rows`）。有值時 claude 的框照真 claude 2.1.280 的樣子
    /// 最多畫 `rows/2 - 5` 列、只留最後幾列（#403）；`None` 時整段都畫、`pane.get` 不回 `scroll`。
    pub rows: Option<u32>,
    /// 不畫那條永遠在轉的 `✻ Crunching…` 假 spinner。stall watchdog 看到畫面上有進行中的 spinner 就當 agent 在忙、不判失敗不重送
    /// （issue #956），所以要驗「真的 stall 了」的測試得用一個沒有 spinner 的畫面。
    pub no_spinner: bool,
    /// claude 2.1.296 把使用者回音畫成灰底、整列寬（真機 2026-10-12 mac_builder，issue #1479）：herdr 的 styled 讀取會把列尾
    /// 補成一排空白。有值時 `❯ ` 開頭的回音列補空白到 `width`（沒設寬度就補到 120 欄）。
    pub pad_echo: bool,
    /// 送出去的字不在畫面上留回音列（被 spinner 擠出視窗、被重畫吃掉）：框空了，證據卻看不到。
    pub hide_echo: bool,
    /// Enter 沒有送出：框被重畫成這些列（TUI 把長句折行的樣子），字還是同一則（#1571／#1577 的守門測試用）。
    pub enter_redraws: Option<Vec<String>>,
    /// Enter 照常送出（寫進 transcript），但框裡接著出現這些列——別人開始打的下一則草稿（#1577 的測試用）。
    pub after_enter_composer: Option<Vec<String>>,
    /// #1876：冷快取選單遮住 composer；Resume 只關框，下一個 Enter 才可能送原訊息。
    pub cold_resume_menu: Option<String>,
    /// 下一次送出時先跳額度警告，保留尚未送出的 composer（合成首訊息變體）。
    pub cold_resume_on_submit: Option<String>,
    /// idle 警告也可能在貼字後、第一次 Enter 之前打開。
    pub cold_resume_on_type: Option<String>,
    /// 某些 CLI 變體選 Resume 後自動繼續先前的送出；送達確認不能再多按 Enter。
    pub cold_resume_submit_on_accept: bool,
}

/// 框裡的字送出去：進 transcript，有 transcript 檔就照 claude 的格式補一筆 user entry。
/// Enter 與 send-now 和弦（issue #103）共用這一段——兩顆鍵對框的效果一樣。
fn submit_composer(p: &mut LivePane) {
    if let Some(menu) = p.cold_resume_on_submit.take() {
        p.cold_resume_menu = Some(menu);
        return;
    }
    if let Some(redraw) = &p.enter_redraws {
        p.composer = redraw.clone();
        return;
    }
    if let Some(strips) = p.strips_on_enter {
        let removed: usize = p.composer.iter().map(|r| r.chars().filter(|c| strips(*c)).count()).sum();
        if removed > 0 {
            for r in p.composer.iter_mut() {
                r.retain(|c| !strips(c));
            }
            let what = if removed == 1 { "Removed 1 invisible character".to_string() } else { format!("Removed {removed} invisible characters") };
            p.notice = Some(format!("{what} · review and press Enter to send"));
            return;
        }
    }
    if !p.agy {
        p.notice = None;
    }
    let rows: Vec<String> = p.composer.drain(..).collect();
    if let (Some(path), false) = (&p.transcript_file, rows.is_empty()) {
        use std::io::Write as _;
        let entry = json!({"type": "user", "message": {"role": "user", "content": rows.join("\n")}});
        if let Ok(mut f) = std::fs::OpenOptions::new().create(true).append(true).open(path) {
            let _ = writeln!(f, "{entry}");
        }
    }
    if let Some(next) = p.after_enter_composer.take() {
        p.composer = next;
    }
    if p.hide_echo {
        return;
    }
    if let Some((first, rest)) = rows.split_first() {
        p.transcript.push(format!("❯ {first}"));
        for r in rest {
            p.transcript.push(format!("  {r}"));
        }
    }
}

impl LivePane {
    pub fn render(&self) -> String {
        if let Some(menu) = &self.cold_resume_menu {
            return menu.clone();
        }
        let mut out = String::new();
        if self.codex {
            for line in &self.transcript {
                out.push_str(&line.replacen("❯ ", "› ", 1));
                out.push('\n');
            }
            out.push('\n');
            match self.composer.split_first() {
                None => out.push_str("›\n"),
                Some((first, rest)) => {
                    out.push_str(&format!("› {first}\n"));
                    for r in rest {
                        out.push_str(&format!("  {r}\n"));
                    }
                }
            }
            out.push_str("\ngpt-6-astra low · ~/proj · Context 3% used\n");
            return out;
        }
        for line in &self.transcript {
            if self.agy {
                out.push_str(&line.replacen("❯ ", "> ", 1));
                out.push('\n');
                continue;
            }
            out.push_str(line);
            if self.pad_echo && line.starts_with("❯ ") {
                let cols = self.width.unwrap_or(120) as usize;
                out.push_str(&" ".repeat(cols.saturating_sub(line.chars().count())));
            }
            out.push('\n');
        }
        if !self.no_spinner {
            out.push_str(&format!("✻ Crunching… ({}s · esc to interrupt)\n", self.reads));
        }
        if self.agy {
            let rule = "────────────────────────────────────────";
            out.push_str(&format!(" Antigravity CLI 1.2.16\n Gemini 3.1 Pro\n\n{rule}\n"));
            match self.composer.split_first() {
                None => out.push_str(">\n"),
                Some((first, _)) => out.push_str(&format!("> {first}\n")),
            }
            out.push_str(&format!("{rule}\n"));
            if let Some(footer) = &self.notice {
                out.push_str(footer);
                out.push('\n');
            }
            return out;
        }
        if self.boxed {
            out.push_str("  ╭──────────────────────────────────────────╮\n");
            match self.composer.split_first() {
                None => out.push_str("  │ ❯                                        │\n"),
                Some((first, rest)) => {
                    out.push_str(&format!("  │ ❯ {first:<40} │\n"));
                    for r in rest {
                        out.push_str(&format!("  │   {r:<40} │\n"));
                    }
                }
            }
            out.push_str("  ╰──────────────── Grok 4.6 (low) · always-approve ─╯\n");
            return out;
        }
        out.push_str("─────────────────────────────────────────────\n");
        match self.composer.split_first() {
            None => match &self.suggestion {
                Some(s) => out.push_str(&format!("❯\u{a0}\u{1b}[2m{s}\u{1b}[0m\n")),
                None => out.push_str("❯\n"),
            },
            Some(_) => {
                let max = self.rows.map_or(usize::MAX, |r| crate::lifecycle::paste_check::claude_box_max_rows(r as usize).max(1));
                let shown = &self.composer[self.composer.len().saturating_sub(max)..];
                for (n, r) in shown.iter().enumerate() {
                    out.push_str(&format!("{}{r}\n", if n == 0 { "❯ " } else { "  " }));
                }
            }
        }
        out.push_str("─────────────────────────────────────────────\n");
        if let Some(n) = &self.notice {
            out.push_str(&format!("  {n}\n"));
        }
        out.push_str("  user. | proj | OP5 61% | 5h:53%(rst 2h 35m) | 7d:95%\n");
        out
    }
}

#[derive(Clone)]
struct MockState {
    workspaces: Arc<StdMutex<BTreeMap<String, String>>>,
    tabs: Arc<StdMutex<Vec<MockTab>>>,
    calls: Arc<StdMutex<Vec<(String, Value)>>>,
    agents: Arc<StdMutex<Vec<Value>>>,
    screens: Arc<StdMutex<BTreeMap<String, String>>>,
    screen_revisions: Arc<StdMutex<BTreeMap<String, u64>>>,
    live: Arc<StdMutex<BTreeMap<String, LivePane>>>,
    reject_ansi: Arc<std::sync::atomic::AtomicBool>,
    ignore_ansi: Arc<std::sync::atomic::AtomicBool>,
    argvs: Arc<StdMutex<BTreeMap<String, Vec<String>>>>,
    pids: Arc<StdMutex<BTreeMap<String, i64>>>,
    shell_pids: Arc<StdMutex<BTreeMap<String, i64>>>,
    default_shell_pid: Arc<StdMutex<Option<i64>>>,
    faults: Arc<StdMutex<Vec<(String, Fault)>>>,
    defer: Arc<StdMutex<Vec<(String, usize, Fault)>>>,
    hide_agent_list: Arc<std::sync::atomic::AtomicBool>,
    labels: Arc<StdMutex<BTreeMap<String, String>>>,
    allow_subscribe: Arc<std::sync::atomic::AtomicBool>,
    cwds: Arc<StdMutex<BTreeMap<String, String>>>,
    foreground_cwds: Arc<StdMutex<BTreeMap<String, String>>>,
    pong: Arc<StdMutex<(String, u32)>>,
    seq: Arc<std::sync::atomic::AtomicU64>,
}

/// `set_stale_agent` 記號的欄位名（只在替身內部用，回給 client 前拿掉）。
const STALE_KEY: &str = "__stale_agent";

fn is_stale(a: &Value) -> bool {
    a.get(STALE_KEY).and_then(Value::as_bool) == Some(true)
}

/// 回給 client 的 agent：拿掉替身內部的記號。
fn wire_agent(a: &Value) -> Value {
    let mut v = a.clone();
    if let Some(o) = v.as_object_mut() {
        o.remove(STALE_KEY);
    }
    v
}

/// 下一顆 MockHerdr 的 id 起點（行程全域）。
static MOCK_SEQ_BASE: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(1);

impl MockState {
    fn next(&self) -> u64 {
        self.seq.fetch_add(1, std::sync::atomic::Ordering::SeqCst)
    }
    fn pane_json(&self, pane_id: &str, tab: &MockTab, cwd: Option<&Value>) -> Value {
        let occupant = self
            .agents
            .lock()
            .unwrap()
            .iter()
            .find(|a| !is_stale(a) && a.get("pane_id").and_then(Value::as_str) == Some(pane_id))
            .cloned();
        let pane_cwd = self.cwds.lock().unwrap().get(pane_id).cloned();
        let fg_cwd = self.foreground_cwds.lock().unwrap().get(pane_id).cloned();
        let mut v = json!({
            "pane_id": pane_id,
            "workspace_id": tab.workspace_id,
            "tab_id": tab.tab_id,
            "cwd": cwd.cloned().or_else(|| pane_cwd.map(Value::String)).unwrap_or(Value::Null),
            "foreground_cwd": fg_cwd.map(Value::String).unwrap_or(Value::Null),
        });
        match occupant {
            Some(a) => {
                v["agent"] = a.get("agent").cloned().unwrap_or(Value::Null);
                v["agent_status"] = a.get("agent_status").cloned().unwrap_or(Value::Null);
            }
            None => v["agent_status"] = json!("unknown"),
        }
        if let Some(rows) = self.live.lock().unwrap().get(pane_id).and_then(|p| p.rows) {
            v["scroll"] = json!({"offset_from_bottom": 0, "max_offset_from_bottom": 0, "viewport_rows": rows});
        }
        if let Some(label) = self.labels.lock().unwrap().get(pane_id) {
            v["label"] = json!(label);
        }
        v
    }
    fn tab_json(t: &MockTab) -> Value {
        json!({"tab_id": t.tab_id, "workspace_id": t.workspace_id, "label": t.label,
               "pane_count": t.panes.len()})
    }
    fn new_tab(&self, workspace_id: &str, label: &str) -> (MockTab, String) {
        let n = self.next();
        let tab = MockTab {
            tab_id: format!("{workspace_id}:t{n}"),
            workspace_id: workspace_id.to_string(),
            label: label.to_string(),
            panes: vec![format!("{workspace_id}:p{n}")],
        };
        let pane = tab.panes[0].clone();
        self.tabs.lock().unwrap().push(tab.clone());
        (tab, pane)
    }
    fn find_pane(&self, pane_id: &str) -> Option<MockTab> {
        self.tabs.lock().unwrap().iter().find(|t| t.panes.iter().any(|p| p == pane_id)).cloned()
    }
    /// 替身認得的 pane：掛在某個 tab 上，或有任何一張表（畫面、live、argv、pid、agent）提到它。
    /// 真 herdr 對不認得的 pane 一律 `pane_not_found`（#1452）。
    fn knows(&self, pane_id: &str) -> bool {
        self.find_pane(pane_id).is_some()
            || self.live.lock().unwrap().contains_key(pane_id)
            || self.screens.lock().unwrap().contains_key(pane_id)
            || self.argvs.lock().unwrap().contains_key(pane_id)
            || self.pids.lock().unwrap().contains_key(pane_id)
            || self.shell_pids.lock().unwrap().contains_key(pane_id)
            || self.agents.lock().unwrap().iter().any(|a| !is_stale(a) && a.get("pane_id").and_then(Value::as_str) == Some(pane_id))
    }
}

impl MockHerdr {
    pub fn start(socket: std::path::PathBuf) -> MockHerdr {
        let _ = std::fs::remove_file(&socket);
        let listener = tokio::net::UnixListener::bind(&socket)
            .unwrap_or_else(|e| panic!("bind mock herdr socket {} ({} 位元組；macOS 上限 104): {e}", socket.display(), socket.as_os_str().len()));
        let state = MockState {
            workspaces: Default::default(),
            tabs: Default::default(),
            calls: Default::default(),
            agents: Default::default(),
            screens: Default::default(),
            screen_revisions: Default::default(),
            live: Default::default(),
            reject_ansi: Default::default(),
            ignore_ansi: Default::default(),
            argvs: Default::default(),
            pids: Default::default(),
            shell_pids: Default::default(),
            default_shell_pid: Default::default(),
            faults: Default::default(),
            defer: Default::default(),
            hide_agent_list: Default::default(),
            labels: Default::default(),
            allow_subscribe: Default::default(),
            cwds: Default::default(),
            foreground_cwds: Default::default(),
            pong: Arc::new(StdMutex::new(("mock".into(), 20))),
            seq: Arc::new(std::sync::atomic::AtomicU64::new(MOCK_SEQ_BASE.fetch_add(1_000_000, std::sync::atomic::Ordering::SeqCst))),
        };
        let (workspaces, tabs, calls, agents) =
            (state.workspaces.clone(), state.tabs.clone(), state.calls.clone(), state.agents.clone());
        let (screens, screen_revisions, argvs, pids, shell_pids) = (
            state.screens.clone(),
            state.screen_revisions.clone(),
            state.argvs.clone(),
            state.pids.clone(),
            state.shell_pids.clone(),
        );
        let default_shell_pid = state.default_shell_pid.clone();
        let (cwds, foreground_cwds) = (state.cwds.clone(), state.foreground_cwds.clone());
        let live = state.live.clone();
        let reject_ansi = state.reject_ansi.clone();
        let ignore_ansi = state.ignore_ansi.clone();
        let faults = state.faults.clone();
        let defer = state.defer.clone();
        let hide_agent_list = state.hide_agent_list.clone();
        let labels = state.labels.clone();
        let allow_subscribe = state.allow_subscribe.clone();
        let pong = state.pong.clone();
        let handle = tokio::spawn(async move {
            while let Ok((stream, _)) = listener.accept().await {
                let st = state.clone();
                tokio::spawn(async move {
                    use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
                    let (r, mut w) = stream.into_split();
                    let mut line = String::new();
                    if BufReader::new(r).read_line(&mut line).await.unwrap_or(0) == 0 {
                        return;
                    }
                    let req: Value = serde_json::from_str(line.trim()).unwrap_or(Value::Null);
                    let id = req.get("id").cloned().unwrap_or(Value::Null);
                    let method = req.get("method").and_then(Value::as_str).unwrap_or("").to_string();
                    let params = req.get("params").cloned().unwrap_or(json!({}));
                    st.calls.lock().unwrap().push((method.clone(), params.clone()));
                    {
                        let mut d = st.defer.lock().unwrap();
                        if let Some(i) = d.iter().position(|(m, _, _)| m == &method) {
                            if d[i].1 == 0 {
                                let (_, _, fault) = d.remove(i);
                                st.faults.lock().unwrap().insert(0, (method.clone(), fault));
                            } else {
                                d[i].1 -= 1;
                            }
                        }
                    }
                    let fault = {
                        let mut f = st.faults.lock().unwrap();
                        f.iter().position(|(m, _)| *m == method).map(|i| f.remove(i).1)
                    };
                    match fault {
                        Some(Fault::DropBefore) => return,
                        Some(f @ (Fault::Refuse | Fault::RefuseWith(_))) => {
                            let code = if let Fault::RefuseWith(c) = f { c } else { "injected_refusal" };
                            let out = json!({"id": id, "error": {"code": code, "message": format!("mock herdr refused {method}")}});
                            let mut bytes = serde_json::to_vec(&out).unwrap();
                            bytes.push(b'\n');
                            let _ = w.write_all(&bytes).await;
                            let _ = w.flush().await;
                            return;
                        }
                        Some(Fault::DropAfter) | None => {}
                    }
                    let wid_of = |k: &str| params.get(k).and_then(Value::as_str).unwrap_or("").to_string();
                    let out = match method.as_str() {
                        "ping" => {
                            let (v, p) = st.pong.lock().unwrap().clone();
                            json!({"id": id, "result": {"version": v, "protocol": p}})
                        }
                        "workspace.create" => {
                            let wid = format!("ws-{}", st.next());
                            let label = params.get("label").and_then(Value::as_str).unwrap_or("").to_string();
                            st.workspaces.lock().unwrap().insert(wid.clone(), label.clone());
                            let (tab, pane) = st.new_tab(&wid, &label);
                            json!({"id": id, "result": {
                                "workspace": {"workspace_id": wid, "label": label, "pane_count": 1},
                                "tab": MockState::tab_json(&tab),
                                "root_pane": st.pane_json(&pane, &tab, params.get("cwd"))}})
                        }
                        "workspace.get" => {
                            let wid = wid_of("workspace_id");
                            match st.workspaces.lock().unwrap().get(&wid).cloned() {
                                Some(label) => json!({"id": id, "result": {"workspace":
                                    {"workspace_id": wid, "label": label, "pane_count": 1}}}),
                                None => json!({"id": id, "error": {"code": "workspace_not_found", "message": format!("workspace {wid} not found")}}),
                            }
                        }
                        "workspace.list" => {
                            let wss: Vec<Value> = st
                                .workspaces
                                .lock()
                                .unwrap()
                                .iter()
                                .map(|(w, l)| json!({"workspace_id": w, "label": l, "pane_count": 1}))
                                .collect();
                            json!({"id": id, "result": {"type": "workspace_list", "workspaces": wss}})
                        }
                        "workspace.close" => {
                            let wid = wid_of("workspace_id");
                            st.workspaces.lock().unwrap().remove(&wid);
                            st.tabs.lock().unwrap().retain(|t| t.workspace_id != wid);
                            json!({"id": id, "result": {}})
                        }
                        "tab.create" => {
                            let wid = wid_of("workspace_id");
                            let label = params.get("label").and_then(Value::as_str).unwrap_or("").to_string();
                            if !st.workspaces.lock().unwrap().contains_key(&wid) {
                                json!({"id": id, "error": {"code": "workspace_not_found", "message": wid}})
                            } else {
                                let (tab, pane) = st.new_tab(&wid, &label);
                                json!({"id": id, "result": {"type": "tab_created",
                                    "tab": MockState::tab_json(&tab),
                                    "root_pane": st.pane_json(&pane, &tab, params.get("cwd"))}})
                            }
                        }
                        "tab.list" => {
                            let wid = wid_of("workspace_id");
                            if !wid.is_empty() && !st.workspaces.lock().unwrap().contains_key(&wid) {
                                json!({"id": id, "error": {"code": "workspace_not_found", "message": format!("workspace {wid} not found")}})
                            } else {
                                let tabs: Vec<Value> = st
                                    .tabs
                                    .lock()
                                    .unwrap()
                                    .iter()
                                    .filter(|t| wid.is_empty() || t.workspace_id == wid)
                                    .map(MockState::tab_json)
                                    .collect();
                                json!({"id": id, "result": {"type": "tab_list", "tabs": tabs}})
                            }
                        }
                        "tab.close" => {
                            let tid = wid_of("tab_id");
                            let mut tabs = st.tabs.lock().unwrap();
                            let before = tabs.len();
                            tabs.retain(|t| t.tab_id != tid);
                            if tabs.len() == before {
                                json!({"id": id, "error": {"code": "tab_not_found", "message": tid}})
                            } else {
                                json!({"id": id, "result": {"type": "ok"}})
                            }
                        }
                        "pane.split" => {
                            let target = wid_of("target_pane_id");
                            let mut tabs = st.tabs.lock().unwrap();
                            match tabs.iter_mut().find(|t| t.panes.iter().any(|p| *p == target)) {
                                None => json!({"id": id, "error": {"code": "pane_not_found", "message": target}}),
                                Some(t) => {
                                    let pane = format!("{}:p{}", t.workspace_id, st.next());
                                    t.panes.push(pane.clone());
                                    if let Some(c) = params.get("cwd").and_then(Value::as_str) {
                                        st.cwds.lock().unwrap().insert(pane.clone(), c.to_string());
                                    }
                                    json!({"id": id, "result": {"type": "pane_info", "pane": st.pane_json(&pane, t, params.get("cwd"))}})
                                }
                            }
                        }
                        "pane.close" => {
                            let pid = wid_of("pane_id");
                            let mut tabs = st.tabs.lock().unwrap();
                            for t in tabs.iter_mut() {
                                t.panes.retain(|p| *p != pid);
                            }
                            json!({"id": id, "result": {"type": "ok"}})
                        }
                        "pane.get" => {
                            let pid = wid_of("pane_id");
                            let occupant_tab = st.agents.lock().unwrap().iter().find(|a| !is_stale(a) && a.get("pane_id").and_then(Value::as_str) == Some(pid.as_str())).map(|a| MockTab {
                                tab_id: a.get("tab_id").and_then(Value::as_str).unwrap_or("tab-1").to_string(),
                                workspace_id: a.get("workspace_id").and_then(Value::as_str).unwrap_or("ws-1").to_string(),
                                label: String::new(),
                                panes: vec![],
                            });
                            match st.find_pane(&pid).or(occupant_tab) {
                                Some(t) => json!({"id": id, "result": {"type": "pane_info",
                                    "pane": st.pane_json(&pid, &t, None)}}),
                                None if st.live.lock().unwrap().get(&pid).is_some_and(|p| p.rows.is_some()) => {
                                    let t = MockTab { tab_id: "w0:t0".into(), workspace_id: "w0".into(), label: String::new(), panes: vec![] };
                                    json!({"id": id, "result": {"type": "pane_info", "pane": st.pane_json(&pid, &t, None)}})
                                }
                                None => json!({"id": id, "error": {"code": "pane_not_found", "message": pid}}),
                            }
                        }
                        "pane.move" => {
                            let pid = wid_of("pane_id");
                            let label = params
                                .get("destination")
                                .and_then(|d| d.get("label"))
                                .and_then(Value::as_str)
                                .unwrap_or("")
                                .to_string();
                            match st.find_pane(&pid) {
                                None => json!({"id": id, "error": {"code": "pane_not_found", "message": pid}}),
                                Some(prev) => {
                                    st.tabs.lock().unwrap().iter_mut().for_each(|t| t.panes.retain(|p| *p != pid));
                                    let n = st.next();
                                    let tab = MockTab {
                                        tab_id: format!("{}:t{n}", prev.workspace_id),
                                        workspace_id: prev.workspace_id.clone(),
                                        label,
                                        panes: vec![pid.clone()],
                                    };
                                    st.tabs.lock().unwrap().push(tab.clone());
                                    json!({"id": id, "result": {"type": "pane_move", "move_result": {
                                        "changed": true,
                                        "previous_pane_id": pid,
                                        "previous_workspace_id": prev.workspace_id,
                                        "previous_tab_id": prev.tab_id,
                                        "created_tab": MockState::tab_json(&tab),
                                        "pane": st.pane_json(&pid, &tab, None)}}})
                                }
                            }
                        }
                        "session.snapshot" => {
                            let tabs = st.tabs.lock().unwrap().clone();
                            let names: Vec<String> = st
                                .agents
                                .lock()
                                .unwrap()
                                .iter()
                                .filter_map(|a| a.get("pane_id").and_then(Value::as_str).map(String::from))
                                .collect();
                            let panes: Vec<Value> = tabs
                                .iter()
                                .flat_map(|t| t.panes.iter().map(|p| (t.workspace_id.clone(), p.clone())))
                                .map(|(ws, p)| json!({"pane_id": p, "workspace_id": ws, "agent": if names.contains(&p) { json!("x") } else { Value::Null }}))
                                .collect();
                            let wss: Vec<Value> = st
                                .workspaces
                                .lock()
                                .unwrap()
                                .iter()
                                .map(|(w, l)| json!({"workspace_id": w, "label": l}))
                                .collect();
                            json!({"id": id, "result": {"type": "session_snapshot", "snapshot":
                                {"workspaces": wss, "panes": panes,
                                 "tabs": tabs.iter().map(MockState::tab_json).collect::<Vec<_>>()}}})
                        }
                        "pane.read" if !matches!(params.get("source").and_then(Value::as_str),
                            None | Some("visible" | "recent" | "recent_unwrapped" | "detection")) =>
                        {
                            json!({"id": id, "error": {"code": "invalid_request", "message": format!(
                                "invalid request: unknown variant `{}`, expected one of `visible`, `recent`, `recent_unwrapped`, `detection`",
                                params["source"].as_str().unwrap_or_default())}})
                        }
                        "pane.read" if params.get("format").and_then(Value::as_str) == Some("ansi")
                            && st.reject_ansi.load(std::sync::atomic::Ordering::SeqCst) =>
                        {
                            json!({"id": id, "error": {"code": "invalid_params", "message": "unknown field `format`"}})
                        }
                        "pane.read" if !st.knows(&wid_of("pane_id")) && !st.screens.lock().unwrap().contains_key("*") => {
                            let pid = wid_of("pane_id");
                            json!({"id": id, "error": {"code": "pane_not_found", "message": format!("pane {pid} not found")}})
                        }
                        "pane.read" => {
                            let pid = wid_of("pane_id");
                            let live_read = {
                                let mut live = st.live.lock().unwrap();
                                live.get_mut(&pid).map(|p| {
                                    p.reads += 1;
                                    (p.render(), if p.zero_revision { 0 } else { p.revision.max(1) }, p.long_history)
                                })
                            };
                            let (text, revision, truncated) = live_read.unwrap_or_else(|| {
                                let screens = st.screens.lock().unwrap();
                                let text = screens.get(&pid).cloned().or_else(|| screens.get("*").cloned()).unwrap_or_default();
                                let revisions = st.screen_revisions.lock().unwrap();
                                let revision = revisions.get(&pid).or_else(|| revisions.get("*")).copied().unwrap_or(1);
                                (text, revision, false)
                            });
                            if text == "__READ_ERROR__" {
                                json!({"id": id, "error": {"code": "pane_unavailable", "message": "pane read failed"}})
                            } else {
                                let asked_ansi = params.get("format").and_then(Value::as_str) == Some("ansi");
                                let format = if asked_ansi && !st.ignore_ansi.load(std::sync::atomic::Ordering::SeqCst) { "ansi" } else { "text" };
                                json!({"id": id, "result": {"type": "pane_read", "read": {
                                    "pane_id": pid, "source": params.get("source").cloned().unwrap_or(json!("recent_unwrapped")),
                                    "format": format, "text": text, "revision": revision, "truncated": truncated}}})
                            }
                        }
                        "pane.wait_for_output" => {
                            let pid = wid_of("pane_id");
                            let needle = params.pointer("/match/value").and_then(Value::as_str).unwrap_or("").to_string();
                            let lines = params.get("lines").and_then(Value::as_u64).unwrap_or(u64::MAX) as usize;
                            let screen = st.live.lock().unwrap().get(&pid).map(LivePane::render);
                            let tail = |text: &str| {
                                let rows: Vec<&str> = text.lines().collect();
                                rows[rows.len().saturating_sub(lines)..].join("\n")
                            };
                            match screen {
                                None => json!({"id": id, "error": {"code": "pane_not_found", "message": format!("pane {pid} not found")}}),
                                Some(text) if !needle.is_empty() && tail(&text).contains(&needle) => {
                                    json!({"id": id, "result": {"pane_id": pid, "matched_line": needle,
                                        "read": {"pane_id": pid, "source": params.get("source").cloned(), "format": "text", "text": text, "revision": 0}}})
                                }
                                Some(_) => {
                                    let ms = params.get("timeout_ms").and_then(Value::as_u64).unwrap_or(0);
                                    tokio::time::sleep(std::time::Duration::from_millis(ms)).await;
                                    json!({"id": id, "error": {"code": "timeout", "message": "timed out waiting for output match"}})
                                }
                            }
                        }
                        "pane.process_info" if !st.knows(&wid_of("pane_id")) => {
                            let pid = wid_of("pane_id");
                            json!({"id": id, "error": {"code": "pane_not_found", "message": format!("pane {pid} not found")}})
                        }
                        "pane.process_info" => {
                            let pid = wid_of("pane_id");
                            let os_pid = st.pids.lock().unwrap().get(&pid).copied().unwrap_or(1);
                            let shell_pid = st.shell_pids.lock().unwrap().get(&pid).copied().or(*st.default_shell_pid.lock().unwrap());
                            match st.argvs.lock().unwrap().get(&pid).cloned() {
                                None => json!({"id": id, "result": {"process_info":
                                    {"pane_id": pid, "shell_pid": shell_pid, "foreground_processes": []}}}),
                                Some(argv) => json!({"id": id, "result": {"process_info": {"pane_id": pid, "shell_pid": shell_pid,
                                    "foreground_processes": [{"argv": argv, "argv0": argv.first().cloned(),
                                    "cwd": "/tmp/p", "pid": os_pid}]}}}),
                            }
                        }
                        "pane.layout" => {
                            let pid = wid_of("pane_id");
                            let width = st.live.lock().unwrap().get(&pid).and_then(|p| p.width);
                            match width {
                                Some(w) => json!({"id": id, "result": {"layout": {"panes": [
                                    {"pane_id": pid, "rect": {"x": 0, "y": 0, "width": w, "height": 40}}]}}}),
                                None if pid.is_empty() => json!({"id": id, "result": {"layout": {"panes": []}}}),
                                None => json!({"id": id, "error": {"code": "unsupported", "message": "no layout"}}),
                            }
                        }
                        "pane.send_text" if !st.knows(&wid_of("pane_id")) => {
                            let pid = wid_of("pane_id");
                            json!({"id": id, "error": {"code": "pane_not_found", "message": format!("pane {pid} not found")}})
                        }
                        "pane.send_text" => {
                            let pid = wid_of("pane_id");
                            let text = params.get("text").and_then(Value::as_str).unwrap_or("").to_string();
                            if let Some(p) = st.live.lock().unwrap().get_mut(&pid) {
                                let text = match p.send_text_drops_head_over {
                                    Some(cap) if text.len() > cap => {
                                        let mut cut = cap;
                                        while !text.is_char_boundary(cut) {
                                            cut += 1;
                                        }
                                        text[cut..].to_string()
                                    }
                                    _ => text,
                                };
                                if !p.swallow_text {
                                    for (n, line) in text.split('\n').enumerate() {
                                        match p.composer.last_mut() {
                                            Some(last) if n == 0 => last.push_str(line),
                                            _ => p.composer.push(line.to_string()),
                                        }
                                    }
                                }
                                if let Some(menu) = p.cold_resume_on_type.take() {
                                    p.cold_resume_menu = Some(menu);
                                }
                            }
                            json!({"id": id, "result": {"type": "ok"}})
                        }
                        "pane.send_keys" if !st.knows(&wid_of("pane_id")) => {
                            let pid = wid_of("pane_id");
                            json!({"id": id, "error": {"code": "pane_not_found", "message": format!("pane {pid} not found")}})
                        }
                        "pane.send_keys" => {
                            let pid = wid_of("pane_id");
                            let keys: Vec<String> = params
                                .get("keys")
                                .and_then(Value::as_array)
                                .map(|a| a.iter().filter_map(Value::as_str).map(|k| k.to_ascii_lowercase()).collect())
                                .unwrap_or_default();
                            if let Some(p) = st.live.lock().unwrap().get_mut(&pid) {
                                let mut prev = String::new();
                                for k in &keys {
                                    if let Some(menu) = &mut p.cold_resume_menu {
                                        if k == "up" {
                                            *menu = menu.replace("  ❯ Start a new conversation", "    Start a new conversation")
                                                .replace("    Resume\n", "  ❯ Resume\n")
                                                .replace("  ❯ 2. Start a new conversation", "    2. Start a new conversation")
                                                .replace("    1. Resume\n", "  ❯ 1. Resume\n");
                                        } else if k == "down" && menu.contains("❯ 1. Resume from summary") {
                                            *menu = menu.replace("❯ 1. Resume from summary", "  1. Resume from summary")
                                                .replace("  2. Resume full session as-is", "❯ 2. Resume full session as-is");
                                        } else if k == "down" && menu.contains("❯ 2. Resume full session as-is") {
                                            *menu = menu.replace("❯ 2. Resume full session as-is", "  2. Resume full session as-is")
                                                .replace("  3. Don't ask again", "❯ 3. Don't ask again");
                                        } else if k == "enter" && menu.lines().any(|l| { let t = l.trim(); matches!(t, "❯ Resume" | "❯ 1. Resume") || (t.starts_with("❯ 3.") && t.contains("Don't ask again")) }) {
                                            p.cold_resume_menu = None;
                                            if p.cold_resume_submit_on_accept {
                                                submit_composer(p);
                                            }
                                        }
                                        continue;
                                    }
                                    let send_now = k == "ctrl+s" && prev == "ctrl+x";
                                    match k.as_str() {
                                        "enter" if !p.swallow_enter => submit_composer(p),
                                        _ if send_now && !p.swallow_enter => submit_composer(p),
                                        "ctrl+c" => p.composer.clear(),
                                        "ctrl+u" => {
                                            p.composer.pop();
                                        }
                                        "tab" if !p.swallow_tab && p.composer.is_empty() => {
                                            if let Some(s) = p.suggestion.take() {
                                                p.composer = vec![s];
                                            }
                                        }
                                        _ => {}
                                    }
                                    prev.clone_from(k);
                                }
                            }
                            json!({"id": id, "result": {"type": "ok"}})
                        }
                        "agent.send_keys" => {
                            let target = wid_of("target");
                            let ctrl_c = params
                                .get("keys")
                                .and_then(Value::as_array)
                                .map(|keys| keys.iter().any(|k| k.as_str() == Some("ctrl+c")))
                                .unwrap_or(false);
                            if ctrl_c {
                                st.agents
                                    .lock()
                                    .unwrap()
                                    .retain(|a| a.get("ignore_ctrl_c").and_then(Value::as_bool) == Some(true)
                                        || (a.get("name").and_then(Value::as_str) != Some(target.as_str())
                                            && a.get("pane_id").and_then(Value::as_str) != Some(target.as_str())));
                            }
                            json!({"id": id, "result": {}})
                        }
                        "agent.start" => {
                            let name = wid_of("name");
                            let kind = wid_of("kind");
                            let pane_id = wid_of("pane_id");
                            let args = params
                                .get("args")
                                .and_then(Value::as_array)
                                .map(|a| a.iter().filter_map(Value::as_str).map(String::from).collect::<Vec<_>>())
                                .unwrap_or_default();
                            let tab = st.find_pane(&pane_id);
                            let (workspace_id, tab_id, cwd) = tab
                                .map(|t| (t.workspace_id, t.tab_id, params.get("cwd").and_then(Value::as_str).unwrap_or("/tmp/p").to_string()))
                                .unwrap_or_else(|| ("ws-1".into(), "tab-1".into(), "/tmp/p".into()));
                            let agent = json!({
                                "name": name,
                                "agent": kind,
                                "agent_status": "idle",
                                "workspace_id": workspace_id,
                                "tab_id": tab_id,
                                "pane_id": pane_id,
                                "cwd": cwd,
                                "interactive_ready": true,
                                "launch_pending": false,
                                "state_change_seq": 1,
                                "revision": 1,
                            });
                            st.argvs.lock().unwrap().insert(pane_id, args);
                            let mut agents = st.agents.lock().unwrap();
                            agents.retain(|a| a.get("name") != Some(&Value::String(name.clone())));
                            agents.push(agent.clone());
                            json!({"id": id, "result": {"agent": agent}})
                        }
                        "agent.rename" => {
                            let target = wid_of("target");
                            let name = params.get("name").and_then(Value::as_str).map(String::from);
                            let mut agents = st.agents.lock().unwrap();
                            let hit = agents.iter_mut().find(|a| {
                                a.get("pane_id").and_then(Value::as_str) == Some(target.as_str())
                                    || a.get("name").and_then(Value::as_str) == Some(target.as_str())
                            });
                            match hit {
                                Some(a) => {
                                    a["name"] = name.map(Value::from).unwrap_or(Value::Null);
                                    json!({"id": id, "result": {"agent": a.clone()}})
                                }
                                None => json!({"id": id, "error": {"code": "agent_not_found", "message": target}}),
                            }
                        }
                        "agent.wait" => {
                            let target = wid_of("target");
                            match st
                                .agents
                                .lock()
                                .unwrap()
                                .iter()
                                .find(|a| a.get("name").and_then(Value::as_str) == Some(target.as_str())
                                    || (!is_stale(a) && a.get("pane_id").and_then(Value::as_str) == Some(target.as_str())))
                                .cloned()
                            {
                                Some(agent) => json!({"id": id, "result": {"agent": agent}}),
                                None => json!({"id": id, "error": {"code": "agent_not_found", "message": format!("agent target {target} not found")}}),
                            }
                        }
                        "agent.list" => {
                            let agents = if st.hide_agent_list.load(std::sync::atomic::Ordering::SeqCst) {
                                vec![]
                            } else {
                                st.agents.lock().unwrap().iter().map(wire_agent).collect()
                            };
                            json!({"id": id, "result": {"agents": agents}})
                        }
                        "agent.get" => {
                            let target = wid_of("target");
                            let found = st
                                .agents
                                .lock()
                                .unwrap()
                                .iter()
                                .find(|a| {
                                    a.get("name").and_then(Value::as_str) == Some(target.as_str())
                                        || (!is_stale(a) && a.get("pane_id").and_then(Value::as_str) == Some(target.as_str()))
                                })
                                .cloned();
                            match found {
                                Some(a) => json!({"id": id, "result": {"agent": wire_agent(&a)}}),
                                None => json!({"id": id, "error": {"code": "agent_not_found", "message": format!("agent target {target} not found")}}),
                            }
                        }
                        "events.subscribe" if st.allow_subscribe.load(std::sync::atomic::Ordering::SeqCst) => {
                            let ack = json!({"id": id, "result": {"type": "subscription_started"}});
                            let mut bytes = serde_json::to_vec(&ack).unwrap();
                            bytes.push(b'\n');
                            let _ = w.write_all(&bytes).await;
                            let _ = w.flush().await;
                            std::future::pending::<()>().await;
                            return;
                        }
                        "pane.focus" if !st.knows(&wid_of("pane_id")) => {
                            let pid = wid_of("pane_id");
                            json!({"id": id, "error": {"code": "pane_not_found", "message": format!("pane {pid} not found")}})
                        }
                        "pane.focus" => json!({"id": id, "result": {"type": "ok"}}),
                        "pane.rename" if !st.knows(&wid_of("pane_id")) => {
                            let pid = wid_of("pane_id");
                            json!({"id": id, "error": {"code": "pane_not_found", "message": format!("pane {pid} not found")}})
                        }
                        "pane.rename" => {
                            let pid = wid_of("pane_id");
                            let label = wid_of("label");
                            st.labels.lock().unwrap().insert(pid, label);
                            json!({"id": id, "result": {"type": "ok"}})
                        }
                        "pane.list" => {
                            let wid = wid_of("workspace_id");
                            let tabs = st.tabs.lock().unwrap().clone();
                            let mut panes = Vec::new();
                            for t in tabs.iter().filter(|t| wid.is_empty() || t.workspace_id == wid) {
                                for p in &t.panes {
                                    panes.push(st.pane_json(p, t, None));
                                }
                            }
                            json!({"id": id, "result": {"type": "pane_list", "panes": panes}})
                        }
                        other => json!({"id": id, "error": {"code": "unsupported",
                                        "message": format!("mock herdr does not implement {other}")}}),
                    };
                    if fault == Some(Fault::DropAfter) {
                        return;
                    }
                    let mut bytes = serde_json::to_vec(&out).unwrap();
                    bytes.push(b'\n');
                    let _ = w.write_all(&bytes).await;
                    let _ = w.flush().await;
                });
            }
        });
        MockHerdr { workspaces, tabs, calls, agents, screens, screen_revisions, live, reject_ansi, ignore_ansi, argvs, pids, shell_pids, default_shell_pid, faults, defer, hide_agent_list, labels, allow_subscribe, cwds, foreground_cwds, pong, handle }
    }

    pub fn set_pane_cwd(&self, pane_id: &str, cwd: &str) {
        self.cwds.lock().unwrap().insert(pane_id.to_string(), cwd.to_string());
    }

    pub fn set_pane_foreground_cwd(&self, pane_id: &str, cwd: &str) {
        self.foreground_cwds.lock().unwrap().insert(pane_id.to_string(), cwd.to_string());
    }

    /// 接下來第一次呼叫 `method` 時照 `fault` 壞一次（排幾次就壞幾次，依序）。呼叫一樣記在 `calls` 裡。
    pub fn fail_next(&self, method: &str, fault: Fault) {
        self.faults.lock().unwrap().push((method.to_string(), fault));
    }

    /// 這個方法先成功 `skip` 次，下一次才套 `fault`。`skip = 1` 是「第 2 次才壞」。
    pub fn fail_after(&self, method: &str, skip: usize, fault: Fault) {
        self.defer.lock().unwrap().push((method.to_string(), skip, fault));
    }

    /// 同 [`MockHerdr::fail_next`]，但拿得進 `race_point` 的 `'static` 閉包：要在某一瞬間之後才壞的時候用（#157）。
    pub fn fail_later(&self) -> impl Fn(&str, Fault) + Send + Sync + 'static {
        let faults = self.faults.clone();
        move |method, fault| faults.lock().unwrap().push((method.to_string(), fault))
    }

    pub fn methods(&self) -> Vec<String> {
        self.calls.lock().unwrap().iter().map(|(m, _)| m.clone()).collect()
    }

    /// 這支方法收到的每一次參數，依序。`first_call` 只看得到第一次；要驗「按了哪些鍵、按了幾次」
    /// 得看全部（issue #103）。
    pub fn calls_to(&self, method: &str) -> Vec<Value> {
        self.calls.lock().unwrap().iter().filter(|(m, _)| m == method).map(|(_, p)| p.clone()).collect()
    }

    pub fn first_call(&self, method: &str) -> Option<Value> {
        self.calls.lock().unwrap().iter().find(|(m, _)| m == method).map(|(_, p)| p.clone())
    }

    /// Make this pane behave like a TUI (see [`LivePane`]). Returns nothing; inspect it with
    /// [`MockHerdr::pane`].
    pub fn live_pane(&self, pane_id: &str, pane: LivePane) {
        self.live.lock().unwrap().insert(pane_id.to_string(), pane);
    }

    /// 這顆 pane 之後改用 [`Self::set_screen`] 的固定畫面。
    pub fn drop_live_pane(&self, pane_id: &str) {
        self.live.lock().unwrap().remove(pane_id);
    }

    pub fn pane(&self, pane_id: &str) -> Option<LivePane> {
        self.live.lock().unwrap().get(pane_id).cloned()
    }

    pub fn set_agent_status(&self, pane_id: &str, status: &str) {
        for agent in self.agents.lock().unwrap().iter_mut() {
            if agent.get("pane_id").and_then(Value::as_str) == Some(pane_id) {
                agent["agent_status"] = json!(status);
            }
        }
    }

    /// Register an agent for `agent.get` / `agent.list`, with or without herdr's session binding.
    pub fn set_agent(&self, name: &str, pane_id: &str, session_bound: bool) {
        let mut agent = serde_json::Map::new();
        agent.insert("name".into(), json!(name));
        agent.insert("agent".into(), json!("claude"));
        agent.insert("agent_status".into(), json!("idle"));
        agent.insert("workspace_id".into(), json!("ws-1"));
        agent.insert("tab_id".into(), json!("tab-1"));
        agent.insert("pane_id".into(), json!(pane_id));
        if session_bound {
            agent.insert("agent_session".into(), json!({"agent": "claude", "kind": "id", "value": "sess-1"}));
        }
        self.agents.lock().unwrap().push(Value::Object(agent));
    }

    /// herdr 把名字從 pane 上拿掉之後的樣子（`agent start` 等不到準備好）：agent 還在、`agent.get <pane>` 查得到，沒有 `name`。
    pub fn set_unnamed_agent(&self, pane_id: &str, session: Option<&str>) {
        let mut agent = serde_json::Map::new();
        agent.insert("agent".into(), json!("claude"));
        agent.insert("agent_status".into(), json!("working"));
        agent.insert("workspace_id".into(), json!("ws-1"));
        agent.insert("tab_id".into(), json!("tab-1"));
        agent.insert("pane_id".into(), json!(pane_id));
        if let Some(sid) = session {
            agent.insert("agent_session".into(), json!({"agent": "claude", "kind": "id", "value": sid}));
        }
        self.agents.lock().unwrap().push(Value::Object(agent));
    }

    /// 重啟的瞬間：herdr 以名字查 agent 仍回舊的、已經關掉的 pane（名字還沒換過來；cb12b83d，2026-09-11 的事故）。
    /// 這是**暫態**，只給測試用。它只在 `agent.list`／`agent.get <名字>` 看得到；它住的 pane 已經不在，
    /// `pane.get`、`agent.get <pane>` 都查不到，所以它不算「agent 住在某顆 pane 上」——穩態的契約照舊，見 `set_agent`。
    pub fn set_stale_agent(&self, name: &str, closed_pane: &str) {
        let agent = json!({"name": name, "agent": "claude", "agent_status": "idle", "workspace_id": "ws-1",
            "tab_id": "tab-1", "pane_id": closed_pane, "cwd": "/tmp/p", STALE_KEY: true});
        self.agents.lock().unwrap().push(agent);
    }

    pub fn set_screen(&self, pane_id: &str, text: &str) {
        self.screens.lock().unwrap().insert(pane_id.to_string(), text.to_string());
    }
    /// 讓替身認得這顆 pane（一張空畫面）。`fake_run` 種的 `pane-<bot>` 不是真 herdr 會有的 pane，要的測試自己呼叫這個（#1452）。
    pub fn know_pane(&self, pane_id: &str) {
        self.screens.lock().unwrap().entry(pane_id.to_string()).or_default();
    }

    /// Capture-safe screen replacement for a race point; changing the screen also advances its revision.
    pub fn set_screen_later(&self) -> impl Fn(&str, &str) + Send + Sync + 'static {
        let screens = self.screens.clone();
        let revisions = self.screen_revisions.clone();
        move |pane_id, text| {
            screens.lock().unwrap().insert(pane_id.to_string(), text.to_string());
            let mut revisions = revisions.lock().unwrap();
            let revision = revisions.entry(pane_id.to_string()).or_insert(1);
            *revision = (*revision).saturating_add(1);
        }
    }

    /// Simulate a pane redraw that preserves its visible text but advances the revision.
    pub fn bump_screen_revision_later(&self) -> impl Fn(&str) + Send + Sync + 'static {
        let revisions = self.screen_revisions.clone();
        move |pane_id| {
            let mut revisions = revisions.lock().unwrap();
            let revision = revisions.entry(pane_id.to_string()).or_insert(1);
            *revision = (*revision).saturating_add(1);
        }
    }

    pub fn set_argv(&self, pane_id: &str, argv: &[&str]) {
        self.argvs.lock().unwrap().insert(pane_id.to_string(), argv.iter().map(|s| s.to_string()).collect());
    }

    pub fn set_pid(&self, pane_id: &str, pid: i64) {
        self.pids.lock().unwrap().insert(pane_id.to_string(), pid);
    }

    /// `pane.process_info` 回這個 `shell_pid`（§6.5e：GC 與打字前複查都從它走 `ps` 的行程樹）。
    pub fn set_shell_pid(&self, pane_id: &str, pid: i64) {
        self.shell_pids.lock().unwrap().insert(pane_id.to_string(), pid);
    }

    /// 沒有逐顆設定時，`pane.process_info` 回這個 `shell_pid`（新開的 pane 不知道 id 時用）。
    pub fn set_default_shell_pid(&self, pid: i64) {
        *self.default_shell_pid.lock().unwrap() = Some(pid);
    }

    pub fn tab(&self, tab_id: &str) -> Option<MockTab> {
        self.tabs.lock().unwrap().iter().find(|t| t.tab_id == tab_id).cloned()
    }

    pub fn tabs_in(&self, workspace_id: &str) -> Vec<MockTab> {
        self.tabs.lock().unwrap().iter().filter(|t| t.workspace_id == workspace_id).cloned().collect()
    }
}

pub struct Env {
    pub app: Arc<App>,
    pub project_id: String,
    pub repo: std::path::PathBuf,
    pub dir: std::path::PathBuf,
    pub herdr: MockHerdr,
}

impl Drop for Env {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.dir);
    }
}

/// 測試行程專屬的假家目錄（`crate::home::dir()` 在測試裡回它）：會寫使用者家目錄的程式碼不能碰真的 HOME。
/// 本機 claude bot 的 transcript 只有在它自己的 `CLAUDE_CONFIG_DIR/projects/` 底下才被信任（hook／讀取端的信任邊界）。
/// 測試要放 transcript 時用這個：把 bot 的 `CLAUDE_CONFIG_DIR` 指到 `root/claude-config`（保留既有 env），回傳裡面的路徑。
pub async fn trusted_transcript(app: &crate::state::App, bot_id: &str, root: &std::path::Path, name: &str) -> std::path::PathBuf {
    let config_dir = root.join("claude-config");
    let env_json: Option<String> = sqlx::query_scalar("SELECT env_json FROM bots WHERE id = ?").bind(bot_id).fetch_one(&app.db).await.unwrap();
    let mut env: serde_json::Map<String, serde_json::Value> =
        env_json.as_deref().and_then(|s| serde_json::from_str(s).ok()).unwrap_or_default();
    env.insert("CLAUDE_CONFIG_DIR".into(), serde_json::Value::String(config_dir.to_string_lossy().into_owned()));
    sqlx::query("UPDATE bots SET env_json = ? WHERE id = ?")
        .bind(serde_json::Value::Object(env).to_string())
        .bind(bot_id)
        .execute(&app.db)
        .await
        .unwrap();
    let dir = config_dir.join("projects/-t");
    std::fs::create_dir_all(&dir).unwrap();
    dir.join(name)
}

pub fn fake_home() -> std::path::PathBuf {
    crate::test_home::dir().to_path_buf()
}

/// 測試自己建的暫存資料目錄（`App` 的 `data_dir`）：註冊進來，最後一個 `Arc<App>` 掉了就由 `App` 的 `Drop` 刪掉
/// （`state.rs`）。以前這些 `app()` 輔助函式只建不刪，每跑一輪整樹測試 `/tmp` 多出上千個帶 sqlite 的目錄
/// （2026-10-01 實測 6GB、其中 4GB 是 supervisor 測試），ubuntu-ci 在 17:20 因為 ENOSPC 紅過一輪。
/// 只有註冊過的目錄才會被刪：重開同一個目錄的測試（`restart_app` 之類）不註冊，不受影響。
fn scratch_registry() -> &'static StdMutex<std::collections::HashSet<std::path::PathBuf>> {
    static R: std::sync::OnceLock<StdMutex<std::collections::HashSet<std::path::PathBuf>>> = std::sync::OnceLock::new();
    R.get_or_init(Default::default)
}

/// 寫一支測試用的假腳本（`content` 要以 `#!` 開頭）並確定它**已經可以被 exec**（issue #189）：並行的別條測試在別的執行緒
/// `fork` 時會短暫繼承這個檔案的寫入 fd，這段時間 exec 它回 `ETXTBSY`——不管是測試直接 exec，還是被測的程式去 exec。
/// shell 腳本在第一行後面插一行 `AM_TEST_EXEC_PROBE` 的守衛（有設就 `exit 0`），寫完用它 exec 一次、`ETXTBSY` 就重試
/// （[`crate::exec_retry`]，等的是條件不是時間）；exec 成功的那一刻沒有任何行程握著寫入 fd，之後不會再撞。
/// 不是 shell 的腳本（沒有守衛可插）只寫檔加 chmod。
pub fn write_exec(path: impl AsRef<std::path::Path>, content: impl AsRef<str>) {
    use std::os::unix::fs::PermissionsExt as _;
    let (path, content) = (path.as_ref(), content.as_ref());
    let (shebang, rest) = content.split_once('\n').unwrap_or((content, ""));
    assert!(shebang.starts_with("#!"), "script needs a shebang line: {shebang}");
    let is_shell = shebang.split_whitespace().any(|w| matches!(w.rsplit('/').next(), Some("sh" | "bash" | "zsh" | "dash")));
    let body = if is_shell { format!("{shebang}\n[ -z \"${{AM_TEST_EXEC_PROBE:-}}\" ] || exit 0\n{rest}") } else { content.to_string() };
    std::fs::write(path, body).unwrap();
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o755)).unwrap();
    if is_shell {
        let out = crate::exec_retry::output(std::process::Command::new(path).env("AM_TEST_EXEC_PROBE", "1")).unwrap();
        assert!(out.status.success(), "{}: {:?}", path.display(), out.status);
    }
}

/// ULID 的尾端 10 個隨機字元（50 bit）：測試暫存目錄名用它，不用整條 26 字元的 ULID。macOS 的 unix socket 路徑上限是 104 位元組
/// （`SUN_LEN`），`/private/var/folders/…/T/` 本身就佔 50 多個，目錄名再帶整條 ULID 加上 `/h.sock` 就超過、bind 回 InvalidInput
/// （#1964：夜間 macos-latest 一次紅 19 條 mock herdr 相關測試）。Linux 的 `/tmp` 短，一直沒碰到。
pub fn short_id() -> String {
    db::ulid()[16..].to_string()
}

/// `$TMPDIR/<prefix>-<short_id>`，已建好並註冊。除了 `App` 掉了就刪（見上），測試行程結束時也一定會掃掉（[`remove_at_exit`]）：
/// 只回一個 `PathBuf` 的輔助函式（沒有地方放 guard）靠這一條不留殘骸，測試 panic 也一樣。
/// 基底先 canonicalize（macOS 的 TMPDIR 在 `/var/…` → `/private/var/…`）：生產端回的路徑是 canonical 的，
/// 測試拿原始路徑比對會只在 macOS 紅（#1964）。Linux 的 /tmp 不是符號連結，canonicalize 是 no-op。
pub fn scratch_dir(prefix: &str) -> std::path::PathBuf {
    let dir = std::env::temp_dir().canonicalize().unwrap().join(format!("{prefix}-{}", short_id()));
    std::fs::create_dir_all(&dir).unwrap();
    scratch_registry().lock().unwrap_or_else(|e| e.into_inner()).insert(dir.clone());
    remove_at_exit(&dir);
    dir
}

/// 測試行程結束（`exit`）時刪掉這個檔案或目錄。`libc::atexit` 只掛一次；測試 harness 收尾走 `process::exit`，會跑到。
pub fn remove_at_exit(path: &std::path::Path) {
    static LIST: StdMutex<Vec<std::path::PathBuf>> = StdMutex::new(Vec::new());
    static HOOK: std::sync::Once = std::sync::Once::new();
    extern "C" fn sweep() {
        for p in LIST.lock().unwrap_or_else(|e| e.into_inner()).drain(..) {
            if std::fs::remove_dir_all(&p).is_err() {
                let _ = std::fs::remove_file(&p);
            }
        }
    }
    LIST.lock().unwrap_or_else(|e| e.into_inner()).push(path.to_path_buf());
    HOOK.call_once(|| {
        unsafe { libc::atexit(sweep) };
    });
}

/// 把測試自己組的暫存路徑（`temp_dir().join(…)`）登記成「行程結束時刪掉」，原樣回傳、**不建立**（有些測試要它先不存在）。
/// 測試 panic 在 `remove_dir_all` 之前、或根本沒寫清理，都不會再留殘骸（issue #763）。
pub fn track(path: std::path::PathBuf) -> std::path::PathBuf {
    remove_at_exit(&path);
    path
}

/// `true`＝這個目錄是 [`scratch_dir`] 建的、現在交還給呼叫端刪。
pub(crate) fn release_scratch(dir: &std::path::Path) -> bool {
    scratch_registry().lock().unwrap_or_else(|e| e.into_inner()).remove(dir)
}

/// The data directory is a **sibling** of the repo, so nothing the daemon writes lands in the checkout.
pub async fn env() -> Env {
    env_with_port(7799).await
}

pub(crate) async fn env_with_port(port: u16) -> Env {
    let dir = std::env::temp_dir().join(format!("am-test-{}", short_id()));
    let repo = dir.join("repo");
    let data = dir.join("data");
    std::fs::create_dir_all(&data).unwrap();
    git::init_repo(&repo);
    let pool = crate::app_ports_p1::open(&data.join("db.sqlite3")).await.unwrap();
    let cfg = crate::runners::app_ports_p2::load_config(data.join("config.toml")).await.unwrap();
    cfg.update(|c| {
        c.codex_history.enabled = true;
        Ok(())
    })
    .await
    .unwrap();
    let sock = data.join("herdr.sock");
    let herdr = MockHerdr::start(sock.clone());
    let client = crate::herdr::HerdrClient::new(sock);
    let app = App::new(
        pool,
        client.clone(),
        client,
        cfg,
        data.clone(),
        data.join("agents-managerd"),
        port,
        "test-token".into(),
        "test".into(),
        false,
    );
    app.set_startup_ready(false);
    crate::api_bot::startup_gate::barrier(&app).await;
    assert!(app.api_startup_gate.ready(), "synthetic no-API startup must succeed");
    app.set_startup_ready(true);
    app.connected.store(true, std::sync::atomic::Ordering::SeqCst);
    let pid = db::ulid();
    sqlx::query("INSERT INTO projects (id, path, label, host, created_at) VALUES (?,?,?, 'local', ?)")
        .bind(&pid)
        .bind(repo.to_string_lossy().to_string())
        .bind("proj")
        .bind(db::now())
        .execute(&app.db)
        .await
        .unwrap();
    Env { app, project_id: pid, repo, dir, herdr }
}

/// A second `App` on the same database and mock herdr, the way a restarted daemon would open them.
/// In-memory state (timers, pollers) starts empty; everything persisted is still there.
pub async fn restart_app(env: &Env) -> Arc<App> {
    restart_app_lan(env, false).await
}

/// Same as [`restart_app`] with `allow_lan` chosen (the packaged app has it off; dev/LAN daemons turn it on).
pub async fn restart_app_lan(env: &Env, allow_lan: bool) -> Arc<App> {
    let data = env.dir.join("data");
    let pool = crate::app_ports_p1::open(&data.join("db.sqlite3")).await.unwrap();
    let cfg = crate::runners::app_ports_p2::load_config(data.join("config.toml")).await.unwrap();
    let client = crate::herdr::HerdrClient::new(data.join("herdr.sock"));
    let app = App::new(
        pool,
        client.clone(),
        client,
        cfg,
        data.clone(),
        data.join("agents-managerd"),
        7799,
        "test-token".into(),
        "test".into(),
        allow_lan,
    );
    app.connected.store(true, std::sync::atomic::Ordering::SeqCst);
    app
}

/// Straight into the DB, not config.toml.
pub async fn claude_bot(app: &Arc<App>, project_id: &str, name: &str) -> db::Bot {
    let id = db::ulid();
    sqlx::query(
        "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at)
         VALUES (?,?,?,'claude','[]',0,1,'tok','user',?)",
    )
    .bind(&id)
    .bind(project_id)
    .bind(name)
    .bind(db::now())
    .execute(&app.db)
    .await
    .unwrap();
    db::bot(&app.db, &id).await.unwrap().unwrap()
}

/// Looks running to `prompt_grouped` with no live agent; the RPC then fails as
/// `delivery = "unknown"`, which lets a prompt's DB side be tested end to end.
pub async fn fake_run(app: &Arc<App>, bot_id: &str) -> String {
    let id = db::ulid();
    sqlx::query(
        "INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at)
         VALUES (?,?,'running','idle','ws-1',?, 'agent', 'test', ?)",
    )
    .bind(&id)
    .bind(bot_id)
    .bind(format!("pane-{bot_id}"))
    .bind(db::now())
    .execute(&app.db)
    .await
    .unwrap();
    id
}

/// 等到條件成立（巨集：條件裡可以 `.await`），回是否在期限內成立。
///
/// 測試裡「等背景工作做完」一律用這個，不要 `sleep(固定時間)` 之後直接斷言、也不要自己寫 `for _ in 0..N` 的短輪詢：
/// 完整測試同時跑上千條，runner 一慢，固定的短等待就偶發紅（#255、#256、quota_refresh）。這裡的期限只是**放棄的上限**
/// （30 秒，條件一成立就立刻回），不是成功的條件。要斷言「沒有發生」的事仍可以固定睡一下再看，那種只會在慢 runner 上少測到，不會翻紅。
macro_rules! eventually {
    ($cond:expr) => {{
        let deadline = std::time::Instant::now() + std::time::Duration::from_secs(30);
        loop {
            if $cond {
                break true;
            }
            if std::time::Instant::now() >= deadline {
                break false;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }
    }};
}
pub(crate) use eventually;

/// #831：「讀完、還沒寫」那一瞬插進一個**不相干**的 writer（沿用 #814 的手法）。在 `point`／`key` 掛一個一次性的動作：
/// 另開一條連線、`busy_timeout = 0`（不等鎖），拿得到寫鎖就當場寫一筆並 commit。
///
/// 動作跑完後格子裡是 `Some(true)`＝插進去了（deferred 交易就是這樣：讀快照因此過期，之後升級寫鎖直接
/// 517 BUSY_SNAPSHOT）、`Some(false)`＝被擋（交易從 BEGIN 就拿著寫鎖，[`db::begin_write`]）、`None`＝沒走到那個點。
/// 寫的是一張只有測試用的表：真的改到頁面才會讓快照過期，`UPDATE … WHERE 0` 那種不算。
pub fn arm_foreign_writer(file: &std::path::Path, point: &'static str, key: &str) -> Arc<StdMutex<Option<bool>>> {
    use sqlx::ConnectOptions;
    let seen = Arc::new(StdMutex::new(None::<bool>));
    let (file, cell) = (file.to_path_buf(), seen.clone());
    crate::race_point::arm(point, key, move || async move {
        let mut other = sqlx::sqlite::SqliteConnectOptions::new()
            .filename(&file)
            .busy_timeout(std::time::Duration::ZERO)
            .connect()
            .await
            .unwrap();
        let wrote = async {
            sqlx::query("BEGIN IMMEDIATE").execute(&mut other).await?;
            sqlx::query("CREATE TABLE IF NOT EXISTS am_test_foreign_writes (at TEXT NOT NULL)").execute(&mut other).await?;
            sqlx::query("INSERT INTO am_test_foreign_writes (at) VALUES (?)").bind(db::now()).execute(&mut other).await?;
            sqlx::query("COMMIT").execute(&mut other).await?;
            Ok::<_, sqlx::Error>(())
        }
        .await
        .is_ok();
        *cell.lock().unwrap() = Some(wrote);
    });
    seen
}

/// [`arm_foreign_writer`] 對著 `app` 的 DB。
pub fn arm_app_foreign_writer(app: &Arc<App>, point: &'static str, key: &str) -> Arc<StdMutex<Option<bool>>> {
    arm_foreign_writer(app.db.connect_options().get_filename(), point, key)
}

/// 讀取故障的注入：`table` 的 SELECT 全部壞掉（`no such table`），到 [`make_table_readable`] 為止。
/// 連線池的每條連線各有自己的 schema 快取：先在**同一條**連線上讀一次 `sqlite_master` 刷新，再 ALTER；
/// 不然剛好抽到沒看過上一次改動的連線，`ALTER` 在編譯階段就 `no such table`（時有時無）。
pub async fn make_table_unreadable(app: &Arc<App>, table: &str) {
    rename_table(app, table, &format!("{table}_unreadable")).await;
}

pub async fn make_table_readable(app: &Arc<App>, table: &str) {
    rename_table(app, &format!("{table}_unreadable"), table).await;
}

async fn rename_table(app: &Arc<App>, from: &str, to: &str) {
    let mut conn = app.db.acquire().await.unwrap();
    sqlx::query("SELECT count(*) FROM sqlite_master").fetch_one(&mut *conn).await.unwrap();
    sqlx::query(&format!("ALTER TABLE {from} RENAME TO {to}")).execute(&mut *conn).await.unwrap();
}

pub mod git {
    //! So the git tests never touch the repo they run in.
    use std::fs::Permissions;
    use std::path::{Path, PathBuf};
    use std::process::Command;
    use std::sync::OnceLock;

    pub fn run(dir: &std::path::Path, args: &[&str]) -> String {
        let o = Command::new("git")
            .args(args)
            .current_dir(dir)
            .env("GIT_AUTHOR_NAME", "am-test")
            .env("GIT_AUTHOR_EMAIL", "am-test@example.invalid")
            .env("GIT_COMMITTER_NAME", "am-test")
            .env("GIT_COMMITTER_EMAIL", "am-test@example.invalid")
            .output()
            .unwrap_or_else(|e| panic!("git {args:?}: {e}"));
        assert!(o.status.success(), "git {args:?} failed: {}", String::from_utf8_lossy(&o.stderr));
        String::from_utf8_lossy(&o.stdout).trim().to_string()
    }

    /// A repo with one commit, private to the caller. Git runs once per process; every repo is written out from that result.
    pub fn init_repo(dir: &PathBuf) {
        static SEED: OnceLock<Vec<(PathBuf, Option<Vec<u8>>, Permissions)>> = OnceLock::new();
        let seed = SEED.get_or_init(|| {
            let root = super::scratch_dir("am-git-seed");
            init_repo_with_git(&root);
            let mut entries = Vec::new();
            snapshot(&root, &root, &mut entries);
            std::fs::remove_dir_all(&root).unwrap();
            entries
        });
        std::fs::create_dir_all(dir).unwrap();
        for (path, bytes, permissions) in seed {
            let target = dir.join(path);
            match bytes {
                Some(bytes) => std::fs::write(&target, bytes).unwrap(),
                None => std::fs::create_dir(&target).unwrap(),
            }
            std::fs::set_permissions(&target, permissions.clone()).unwrap();
        }
    }

    /// Parents come before what is in them.
    fn snapshot(root: &Path, dir: &Path, entries: &mut Vec<(PathBuf, Option<Vec<u8>>, Permissions)>) {
        for entry in std::fs::read_dir(dir).unwrap() {
            let path = entry.unwrap().path();
            let metadata = std::fs::symlink_metadata(&path).unwrap();
            assert!(metadata.is_dir() || metadata.is_file(), "unexpected file type in the git seed: {}", path.display());
            let bytes = metadata.is_file().then(|| std::fs::read(&path).unwrap());
            entries.push((path.strip_prefix(root).unwrap().to_path_buf(), bytes, metadata.permissions()));
            if metadata.is_dir() {
                snapshot(root, &path, entries);
            }
        }
    }

    fn init_repo_with_git(dir: &Path) {
        run(dir, &["init", "--initial-branch=main", "-q"]);
        run(dir, &["config", "user.name", "am-test"]);
        run(dir, &["config", "user.email", "am-test@example.invalid"]);
        run(dir, &["config", "commit.gpgsign", "false"]);
        std::fs::write(dir.join("README.md"), "base\n").unwrap();
        run(dir, &["add", "-A"]);
        run(dir, &["commit", "-q", "-m", "base"]);
    }

    /// Each repo starts clean and valid, and nothing done in one shows up in another or in a repo made later.
    #[test]
    fn repos_from_the_seed_do_not_share_config_refs_index_or_objects() {
        let root = super::scratch_dir("am-git-seed-test");
        let [a, b, c] = ["a", "b", "c"].map(|name| root.join(name));
        init_repo(&a);
        init_repo(&b);
        let pristine = |dir: &PathBuf| {
            assert_eq!(run(dir, &["status", "--porcelain"]), "");
            run(dir, &["fsck", "--strict"]);
            assert_eq!(run(dir, &["for-each-ref", "--format=%(refname)"]), "refs/heads/main");
            assert_eq!(run(dir, &["ls-files"]), "README.md");
            assert_eq!(run(dir, &["rev-list", "--count", "--all"]), "1");
            assert_eq!(run(dir, &["config", "user.name"]), "am-test");
            assert_eq!(std::fs::read_to_string(dir.join("README.md")).unwrap(), "base\n");
        };
        pristine(&a);
        run(&a, &["config", "user.name", "changed"]);
        run(&a, &["branch", "other"]);
        std::fs::write(a.join("README.md"), "BASE\n").unwrap();
        std::fs::write(a.join("new.txt"), "new\n").unwrap();
        assert_eq!(run(&a, &["status", "--porcelain"]), "M README.md\n?? new.txt");
        run(&a, &["add", "-A"]);
        run(&a, &["commit", "-q", "-m", "second"]);
        std::fs::write(a.join("staged.txt"), "staged\n").unwrap();
        run(&a, &["add", "staged.txt"]);
        pristine(&b);
        init_repo(&c);
        pristine(&c);
        assert_eq!(run(&a, &["config", "user.name"]), "changed");
        assert_eq!(run(&a, &["rev-list", "--count", "main"]), "2");
        std::fs::remove_dir_all(&root).unwrap();
    }
}

#[cfg(test)]
mod mock_herdr_id_tests {
    /// issue #949：每顆 MockHerdr 的 id 從各自的空間起算；以前都從 1 起算，每條測試拿到同一組 `ws-N:pM`，
    /// 以 pane id 當 key 的 `race_point` 在不同測試之間互相吃動作。
    #[tokio::test]
    async fn two_mock_herdrs_never_hand_out_the_same_pane_ids() {
        let dir = super::scratch_dir("am-mock-ids");
        let (sock_a, sock_b) = (dir.join("a.sock"), dir.join("b.sock"));
        let _a = super::MockHerdr::start(sock_a.clone());
        let _b = super::MockHerdr::start(sock_b.clone());
        let (client_a, client_b) = (crate::herdr::HerdrClient::new(sock_a), crate::herdr::HerdrClient::new(sock_b));
        let (_, pane_a) = client_a.workspace_create("/tmp", "a", serde_json::json!({})).await.unwrap();
        let (_, pane_b) = client_b.workspace_create("/tmp", "b", serde_json::json!({})).await.unwrap();
        assert_ne!(pane_a.pane_id, pane_b.pane_id, "兩顆 mock 的 root pane id 不同");
        let _ = std::fs::remove_dir_all(&dir);
    }
}

#[cfg(test)]
mod write_exec_tests {
    /// 守衛只在探測那一次生效：寫完之後腳本照常跑，參數與 `$0` 都沒變；不是 shell 的腳本原樣寫、不插守衛。
    #[test]
    fn the_probe_guard_is_invisible_to_normal_runs_and_skipped_for_other_interpreters() {
        let dir = super::scratch_dir("am-write-exec");
        let sh = dir.join("echo.sh");
        super::write_exec(&sh, "#!/bin/sh\nprintf '%s|%s' \"$0\" \"$1\"\n");
        let out = std::process::Command::new(&sh).arg("x").output().unwrap();
        assert_eq!(String::from_utf8_lossy(&out.stdout), format!("{}|x", sh.display()));
        assert!(std::fs::read_to_string(&sh).unwrap().contains("AM_TEST_EXEC_PROBE"));

        let py = dir.join("noop.py");
        super::write_exec(&py, "#!/usr/bin/env python3\nprint('hi')\n");
        assert!(!std::fs::read_to_string(&py).unwrap().contains("AM_TEST_EXEC_PROBE"), "非 shell 不插守衛");
        let _ = std::fs::remove_dir_all(&dir);
    }
}

#[cfg(test)]
mod scratch_dir_canonical_tests {
    use super::*;

    /// #1964：`scratch_dir` 回的路徑就是登記與清理用的那個形式（canonical），`release_scratch` 認得它，
    /// 不會因為基底換成 canonical 而清不掉或重複登記。
    #[test]
    fn scratch_dir_is_canonical_and_registered_under_the_same_path() {
        let dir = scratch_dir("canon-check");
        assert_eq!(dir, dir.canonicalize().unwrap(), "scratch_dir 必須回 canonical 路徑");
        assert!(release_scratch(&dir), "回傳的路徑要跟登記時是同一個 key");
        assert!(!release_scratch(&dir), "交還一次之後就不再登記");
        std::fs::remove_dir_all(&dir).unwrap();
    }
}

#[cfg(test)]
mod scratch_leak_guard {
    use am_base::scratch_guard::{find_violations, scan_tree};

    /// issue #763：測試裡直接 `std::env::temp_dir().join(…)` 的目錄沒有人保證會刪，整樹跑一輪 `/tmp` 多出上萬個。
    /// 每一處都要過 `testing::track` / `testing::scratch_dir`（行程結束時一定掃掉）。
    /// 判斷邏輯只在 `am_base::scratch_guard::find_violations`（#1968），這裡只負責掃 daemon/src；`testing.rs` 自己免掃。
    #[test]
    fn no_test_builds_an_unregistered_path_under_temp_dir() {
        let bad = scan_tree(&std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("src"), &|p| p.ends_with("testing.rs"));
        assert!(bad.is_empty(), "wrap with crate::testing::track(…) or use testing::scratch_dir:\n{}", bad.join("\n"));
    }

    /// 與 am-base 的 `scratch_guard` 測試用同一份輸入（逐字相同），預期行號一致。
    #[test]
    fn same_input_gives_the_same_answer_as_am_base() {
        let sample = "let a = std::env::temp_dir().join(\"bad\");\nlet b = std::env::temp_dir().join(\"x\"); // scratch-guard: allow\nlet c = crate::test_dirs::scratch_dir(\"ok\");\nlet d = std::env::temp_dir().join(\"y\"); // scratch-guard: allow 正式程式碼有 Drop\n";
        let lines: Vec<usize> = find_violations(sample).iter().map(|(n, _)| *n).collect();
        assert_eq!(lines, vec![1, 2]);
    }
}

/// 替身對照真 herdr 0.9.3（protocol 22）的契約：替身不能讓真 herdr 不可能出現的狀態成立（#1451）。
#[cfg(test)]
mod mock_herdr_contract_tests {
    use super::*;
    use crate::herdr::{AgentStatus, HerdrClient, HerdrError};

    async fn start() -> (MockHerdr, HerdrClient) {
        let dir = scratch_dir("mock-herdr-contract");
        let mock = MockHerdr::start(dir.join("h.sock"));
        let client = HerdrClient::new(dir.join("h.sock"));
        (mock, client)
    }

    fn code_of(e: &anyhow::Error) -> String {
        e.downcast_ref::<HerdrError>().map(|h| h.code.clone()).unwrap_or_else(|| format!("{e:#}"))
    }

    #[tokio::test]
    async fn an_agents_pane_is_always_visible_to_pane_get() {
        let (mock, client) = start().await;
        mock.set_agent("a", "w9:p1", false);
        let pane = client.pane_get("w9:p1").await.unwrap().expect("agent 一定住在某顆 pane 上");
        assert_eq!(pane.agent.as_deref(), Some("claude"));
    }

    #[tokio::test]
    async fn an_empty_pane_answers_like_herdr_0_9_3() {
        let (_mock, client) = start().await;
        let (_ws, root) = client.workspace_create("/tmp", "w", json!({})).await.unwrap();
        let pane = client.pane_get(&root.pane_id).await.unwrap().unwrap();
        assert_eq!(pane.agent, None);
        assert_eq!(pane.agent_status, Some(AgentStatus::Unknown));
        let raw = client.call("pane.get", json!({"pane_id": root.pane_id})).await.unwrap();
        assert!(raw["pane"].get("agent").is_none(), "空 pane 沒有 agent 這個 key：{raw}");
    }

    #[tokio::test]
    async fn not_found_codes_match_herdr() {
        let (_mock, client) = start().await;
        let (_ws, root) = client.workspace_create("/tmp", "w", json!({})).await.unwrap();
        let cases = [
            ("agent.get", json!({"target": root.pane_id}), "agent_not_found"),
            ("agent.get", json!({"target": "nope"}), "agent_not_found"),
            ("workspace.get", json!({"workspace_id": "nope"}), "workspace_not_found"),
            ("tab.list", json!({"workspace_id": "nope"}), "workspace_not_found"),
            ("pane.get", json!({"pane_id": "nope"}), "pane_not_found"),
        ];
        for (method, params, want) in cases {
            let err = client.call(method, params).await.unwrap_err();
            assert_eq!(code_of(&err), want, "{method}");
        }
    }

    #[tokio::test]
    async fn a_layout_without_a_pane_id_does_not_contain_the_pane() {
        let (mock, client) = start().await;
        mock.live_pane("w9:p2", LivePane { width: Some(24), ..Default::default() });
        let raw = client.call("pane.layout", json!({"workspace_id": "w"})).await.unwrap();
        assert!(raw["layout"]["panes"].as_array().unwrap().is_empty(), "沒帶 pane_id 時真 herdr 回別的分頁，不含這顆：{raw}");
        assert_eq!(client.pane_size("w9:p2").await.unwrap(), Some((24, 40)));
    }

    #[tokio::test]
    async fn an_unknown_pane_is_not_found_for_every_pane_rpc() {
        let (_mock, client) = start().await;
        let p = "w9:pNope";
        let e = client.pane_read(p, "visible", 5).await.unwrap_err();
        assert_eq!(code_of(&e), "pane_not_found");
        assert!(crate::herdr::never_applied(&e), "讀取失敗不改任何東西");
        let e = client.pane_process_info(p).await.unwrap_err();
        assert_eq!(code_of(&e), "pane_not_found");
        let e = client.pane_shell(p).await.unwrap_err();
        assert_eq!(code_of(&e), "pane_not_found");
        let e = client.pane_send_text(p, "x").await.unwrap_err();
        assert_eq!(code_of(&e), "pane_not_found");
        assert!(crate::herdr::never_applied(&e), "送進不存在的 pane 什麼都沒送到");
        let e = client.pane_send_keys(p, &["enter"]).await.unwrap_err();
        assert_eq!(code_of(&e), "pane_not_found");
        assert!(crate::herdr::never_applied(&e));
    }

    #[tokio::test]
    async fn a_known_pane_keeps_answering() {
        let (mock, client) = start().await;
        mock.know_pane("w9:pK");
        client.pane_read("w9:pK", "visible", 5).await.unwrap();
        client.pane_process_info("w9:pK").await.unwrap();
        client.pane_shell("w9:pK").await.unwrap();
        client.pane_send_text("w9:pK", "x").await.unwrap();
        client.pane_send_keys("w9:pK", &["enter"]).await.unwrap();
        mock.set_screen("w9:pS", "hi");
        assert_eq!(client.pane_read("w9:pS", "visible", 5).await.unwrap().text, "hi");
        mock.set_screen("*", "any");
        assert_eq!(client.pane_read("w9:pAny", "visible", 5).await.unwrap().text, "any", "萬用畫面照舊讓任何 pane 讀得到");
        let e = client.pane_process_info("w9:pOther").await.unwrap_err();
        assert_eq!(code_of(&e), "pane_not_found", "萬用畫面不等於認得這顆 pane");
    }

    /// `fake_run` 種的 `pane-<bot>` 不是真 herdr 會有的 pane：要用它的測試得自己讓替身認得它（#1452）。
    #[tokio::test]
    async fn fake_run_alone_is_a_pane_herdr_does_not_know() {
        let e = env().await;
        let bot = claude_bot(&e.app, &e.project_id, "alfa").await;
        fake_run(&e.app, &bot.id).await;
        let pane = format!("pane-{}", bot.id);
        let err = e.app.herdr.pane_read(&pane, "visible", 5).await.unwrap_err();
        assert_eq!(code_of(&err), "pane_not_found");
        e.herdr.know_pane(&pane);
        e.app.herdr.pane_read(&pane, "visible", 5).await.unwrap();
    }

    #[tokio::test]
    async fn rename_and_list_round_trip() {
        let (mock, client) = start().await;
        let (_ws, root) = client.workspace_create("/tmp", "w", json!({})).await.unwrap();
        client.pane_rename(&root.pane_id, "scratch").await.unwrap();
        assert_eq!(mock.calls_to("pane.rename"), vec![json!({"pane_id": root.pane_id, "label": "scratch"})]);
        let listed = client.pane_list(None).await.unwrap();
        let me = listed.iter().find(|p| p.pane_id == root.pane_id).expect("剛開的 root pane 要列得出來");
        assert_eq!(me.agent_status, Some(AgentStatus::Unknown));
        assert!(client.pane_list(Some("nope")).await.unwrap().is_empty(), "不存在的 workspace 底下沒有 pane");
    }

    /// 重啟暫態：以名字查得到舊的、已關掉的 pane，但那顆 pane 本身查不到，也不能用 pane id 查到 agent。
    #[tokio::test]
    async fn a_stale_agent_is_found_by_name_only_and_its_closed_pane_is_gone() {
        let (mock, client) = start().await;
        mock.set_stale_agent("restarting", "w9:pOld");
        let by_name = client.call("agent.get", json!({"target": "restarting"})).await.unwrap();
        assert_eq!(by_name["agent"]["pane_id"], "w9:pOld");
        assert!(by_name["agent"].get(STALE_KEY).is_none(), "替身的記號不外露");
        assert!(client.pane_get("w9:pOld").await.unwrap().is_none(), "住的 pane 已經不在");
        let e = client.call("agent.get", json!({"target": "w9:pOld"})).await.unwrap_err();
        assert_eq!(code_of(&e), "agent_not_found", "暫態不是穩態：pane id 查不到它");
    }
}

/// 設定檔要跟 DB 對得上（投影會拒絕「只有 DB 有的專案」）：把測試環境的專案寫回 config.toml。
/// `testing::env` 只種 DB 那一列；bot 要從設定檔進來的測試先呼叫這個。
pub async fn seed_project_config(e: &Env) {
    let (pid, repo) = (e.project_id.clone(), e.repo.to_string_lossy().to_string());
    e.app
        .cfg
        .update(move |cfg| {
            cfg.projects.push(crate::config::ProjectCfg { mode: "parent_child".into(), role_policy: Default::default(), deputy: None, specialist_dispatch: true, handed_off_to: None, id: Some(pid), path: repo, label: "proj".into(), host: crate::config::LOCAL_HOST.into(), bots: vec![] });
            Ok(())
        })
        .await
        .unwrap();
}

/// 讀一個 server→client 的 WebSocket text 幀（沒有 mask；長度 126 以上才有 16-bit 的延伸長度）。
pub async fn read_text_frame(s: &mut tokio::net::TcpStream) -> serde_json::Value {
    use tokio::io::AsyncReadExt as _;
    let mut hdr = [0u8; 2];
    s.read_exact(&mut hdr).await.unwrap();
    assert_eq!(hdr[0] & 0x0f, 1, "只預期 text 幀，拿到 opcode {:x}", hdr[0] & 0x0f);
    let mut len = (hdr[1] & 0x7f) as usize;
    if len == 126 {
        let mut ext = [0u8; 2];
        s.read_exact(&mut ext).await.unwrap();
        len = u16::from_be_bytes(ext) as usize;
    }
    let mut buf = vec![0u8; len];
    s.read_exact(&mut buf).await.unwrap();
    serde_json::from_slice(&buf).unwrap()
}

impl crate::capabilities::Db for Env {
    fn db(&self) -> &sqlx::SqlitePool {
        &self.app.db
    }
}

impl crate::lifecycle::restart_kind_tests::RestartKindFixture for Env {
    fn project_id(&self) -> &str {
        &self.project_id
    }

    fn herdr_client(&self) -> crate::herdr::HerdrClient {
        crate::herdr::HerdrClient::new(self.dir.join("data/herdr.sock"))
    }

    async fn create_parent(&self, name: &str) -> String {
        claude_bot(&self.app, &self.project_id, name).await.id
    }

    fn record_agent(&self, agent: serde_json::Value) {
        self.herdr.agents.lock().unwrap().push(agent);
    }

    fn tab_has_pane(&self, tab_id: &str, pane_id: &str) -> bool {
        self.herdr.tab(tab_id).unwrap().panes.iter().any(|pane| pane == pane_id)
    }

    fn calls_to(&self, method: &str) -> Vec<serde_json::Value> {
        self.herdr.calls_to(method)
    }
}
