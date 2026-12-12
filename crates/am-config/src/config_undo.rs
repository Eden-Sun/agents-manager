use anyhow::{Result, ensure};
use std::collections::HashMap;
use std::hash::Hash;
use toml::{Table, Value};

/// 投影與 SQLite 的唯一鍵：回滾不能造出檔案現況（`latest`）與寫入前（`before`）都沒有的重複，否則之後每次投影都失敗。
/// 本來就有的重複照樣還原得回去。bot 名字（同一專案內）在 [`undo_array`] 逐個陣列查。
pub(super) fn ensure_no_new_duplicates(
    merged: &super::ConfigFile,
    latest: &super::ConfigFile,
    before: &super::ConfigFile,
) -> Result<()> {
    fn check<K: Eq + Hash>(
        what: &str,
        [merged, latest, before]: [&super::ConfigFile; 3],
        keys: impl Fn(&super::ConfigFile) -> Vec<K>,
    ) -> Result<()> {
        let (latest, before) = (counts(keys(latest)), counts(keys(before)));
        for (key, count) in counts(keys(merged)) {
            let existing = latest.get(&key).max(before.get(&key)).copied().unwrap_or(0);
            ensure!(
                count <= 1 || count <= existing,
                "config rollback would duplicate a {what}"
            );
        }
        Ok(())
    }
    let all = [merged, latest, before];
    check("host name", all, |cfg| {
        cfg.hosts.iter().map(|h| h.name.clone()).collect()
    })?;
    check("project id", all, |cfg| {
        cfg.projects.iter().filter_map(|p| p.id.clone()).collect()
    })?;
    check("project path", all, |cfg| {
        cfg.projects
            .iter()
            .map(|p| (p.host.clone(), super::projected_path(&p.host, &p.path)))
            .collect()
    })?;
    check("bot id", all, |cfg| {
        let bots = cfg.projects.iter().flat_map(|p| &p.bots);
        bots.filter_map(|b| b.id.clone()).collect()
    })
}

fn counts<K: Eq + Hash>(keys: impl IntoIterator<Item = K>) -> HashMap<K, usize> {
    let mut counts = HashMap::new();
    for key in keys {
        *counts.entry(key).or_insert(0) += 1;
    }
    counts
}

pub(super) fn undo_table(
    latest: &mut Table,
    before: &Table,
    applied: &Table,
    path: &str,
) -> Result<()> {
    for key in before
        .keys()
        .chain(applied.keys().filter(|key| !before.contains_key(*key)))
    {
        let old = before.get(key);
        let written = applied.get(key);
        if old == written {
            continue;
        }
        let field = super::join_path(path, key);
        match undo_value(latest.get(key), old, written, &field)? {
            Some(value) => {
                latest.insert(key.clone(), value);
            }
            None => {
                latest.remove(key);
            }
        }
    }
    Ok(())
}

fn undo_value(
    latest: Option<&Value>,
    before: Option<&Value>,
    applied: Option<&Value>,
    path: &str,
) -> Result<Option<Value>> {
    if before == applied || latest == before {
        return Ok(latest.cloned());
    }
    if latest == applied {
        return Ok(before.cloned());
    }
    if let (Some(Value::Table(latest)), Some(Value::Table(before)), Some(Value::Table(applied))) =
        (latest, before, applied)
    {
        let mut merged = latest.clone();
        undo_table(&mut merged, before, applied, path)?;
        return Ok(Some(Value::Table(merged)));
    }
    if let Some(key) = ArrayKey::for_path(path) {
        let rows = |value: Option<&Value>| {
            value.map_or(Some(Vec::new()), |value| value.as_array().cloned())
        };
        if let (Some(latest), Some(before), Some(applied)) =
            (rows(latest), rows(before), rows(applied))
        {
            let merged = undo_array(&latest, &before, &applied, key, path)?;
            return Ok(Some(Value::Array(merged)));
        }
    }
    anyhow::bail!("config rollback conflicts with a concurrent edit at {path}")
}

#[derive(Clone, Copy)]
enum ArrayKey {
    Project,
    Bot,
    Host,
    Identity,
    BuildHost,
}

impl ArrayKey {
    fn for_path(path: &str) -> Option<Self> {
        match path {
            "projects" => Some(Self::Project),
            "hosts" => Some(Self::Host),
            "identities" => Some(Self::Identity),
            "build.remote.hosts" => Some(Self::BuildHost),
            _ if path
                .strip_prefix("projects[")
                .and_then(|tail| tail.strip_suffix("].bots"))
                .is_some_and(|index| index.parse::<usize>().is_ok()) =>
            {
                Some(Self::Bot)
            }
            _ => None,
        }
    }

    fn matches(self, left: &Value, right: &Value) -> bool {
        if matches!(self, Self::Project | Self::Bot) {
            if let (Some(left), Some(right)) = (field(left, "id"), field(right, "id")) {
                return left == right;
            }
        }
        let same = |name| {
            field(left, name)
                .zip(field(right, name))
                .is_some_and(|(a, b)| a == b)
        };
        match self {
            Self::Project => {
                let path = |row| {
                    Some(super::projected_path(
                        field(row, "host")?,
                        field(row, "path")?,
                    ))
                };
                same("host") && path(left).is_some() && path(left) == path(right)
            }
            Self::Bot | Self::Host => same("name"),
            Self::Identity => same("name") && field(left, "host") == field(right, "host"),
            Self::BuildHost => same("host") && field(left, "user") == field(right, "user"),
        }
    }

    fn find(self, value: &Value, rows: &[Value], path: &str) -> Result<Option<usize>> {
        let mut matches = rows
            .iter()
            .enumerate()
            .filter(|(_, row)| self.matches(value, row));
        let first = matches.next().map(|(index, _)| index);
        ensure!(
            matches.next().is_none(),
            "config rollback has an ambiguous row key at {path}"
        );
        Ok(first)
    }
}

fn field<'a>(row: &'a Value, name: &str) -> Option<&'a str> {
    row.get(name)?.as_str()
}

fn undo_array(
    latest: &[Value],
    before: &[Value],
    applied: &[Value],
    key: ArrayKey,
    path: &str,
) -> Result<Vec<Value>> {
    let mut slots: Vec<_> = latest.iter().cloned().map(Some).collect();
    let mut before_slots = vec![None; before.len()];
    let mut inserts = Vec::new();
    let mut used_applied = std::collections::HashSet::new();
    let mut used_latest = std::collections::HashSet::new();
    let mut common = Vec::new();

    for (index, old) in before.iter().enumerate() {
        let written_index = key.find(old, applied, path)?;
        let written = written_index.map(|i| &applied[i]);
        let slot = key.find(written.unwrap_or(old), latest, path)?;
        if let Some(written_index) = written_index {
            ensure!(
                used_applied.insert(written_index),
                "config rollback has an ambiguous row key at {path}"
            );
        }
        let row_path = format!("{path}[{index}]");
        let restored = undo_value(slot.map(|i| &latest[i]), Some(old), written, &row_path)?;
        match (slot, restored) {
            (Some(slot), restored) => {
                ensure!(
                    used_latest.insert(slot),
                    "config rollback has an ambiguous row key at {path}"
                );
                if restored.is_some() {
                    before_slots[index] = Some(slot);
                    if let Some(written_index) = written_index {
                        common.push((index, written_index, slot));
                    }
                }
                slots[slot] = restored;
            }
            (None, Some(value)) => inserts.push((index, value)),
            (None, None) => {}
        }
    }
    for (index, written) in applied
        .iter()
        .enumerate()
        .filter(|(i, _)| !used_applied.contains(i))
    {
        if let Some(slot) = key.find(written, latest, path)? {
            ensure!(
                used_latest.insert(slot),
                "config rollback has an ambiguous row key at {path}"
            );
            slots[slot] = undo_value(
                Some(&latest[slot]),
                None,
                Some(written),
                &format!("{path}[{index}]"),
            )?;
        }
    }

    if !common.is_sorted_by_key(|(_, written, _)| *written)
        && !common.is_sorted_by_key(|(_, _, slot)| *slot)
    {
        let mut applied_order = common.clone();
        applied_order.sort_unstable_by_key(|(_, written, _)| *written);
        ensure!(
            applied_order.is_sorted_by_key(|(_, _, slot)| *slot),
            "config rollback conflicts with a concurrent reorder at {path}"
        );
        let values: Vec<_> = common
            .iter()
            .map(|(_, _, slot)| slots[*slot].take())
            .collect();
        for (((index, _, _), (_, _, slot)), value) in
            common.into_iter().zip(applied_order).zip(values)
        {
            slots[slot] = value;
            before_slots[index] = Some(slot);
        }
    }

    let mut at = vec![Vec::new(); slots.len() + 1];
    for (index, value) in inserts {
        let slot = before_slots[index + 1..]
            .iter()
            .flatten()
            .next()
            .copied()
            .unwrap_or_else(|| {
                before_slots[..index]
                    .iter()
                    .rev()
                    .flatten()
                    .next()
                    .map_or(slots.len(), |slot| slot + 1)
            });
        at[slot].push(value);
    }
    let tail = at.pop().unwrap();
    let merged: Vec<_> = at
        .into_iter()
        .zip(slots)
        .flat_map(|(insertions, value)| insertions.into_iter().chain(value))
        .chain(tail)
        .collect();
    if matches!(key, ArrayKey::Bot) {
        let last = bot_name_counts(latest);
        let old = bot_name_counts(before);
        for (name, count) in bot_name_counts(&merged) {
            let existing = last
                .get(name)
                .copied()
                .max(old.get(name).copied())
                .unwrap_or(0);
            ensure!(
                count <= 1 || count <= existing,
                "config rollback would duplicate a bot name at {path}"
            );
        }
    }
    Ok(merged)
}

fn bot_name_counts(rows: &[Value]) -> HashMap<&str, usize> {
    counts(rows.iter().filter_map(|row| field(row, "name")))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::ConfigFile;

    fn undo(latest: &str, before: &str, applied: &str) -> Result<Table> {
        let mut latest: Table = latest.parse()?;
        undo_table(&mut latest, &before.parse()?, &applied.parse()?, "")?;
        Ok(latest)
    }

    #[test]
    fn restores_added_deleted_and_modified_rows_by_key() {
        let before = r#"
            hosts = [{name="a", value="old"}, {name="b", value="restore"}]
            projects = [{id="p", label="before", bots=[{id="b", name="A"}]}]
        "#;
        let applied = r#"
            hosts = [{name="a", value="new"}, {name="c", value="remove"}]
            projects = [{id="p", label="after", bots=[{id="b", name="A"}]}]
        "#;
        let latest = r#"
            hosts = [{name="a", value="new", extra=true}, {name="c", value="remove"}, {name="d", value="keep"}]
            projects = [{id="p", label="after", bots=[{id="b", name="B"}]}]
        "#;
        let expected: Table = r#"
            hosts = [{name="a", value="old", extra=true}, {name="b", value="restore"}, {name="d", value="keep"}]
            projects = [{id="p", label="before", bots=[{id="b", name="B"}]}]
        "#.parse().unwrap();
        assert_eq!(undo(latest, before, applied).unwrap(), expected);
    }

    #[test]
    fn conflicts_with_overlapping_changes_name_the_affected_row_or_field() {
        let cases = [
            (
                "hosts = [{name='a', value='before'}]",
                "hosts = [{name='a', value='after'}]",
                "hosts = [{name='a', value='concurrent'}]",
                "hosts[0].value",
            ),
            (
                "hosts = []",
                "hosts = [{name='a', value='added'}]",
                "hosts = [{name='a', value='edited after addition'}]",
                "hosts[0]",
            ),
            (
                "hosts = [{name='a', value='removed'}]",
                "hosts = []",
                "hosts = [{name='a', value='recreated differently'}]",
                "hosts[0]",
            ),
        ];
        for (before, applied, latest, path) in cases {
            let error = undo(latest, before, applied).unwrap_err();
            assert!(error.to_string().contains(path), "{error:#}");
        }
    }

    #[test]
    fn restoring_a_deleted_bot_conflicts_when_its_name_has_been_reused() {
        let before = r#"projects = [{id="p", bots=[{id="old", name="same"}]}]"#;
        let applied = r#"projects = [{id="p", bots=[]}]"#;
        let latest = r#"projects = [{id="p", bots=[{id="new", name="same"}]}]"#;
        let error = undo(latest, before, applied).unwrap_err();
        assert!(
            error
                .to_string()
                .contains("duplicate a bot name at projects[0].bots"),
            "{error:#}"
        );
    }

    async fn undo_on_disk(before: &str, applied: &str, latest: &str) -> (Result<()>, ConfigFile, ConfigFile) {
        let dir = crate::test_support::scratch_dir("config-undo-unique");
        let path = dir.join("config.toml");
        std::fs::write(&path, latest).unwrap();
        let store = crate::ConfigStore::load_with_hooks(path, std::sync::Arc::new(crate::test_support::NoHooks)).await.unwrap();
        let change = crate::ConfigChange {
            before: Box::new(toml::from_str(before).unwrap()),
            next: Box::new(toml::from_str(applied).unwrap()),
            text: Some(before.into()),
            written: Some(applied.into()),
        };
        let result = store.undo_at(std::panic::Location::caller(), change).await;
        (result, store.get().await, toml::from_str(latest).unwrap())
    }

    #[tokio::test]
    async fn a_concurrent_empty_value_in_freeform_config_refuses_undo() {
        for section in ["[projects.role_policy.manager]", "[projects.bots.runtime_override]"] {
            let mut prefix = "[[projects]]\nid='project'\npath='/fake'\nlabel='project'\n".to_string();
            if section.contains("bots") {
                prefix.push_str("[[projects.bots]]\nid='bot'\nname='worker'\nkind='claude'\n");
            }
            prefix.push_str(section);
            let before = format!("{prefix}\nskip=['x']\nkeep='yes'\n");
            let applied = format!("{prefix}\nkeep='yes'\n");
            for empty in ["[]", "{}"] {
                let latest = format!("{prefix}\nskip={empty}\nkeep='yes'\n");
                let (result, actual, expected) = undo_on_disk(&before, &applied, &latest).await;
                let error = result.unwrap_err();
                assert!(error.to_string().contains("skip"), "{error:#}");
                assert_eq!(actual, expected);
            }
        }
    }

    fn project(id: &str, host: &str, path: &str, bots: &[(&str, &str)]) -> String {
        let bots: String = bots.iter().map(|(id, name)| format!("[[projects.bots]]\nid='{id}'\nname='{name}'\nkind='claude'\n")).collect();
        format!("[[projects]]\nid='{id}'\nlabel='{id}'\nhost='{host}'\npath='{path}'\n{bots}")
    }

    /// 回滾後會撞到投影或 SQLite 唯一鍵的，整個回滾都不做、檔案維持現狀。
    #[tokio::test]
    async fn a_rollback_never_creates_a_duplicate_unique_key() {
        let dir = crate::test_support::scratch_dir("config-undo-paths");
        let real = dir.join("alpha");
        std::fs::create_dir_all(&real).unwrap();
        let real = real.to_string_lossy().into_owned();
        let same_dir = format!("{real}/../alpha");
        let cases = [
            (
                "搬走後舊路徑被新專案用掉",
                project("a", "box", "/alpha", &[]),
                project("a", "box", "/moved", &[]),
                project("a", "box", "/moved", &[]) + &project("b", "box", "/alpha", &[]),
                "project path",
            ),
            (
                "本機路徑寫法不同但正規化後相同",
                project("a", "local", &real, &[]),
                project("a", "local", "/moved", &[]),
                project("a", "local", "/moved", &[]) + &project("b", "local", &same_dir, &[]),
                "project path",
            ),
            (
                "刪掉的專案同路徑重建",
                project("a", "box", "/alpha", &[]),
                String::new(),
                project("b", "box", "/alpha", &[]),
                "project path",
            ),
            (
                "bot 已移到別的專案",
                project("a", "box", "/alpha", &[("x", "x")]) + &project("b", "box", "/beta", &[]),
                project("a", "box", "/alpha", &[]) + &project("b", "box", "/beta", &[]),
                project("a", "box", "/alpha", &[]) + &project("b", "box", "/beta", &[("x", "x")]),
                "bot id",
            ),
        ];
        for (what, before, applied, latest, key) in cases {
            let (result, now, unchanged) = undo_on_disk(&before, &applied, &latest).await;
            let error = format!("{:#}", result.expect_err(what));
            assert!(error.contains(&format!("config rollback would duplicate a {key}")), "{what}: {error}");
            assert_eq!(now, unchanged, "{what}");
        }
    }

    /// 遠端路徑不在這台機器上正規化；不同主機同路徑、回滾前後本來就有的重複都不算新造成的。
    #[tokio::test]
    async fn a_rollback_still_runs_when_no_new_duplicate_appears() {
        let dir = crate::test_support::scratch_dir("config-undo-paths-ok");
        let real = dir.join("alpha");
        std::fs::create_dir_all(&real).unwrap();
        let real = real.to_string_lossy().into_owned();
        let same_dir = format!("{real}/../alpha");
        let dup = project("c", "box", "/dup", &[]) + &project("d", "box", "/dup", &[]);
        for (host, path, other_host, other_path) in [("box", "/alpha", "other", "/alpha"), ("box", real.as_str(), "box", same_dir.as_str())] {
            let others = project("b", other_host, other_path, &[]) + &dup;
            let (result, now, _) = undo_on_disk(
                &(project("a", host, path, &[]) + &dup),
                &(project("a", host, "/moved", &[]) + &dup),
                &(project("a", host, "/moved", &[]) + &others),
            )
            .await;
            result.unwrap();
            assert_eq!(now.projects.iter().find(|p| p.id.as_deref() == Some("a")).unwrap().path, path);
            assert_eq!(now.projects.len(), 4);
        }
    }
}
