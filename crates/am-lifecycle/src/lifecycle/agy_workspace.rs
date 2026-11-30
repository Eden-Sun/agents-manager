//! agy 對話複本的工作目錄改寫。專案搬家後，凍結的基準對話仍記著舊目錄（`trajectory_metadata_blob` 的 workspace URI，
//! 以及 executor／gen metadata、steps 裡的同一路徑）；複本接續時 `run_command` 會在舊目錄執行，舊目錄刪掉後全部
//! `no such directory`（2026-11-30 WT-ON-JUll）。agy 1.5.20 沒有指定主工作目錄的旗標（`--add-dir` 只追加），所以在複本裡改。
//!
//! 這些欄位是 protobuf：字串變長變短時，外層每一層的長度前綴都要重算，不能用 SQL `replace()`。
//! 改寫只碰複本（[`super::agy_session::clone_conversation`] 剛複出來的檔），來源對話不動。

type Pat = (Vec<u8>, Vec<u8>);

fn read_varint(b: &[u8], i: &mut usize) -> Option<u64> {
    let mut v = 0u64;
    for shift in (0..64).step_by(7) {
        let x = *b.get(*i)?;
        *i += 1;
        v |= u64::from(x & 0x7f) << shift;
        if x & 0x80 == 0 {
            return Some(v);
        }
    }
    None
}

fn put_varint(out: &mut Vec<u8>, mut v: u64) {
    while v >= 0x80 {
        out.push((v as u8) | 0x80);
        v >>= 7;
    }
    out.push(v as u8);
}

fn match_at<'a>(p: &[u8], i: usize, pats: &'a [Pat]) -> Option<&'a Pat> {
    pats.iter().find(|(from, _)| {
        p[i..].starts_with(from) && !p.get(i + from.len()).is_some_and(|c| c.is_ascii_alphanumeric() || b"._-".contains(c))
    })
}

fn contains(p: &[u8], pats: &[Pat]) -> bool {
    pats.iter().any(|(from, _)| p.windows(from.len()).any(|w| w == from.as_slice()))
}

fn replace_bytes(p: &[u8], pats: &[Pat]) -> Vec<u8> {
    let mut out = Vec::with_capacity(p.len());
    let mut i = 0;
    while i < p.len() {
        if let Some((from, to)) = match_at(p, i, pats) {
            out.extend_from_slice(to);
            i += from.len();
        } else {
            out.push(p[i]);
            i += 1;
        }
    }
    out
}

/// 照 protobuf wire format 走一遍；不是合法的訊息（壞 tag、group、長度越界）＝`None`。
/// 長度欄位能解成巢狀訊息就往下改，解不了（字串、bytes）才在裡面取代路徑；長度前綴照新內容重算。
/// 要不要往下看用原始子字串判斷：舊路徑在父層的位元組裡後面接的是下一個 tag，邊界只在真正取代的那層判斷。
fn message(b: &[u8], pats: &[Pat]) -> Option<Vec<u8>> {
    let mut out = Vec::with_capacity(b.len());
    let mut i = 0;
    while i < b.len() {
        let start = i;
        let key = read_varint(b, &mut i)?;
        if key >> 3 == 0 {
            return None;
        }
        match key & 7 {
            0 => {
                read_varint(b, &mut i)?;
            }
            1 => i = i.checked_add(8).filter(|&e| e <= b.len())?,
            5 => i = i.checked_add(4).filter(|&e| e <= b.len())?,
            2 => {
                let key_end = i;
                let len = usize::try_from(read_varint(b, &mut i)?).ok()?;
                let end = i.checked_add(len).filter(|&e| e <= b.len())?;
                let payload = &b[i..end];
                if contains(payload, pats) {
                    let new = message(payload, pats).unwrap_or_else(|| replace_bytes(payload, pats));
                    out.extend_from_slice(&b[start..key_end]);
                    put_varint(&mut out, new.len() as u64);
                    out.extend_from_slice(&new);
                    i = end;
                    continue;
                }
                i = end;
            }
            _ => return None,
        }
        out.extend_from_slice(&b[start..i]);
    }
    Some(out)
}

fn percent_encode(path: &str) -> String {
    path.bytes()
        .map(|c| if c.is_ascii_alphanumeric() || b"/-._~".contains(&c) { (c as char).to_string() } else { format!("%{c:02X}") })
        .collect()
}

fn percent_decode(s: &str) -> Option<String> {
    let b = s.as_bytes();
    let mut out = Vec::with_capacity(b.len());
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'%' {
            let hex = std::str::from_utf8(b.get(i + 1..i + 3)?).ok()?;
            out.push(u8::from_str_radix(hex, 16).ok()?);
            i += 3;
        } else {
            out.push(b[i]);
            i += 1;
        }
    }
    String::from_utf8(out).ok()
}

/// 舊目錄換新目錄的取代表（原樣路徑；URI 編碼後不同時再加一組）。兩邊不是絕對路徑、或相同＝空表（不用改）。
pub fn patterns(from: &str, to: &str) -> Vec<Pat> {
    let (from, to) = (from.trim().trim_end_matches('/'), to.trim().trim_end_matches('/'));
    if !from.starts_with('/') || !to.starts_with('/') || from == to {
        return Vec::new();
    }
    let mut pats = vec![(from.as_bytes().to_vec(), to.as_bytes().to_vec())];
    let (ef, et) = (percent_encode(from), percent_encode(to));
    if ef != from || et != to {
        pats.push((ef.into_bytes(), et.into_bytes()));
    }
    pats
}

/// 對話記下的主工作目錄：`trajectory_metadata_blob` 裡第一個 `file://` URI（深度優先）。
pub fn workspace_of(meta: &[u8]) -> Option<String> {
    fn walk(b: &[u8], depth: usize) -> Option<String> {
        if depth > 8 {
            return None;
        }
        let mut i = 0;
        while i < b.len() {
            let key = read_varint(b, &mut i)?;
            if key >> 3 == 0 {
                return None;
            }
            match key & 7 {
                0 => {
                    read_varint(b, &mut i)?;
                }
                1 => i = i.checked_add(8).filter(|&e| e <= b.len())?,
                5 => i = i.checked_add(4).filter(|&e| e <= b.len())?,
                2 => {
                    let len = usize::try_from(read_varint(b, &mut i)?).ok()?;
                    let end = i.checked_add(len).filter(|&e| e <= b.len())?;
                    let p = &b[i..end];
                    if let Some(path) = std::str::from_utf8(p).ok().and_then(|s| s.strip_prefix("file://")).filter(|s| s.starts_with('/')) {
                        return percent_decode(path);
                    }
                    if let Some(found) = walk(p, depth + 1) {
                        return Some(found);
                    }
                    i = end;
                }
                _ => return None,
            }
        }
        None
    }
    walk(meta, 0)
}

/// 改寫一格 blob。沒有舊路徑、或整格不是合法 protobuf（不敢動長度）＝`None`，原樣保留。
pub fn rewrite(blob: &[u8], pats: &[Pat]) -> Option<Vec<u8>> {
    if pats.is_empty() || !contains(blob, pats) {
        return None;
    }
    message(blob, pats).filter(|r| r.as_slice() != blob)
}

pub fn hex(b: &[u8]) -> String {
    b.iter().map(|x| format!("{x:02X}")).collect()
}

pub fn unhex(s: &str) -> Option<Vec<u8>> {
    let s = s.trim();
    if s.len() % 2 != 0 {
        return None;
    }
    (0..s.len()).step_by(2).map(|i| u8::from_str_radix(s.get(i..i + 2)?, 16).ok()).collect()
}

fn ident_ok(s: &str) -> bool {
    !s.is_empty() && s.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'_')
}

/// 第一步的查詢：所有 BLOB 欄位（`C|<表>|<欄>`）。
pub const COLUMNS_SQL: &str = "SELECT 'C', m.name, p.name FROM sqlite_master m JOIN pragma_table_info(m.name) p WHERE m.type = 'table' AND upper(p.type) = 'BLOB';";
/// 第二步（有 `trajectory_metadata_blob.data` 才問）：workspace blob（`M|<hex>`）。
pub const WORKSPACE_SQL: &str = "SELECT 'M', hex(data) FROM trajectory_metadata_blob LIMIT 1;";

pub struct Probe {
    pub workspace: Option<String>,
    pub columns: Vec<(String, String)>,
}

impl Probe {
    pub fn has_workspace_blob(&self) -> bool {
        self.columns.iter().any(|(t, c)| t == "trajectory_metadata_blob" && c == "data")
    }
}

pub fn parse_probe(out: &str) -> Probe {
    let mut probe = Probe { workspace: None, columns: Vec::new() };
    for line in out.lines() {
        let mut parts = line.trim_end().split('|');
        match (parts.next(), parts.next(), parts.next()) {
            (Some("M"), Some(h), None) => probe.workspace = unhex(h).as_deref().and_then(workspace_of),
            (Some("C"), Some(t), Some(c)) if ident_ok(t) && ident_ok(c) => probe.columns.push((t.to_string(), c.to_string())),
            _ => {}
        }
    }
    probe
}

/// 第二步的查詢：含舊路徑（任一取代樣式）的格子，一列 `<表>|<欄>|<rowid>|<hex>`。
pub fn cells_sql(columns: &[(String, String)], pats: &[Pat]) -> Option<String> {
    if columns.is_empty() || pats.is_empty() {
        return None;
    }
    let cond = |c: &str| pats.iter().map(|(from, _)| format!("instr(\"{c}\", X'{}') > 0", hex(from))).collect::<Vec<_>>().join(" OR ");
    let parts: Vec<String> = columns
        .iter()
        .map(|(t, c)| format!("SELECT '{t}', '{c}', rowid, hex(\"{c}\") FROM \"{t}\" WHERE typeof(\"{c}\") = 'blob' AND ({})", cond(c)))
        .collect();
    Some(format!("{};", parts.join(" UNION ALL ")))
}

/// 第三步：把改得動的格子寫回去的 SQL（一個交易）；沒有要寫的＝`None`。回 (SQL, 改了幾格)。
pub fn update_sql(cells: &str, pats: &[Pat]) -> (Option<String>, usize) {
    let mut sql = String::from("BEGIN;\n");
    let mut n = 0;
    for line in cells.lines() {
        let mut parts = line.trim_end().splitn(4, '|');
        let (Some(t), Some(c), Some(rowid), Some(h)) = (parts.next(), parts.next(), parts.next(), parts.next()) else { continue };
        if !ident_ok(t) || !ident_ok(c) || rowid.parse::<i64>().is_err() {
            continue;
        }
        let Some(new) = unhex(h).and_then(|b| rewrite(&b, pats)) else { continue };
        sql.push_str(&format!("UPDATE \"{t}\" SET \"{c}\" = X'{}' WHERE rowid = {rowid};\n", hex(&new)));
        n += 1;
    }
    sql.push_str("COMMIT;\n");
    if n == 0 { (None, 0) } else { (Some(sql), n) }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn field_len(n: u64, payload: &[u8]) -> Vec<u8> {
        let mut out = Vec::new();
        put_varint(&mut out, (n << 3) | 2);
        put_varint(&mut out, payload.len() as u64);
        out.extend_from_slice(payload);
        out
    }

    fn field_varint(n: u64, v: u64) -> Vec<u8> {
        let mut out = Vec::new();
        put_varint(&mut out, n << 3);
        put_varint(&mut out, v);
        out
    }

    const OLD: &str = "/Users/u/project/old-root/projects/wt";
    const NEW: &str = "/Users/u/project/wt";

    fn meta(root: &str) -> Vec<u8> {
        let uri = format!("file://{root}");
        let git = [field_len(1, b"owner/repo"), field_len(2, b"git@example.com:owner/repo.git"), field_len(4, b"main")].concat();
        let ws = [field_len(1, uri.as_bytes()), field_len(2, uri.as_bytes()), field_len(3, &git)].concat();
        let stamp = [field_varint(1, 1_764_000_000), field_varint(2, 76_000_000)].concat();
        [
            field_len(1, &ws),
            field_len(2, &stamp),
            field_len(3, b"5507d8b7-7cdf-46ff-9ac0-36a84f639a02"),
            field_len(6, b"081c0922-6148-45e5-8df2-719f211c84a3"),
            field_len(7, uri.as_bytes()),
            field_len(18, b"default-cli-project"),
        ]
        .concat()
    }

    #[test]
    fn the_workspace_is_the_first_file_uri() {
        assert_eq!(workspace_of(&meta(OLD)).as_deref(), Some(OLD));
        assert_eq!(workspace_of(&meta("/tmp/a%20b")).as_deref(), Some("/tmp/a b"));
        assert_eq!(workspace_of(b"\x0a\x03abc"), None);
    }

    #[test]
    fn a_moved_root_is_rewritten_with_every_length_prefix_recomputed() {
        let pats = patterns(OLD, NEW);
        let new = rewrite(&meta(OLD), &pats).expect("rewritten");
        assert_eq!(new, meta(NEW));
        assert_eq!(workspace_of(&new).as_deref(), Some(NEW));
        assert!(rewrite(&new, &pats).is_none(), "已改過的不再動");
    }

    #[test]
    fn growing_past_a_one_byte_length_still_encodes_valid_varints() {
        let long = format!("/Users/u/{}", "x".repeat(200));
        let new = rewrite(&meta(NEW), &patterns(NEW, &long)).expect("rewritten");
        assert_eq!(new, meta(&long));
    }

    #[test]
    fn a_path_inside_text_is_replaced_and_siblings_are_not_prefix_matched() {
        let text = format!("cd {OLD} && ls {OLD}/src; {OLD}-backup {OLD}2");
        let blob = [field_varint(1, 7), field_len(2, text.as_bytes())].concat();
        let new = rewrite(&blob, &patterns(OLD, NEW)).expect("rewritten");
        let want = format!("cd {NEW} && ls {NEW}/src; {OLD}-backup {OLD}2");
        assert_eq!(new, [field_varint(1, 7), field_len(2, want.as_bytes())].concat());
    }

    #[test]
    fn a_cell_that_is_not_protobuf_is_left_alone() {
        let raw = format!("\u{7}{OLD}");
        assert!(rewrite(raw.as_bytes(), &patterns(OLD, NEW)).is_none());
        let truncated = &meta(OLD)[..60];
        assert!(rewrite(truncated, &patterns(OLD, NEW)).is_none());
    }

    #[test]
    fn a_nested_path_followed_by_an_alphanumeric_tag_byte_is_still_rewritten() {
        let uri = |root: &str| format!("file://{root}");
        let inner = |root: &str| [field_len(1, uri(root).as_bytes()), field_len(15, b"xy")].concat();
        let blob = |root: &str| [field_len(3, &inner(root)), field_varint(4, 1)].concat();
        assert_eq!(field_len(15, b"")[0], b'z');
        assert_eq!(rewrite(&blob(OLD), &patterns(OLD, NEW)).expect("rewritten"), blob(NEW));
    }

    #[test]
    fn same_or_relative_roots_need_no_patterns() {
        assert!(patterns(NEW, NEW).is_empty());
        assert!(patterns(&format!("{NEW}/"), NEW).is_empty());
        assert!(patterns("rel/dir", NEW).is_empty());
        assert_eq!(patterns("/a b", "/c").len(), 2);
    }

    #[test]
    fn probe_and_update_sql_round_trip() {
        let out = format!("M|{}\nC|steps|step_payload\nC|bad name|x\nC|executor_metadata|data\n", hex(&meta(OLD)));
        let probe = parse_probe(&out);
        assert_eq!(probe.workspace.as_deref(), Some(OLD));
        assert!(!probe.has_workspace_blob());
        assert!(parse_probe("C|trajectory_metadata_blob|data\n").has_workspace_blob());
        assert_eq!(probe.columns, vec![("steps".to_string(), "step_payload".to_string()), ("executor_metadata".to_string(), "data".to_string())]);
        let pats = patterns(OLD, NEW);
        let sql = cells_sql(&probe.columns, &pats).unwrap();
        assert!(sql.contains(&format!("X'{}'", hex(OLD.as_bytes()))), "{sql}");
        let cells = format!("trajectory_metadata_blob|data|1|{}\nsteps|step_payload|2|{}\nsteps|x;drop|3|00\n", hex(&meta(OLD)), hex(b"\x07nope"));
        let (sql, n) = update_sql(&cells, &pats);
        assert_eq!(n, 1);
        let sql = sql.unwrap();
        assert!(sql.starts_with("BEGIN;\n") && sql.ends_with("COMMIT;\n"));
        assert!(sql.contains(&format!("UPDATE \"trajectory_metadata_blob\" SET \"data\" = X'{}' WHERE rowid = 1;", hex(&meta(NEW)))), "{sql}");
        assert_eq!(update_sql("", &pats), (None, 0));
    }
}
