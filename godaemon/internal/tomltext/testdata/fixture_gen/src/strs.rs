pub fn inputs() -> Vec<&'static str> {
    vec![
        "", "plain", "it's", "say \"hi\"", "back\\slash", "a'b\"c\\d",
        "line1\nline2", "line\n\"q\"\n", "\"\"\"triple", "x\n\"\"\"y",
        "x\n\"\"\"y'''z", "tab\there", "cr\r\nlf", "ctl\u{1}\u{7f}", "bs\u{8}ff\u{c}",
        "中文 規則\n`echo \"$X\"` \\n", "'''\\", "a''\\b", "two\"\"quotes\nx", "ends with quote\"",
    ]
}
