//! 「先開、再用同一個 fd 驗」的共用邊界（issue #89）：outbox／local-image 過去都是先用路徑名字驗證
//! （canonicalize＋containment＋metadata），再用路徑名字重新 open 一次讀內容——兩次 open 之間，寫得到
//! 那個目錄的 process（bot 自己）可以把驗證通過的路徑換成指到界線外的符號連結，第二次 open 就讀到別的
//! 檔案：
//!
//! ```text
//! canonicalize(path) → 確認在界線內 → metadata(path) → read(path)  // 每個箭頭之間都能把 path 換掉
//! ```
//!
//! 這裡改成逐層 `openat(2)` 帶 `O_NOFOLLOW`：一段路徑是不是符號連結、打開的是哪個 inode，由同一個系統
//! 呼叫決定，不會有「查完才發現被換了」的窗口。拿到 [`std::fs::File`] 之後所有判斷（是不是一般檔案、
//! 擁有者、大小、內容開頭）都讀同一個 fd 的 `fstat`／內容，不再用路徑名字重新 open。
//!
//! 只支援 Unix（`libc::openat`／`O_NOFOLLOW`）——這個 daemon 只在 macOS 上跑，沒有另外做 Windows 的路。

use std::ffi::{OsStr, OsString};
use std::io::Read;
use std::path::{Component, Path};
use std::time::SystemTime;

pub use crate::platform::bound_fs::*;

/// `requested` 拆成一串一般 component：`..`、`.`、`/` 開頭（絕對路徑）、空字串一律 `None`。呼叫端要嘛已經
/// 把絕對路徑用字串比對砍成相對於信任邊界的殘餘，要嘛本來就是相對路徑——這裡不處理「怎麼變成相對的」，
/// 只確認拆出來的每一段都是普通檔名，不會被解讀成往上跳或跳到別的分支。
pub fn safe_relative_components(requested: &Path) -> Option<Vec<&OsStr>> {
    let mut out = Vec::new();
    for c in requested.components() {
        match c {
            Component::Normal(s) => out.push(s),
            _ => return None,
        }
    }
    if out.is_empty() {
        None
    } else {
        Some(out)
    }
}

pub enum BoundedReadError {
    TooLarge { observed: u64 },
    Io,
}

/// Read at most `max_bytes + 1` bytes so a file that grows after its metadata check cannot
/// bypass the limit. The extra byte is enough to reject it without reading the rest.
pub fn read_limited<R: Read>(reader: R, max_bytes: u64) -> Result<Vec<u8>, BoundedReadError> {
    let Some(read_limit) = max_bytes.checked_add(1) else {
        return Err(BoundedReadError::TooLarge { observed: max_bytes });
    };
    let mut bytes = Vec::new();
    reader.take(read_limit).read_to_end(&mut bytes).map_err(|_| BoundedReadError::Io)?;
    if bytes.len() as u64 > max_bytes {
        return Err(BoundedReadError::TooLarge { observed: bytes.len() as u64 });
    }
    Ok(bytes)
}

/// 一個目錄項目：名字、是不是一般檔案（符號連結／目錄／其他都是 `false`）、大小、mtime、ctime。
pub struct BoundEntry {
    pub name: OsString,
    pub is_file: bool,
    pub is_dir: bool,
    pub is_symlink: bool,
    pub size: u64,
    pub modified: SystemTime,
    /// inode 最後一次變動（搬進來、改名、chmod、寫入都會動）：`mv`／`cp -p` 進來的舊檔 mtime 不變、ctime 是搬入那一刻。
    pub changed: SystemTime,
}
