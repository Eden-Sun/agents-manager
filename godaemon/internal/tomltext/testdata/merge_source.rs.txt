use std::collections::{HashMap, HashSet};
use toml_edit::Table;
#[derive(Default)]
pub struct Keep { pub unknown: HashSet<String>, pub removed: HashMap<(&'static str, String), RemovedRow> }
pub struct RemovedRow { pub table: Table, pub path: String, pub keep: std::rc::Rc<Keep> }
pub fn join_path(prefix: &str, key: &str) -> String {
    if prefix.is_empty() { key.to_string() } else { format!("{prefix}.{key}") }
}

pub fn merge_table(old: &mut toml_edit::Table, new: &toml_edit::Table, path: &str, keep: &Keep) {
    let stale: Vec<String> = old
        .iter()
        .map(|(k, _)| k.to_string())
        .filter(|k| !new.contains_key(k) && !keep.unknown.contains(&join_path(path, k)))
        .collect();
    for k in stale {
        old.remove(&k);
    }
    for (k, n) in new.iter() {
        let p = join_path(path, k);
        match old.get_mut(k) {
            Some(o) => merge_item(o, n, &p, keep),
            None => {
                old.insert(k, inserted(n, &p, keep));
            }
        }
    }
}

pub fn merge_item(old: &mut toml_edit::Item, new: &toml_edit::Item, path: &str, keep: &Keep) {
    use toml_edit::Item;
    match (&mut *old, new) {
        (Item::Table(o), Item::Table(n)) => merge_table(o, n, path, keep),
        (Item::ArrayOfTables(o), Item::ArrayOfTables(n)) => merge_array_of_tables(o, n, path, keep),
        (Item::Value(o), Item::Value(n)) => {
            if !same_value(o, n) {
                let decor = o.decor().clone();
                let mut v = n.clone();
                *v.decor_mut() = decor;
                *o = v;
            }
        }
        _ => {
            *old = inserted(new, path, keep);
        }
    }
}

/// 語意相同就不動它（使用者寫 `'x'` 而序列化器寫 `"x"` 不算改動）；陣列與 inline table 比去掉前後空白的文字。
pub fn same_value(a: &toml_edit::Value, b: &toml_edit::Value) -> bool {
    use toml_edit::Value::*;
    match (a, b) {
        (String(x), String(y)) => x.value() == y.value(),
        (Integer(x), Integer(y)) => x.value() == y.value(),
        (Boolean(x), Boolean(y)) => x.value() == y.value(),
        (Float(x), Float(y)) => x.value() == y.value(),
        _ => {
            let strip = |v: &toml_edit::Value| {
                let mut v = v.clone();
                *v.decor_mut() = toml_edit::Decor::default();
                v.to_string()
            };
            strip(a) == strip(b)
        }
    }
}

/// 依序試這幾組欄位找舊檔裡的同一個元素：`id`、（`name`＋`host`）、（`label`＋`path`）、`name`、`label`。每組要兩邊都有而且都相等。
pub fn match_old_element(old: &toml_edit::ArrayOfTables, used: &[bool], new: &toml_edit::Table) -> Option<usize> {
    const KEYS: &[&[&str]] = &[&["id"], &["name", "host"], &["label", "path"], &["name"], &["label"]];
    let field = |t: &toml_edit::Table, k: &str| t.get(k).and_then(|i| i.as_str()).map(str::to_owned);
    for keys in KEYS {
        let want: Option<Vec<String>> = keys.iter().map(|k| field(new, k)).collect();
        let Some(want) = want else { continue };
        for (i, t) in old.iter().enumerate() {
            if used[i] {
                continue;
            }
            let have: Option<Vec<String>> = keys.iter().map(|k| field(t, k)).collect();
            if have.as_ref() == Some(&want) {
                return Some(i);
            }
        }
    }
    None
}

/// 舊檔沒有的項目；陣列表格逐列走 [`merge_array_of_tables`]，撤銷時才找得回每一列的原始節點。
pub fn inserted(new: &toml_edit::Item, path: &str, keep: &Keep) -> toml_edit::Item {
    let toml_edit::Item::ArrayOfTables(rows) = new else { return without_positions(new) };
    let mut out = toml_edit::ArrayOfTables::new();
    merge_array_of_tables(&mut out, rows, path, keep);
    toml_edit::Item::ArrayOfTables(out)
}

pub fn merge_array_of_tables(old: &mut toml_edit::ArrayOfTables, new: &toml_edit::ArrayOfTables, path: &str, keep: &Keep) {
    let kind = if path == "projects" { "projects" } else if path.ends_with(".bots") { "bots" } else { "" };
    let id = |t: &toml_edit::Table| t.get("id").and_then(|id| id.as_str()).map(str::to_owned);
    let mut used = vec![false; old.len()];
    let mut merged = toml_edit::ArrayOfTables::new();
    for n in new.iter() {
        if let Some(row) = id(n).filter(|want| !old.iter().any(|t| id(t).as_ref() == Some(want))).and_then(|want| keep.removed.get(&(kind, want))) {
            let mut t = row.table.clone();
            merge_table(&mut t, n, &row.path, &row.keep);
            merged.push(t);
            continue;
        }
        match match_old_element(old, &used, n) {
            Some(i) => {
                used[i] = true;
                let mut t = old.get(i).expect("matched index").clone();
                merge_table(&mut t, n, &format!("{path}.{i}"), keep);
                merged.push(t);
            }
            None => {
                merged.push(rebuilt_table(n));
            }
        }
    }
    *old = merged;
}

/// 從另一份文件複製過來的表格帶著那份文件的顯示順序（`position`），toml_edit 又不給清掉：重建一份沒有 position 的（內容與
/// 表格旗標照舊），才會接在目標的最後面，不會插到別的表格中間。鍵上的註解照帶（撤銷時插回的是使用者原本的表格）。
pub fn without_positions(item: &toml_edit::Item) -> toml_edit::Item {
    match item {
        toml_edit::Item::Table(t) => toml_edit::Item::Table(rebuilt_table(t)),
        toml_edit::Item::ArrayOfTables(a) => {
            let mut out = toml_edit::ArrayOfTables::new();
            a.iter().for_each(|t| out.push(rebuilt_table(t)));
            toml_edit::Item::ArrayOfTables(out)
        }
        other => other.clone(),
    }
}

pub fn rebuilt_table(t: &toml_edit::Table) -> toml_edit::Table {
    let mut out = toml_edit::Table::new();
    out.set_implicit(t.is_implicit());
    out.set_dotted(t.is_dotted());
    *out.decor_mut() = t.decor().clone();
    for (k, v) in t.iter() {
        out.insert_formatted(t.key(k).expect("iterated key"), without_positions(v));
    }
    out
}
