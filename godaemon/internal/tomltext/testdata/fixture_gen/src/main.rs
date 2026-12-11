mod merge;
mod bin_pretty;
mod aot;
mod strs;
mod strings_fixture;
mod proj;
use merge::*;
use serde_json::{json, Value as J};
use std::collections::HashSet;
use toml_edit::DocumentMut;

fn render(old: &str, next: &str, unknown: &[&str]) -> String {
    let mut doc: DocumentMut = old.parse().unwrap();
    let want: DocumentMut = next.parse().unwrap();
    let keep = Keep { unknown: unknown.iter().map(|s| s.to_string()).collect::<HashSet<_>>(), ..Default::default() };
    merge_table(doc.as_table_mut(), want.as_table(), "", &keep);
    doc.to_string()
}

fn value_token(v: toml::Value) -> String {
    let mut t = toml::Table::new();
    t.insert("v".into(), v);
    let s = toml::to_string_pretty(&t).unwrap();
    s.strip_prefix("v = ").unwrap().trim_end_matches('\n').to_string()
}

fn main() {
    let cases: Vec<(&str, &str, &str, Vec<&str>)> = vec![
        ("noop", "a = 1\n", "a = 1\n", vec![]),
        ("change_value_keeps_comment", "[server]\nlisten = \"a\" # keep\nherdr = 'x'\n", "[server]\nlisten = \"b\"\nherdr = \"x\"\n", vec![]),
        ("same_value_other_quotes_untouched", "k = 'x'\n", "k = \"x\"\n", vec![]),
        ("add_key_to_table", "[server]\na = 1\n\n[other]\nz = 1\n", "[server]\na = 1\nb = \"2\"\n\n[other]\nz = 1\n", vec![]),
        ("remove_key", "[server]\na = 1\nb = 2\n", "[server]\na = 1\n", vec![]),
        ("unknown_key_kept", "[server]\ntypo = 1\na = 1\n", "[server]\na = 2\n", vec!["server.typo"]),
        ("append_new_table", "a = 1\n", "a = 1\n[new]\nq = true\n", vec![]),
        ("nested_table_change", "[a.b]\nc = 1\n", "[a.b]\nc = 2\n", vec![]),
        ("array_change", "arr = [1, 2]\n", "arr = [3]\n", vec![]),
        ("inline_table_change", "t = { x = 1 }\n", "t = { x = 2 }\n", vec![]),
        ("comment_above_changed_key", "# note\nk = 1\n", "k = 2\n", vec![]),
        ("scalar_kinds", "i = 1\nf = 1.5\nb = false\n", "i = 2\nf = 2.5\nb = true\n", vec![]),
        ("aot_change_by_id", "[[projects]]\nid = \"p\"\nname = \"a\"\n", "[[projects]]\nid = \"p\"\nname = \"b\"\n", vec![]),
        ("aot_append_element", "[[projects]]\nid = \"p\"\n", "[[projects]]\nid = \"p\"\n[[projects]]\nid = \"q\"\n", vec![]),
        ("remove_whole_table", "[gone]\nx = 1\n\n[keep]\ny = 2\n", "[keep]\ny = 2\n", vec![]),
        ("empty_old", "", "a = 1\n[t]\nk = \"v\"\n", vec![]),
        ("trailer_comment_kept", "a = 1\n# trailer\n", "a = 2\n", vec![]),
        ("remove_key_with_comment_above", "# gone\na = 1\nb = 2\n", "b = 2\n", vec![]),
        ("remove_table_with_comment_above", "# c\n[gone]\nx = 1\n\n[keep]\ny = 2\n", "[keep]\ny = 2\n", vec![]),
        ("add_root_key_before_tables", "a = 1\n[s]\nx = 1\n", "a = 1\nb = 2\n[s]\nx = 1\n", vec![]),
        ("add_key_after_last_entry_before_comment", "[s]\nx = 1 # c\n# trailing\n\n[t]\nk = 1\n", "[s]\nx = 1\ny = 2\n[t]\nk = 1\n", vec![]),
        ("multiline_replaced_keeps_comment", "k = \"\"\"\na\nb\"\"\" # keep\n", "k = \"x\"\n", vec![]),
        ("root_insert_with_leading_comment", "# head\n\n[s]\nx = 1\n", "k = 1\n[s]\nx = 1\n", vec![]),
        ("empty_table_added", "", "[e]\n", vec![]),
        ("no_trailing_newline_old", "a = 1", "a = 2\n", vec![]),
        ("no_trailing_newline_insert", "a = 1", "a = 1\nb = 2\n", vec![]),
        ("no_trailing_newline_same", "a = 1", "a = 1\n", vec![]),
        ("remove_blank_and_comment_block_above_key", "a = 1\n\n# x\n\nb = 2\nc = 3\n", "a = 1\nc = 3\n", vec![]),
        ("aot_remove_element", "[[hosts]]\nid = \"a\"\n[[hosts]]\nid = \"b\"\n", "[[hosts]]\nid = \"b\"\n", vec![]),
        ("aot_add_first", "[[hosts]]\nid = \"a\"\n", "[[hosts]]\nid = \"n\"\n[[hosts]]\nid = \"a\"\n", vec![]),
        ("aot_add_middle", "[[hosts]]\nid = \"a\"\n\n[[hosts]]\nid = \"c\"\n", "[[hosts]]\nid = \"a\"\n[[hosts]]\nid = \"b\"\n[[hosts]]\nid = \"c\"\n", vec![]),
        ("aot_replace_all", "[[hosts]]\nid = \"a\"\n", "[[hosts]]\nid = \"n\"\n", vec![]),
        ("implicit_parent_header_before_child", "a = 1\n\n# c\n[agents.projects]\n\"/p\" = 'A'\n\n[s]\nx = 1\n", "a = 1\n\n[agents]\nm = \"c\"\n\n[agents.projects]\n\"/p\" = \"A\"\n\n[s]\nx = 1\n", vec![]),
        ("implicit_parent_at_start", "[agents.projects]\n\"/p\" = 'A'\n", "[agents]\nm = \"c\"\n\n[agents.projects]\n\"/p\" = \"A\"\n", vec![]),
        ("implicit_parent_children_apart", "[s]\nx = 1\n\n[a.b]\nk = 1\n\n[t]\ny = 1\n\n[a.c]\nk = 2\n", "[s]\nx = 1\n\n[a]\nm = 1\n\n[a.b]\nk = 1\n\n[a.c]\nk = 2\n\n[t]\ny = 1\n", vec![]),
        ("implicit_parent_after_quoted_dotted_table", "['agents.extra']\nq = 1\n\n# c\n[agents.projects]\n\"/p\" = 'A'\n", "[agents]\nm = \"c\"\n\n[agents.projects]\n\"/p\" = \"A\"\n\n['agents.extra']\nq = 1\n", vec![]),
        ("implicit_parent_at_start_with_root_key", "[agents.projects]\n\"/p\" = 'A'\n", "r = 1\n\n[agents]\nm = \"c\"\n\n[agents.projects]\n\"/p\" = \"A\"\n", vec![]),
        ("implicit_parent_comment_start_with_root_key", "# c\n[agents.projects]\n\"/p\" = 'A'\n", "r = 1\n\n[agents]\nm = \"c\"\n\n[agents.projects]\n\"/p\" = \"A\"\n", vec![]),
        ("implicit_parent_root_key_removed", "a = 1\n\n[agents.projects]\n\"/p\" = 'A'\n", "[agents]\nm = \"c\"\n\n[agents.projects]\n\"/p\" = \"A\"\n", vec![]),
        ("implicit_parent_root_key_and_prior_table_removed", "a = 1\n\n['agents.extra']\nq = 1\n\n[agents.projects]\nx = 1\n", "[agents]\nm = 1\n\n[agents.projects]\nx = 1\n", vec![]),
        ("implicit_parents_children_reversed", "[b.y]\nk = 1\n\n[a.x]\nk = 2\n", "[a]\nm = 1\n\n[a.x]\nk = 2\n\n[b]\nn = 1\n\n[b.y]\nk = 1\n", vec![]),
        ("implicit_parent_after_table_gaining_key", "[judge]\nmodel = 'x'\n\n[agents.projects]\nx = 1\n", "[agents]\nm = 1\n\n[agents.projects]\nx = 1\n\n[judge]\nmodel = \"x\"\nenabled = true\n", vec![]),
        ("implicit_parent_after_table_gaining_key_judge_first", "[judge]\nmodel = 'x'\n\n[agents.projects]\nx = 1\n", "[judge]\nmodel = \"x\"\nenabled = true\n\n[agents]\nm = 1\n\n[agents.projects]\nx = 1\n", vec![]),
        ("implicit_parent_after_table_gaining_key_and_subtable", "[s]\nx = 1\n\n[a.b]\nk = 1\n", "[a]\nm = 1\n\n[a.b]\nk = 1\n\n[s]\nx = 1\nz = 2\n\n[s.sub]\nq = 1\n", vec![]),
        ("table_gaining_key_and_subtable_before_next_table", "[s]\nx = 1\n\n[t]\ny = 1\n", "[s]\nx = 1\nz = 2\n\n[s.sub]\nq = 1\n\n[t]\ny = 1\n", vec![]),
        ("implicit_parents_nested_same_offset", "[a.b.c]\nk = 1\n", "[a.b]\nn = 2\n\n[a]\nm = 1\n\n[a.b.c]\nk = 1\n", vec![]),
        ("implicit_parents_nested_after_root_key", "r = 1\n\n[a.b.c]\nk = 1\n", "r = 1\n\n[a.b]\nn = 2\n\n[a]\nm = 1\n\n[a.b.c]\nk = 1\n", vec![]),
        ("append_table_without_blank_after_implicit_parent", "[agents.projects]\nx = 1\n", "[agents]\nm = 1\n[server]\nx = 1\n", vec![]),
        ("append_first_table_with_blank_prefix", "a = 1\n", "a = 1\n\n[t]\nk = 1\n", vec![]),
        ("subtable_added_after_existing_subtable", "[s]\nx = 1\n\n[s.a]\nk = 1\n\n[t]\ny = 1\n", "[s]\nx = 1\n\n[s.a]\nk = 1\n\n[s.b]\nq = 2\n\n[t]\ny = 1\n", vec![]),
        ("new_tables_skip_deleted_sibling_anchors", "[a]\ny = 1\n\n# c s.sub\n[s.sub]\nz = 2\n\n# c a.b.c\n[a.b.c]\ny = 2\n", "[a]\ny = 1\nm = 3\n\n[a.x]\nm = 1\n\n[s.a]\nm = 1\n\n[t]\nm = 1\n", vec![]),
        ("new_subtable_after_deleted_subtree_goes_last", "r = 1\n\n[agents]\ny = 1\n\n# c s.a\n[s.a]\nx = 1\n\n[t]\ny = 1\n\n[agents.projects]\nx = 1\n", "r = 1\n\n[s.b]\nm = 1\n\n[t]\ny = 1\nq = 2\n\n[agents]\ny = 1\nn = 2\n\n[agents.projects]\nx = 1\nm = 3\n", vec![]),
        ("new_grandchild_follows_existing_grandparent", "[a]\ny = 2\n# c s.sub\n[s.sub]\nz = 2\n", "[a]\ny = 2\n\n[a.b.c]\nq = 3\n\n[s.a]\nm = 1\n", vec![]),
        ("new_tables_follow_dfs_not_file_order", "[s.sub]\nx = 3\n", "w = 2\n\n[a.x]\nq = 2\n\n[s.b]\nm = 1\n", vec![]),
        ("parent_header_after_child_moves_parent_last", "[s.b]\nz = 1\n\n[a.x]\nk = 3\n\n[s]\nk = 2\n", "[b]\nm = 1\n\n[a]\nn = 1\n\n[s]\nk = 2\n", vec![]),
        ("new_tables_after_array_of_tables", "[a.x]\nx = 3\n\n[[p]]\nid = \"1\"\n\n[[p.bots]]\nid = \"b\"\n\n[t]\nx = 2\n", "[a.x]\nx = 3\n\n[a.y]\nm = 1\n\n[[p]]\nid = \"1\"\n\n[[p.bots]]\nid = \"b\"\n\n[t]\nx = 2\n\n[judge]\nn = 1\n", vec![]),
        ("empty_parent_in_next_stays_implicit", "[a.b]\nk = 1\n", "[a]\n\n[a.b]\nk = 1\nm = 2\n", vec![]),
        ("new_table_after_trailing_array_of_tables", "[[p]]\nid = \"3\"\n\n[[p.bots]]\nid = \"b3\"\n", "[[p]]\nid = \"3\"\n\n[[p.bots]]\nid = \"b3\"\n\n[s]\nn = 3\n", vec![]),
        ("judge_added_after_trailing_projects_and_bots", "[server]\nlisten = 'x'\n\n[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\n# tail\n", "[server]\nlisten = \"x\"\n\n[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\n\n[judge]\nenabled = true\n\n[agents]\nmodel_mode = \"claude\"\n", vec![]),
        ("aot_empty_old_add", "title = 1\n", "title = 1\n[[hosts]]\nid = \"n\"\n", vec![]),
        ("aot_child_table_change", "[[identities]]\nname = \"x\"\n[identities.env]\nA = \"1\"\n", "[[identities]]\nname = \"x\"\n[identities.env]\nA = \"2\"\n", vec![]),
        ("aot_child_table_key_added", "[[identities]]\nname = \"x\"\n[identities.env]\nA = \"1\"\n", "[[identities]]\nname = \"x\"\n[identities.env]\nA = \"1\"\nB = \"2\"\n", vec![]),
        ("aot_match_by_name_and_host", "[[identities]]\nname = \"x\"\nhost = \"h\"\nargs = []\n[[identities]]\nname = \"x\"\nhost = \"g\"\nargs = []\n", "[[identities]]\nname = \"x\"\nhost = \"g\"\nargs = [\"q\"]\n", vec![]),
        ("aot_reorder", "[[hosts]]\nid = \"a\"\n[[hosts]]\nid = \"b\"\n", "[[hosts]]\nid = \"b\"\n[[hosts]]\nid = \"a\"\n", vec![]),
        ("aot_inner_key_removed", "[[hosts]]\nid = \"a\"\nx = 1\n", "[[hosts]]\nid = \"a\"\n", vec![]),
        ("judge_change_adds_missing_server_default", "[server]\nlisten = 'a'\n\n[judge]\nmodel = 'x'\n", "[server]\nlisten = \"a\"\nherdr_session = \"agents-manager\"\n\n[judge]\nmodel = \"y\"\n", vec![]),
        ("unknown_in_server_kept", "[server]\nlisten = 'a'\nfuture_key = 1\n[server.extra]\nq = 2\n", "[server]\nlisten = \"b\"\nherdr_session = \"agents-manager\"\n", vec!["server.future_key", "server.extra", "server.extra.q"]),
        ("nested_bot_change_by_id", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\" # keep\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"z\"\n", vec![]),
        ("nested_bot_added_to_first_project", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n[[projects.bots]]\nid = \"b9\"\nname = \"n\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n", vec![]),
        ("nested_bot_added_to_empty_project", "[[projects]]\nid = \"p1\"\nlabel = \"a\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n", "[[projects]]\nid = \"p1\"\nlabel = \"a\"\n\n[[projects.bots]]\nid = \"b9\"\nname = \"n\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n", vec![]),
        ("nested_bot_removed", "[[projects]]\nid = \"p1\"\n\n# first\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n[projects.bots.env]\nA = \"1\"\n\n[[projects.bots]]\nid = \"b3\"\nname = \"w\"\n\n[[projects]]\nid = \"p2\"\n", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b3\"\nname = \"w\"\n\n[[projects]]\nid = \"p2\"\n", vec![]),
        ("project_with_bots_removed", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n", "[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n", vec![]),
        ("project_with_bots_appended", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n\n[projects.bots.env]\nK = \"v\"\n", vec![]),
        ("nested_bot_env_changed", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n[projects.bots.env]\nA = \"1\" # c\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n\n[projects.bots.env]\nA = \"1\"\n", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n[projects.bots.env]\nA = \"1\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n\n[projects.bots.env]\nA = \"2\"\nB = \"3\"\n", vec![]),
        ("role_policy_changed", "[[projects]]\nid = \"p1\"\nmode = \"expert\"\n\n[projects.role_policy.manager]\nkeep_warm = true\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n", "[[projects]]\nid = \"p1\"\nmode = \"expert\"\n\n[projects.role_policy.advisor]\nkeep_warm = false\n\n[projects.role_policy.manager]\nkeep_warm = false\ncontext_tokens = 200000\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n", vec![]),
        ("nested_bot_unknown_key_kept", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\nfuture = 1\ninstruction_files = [\"a\"]\n", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"z\"\n", vec!["projects.0.bots.0.future", "projects.0.bots.0.instruction_files"]),
        ("nested_bot_reorder", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n", vec![]),
        ("deputy_added", "[[projects]]\nid = \"p1\"\nmode = \"expert\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n", "[[projects]]\nid = \"p1\"\nmode = \"expert\"\n\n[projects.deputy]\nbot_id = \"b1\"\nafter_sec = 180\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n", vec![]),
        ("bot_moved_between_projects", "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\" # c1\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n", "[[projects]]\nid = \"p1\"\n\n[[projects]]\nid = \"p2\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n", vec![]),
        ("project_reorder", "# head\n[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n\n# second\n[[projects]]\nid = \"p2\"\n", "[[projects]]\nid = \"p2\"\n\n[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n", vec![]),
        ("append_table_after_table", "[judge]\nmodel = 'x'  # c\n", "[judge]\nmodel = \"x\"\n\n[agents]\nmodel_mode = \"claude\"\n\n[updates]\nauto = [\n    \"a\",\n]\n", vec![]),
        ("append_table_after_table_no_trailing_newline", "[judge]\nmodel = 'x'", "[judge]\nmodel = \"x\"\n\n[agents]\nmodel_mode = \"claude\"\n", vec![]),
        ("append_table_after_blank_tail", "[judge]\nmodel = 'x'\n\n", "[judge]\nmodel = \"x\"\n\n[agents]\nmodel_mode = \"claude\"\n", vec![]),
        ("append_table_before_trailing_comment", "[judge]\nmodel = 'x'\n\n# tail\n", "[judge]\nmodel = \"x\"\n\n[agents]\nmodel_mode = \"claude\"\n", vec![]),
        ("append_first_table_after_blank_root", "a = 1\n\n", "a = 1\n[agents]\nk = 1\n", vec![]),
        ("string_escapes_new", "a = 1\n", "a = 1\ns = \"x\\ny\\\"\"\n", vec![]),
        ("header_only_table_at_eof_no_newline_gains_key", "[s]", "[s]\nn = 1\n", vec![]),
        ("judge_header_at_eof_no_newline_enabled", "[server]\nlisten = 'x'\n\n[[projects]]\nid = \"p1\"\n\n[judge]", "[server]\nlisten = \"x\"\n\n[[projects]]\nid = \"p1\"\n\n[judge]\nenabled = true\n", vec![]),
        ("eof_no_newline_new_table_and_subtable", "[[p]]\nid = \"1\"", "[[p]]\nid = \"1\"\n\n[t]\nk = 1\n\n[t.c]\nq = 2\n", vec![]),
        ("eof_no_newline_two_new_tables", "[s]\nx = 1", "[s]\nx = 1\n\n[t]\nk = 1\n\n[u]\nq = 2\n", vec![]),
        ("new_table_between_array_of_tables_elements", "[[p]]\nid = \"b0\"\n\n[s]\nx = 1\n\n[[p]]\nid = \"c1\"\n", "[[p]]\nid = \"b0\"\n\n[[p]]\nid = \"c1\"\n\n[s]\nx = 1\n\n[c]\nm = 1\n", vec![]),
    ];
    let merged: Vec<J> = cases
        .iter()
        .map(|(name, old, next, unknown)| json!({"name": name, "old": old, "next": next, "unknown": unknown, "expected": render(old, next, unknown)}))
        .collect();
    let values: Vec<toml::Value> = vec![
        toml::Value::String(String::new()),
        toml::Value::String("plain".into()),
        toml::Value::String("it's".into()),
        toml::Value::String("say \"hi\"".into()),
        toml::Value::String("line1\nline2".into()),
        toml::Value::String("tab\there".into()),
        toml::Value::String("ctl\u{1}".into()),
        toml::Value::Integer(-7),
        toml::Value::Float(2.0),
        toml::Value::Float(0.1),
        toml::Value::Boolean(true),
        toml::Value::Array(vec![toml::Value::Integer(1), toml::Value::Integer(2)]),
        toml::Value::Array(vec![]),
        toml::Value::Array(vec![toml::Value::String("a".into()), toml::Value::String("b\"c".into())]),
    ];
    let tokens: Vec<J> = values.into_iter().map(|v| json!({"token": value_token(v)})).collect();
    let pretty: Vec<J> = (0..2u8).map(|v| json!({"variant": v, "text": toml::to_string_pretty(&bin_pretty::sample(v)).unwrap()})).collect();
    let projs: Vec<J> = (0..3u8).map(|v| json!({"variant": v, "text": toml::to_string_pretty(&proj::sample(v)).unwrap()})).collect();
    let aot: Vec<J> = (0..3u8).map(|v| json!({"variant": v, "text": toml::to_string_pretty(&aot::sample(v)).unwrap()})).collect();
    println!("{}", serde_json::to_string_pretty(&json!({"merge": merged, "values": tokens, "pretty": pretty, "aot": aot, "projects": projs, "strings": strings_fixture::cases()})).unwrap());
}
