def sanitize:
  if type == "string" then
    gsub("/(home|tmp|Users|var|private|root|opt|run|mnt|srv)(/[^\\s:\"',)]+)+"; "<path>")
    | gsub("\\b[0-9]{1,3}(\\.[0-9]{1,3}){3}\\b"; "<addr>")
    | gsub("(?i)(token|secret|password|bearer)[=: ]+[^\\s]+"; "<redacted>")
  else . end;
def status_of($tests; $re): ([$tests[] | select(.test | test($re))] | .[0].status) // "not_run";
def owner_of: ((capture("^(?<o>[^（(：]+)") | .o)? // .) | sub("\\s+$"; "");
def full_sha: type == "string" and test("^[0-9a-f]{40}$");
def minutes: if type == "number" then (. / 60 | floor) else "?" end;
def posnum: type == "number" and . > 0;
def core_check:
  if type != "array" or length == 0 then {verdict: "未量測", problems: ["缺逐表證據（core_tables）"]}
  else
    ([(["shadow_source", "live"] - map(.db? // empty))[] | "逐表證據缺 \(.)"]
     + [.[] | select(type != "object") | "逐表證據格式錯誤"]
     + [.[] | objects | select((.error // "") != "") | "逐表比對錯誤：\(.db)"]
     + [.[] | objects | select(.tables | posnum | not) | "逐表證據沒有表：\(.db)"]
     + [.[] | objects | select(.changed | type != "array") | "逐表證據缺 changed：\(.db)"]) as $missing
    | ([.[] | objects | select((.changed | type) == "array" and (.changed | length) > 0) | "核心表內容有變動：\(.db) \(.changed | map(.table? // "?") | join("、"))"]) as $changed
    | {verdict: (if ($missing | length) > 0 then "未量測" elif ($changed | length) > 0 then "未達" else "通過" end), problems: ($missing + $changed)}
  end;

def core_desc: ([.[]? | objects | "\(.db) \(.tables // "?") 表、變動 \(.changed | if type == "array" then length else "?" end)"] | join("；")) + (core_check | if .verdict == "通過" then "" else "（" + (.problems | join("；")) + "）" end);

($snapshot // {}) as $s
| ($snapshot != null and ($s.build_ok // false)) as $snap_ok
| ($has_core == 1) as $core_ok
| (($s.wiring_missing // {}) | to_entries | group_by(.value) | map({sources: map(.key), items: .[0].value})) as $missing
| ($ports | to_entries | map({port: .key, owner: .value})) as $pp
| (($events // {}) | to_entries | map({input: .key, owner: (.value | owner_of), note: .value})) as $ev
| (if $routes_line == "" then null else ($routes_line | capture("(?<total>[0-9]+) routes: Go (?<go>[0-9]+), pending (?<pending>[0-9]+)") | map_values(tonumber)) end) as $rl
| ($scenarios // []) as $table
| (($shadow // {}).scenarios // []) as $played
| ($table | map(. as $row | ([$played[] | select(.name == $row.name)] | .[0]) as $p
    | {name, covers, runnable, waits_on: (.waits_on // []),
       status: (if $p then $p.status elif .runnable then "no_bundle" else "pending" end),
       diff_units: ($p.report.diff_units // null),
       total_units: ($p.report.total_units // null),
       diff_rate: (if ($p.report.total_units // 0) > 0 then ($p.report.diff_units / $p.report.total_units) else null end)})) as $sc
| (status_of($matrix_tests; "^TestP3ScopeMatrixAgreesWithRust$")) as $scope
| (status_of($matrix_tests; "^TestP3WebSocketMatrixAgreesWithRust$")) as $ws
| (status_of($matrix_tests; "^TestP3SSEMatrixAgreesWithRust$")) as $sse
| (status_of($matrix_tests; "^TestP3SharePortalSSEIsStillPending$")) as $sse_pending
| ($base_sha | full_sha) as $base_full
| (if $soak == null then [] else [
    (if ($soak.base_sha // "") == "" then "壓測 JSON 沒有基底 SHA，無法核對受測版本"
     elif ($soak.base_sha | full_sha | not) then "壓測基底 SHA 不是完整 40 碼：\($soak.base_sha)"
     elif ($base_full | not) then "報告基底 SHA 不是完整 40 碼：\($base_sha)"
     elif $soak.base_sha != $base_sha then "壓測基底 \($soak.base_sha[0:12]) ≠ 報告基底 \($base_sha[0:12])" else empty end),
    (if ($soak.program_tree // "") == "" then "壓測 JSON 沒有受測程式樹指紋" elif $program_tree == "" then "報告樹沒有程式樹指紋"
     elif $soak.program_tree != $program_tree then "受測程式樹不同（壓測 \($soak.program_tree[0:12])、報告 \($program_tree[0:12])）：兩邊疊加的分支帶不同的執行期程式" else empty end),
    (([$queue[]? | select(.status == "next") | .branch]) as $next
      | $merges[] | select(.branch as $b | $next | index($b)) | select((.status // "") | startswith("merged")) | . as $r
      | select([($soak.merges // [])[] | select(.branch == $r.branch and .sha == $r.sha)] | length == 0) | "合流佇列分支 \(.branch) 沒以同一 SHA 進壓測樹"),
    ([($soak.merges // [])[] as $m | $merges[] | select(.branch == $m.branch and .sha != $m.sha) | "\(.branch) 版本不同（壓測 \(($m.sha // "?")[0:12])、報告 \((.sha // "?")[0:12])）"] | .[]),
    (if $merges | any(.[]; (.status // "") | startswith("merged")) and any(.[]; ((.status // "") | startswith("merged")) and ((.sha // "") | full_sha | not)) then "報告整合樹有分支 SHA 不完整" else empty end),
    (if ($soak.merges // []) | any(.[]; ((.sha // "") | full_sha | not) or ((.status // "") | startswith("merged") | not)) then "壓測整合樹有分支沒合進或 SHA 不完整" else empty end)
  ] | unique end) as $soak_version_problems
| (if $soak == null then null else ($soak_version_problems + [
        (if $soak.go_test_exit == null then "沒有 go test 結束碼" elif $soak.go_test_exit != 0 then "go test 結束碼 \($soak.go_test_exit)" else empty end),
        (if ($soak.duration_seconds | type) != "number" or $soak.duration_seconds < 3600 then "未滿 1 小時" else empty end),
        (if ($soak.checks // []) | length == 0 then "沒有檢查結果" else empty end),
        (if ($soak.checks // []) | any(.[]; .name == "核心表零寫入") | not then "沒有核心表零寫入檢查" else empty end),
        (($soak.checks // []) | map(select(.pass | not) | "未過：" + .name) | .[]),
        (if $soak.pass != true then "壓測自評未過" else empty end),
        (if $soak.requests | posnum | not then "沒有負載" else empty end),
        (if ($soak.fixtures | type) != "array" or ($soak.fixtures | length) == 0 or ($soak.replay_cycles | posnum | not) or ($soak.replay_requests_per_cycle | posnum | not) then "沒有錄製重放（錄製、輪數與每輪請求數都須 > 0）" else empty end),
        ($soak.core_tables | core_check | .problems[]),
        (if ($soak.run_error // "") != "" then "daemon 結束錯誤" else empty end)
      ] | unique) end) as $soak_problems
| (if $soak != null and ($soak_problems | length) == 0 and $base_sha != $main_sha then "通過僅適用基底 \($base_sha[0:12])，最新 main \($main_sha[0:12]) 未量測" else null end) as $stale_note
| ($sup_tests | map(select(.status == "pass")) | length) as $sup_pass
| ((($ledger // {}).rows // null)) as $ledger_rows
| (if $ledger_rows == null then null else ($ledger_rows | map(select(.open))) end) as $ledger_open
| {
    generated_at: $generated,
    mode: $mode,
    ref: $ref,
    base_sha: $base_sha,
    main: $main_sha,
    merges: $merges,
    queue: $queue,
    soak: (if $soak == null then null else ($soak | .error_samples = ((.error_samples // []) | map(sanitize)) | .run_error = ((.run_error // null) | sanitize)) end),
    program_tree: $program_tree,
    soak_problems: $soak_problems,
    soak_version_problems: $soak_version_problems,
    stale_note: $stale_note,
    go_test_exit: $go_rc,
    first_build_errors: ($first_errors | map(.first |= map(sanitize))),
    build_errors: ($build_errors | map(.first |= map(sanitize))),
    wiring: {
      available: $core_ok,
      snapshot: $snap_ok,
      pending_ports: (if $core_ok then $pp else null end),
      pending_ports_by_owner: (if $core_ok then ($pp | group_by(.owner) | map({owner: .[0].owner, count: length, items: map(.port)})) else null end),
      pending_event_inputs: $ev,
      pending_event_inputs_by_owner: ($ev | group_by(.owner) | map({owner: .[0].owner, count: length, items: map(.input)})),
      wiring_missing: (if $snap_ok then $missing else null end),
      wiring_missing_distinct: (if $snap_ok then ($missing | map(.items) | add // [] | unique | length) else null end),
      unported: $unported,
      allowed_nil: ($s.allowed_nil // []),
      validate_problems: (($s.validate_problems // []) | map(sanitize | sub("^\\s+"; "")) | map(select(. != "" and . != "接線不完整：")))
    },
    ledger: (if $ledger == null then null else {
      source: ($ledger.source // null),
      rows: $ledger_rows,
      rows_total: ($ledger_rows | length),
      rows_open: ($ledger_open | length),
      items_open: ($ledger_open | map(.items) | add // 0),
      open_tickets: ($ledger_open | map(.tickets[]) | unique)
    } end),
    routes: {pending: $routes, test_counts: $rl},
    matrix: {
      source: $matrix_source,
      how_to_run: [
        "git worktree add <臨時目錄> origin/go/2505（2505 進 main 後改用 origin/main）",
        "cd <臨時目錄> && RUN='TestP3(ScopeMatrix|WebSocketMatrix|SSEMatrix)Agrees|TestP3SharePortalSSEIsStillPending' godaemon/contract/run-p2-contract.sh -json > <log 路徑，放 repo 外>",
        "AM_P3_MATRIX_LOG=<log 路徑> scripts/go-p3-shadow-report.sh",
        "run-p2-contract.sh 會 cargo build agents-managerd 的測試二進位（要有 Rust target 的磁碟空間），跑完移除臨時 worktree"
      ],
      scope: $scope,
      ws: $ws,
      sse: $sse,
      sse_pending_marker: $sse_pending,
      notes: ($matrix_out | split("\n") | map(sanitize | sub("^\\s+"; "")) | map(select(. != "")))
    },
    shadow: {
      source: $shadow_source,
      available: ($has_scenarios == 1),
      scenarios: $sc,
      replayed: (($shadow // {}).replayed // 0),
      total_units: (($shadow // {}).total_units // 0),
      diff_units: (($shadow // {}).diff_units // 0),
      diff_rate: (($shadow // {}).diff_rate // null)
    },
    supervisor: {
      available: ($has_sup == 1),
      ref: $sup_ref,
      exit: $sup_rc,
      build_failed: $sup_build_failed,
      expected: 6,
      passed: $sup_pass,
      tests: $sup_tests
    },
    startup: {
      measured: ($snapshot != null),
      build_ok: ($s.build_ok // false),
      build_error: (($s.build_error // null) | sanitize),
      start_ok: ($s.start_ok // false),
      start_seconds: ($s.start_seconds // null),
      loops: ($s.loops // []),
      known_loops: (($s.known_loops // {}) | length),
      known_loops_by_owner: (($s.known_loops // {}) | to_entries | group_by(.value) | map({owner: .[0].value, count: length})),
      recover_steps: ($s.recover_steps // []),
      shutdown_left: ($s.shutdown_left // []),
      deny_calls: ($s.deny_calls // null)
    },
    core_tables: {
      selftest: $table_selftest,
      snapshot: (if $table_selftest == "pass" then ($s.core_tables // null) else null end),
      soak: (($soak // {}).core_tables // null)
    }
  }
| .gate = [
    {item: "1a 權限矩陣：bot_scope_matrix",
     status: (if $scope == "pass" then "通過" elif $scope == "not_run" or $scope == "skip" then "未量測" else "未達" end),
     detail: (if $scope == "not_run" or $scope == "skip" then "未執行：需 Rust 測試二進位，產法見 (3)" else "scope=\($scope)" end)},
    {item: "1b 權限矩陣：WS 0 差異",
     status: (if $ws == "pass" then "通過" elif $ws == "not_run" or $ws == "skip" then "未量測" else "未達" end),
     detail: (if $ws == "not_run" or $ws == "skip" then "未執行：需 Rust 測試二進位，產法見 (3)" else "ws=\($ws)" end)},
    {item: "1c 權限矩陣：分享 SSE 0 差異",
     status: (if $sse == "pass" then "通過" elif $sse == "not_run" or $sse == "skip" then "未量測" else "未達" end),
     detail: (if $sse == "pass" then "sse=pass"
              elif $sse_pending == "pass" then "分享 SSE 仍待接（TestP3SharePortalSSEIsStillPending 通過），SSE 矩陣尚未實測"
              elif $sse == "not_run" then "沒有 SSE 矩陣測試結果（TestP3SSEMatrixAgreesWithRust）" else "sse=\($sse)" end)},
    {item: "2 全套影子回放 DB 終態 0 差異（或已簽核非決定性差異 < 0.5%）",
     status: (if ($sc | length) > 0 and all($sc[]; .status == "zero_diff") then "通過"
              elif ($sc | length) > 0 and all($sc[]; .status == "zero_diff" or .status == "diff") and ((.shadow.diff_rate // 1) < 0.005) then "待簽核"
              else "未達" end),
     detail: ("情境 \($sc | length)：" + ($sc | group_by(.status) | map("\(.[0].status) \(length)") | join("、"))
              + (if .shadow.diff_rate == null then "；無 diff_rate（\(.shadow.source)）" else "；diff_rate \(.shadow.diff_rate * 10000 | round / 100)%" end))},
    {item: "3 1 小時隔離壓測：無 goroutine 洩漏、無死鎖、記憶體穩定",
     status: (if $soak == null then "未達" elif ($soak_problems | length) == 0 then "通過" else "未達" end),
     detail: (if $soak == null then "尚無壓測產出：跑 scripts/go-p3-soak.sh"
              else "壓測 \($soak.duration_seconds | minutes) 分、請求 \($soak.requests // 0)、基底 \(($soak.base_sha // "?")[0:12])"
                + (if ($soak_problems | length) == 0 then "、各項門檻都過且版本與報告樹一致" + (if $stale_note then "；" + $stale_note else "" end) else "；不計分：" + ($soak_problems | join("；")) end) end)}
  ]
| .readiness = [
    {item: "RuntimeSet ports 全接", status: (if .wiring.pending_ports == null then "未量測" elif (.wiring.pending_ports | length) == 0 then "通過" else "未達" end),
     detail: (if .wiring.pending_ports == null then "整合樹沒有 W0 的 buildCore" else "剩 \(.wiring.pending_ports | length)" end)},
    {item: "events 輸入全接", status: (if $events == null then "未量測" elif (.wiring.pending_event_inputs | length) == 0 then "通過" else "未達" end), detail: (if $events == null then "整合樹的 wire_events.go 還沒有 pendingEventInputs" else "剩 \(.wiring.pending_event_inputs | length)" end)},
    {item: "各領域 Wiring.Missing() 清空", status: (if .wiring.wiring_missing_distinct == null then "未量測" elif .wiring.wiring_missing_distinct == 0 then "通過" else "未達" end),
     detail: (if .wiring.wiring_missing_distinct == null then "snapshot 未產出或 buildCore 失敗" else "剩 \(.wiring.wiring_missing_distinct)" end)},
    {item: "#2544 未移植 Rust 邏輯清空", status: (if .ledger == null then "未量測" elif .ledger.rows_open == 0 then "通過" else "未達" end),
     detail: (if .ledger == null then "讀不到 #2544 清冊" else "未關 \(.ledger.rows_open)/\(.ledger.rows_total) 列（約 \(.ledger.items_open) 項），負責單 \(.ledger.open_tickets | join("、") | if . == "" then "無" else . end)" end)},
    {item: "P3 路由全由 Go 接手", status: (if ($rl.pending // .routes.pending.total) == null then "未量測" elif ($rl.pending // .routes.pending.total) == 0 then "通過" else "未達" end), detail: "Go \($rl.go // "?")／共 \($rl.total // "?")，pending \($rl.pending // .routes.pending.total // "?")"},
    {item: "3g supervisor 六場景", status: (if $sup_pass == 6 then "通過" else "未達" end), detail: ("\($sup_pass)/6 通過" + (if $sup_build_failed then "（套件未編譯或分支未合入）" else "" end))},
    {item: "--shadow-db／--shadow-run 起關", status: (if .startup.measured | not then "未量測" elif .startup.build_ok and .startup.start_ok and (.startup.shutdown_left | length) == 0 and .startup.deny_calls == 0 then "通過" else "未達" end),
     detail: (if .startup.measured | not then "snapshot 未產出" else "迴圈 \(.startup.loops | length)/\(.startup.known_loops)、復原步驟 \(.startup.recover_steps | length)、shutdown 殘留 \(.startup.shutdown_left | length)、denyPort 呼叫 \(.startup.deny_calls // "?")" end)},
    {item: "零核心表寫入（起關）", status: (if .core_tables.snapshot == null then "未量測" else (.core_tables.snapshot | core_check | .verdict) end),
     detail: (if .core_tables.selftest != "pass" then "逐表雜湊自測（TestP3TableSumsDetectSameSizeUpdate）\(.core_tables.selftest)，不採信" elif .core_tables.snapshot == null then "snapshot 未產出" else (.core_tables.snapshot | core_desc) end)},
    {item: "零核心表寫入（1 小時壓測）", status: (if ($soak_version_problems | length) > 0 then "未量測" else (.core_tables.soak | core_check | .verdict) end),
     detail: (if ($soak_version_problems | length) > 0 then "壓測版本與報告樹不符，不採信：" + ($soak_version_problems | join("；")) elif .core_tables.soak == null then "壓測 JSON 沒有逐表比對" else (.core_tables.soak | core_desc) end)}
  ]
| .missing_branches = ($merges | map(select(.status == "conflict" or .status == "build_break" or .status == "missing")) | map(.branch))
| . as $r
| .p4_risks = [
    {risk: "權限矩陣未全量：scope／WS／分享 SSE", status: (if all($r.gate[0:3][]; .status == "通過") then "已解" elif any($r.gate[0:3][]; .status == "未量測") then "未量測" else "未解" end),
     evidence: ($r.gate[0:3] | map(.item + "：" + .status) | join("；")), owner: "#2505"},
    {risk: "影子回放未達 0 差異、或只量到可回放情境（假綠）", status: (if $r.gate[3].status == "通過" then "已解" else "未解" end),
     evidence: ("\($sc | map(select(.status == "zero_diff")) | length)/\($sc | length) 零差異；pending \($sc | map(select(.status == "pending")) | length)、無錄製 \($sc | map(select(.status == "no_bundle")) | length)"), owner: "#2528"},
    {risk: "壓測結果未綁定受測版本或未過", status: (if $r.gate[4].status == "通過" then "已解" else "未解" end), evidence: $r.gate[4].detail, owner: "#2546"},
    {risk: "RuntimeSet 接線缺口", status: ($r.readiness[0].status | if . == "通過" then "已解" elif . == "未量測" then "未量測" else "未解" end),
     evidence: (if $r.wiring.pending_ports == null then "未量測" else ($r.wiring.pending_ports_by_owner | map("\(.owner) \(.count)") | join("、") | if . == "" then "無" else . end) end), owner: "各接線單"},
    {risk: "未移植 Rust 邏輯（#2544）", status: ($r.readiness[3].status | if . == "通過" then "已解" elif . == "未量測" then "未量測" else "未解" end), evidence: $r.readiness[3].detail, owner: "#2544"},
    {risk: "shadow 期間寫入核心表", status: ([$r.readiness[7].status, $r.readiness[8].status] | if all(.[]; . == "通過") then "已解" elif any(.[]; . == "未達") then "未解" else "未量測" end),
     evidence: ($r.readiness[7].detail + "；" + $r.readiness[8].detail), owner: "#2517"},
    {risk: "整合樹缺分支，數字不含其缺口", status: (if ($r.missing_branches | length) == 0 then "已解" else "未解" end), evidence: ($r.missing_branches | join("、") | if . == "" then "無" else . end), owner: "#2517 合流佇列"},
    {risk: "supervisor 六場景未全過", status: ($r.readiness[5].status | if . == "通過" then "已解" else "未解" end), evidence: $r.readiness[5].detail, owner: "#2506"}
  ]
| .summary = {
    pending_ports: (if .wiring.pending_ports == null then "未量測" else (.wiring.pending_ports | length) end),
    pending_event_inputs: (if $events == null then "未量測" else (.wiring.pending_event_inputs | length) end),
    wiring_missing: (.wiring.wiring_missing_distinct // "未量測"),
    unported: (.wiring.unported | map(.count) | add // 0),
    unported_ledger: (if .ledger == null then "未量測" else "\(.ledger.rows_open)/\(.ledger.rows_total) 列未關" end),
    routes_go: ($rl.go // null),
    routes_pending: ($rl.pending // .routes.pending.total // null),
    matrix: "scope=\($scope) ws=\($ws) sse=\($sse)",
    shadow_zero_diff: "\($sc | map(select(.status == "zero_diff")) | length)/\($sc | length)",
    diff_rate: .shadow.diff_rate,
    supervisor_scenarios: "\($sup_pass)/6",
    loops: "\(.startup.loops | length)/\(.startup.known_loops)",
    recover_steps: (.startup.recover_steps | length),
    soak: (if $soak == null then null else "\(if ($soak_problems | length) == 0 then "通過" else "不計分" end)（\($soak.duration_seconds | minutes) 分）" + (if $stale_note then "：" + $stale_note else "" end) end),
    gate2: "\(.gate | map(select(.status == "通過")) | length)/\(.gate | length)",
    p4_risks_open: (.p4_risks | map(select(.status != "已解")) | length),
    merge_conflicts: ($merges | map(select(.status == "conflict")) | length),
    build_break_excluded: ($merges | map(select(.status == "build_break")) | length)
  }
