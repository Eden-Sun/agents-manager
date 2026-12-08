# Anthropic SSE fixture generator

直接以 `#[path]` 編入 `daemon/src/api_bot/sse.rs`，把每個串流的組裝結果寫到 `../sse_fixtures.json`。

```sh
AGM_RUST_ENGINE=cargo cargo run --offline --manifest-path godaemon/internal/apibot/anthropic/testdata/gen/Cargo.toml
```
