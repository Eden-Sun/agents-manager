use super::apply_agy_send_now;

fn argv(items: &[&str]) -> Vec<String> {
    items.iter().map(|s| s.to_string()).collect()
}

#[test]
fn a_fresh_agy_argv_gets_its_own_settings_pair() {
    let mut args = argv(&["--conversation=abc"]);
    assert!(apply_agy_send_now(&mut args));
    assert_eq!(args, argv(&["--conversation=abc", "--settings", r#"{"queuedMessages":"send-immediately"}"#]));
}

#[test]
fn an_existing_settings_json_is_merged_into_one_flag() {
    let mut args = argv(&["--settings", r#"{"theme":"dark","queuedMessages":"queue"}"#, "--model", "x"]);
    assert!(apply_agy_send_now(&mut args));
    assert_eq!(args.iter().filter(|a| a.as_str() == "--settings" || a.starts_with("--settings=")).count(), 1);
    let v: serde_json::Value = serde_json::from_str(&args[1]).unwrap();
    assert_eq!(v["theme"], "dark");
    assert_eq!(v["queuedMessages"], "send-immediately");
    assert_eq!(args[2..], argv(&["--model", "x"])[..]);
}

#[test]
fn an_inline_settings_flag_is_merged_in_place() {
    let mut args = argv(&["--settings={\"theme\":\"dark\"}"]);
    assert!(apply_agy_send_now(&mut args));
    assert_eq!(args.len(), 1);
    let v: serde_json::Value = serde_json::from_str(args[0].strip_prefix("--settings=").unwrap()).unwrap();
    assert_eq!(v["theme"], "dark");
    assert_eq!(v["queuedMessages"], "send-immediately");
}

#[test]
fn a_settings_value_that_is_not_a_json_object_is_not_merged_and_not_claimed() {
    let mut file = argv(&["--settings", "/tmp/s.json"]);
    assert!(!apply_agy_send_now(&mut file));
    assert_eq!(file, argv(&["--settings", "/tmp/s.json"]));
    let mut dangling = argv(&["--settings"]);
    assert!(!apply_agy_send_now(&mut dangling));
    let mut array = argv(&["--settings", "[1,2]"]);
    assert!(!apply_agy_send_now(&mut array));
}
