//! agy 倒回的假畫面（測試用：am-base 的單元測試與 daemon 的倒回測試共用）。
//!
//! 照 `agy.rs` 的實機規則模擬：空輸入列兩下 Esc（第一下出現提示）開 chat-only 選單，Up／Down 不繞圈，
//! Enter 把游標那則放回輸入列，ctrl+u 每行兩下。`send_text` 一律 panic：agy 倒回絕不打字。

use std::sync::{Arc, Mutex as StdMutex};

use super::agy::{HINT, TITLE, CHAT_ONLY, UNTOUCHED};
use super::Pane;

pub struct FakeAgy {
    pub composer: StdMutex<String>,
    /// 由舊到新的使用者訊息（整段）。
    pub entries: StdMutex<Vec<String>>,
    /// `None`＝選單關著；`Some(i)`＝游標在第 i 則（`entries.len()`＝`(current)`）。
    pub menu: StdMutex<Option<usize>>,
    pub hint: StdMutex<bool>,
    pub dangerous: bool,
    pub log: StdMutex<Vec<String>>,
    pub clock: StdMutex<usize>,
}

impl FakeAgy {
    pub fn new(entries: &[&str], composer: &str) -> Arc<Self> {
        Self::new_with(entries, composer, false)
    }
    pub fn new_with(entries: &[&str], composer: &str, dangerous: bool) -> Arc<Self> {
        Arc::new(FakeAgy {
            composer: StdMutex::new(composer.to_string()),
            entries: StdMutex::new(entries.iter().map(|s| s.to_string()).collect()),
            menu: StdMutex::new(None),
            hint: StdMutex::new(false),
            dangerous,
            log: StdMutex::new(Vec::new()),
            clock: StdMutex::new(1),
        })
    }
    pub fn log(&self) -> Vec<String> {
        self.log.lock().unwrap().clone()
    }
    pub fn composer(&self) -> String {
        self.composer.lock().unwrap().clone()
    }
    pub fn entries(&self) -> Vec<String> {
        self.entries.lock().unwrap().clone()
    }
    pub fn key(&self, k: &str) {
        self.log.lock().unwrap().push(k.to_string());
        let len = self.entries.lock().unwrap().len();
        let mut menu = self.menu.lock().unwrap();
        match (*menu, k) {
            (None, "Escape") => {
                let mut hint = self.hint.lock().unwrap();
                if *hint {
                    *hint = false;
                    *menu = Some(len);
                } else if self.composer().is_empty() {
                    *hint = true;
                }
            }
            (Some(_), "Escape") => *menu = None,
            (Some(c), "Up") => *menu = Some(c.saturating_sub(1)),
            (Some(c), "Down") => *menu = Some((c + 1).min(len)),
            (Some(c), "Enter") if c < len => {
                let text = self.entries.lock().unwrap()[c].clone();
                self.entries.lock().unwrap().truncate(c);
                *self.composer.lock().unwrap() = text;
                *menu = None;
            }
            (None, "ctrl+u") => {
                let mut c = self.composer.lock().unwrap();
                match c.rfind('\n') {
                    Some(i) => c.truncate(i),
                    None => c.clear(),
                }
            }
            _ => {}
        }
    }
    fn render(&self) -> String {
        let menu = *self.menu.lock().unwrap();
        let mut out = String::new();
        out.push_str(&format!("{}\n", "─".repeat(40)));
        out.push_str(&format!("> {}\n", self.composer().replace('\n', "\n  ")));
        out.push_str(&format!("{}\n", "─".repeat(40)));
        match menu {
            None => {
                if *self.hint.lock().unwrap() {
                    out.push_str(&format!("  {HINT}\n"));
                }
                out.push_str("? for shortcuts    Gemini 4 Neon · high\n");
            }
            Some(c) => {
                let title = if self.dangerous { TITLE.to_string() } else { format!("{TITLE} {CHAT_ONLY}") };
                out.push_str(&format!("{title}\n"));
                if !self.dangerous {
                    out.push_str(&format!("{UNTOUCHED}\n"));
                }
                out.push('\n');
                for (i, e) in self.entries().iter().enumerate() {
                    let mark = if i == c { "> " } else { "  " };
                    let age = {
                    let mut c = self.clock.lock().unwrap();
                    *c += 1;
                    *c
                };
                out.push_str(&format!("{mark}{}\n    ({age}m ago)\n", e.replace('\n', " ")));
                }
                let mark = if c == self.entries().len() { "> " } else { "  " };
                out.push_str(&format!("{mark}(current)\n"));
                out.push_str("Keyboard: ↑/↓ Navigate  enter Select  esc Cancel\n");
            }
        }
        out
    }
}

impl Pane for Arc<FakeAgy> {
    fn read(&self) -> futures::future::BoxFuture<'_, anyhow::Result<String>> {
        let s = self.render();
        Box::pin(async move { Ok(s) })
    }
    fn send_text<'a>(&'a self, _text: &'a str) -> futures::future::BoxFuture<'a, anyhow::Result<()>> {
        Box::pin(async move { panic!("agy 倒回絕不打字（/rewind 會還原檔案）") })
    }
    fn send_keys<'a>(&'a self, keys: &'a [&'a str]) -> futures::future::BoxFuture<'a, anyhow::Result<()>> {
        Box::pin(async move {
            for k in keys {
                self.key(k);
            }
            Ok(())
        })
    }
    #[cfg(any(test, feature = "test-hooks"))]
    fn race_key(&self) -> String {
        format!("{:p}", std::sync::Arc::as_ptr(self))
    }
}
