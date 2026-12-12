`rust_write_golden.txt` 的重產方式（版本要與現行 Rust 相符，一律在外部建置機跑）：

1. 把 `rust_write_gen.rs` 複製成 `crates/am-config/src/golden_gen.rs`，`lib.rs` 最後暫時加 `#[cfg(test)] mod golden_gen;`。
2. `GOLDEN_CASES=<rust_write_cases.json> GOLDEN_OUT=<輸出檔> cargo test -p am-config --lib -- print_write_golden`。

輸出一行一筆，順序是 `texts` × `ops`。加改動種類時，產生器的 `apply` 與 Go 測試的 `applyGoldenOp` 要一起改。
