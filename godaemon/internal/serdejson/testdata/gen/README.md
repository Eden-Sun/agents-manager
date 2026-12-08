# serdejson fixture generator

使用與 daemon 相同的 Rust `serde`／`serde_json`（預設未開 `preserve_order` 與 `float_roundtrip`）產生 `../serde_fixtures.json`。

## 重跑方式

`Cargo.lock` 已提交並鎖定 `serde_json = 1.0.151`（與 daemon 相同）：

```sh
AGM_RUST_ENGINE=cargo cargo run --locked --offline --manifest-path godaemon/internal/serdejson/testdata/gen/Cargo.toml
```

若本機尚無快取可去掉 `--offline`。
