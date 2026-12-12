//! 持久化記號的純 SQL／字串規則：保溫回合（`client_request_id` 前綴）與熱壓系統訊息（內容前綴）。
//!
//! 這些前綴本身就是寫進 DB 的資料，所以認它們的規則住在 db 這一側（`db::migrate` 的 `messages.keep_warm` trigger／回填也要用）；
//! `cache_clock` 只是用它們算時間（並 re-export 這裡的名字，既有路徑不變）。

/// 保溫回合的 `client_request_id` 前綴（後面接錨點時間，見 `primary_keep_warm`）。不加欄位：這個前綴本身就持久、跨重啟認得出來。
pub const KEEP_WARM_CRID_PREFIX: &str = "keep-warm:";
/// 改名前（`keepalive:`）寫進 DB 的保溫回合；舊資料一律照樣認得（cache_clock、未讀、`messages.keep_warm` 標記）。
pub const LEGACY_KEEP_WARM_CRID_PREFIX: &str = "keepalive:";
/// 熱壓在聊天室留的系統訊息開頭，同時是「這個錨點之後熱壓過了」的持久記號。
pub const WARM_COMPACT_NOTE_PREFIX: &str = "主力熱壓：";
/// 改名前的熱壓訊息開頭；DB 裡的舊訊息照樣是記號。
pub const LEGACY_WARM_COMPACT_NOTE_PREFIX: &str = "主力 cache 到點壓縮：";

/// 這個 `client_request_id` 是不是保溫回合的（新舊前綴都算）。
pub fn is_keep_warm_crid(crid: &str) -> bool {
    crid.starts_with(KEEP_WARM_CRID_PREFIX) || crid.starts_with(LEGACY_KEEP_WARM_CRID_PREFIX)
}

/// SQL 條件：`col` 是保溫回合的 `client_request_id`（NULL 是 NULL，不是 true）。新舊前綴都收。
pub fn keep_warm_crid_sql(col: &str) -> String {
    format!("({col} LIKE '{KEEP_WARM_CRID_PREFIX}%' OR {col} LIKE '{LEGACY_KEEP_WARM_CRID_PREFIX}%')")
}

/// Claude 壓縮對話時 `compaction::record` 留的系統訊息開頭（閒置／自動／手動／不明）。
pub const COMPACT_NOTE_PREFIXES: [&str; 4] = ["Claude 閒置壓縮", "Claude 自動壓縮（context 快滿）", "手動 /compact", "Claude 壓縮了對話"];

/// SQL 條件：`col` 是任何一種壓縮留下的系統訊息內容（熱壓或上面那四種）；「最後一次壓縮」的持久記號。
pub fn any_compact_note_sql(col: &str) -> String {
    let plain: Vec<String> = COMPACT_NOTE_PREFIXES.iter().map(|p| format!("{col} LIKE '{p}%'")).collect();
    format!("({} OR {})", warm_compact_note_sql(col), plain.join(" OR "))
}

/// SQL 條件：`col` 是熱壓留下的系統訊息內容。
pub fn warm_compact_note_sql(col: &str) -> String {
    format!("({col} LIKE '{WARM_COMPACT_NOTE_PREFIX}%' OR {col} LIKE '{LEGACY_WARM_COMPACT_NOTE_PREFIX}%')")
}

/// SQL 條件：`col` 是會讓快取作廢的壓縮說明（手動 `/compact` 或熱壓）。系統壓縮（閒置、自動、不明）不算，見 [`system_compact_note_sql`]。
pub fn manual_or_warm_compact_note_sql(col: &str) -> String {
    format!("({} OR {col} LIKE '{}%')", warm_compact_note_sql(col), COMPACT_NOTE_PREFIXES[2])
}

/// SQL 條件：`col` 是系統自己壓縮留下的說明（閒置、自動、不明）。它只是把快取的計時起點移到壓縮完成，不讓倒數停掉。
pub fn system_compact_note_sql(col: &str) -> String {
    let prefixes = [COMPACT_NOTE_PREFIXES[0], COMPACT_NOTE_PREFIXES[1], COMPACT_NOTE_PREFIXES[3]];
    let parts: Vec<String> = prefixes.iter().map(|p| format!("{col} LIKE '{p}%'")).collect();
    format!("({})", parts.join(" OR "))
}

/// 回合「最後的回覆」的排序（`messages m`）：正文（`source<>'system'`）優先，只有系統補充（目前是 agy 產圖的通知）時才退回它，同類內取最新。
pub const TURN_REPLY_ORDER_SQL: &str = "ORDER BY m.source='system', m.created_at DESC, m.rowid DESC LIMIT 1";

/// 回合 `turn_ref`（SQL 運算式，例 `t.id` 或 `?`）的最後回覆內容，給子查詢用。
pub fn turn_reply_content_sql(turn_ref: &str) -> String {
    format!("(SELECT m.content FROM messages m WHERE m.turn_id={turn_ref} AND m.role='assistant' {TURN_REPLY_ORDER_SQL})")
}

pub const MIXED_TURN_INPUT_SQL: &str = "SELECT COUNT(*)>1 FROM messages m JOIN conversations c ON c.id=m.conversation_id JOIN bots b ON b.id=c.bot_id WHERE m.turn_id=? AND m.role='user' AND NOT (b.kind='agy' AND COALESCE(m.sent_via,'')='supplement')";

#[cfg(test)]
mod tests {
    use super::*;
    use sqlx::SqlitePool;

    async fn pool() -> SqlitePool {
        let pool = sqlx::sqlite::SqlitePoolOptions::new().max_connections(1).connect("sqlite::memory:").await.unwrap();
        sqlx::query("CREATE TABLE messages (id TEXT, turn_id TEXT, role TEXT, content TEXT, source TEXT, created_at TEXT)").execute(&pool).await.unwrap();
        pool
    }

    async fn add(pool: &SqlitePool, id: &str, role: &str, content: &str, source: &str, at: &str) {
        sqlx::query("INSERT INTO messages VALUES (?, 't1', ?, ?, ?, ?)").bind(id).bind(role).bind(content).bind(source).bind(at).execute(pool).await.unwrap();
    }

    async fn reply(pool: &SqlitePool) -> Option<String> {
        let sql = format!("SELECT {} AS reply", turn_reply_content_sql("?"));
        sqlx::query_scalar::<_, Option<String>>(&sql).bind("t1").fetch_one(pool).await.unwrap()
    }

    #[tokio::test]
    async fn the_turn_reply_is_the_body_and_a_system_note_only_stands_in_for_it() {
        let pool = pool().await;
        assert_eq!(reply(&pool).await, None);
        add(&pool, "n1", "assistant", "產圖通知", "system", "2026-11-26T02:00:00Z").await;
        assert_eq!(reply(&pool).await.as_deref(), Some("產圖通知"), "只有系統補充時退回它");
        add(&pool, "a1", "assistant", "正文", "transcript", "2026-11-26T01:00:00Z").await;
        assert_eq!(reply(&pool).await.as_deref(), Some("正文"), "正文＋補充 → 正文，即使補充比較新");
        add(&pool, "a2", "assistant", "更新的正文", "hook", "2026-11-26T01:30:00Z").await;
        assert_eq!(reply(&pool).await.as_deref(), Some("更新的正文"), "正文之間仍取最新");
        add(&pool, "u1", "user", "使用者", "web", "2026-11-26T03:00:00Z").await;
        assert_eq!(reply(&pool).await.as_deref(), Some("更新的正文"), "不取 user 訊息");
    }
}
