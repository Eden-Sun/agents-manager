`rust_write_golden.txt` 是已提交的 Rust 對照輸出（產生器隨 Rust 自 main 移除，#2644；舊 Rust 只剩 `rust-legacy` 分支，不再據此重產）。

輸出一行一筆，順序是 `texts` × `ops`。加改動種類時改 Go 測試的 `applyGoldenOp`，並同步更新這份 golden。
