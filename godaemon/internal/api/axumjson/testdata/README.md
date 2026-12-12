`rust_golden.txt` 的重產方式（一律在外部建置機跑）：把 repo 的 `Cargo.lock` 複製到 `rust_golden_gen/`（版本才會和 daemon 相同，不要提交），再跑 `cargo run -q -- ../rust_golden_cases.json > ../rust_golden.txt`。

每筆是 `[種類, Content-Type 或 null, 內容]`。`zh` 直接編譯 `daemon/src/zh_convert.rs`。
