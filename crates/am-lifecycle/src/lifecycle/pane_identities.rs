//! `AM_IDENTITIES`（issue #1775）：這台主機看得到的身份清單，注入母 bot 的 pane。herdr shim 在那個 pane 裡查
//! `herdr agent start --identity <名>`，挑出子 pane 要用的帳號目錄；以前子 agent 只能吃母 pane 的帳號，要換身份就只剩自己起 CLI 這條路。

use crate::config::{expand_home, IdentityCfg};

/// 身份裡帶進清單的 key：只有帳號目錄（shim 的 `AM_RESERVED_ENV_KEYS` 也只認這三個）。其他 key 可能是憑證，不進 pane env。
const ACCOUNT_KEYS: [&str; 3] = ["CLAUDE_CONFIG_DIR", "CODEX_HOME", "GROK_HOME"];

/// 名稱與 kind 不能含的字元：`/`（kind 與名稱的分界）、`:`（名稱與 KEY 的分界）、`;`（筆與筆）、`,`（KEY 與 KEY）。
const BAD_NAME: [char; 4] = ['/', ':', ';', ','];
/// 路徑值不能含的字元：`;` 與 `,`（同上）。`:` 與 `=` 在路徑裡合法，shim 會切在第一個。
const BAD_VALUE: [char; 2] = [';', ','];

/// 一台主機的身份清單，單行、`;` 分隔，格式 `<kind>/<名稱>[:KEY=路徑,KEY=路徑…]`。路徑已展開成那台的家目錄。
/// 含控制字元或分隔字元的身份整個略過：寧可不列，也不讓一筆壞資料把整串切錯。
pub fn identities_env(identities: &[IdentityCfg], home: &str) -> String {
    identities.iter().filter_map(|i| identity_entry(i, home)).collect::<Vec<_>>().join(";")
}

fn identity_entry(i: &IdentityCfg, home: &str) -> Option<String> {
    if !token_ok(&i.kind, &BAD_NAME) || !token_ok(&i.name, &BAD_NAME) {
        return None;
    }
    let mut kvs = Vec::new();
    let own: &[&str] = match i.kind.as_str() {
        "agy" => &["HOME"],
        "muse" => &crate::muse_identity::ACCOUNT_KEYS,
        _ => &[],
    };
    for key in ACCOUNT_KEYS.into_iter().chain(own.iter().copied()) {
        let Some(raw) = i.env.get(key) else { continue };
        let value = expand_home(raw, home);
        if value.is_empty() {
            continue;
        }
        if !token_ok(&value, &BAD_VALUE) {
            return None;
        }
        kvs.push(format!("{key}={value}"));
    }
    if i.kind == "agy" && kvs.is_empty() && !home.is_empty() && token_ok(home, &BAD_VALUE) {
        kvs.push(format!("HOME={home}"));
    }
    let head = format!("{}/{}", i.kind, i.name);
    Some(if kvs.is_empty() { head } else { format!("{head}:{}", kvs.join(",")) })
}

fn token_ok(s: &str, bad: &[char]) -> bool {
    !s.is_empty() && s.chars().all(|c| !c.is_control() && !bad.contains(&c))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ident(name: &str, kind: &str, env: &[(&str, &str)]) -> IdentityCfg {
        IdentityCfg {
            name: name.into(),
            kind: kind.into(),
            host: Some("box".into()),
            env: env.iter().map(|(k, v)| (k.to_string(), v.to_string())).collect(),
            args: vec![],
        }
    }

    /// 預設帳號（cc0）沒有目錄 key，只列名字；其他身份列出帳號目錄，`$HOME`／`~` 展開成那台的家目錄。
    #[test]
    fn each_identity_is_named_and_its_account_dir_is_expanded_on_that_host() {
        let list = [
            ident("cc0", "claude", &[]),
            ident("cc1", "claude", &[("CLAUDE_CONFIG_DIR", "$HOME/.claude-cc1")]),
            ident("cx1", "codex", &[("CODEX_HOME", "~/.codex-cx1")]),
        ];
        assert_eq!(
            identities_env(&list, "/home/remote"),
            "claude/cc0;claude/cc1:CLAUDE_CONFIG_DIR=/home/remote/.claude-cc1;codex/cx1:CODEX_HOME=/home/remote/.codex-cx1"
        );
    }

    /// agy 的預設帳號（內建 `ag0`，沒有 HOME）明寫那台的真家目錄：母 bot 是 ag1（HOME＝影子家目錄）時，
    /// `--identity ag0` 的子 pane 要換回真的家，不能讓 shim `unset HOME`。有自己 HOME 的 ag1 照舊。
    #[test]
    fn the_agy_default_identity_carries_the_real_home() {
        let list = [ident("ag0", "agy", &[]), ident("ag1", "agy", &[("HOME", "$HOME/.agy-ag1")])];
        assert_eq!(identities_env(&list, "/Users/m4p"), "agy/ag0:HOME=/Users/m4p;agy/ag1:HOME=/Users/m4p/.agy-ag1");
        assert_eq!(identities_env(&[ident("ag0", "agy", &[])], ""), "agy/ag0", "不知道家目錄就不寫，不亂填");
    }

    /// 只帶帳號目錄那三個 key：其他 key（例如 API key）不進 pane env。
    #[test]
    fn only_the_account_dirs_are_listed_not_other_identity_env() {
        let list = [ident("cx1", "codex", &[("CODEX_HOME", "/h/.codex-cx1"), ("OPENAI_API_KEY", "sk-secret")])];
        assert_eq!(identities_env(&list, "/h"), "codex/cx1:CODEX_HOME=/h/.codex-cx1");
    }

    /// 名字或路徑含分隔字元、控制字元的那一筆整個略過，其他的照列。
    #[test]
    fn an_identity_that_would_break_the_line_is_dropped_and_the_rest_kept() {
        let list = [
            ident("bad;name", "claude", &[]),
            ident("cc1", "claude", &[("CLAUDE_CONFIG_DIR", "/h/a,b")]),
            ident("cc2", "claude", &[("CLAUDE_CONFIG_DIR", "/h/a\tb")]),
            ident("ok", "claude", &[]),
        ];
        assert_eq!(identities_env(&list, "/h"), "claude/ok");
    }

    /// 呼叫端（`pane_env_for_fence`）會拿這台 `identities_for_host` 的結果；沒有任何身份時是空字串，shim 就回「沒有這個身份」。
    /// agy 的身份是換 `HOME`：只有 agy 身份把 HOME 列進清單（別的 kind 的 HOME 不是帳號目錄）。
    #[test]
    fn only_agy_identities_list_home() {
        let line = identities_env(&[ident("ag2", "agy", &[("HOME", "$HOME/.agy-ag2")]), ident("cc9", "claude", &[("HOME", "/x")])], "/home/u");
        assert_eq!(line, "agy/ag2:HOME=/home/u/.agy-ag2;claude/cc9");
    }

    /// muse 的身分是 `XDG_CONFIG_HOME`（另可有 `XDG_DATA_HOME`）：只有 muse 身分把這兩個 key 列進清單。
    #[test]
    fn only_muse_identities_list_the_xdg_dirs() {
        let line = identities_env(
            &[
                ident("m0", "muse", &[]),
                ident("m1", "muse", &[("XDG_CONFIG_HOME", "$HOME/.muse-m1"), ("XDG_DATA_HOME", "~/.muse-m1-data"), ("META_API_KEY", "secret")]),
                ident("cc9", "claude", &[("XDG_CONFIG_HOME", "/x")]),
            ],
            "/home/u",
        );
        assert_eq!(line, "muse/m0;muse/m1:XDG_CONFIG_HOME=/home/u/.muse-m1,XDG_DATA_HOME=/home/u/.muse-m1-data;claude/cc9");
    }

    #[test]
    fn no_identities_gives_an_empty_list() {
        assert_eq!(identities_env(&[], "/h"), "");
    }

    /// 規則文字：換身份要用 `--identity`、清單看 `$AM_IDENTITIES`，禁止自己 export／unset，也禁止用 pane run 換帳號。
    #[test]
    fn the_rules_switch_identity_with_the_flag_not_by_hand() {
        let rule = super::super::setup::child_agent_rules();
        assert!(rule.contains("--identity <身份>"), "要說明換身份的旗標：{rule}");
        assert!(rule.contains("$AM_IDENTITIES"), "要說明這台可用的身份看哪裡");
        assert!(rule.contains("**禁止**自己 export／`env -u`／`unset`"), "禁止自己動帳號變數");
        assert!(rule.contains("**禁止**用 `herdr pane run <pane> \"claude …\"` 之類自己起 CLI 來換帳號"), "禁止用 pane run 換帳號");
        assert!(!rule.contains("禁止覆蓋"), "舊的「禁止覆蓋」規則要拿掉");
    }
}
