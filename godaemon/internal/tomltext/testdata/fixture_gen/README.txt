toml_edit_fixture.json 的產生器（Rust toml 0.8.23／toml_edit 0.22.27，Cargo.lock 已固定）。
重跑：cp -r 此目錄 到暫存處 → cargo run -q --offline > ../toml_edit_fixture.json
merge 案例是 am-config 的 render_preserving 所用的合併函式逐字複製（src/merge.rs）。
projects 案例（src/proj.rs）是 am-config 的 ProjectCfg／BotCfg／DeputyCfg 序列化屬性的複本。
