def cell: tostring | gsub("\\|"; "\\|") | gsub("\n"; " ");
def row($xs): "| " + ($xs | map(cell) | join(" | ")) + " |";
def table($head; $rows): ([row($head), row($head | map("---"))] + ($rows | map(row(.)))) | join("\n");
def mark: if . == "通過" then "✅ 通過" elif . == "待簽核" then "🟡 待簽核" elif . == "未量測" then "⚪ 未量測" else "❌ " + . end;

[
  "# go-p3 影子驗收報告（P3-6c）",
  "",
  "由 `scripts/go-p3-shadow-report.sh` 產生，重跑會整份覆寫。產生時間 \(.generated_at)（UTC），模式 \(.mode)，基底 `\(.ref)`（main `\(.main)`）。",
  "",
  "## 總覽",
  "",
  table(["項目", "數字"]; .summary | to_entries | map([({pending_ports: "pendingPorts 剩餘", pending_event_inputs: "pendingEventInputs 剩餘", wiring_missing: "Wiring.Missing() 剩餘（去重）", unported: "未移植計數", routes_go: "Go 已接手路由", routes_pending: "pending 路由", matrix: "6a 權限矩陣", shadow_zero_diff: "6b 零差異情境", diff_rate: "6b diff_rate", supervisor_scenarios: "3g supervisor 場景通過", loops: "登記迴圈／knownLoops", recover_steps: "復原步驟", gate2: "Gate 2 通過項", merge_conflicts: "合併衝突分支", build_break_excluded: "編譯不過而排除的分支"}[.key] // .key), (.value // "—")])),
  "",
  "## Gate 2 門檻",
  "",
  table(["門檻", "狀態", "說明"]; .gate | map([.item, (.status | mark), .detail])),
  "",
  "### 就緒檢核（Gate 2 的前置）",
  "",
  table(["項目", "狀態", "說明"]; .readiness | map([.item, (.status | mark), .detail])),
  "",
  (if (.missing_branches | length) == 0 then empty else "⚠️ 整合樹缺 \(.missing_branches | length) 條分支（\(.missing_branches | join("、"))），上表與下文的接線數字不含它們；「通過」可能只是那些分支的缺口沒被量到。\n" end),
  "## 合流佇列（issue #2517）",
  "",
  table(["分支", "單號", "接線", "狀態"]; .queue | map([.branch, .ticket, .wire, .status])),
  "",
  "`next` 才合進整合樹；`in_main` 已在 main；`waiting` 排在後面，數字不含。",
  "",
  "## 整合樹",
  "",
  (if (.merges | length) == 0 then "直接使用 `\(.ref)`，未合併其他分支。"
   else table(["分支", "commit", "結果", "衝突檔"]; .merges | map([.branch, (.sha // "—"), .status, (.conflicts | join("、") | if . == "" then "—" else . end)])) end),
  "",
  "`merged_union`：衝突只在非 Go 檔，以 union 自動解；`conflict`：動到 Go 檔，整條略過；`build_break`：合得進但整合樹編譯不過（基底與 main 語意衝突），第二輪排除。這兩種分支的數字都不在報告內。Go 測試結束碼 \(.go_test_exit)。",
  "",
  (if (.first_build_errors | length) == 0 then empty else
    "第一輪整合樹的編譯錯誤（觸發排除）：\n\n" + table(["套件", "錯誤數", "前幾行"]; .first_build_errors | map([.pkg, .count, (.first | join(" ⏎ "))])) + "\n" end),
  (if (.build_errors | length) == 0 then "整合樹與 supervisor 樹都編譯成功。" else
    "編譯失敗的套件（該套件的數字缺）：\n\n" + table(["套件", "錯誤數", "前幾行"]; .build_errors | map([.pkg, .count, (.first | join(" ⏎ "))])) end),
  "",
  "## (1) 接線缺口",
  "",
  (if .wiring.available | not then "整合樹沒有 W0 的 `buildCore`，無法量測。" else empty end),
  "### pendingPorts（`wire_ports.go`）剩 \(.wiring.pending_ports | length)",
  "",
  table(["負責單", "數量", "ports"]; .wiring.pending_ports_by_owner | map([.owner, .count, (.items | join("、"))])),
  "",
  "### pendingEventInputs（`wire_events.go`）剩 \(.wiring.pending_event_inputs | length)",
  "",
  table(["負責單", "數量", "輸入"]; .wiring.pending_event_inputs_by_owner | map([.owner, .count, (.items | join("、"))])),
  "",
  "### Wiring.Missing() 剩 \(.wiring.wiring_missing_distinct)（去重）",
  "",
  (if (.wiring.wiring_missing | length) == 0 then "無。" else
    table(["來源", "數量", "項目"]; .wiring.wiring_missing | map([(.sources | join("、")), (.items | length), (.items | join("、"))])) end),
  "",
  "### 未移植計數",
  "",
  (if (.wiring.unported | length) == 0 then "無。" else
    table(["種類", "名稱", "數量"]; .wiring.unported | map([.kind, .name, .count])) end),
  "",
  "allowedNil：\(.wiring.allowed_nil | join("、") | if . == "" then "無" else . end)。validate()：\(if (.wiring.validate_problems | length) == 0 then "無問題" else (.wiring.validate_problems | join("；")) end)。",
  "",
  "## (2) 路由",
  "",
  (if .routes.test_counts then "Go 已接手 \(.routes.test_counts.go)／共 \(.routes.test_counts.total)，pending \(.routes.test_counts.pending)（`TestP3PendingListCoversEveryUnportedRoute`）。" else "未取得 Go 接手數（整合樹沒有 go/2505 的 P3 路由測試或測試沒跑）。" end),
  "",
  (if .routes.pending then table(["單號", "剩餘路由"]; .routes.pending.by_ticket | map([(.ticket | if . == "" then "（空）" else . end), .count])) else "整合樹沒有 `contract/fixtures/p3_pending.tsv`。" end),
  "",
  "## (3) 6a 權限矩陣",
  "",
  "來源 \(.matrix.source)；scope 矩陣 `\(.matrix.scope)`、WS 矩陣 `\(.matrix.ws)`。",
  "",
  (.matrix.notes | map("- " + .) | join("\n")),
  "",
  (if .matrix.scope == "pass" and .matrix.ws == "pass" then empty else
    "產法（要排時間跑，會建 Rust 測試二進位）：\n\n" + (.matrix.how_to_run | to_entries | map("\(.key + 1). `\(.value)`") | join("\n")) + "\n" end),
  "## (4) 6b 影子回放",
  "",
  "來源 \(.shadow.source)" + (if .shadow.source == "none" then "（沒有 AM_P3_SHADOW_REPORT，也沒有 AM_P3_SHADOW_BUNDLES：無錄製）" else "" end)
    + "；回放 \(.shadow.replayed)，單位 \(.shadow.diff_units)/\(.shadow.total_units)，diff_rate \(.shadow.diff_rate // "—")。",
  "",
  (if (.shadow.scenarios | length) == 0 then "整合樹沒有情境表（go/2528）。" else
    table(["情境", "狀態", "可回放", "等待"]; .shadow.scenarios | map([.name, .status, (if .runnable then "是" else "否" end), (.waits_on | join("、") | if . == "" then "—" else . end)])) end),
  "",
  "`no_bundle`：可回放但無錄製；`pending`：等接線。",
  "",
  "## (5) 3g supervisor 六場景",
  "",
  "在 `\(.supervisor.ref)` 自己的樹跑（結束碼 \(.supervisor.exit)）。",
  "",
  (if (.supervisor.tests | length) == 0 then "沒有結果" + (if .supervisor.build_failed then "：套件未編譯或 go/2506 未合入整合樹。" else "。" end) else
    table(["測試", "結果"]; .supervisor.tests | map([.test, .status])) end),
  "",
  "## (6) --shadow-db／--shadow-run 起關",
  "",
  (if .startup.build_ok then "buildCore 成功；start \(if .startup.start_ok then "完成" else "逾時" end)（\(.startup.start_seconds // 0 | . * 1000 | round / 1000) 秒）；shutdown 剩 \(.startup.shutdown_left | length) 個未結束；denyPort 呼叫 \(.startup.deny_calls)。"
   else "buildCore 失敗：\(.startup.build_error // "未執行")" end),
  "",
  "登記迴圈 \(.startup.loops | length)／knownLoops \(.startup.known_loops)：\(.startup.loops | map(.name + "（" + .owner + "）") | join("、") | if . == "" then "無" else . end)。",
  "",
  table(["knownLoops 負責單", "數量"]; .startup.known_loops_by_owner | map([.owner, .count])),
  "",
  "復原步驟 \(.startup.recover_steps | length)：\(.startup.recover_steps | map("\(.order) \(.name)") | join("、") | if . == "" then "無" else . end)。",
  ""
,
  "## (8) 1 小時隔離壓測（Gate 2 第 3 項）",
  "",
  (if .soak == null then "尚無產出。`scripts/go-p3-soak.sh` 跑完會寫 `reports/go-p3-soak.json`，重跑本報告就會帶進來。" else
    ("時長 \(.soak.duration_seconds / 60 | floor) 分（暖機 \(.soak.warmup_seconds / 60 | floor) 分不計）；錄製 \(.soak.fixtures | join("、") | if . == "" then "無" else . end)，每輪重放 \(.soak.replay_requests_per_cycle) 個請求、跑了 \(.soak.replay_cycles) 輪；並發讀取路由 \(.soak.read_routes) 條；總請求 \(.soak.requests)（轉給假 Rust 上游 \(.soak.upstream_calls // 0)），狀態碼 \(.soak.statuses | to_entries | map("\(.key)×\(.value)") | join("、"))；關機 \(.soak.shutdown_seconds * 10 | round / 10) 秒。"
     + (if (.soak.run_error // "") != "" then "\n\ndaemon 結束錯誤：\(.soak.run_error)" else "" end)
     + "\n\n" + table(["檢查", "數值", "門檻", "結果", "規則"]; .soak.checks | map([.name, "\(.value * 100 | round / 100) \(.unit)", "\(.limit * 100 | round / 100) \(.unit)", (if .pass then "✅" else "❌" end), .rule]))
     + "\n\n時間序列（抽樣）：\n\n" + table(["秒", "goroutine", "RSS MiB", "heap MiB", "fd", "DB MiB", "請求", "錯誤", "卡住"];
        (.soak.samples | (length / 12 | ceil | if . < 1 then 1 else . end) as $step | to_entries | map(select(.key % $step == 0)) | map(.value)
         | map([(.t | round), .goroutines, (.rss / 1048576 | round), (.heap_inuse / 1048576 | round), .fds, (.db_bytes / 1048576 * 10 | round / 10), .requests, .errors, .stalls]))))
     + (if (.soak.error_samples | length) > 0 then "\n\n錯誤樣本：\n\n" + (.soak.error_samples | map("- " + .) | join("\n")) else "" end) end),
  ""
] | join("\n")
