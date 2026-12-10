def sanitize:
  if type == "string" then
    gsub("/(home|tmp|Users|var|private|root|opt|run|mnt|srv)(/[^\\s:\"',)]+)+"; "<path>")
    | gsub("\\b[0-9]{1,3}(\\.[0-9]{1,3}){3}\\b"; "<addr>")
    | gsub("(?i)(token|secret|password|bearer)[=: ]+[^\\s]+"; "<redacted>")
  else . end;
def status_of($tests; $re): ([$tests[] | select(.test | test($re))] | .[0].status) // "not_run";
def owner_of: ((capture("^(?<o>[^（(：]+)") | .o)? // .) | sub("\\s+$"; "");

($snapshot // {}) as $s
| (($s.wiring_missing // {}) | to_entries | group_by(.value) | map({sources: map(.key), items: .[0].value})) as $missing
| ($ports | to_entries | map({port: .key, owner: .value})) as $pp
| ($events | to_entries | map({input: .key, owner: (.value | owner_of), note: .value})) as $ev
| (if $routes_line == "" then null else ($routes_line | capture("(?<total>[0-9]+) routes: Go (?<go>[0-9]+), pending (?<pending>[0-9]+)") | map_values(tonumber)) end) as $rl
| ($scenarios // []) as $table
| (($shadow // {}).scenarios // []) as $played
| ($table | map(. as $row | ([$played[] | select(.name == $row.name)] | .[0]) as $p
    | {name, covers, runnable, waits_on: (.waits_on // []),
       status: (if $p then $p.status elif .runnable then "no_bundle" else "pending" end),
       diff_units: ($p.report.diff_units // null)})) as $sc
| (status_of($matrix_tests; "^TestP3ScopeMatrixAgreesWithRust$")) as $scope
| (status_of($matrix_tests; "^TestP3WebSocketMatrixAgreesWithRust$")) as $ws
| ($sup_tests | map(select(.status == "pass")) | length) as $sup_pass
| {
    generated_at: $generated,
    mode: $mode,
    ref: $ref,
    main: $main_sha,
    merges: $merges,
    go_test_exit: $go_rc,
    first_build_errors: ($first_errors | map(.first |= map(sanitize))),
    build_errors: ($build_errors | map(.first |= map(sanitize))),
    wiring: {
      available: ($has_core == 1),
      pending_ports: $pp,
      pending_ports_by_owner: ($pp | group_by(.owner) | map({owner: .[0].owner, count: length, items: map(.port)})),
      pending_event_inputs: $ev,
      pending_event_inputs_by_owner: ($ev | group_by(.owner) | map({owner: .[0].owner, count: length, items: map(.input)})),
      wiring_missing: $missing,
      wiring_missing_distinct: ($missing | map(.items) | add // [] | unique | length),
      unported: $unported,
      allowed_nil: ($s.allowed_nil // []),
      validate_problems: (($s.validate_problems // []) | map(sanitize | sub("^\\s+"; "")) | map(select(. != "" and . != "接線不完整：")))
    },
    routes: {pending: $routes, test_counts: $rl},
    matrix: {
      source: $matrix_source,
      scope: $scope,
      ws: $ws,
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
    }
  }
| .gate = [
    {item: "1 權限矩陣（bot_scope_matrix＋WS/SSE 0 差異）",
     status: (if $scope == "pass" and $ws == "pass" then "通過" else "未達" end),
     detail: (if $scope == "skip" or $ws == "skip" then "未執行：需 Rust 測試二進位（run-p2-contract.sh RUN=TestP3 -json，結果以 AM_P3_MATRIX_LOG 餵入）"
              else "scope=\($scope)、ws=\($ws)" end)},
    {item: "2 全套影子回放 DB 終態 0 差異（或已簽核非決定性差異 < 0.5%）",
     status: (if ($sc | length) > 0 and all($sc[]; .status == "zero_diff") then "通過"
              elif ($sc | length) > 0 and all($sc[]; .status == "zero_diff" or .status == "diff") and ((.shadow.diff_rate // 1) < 0.005) then "待簽核"
              else "未達" end),
     detail: ("情境 \($sc | length)：" + ($sc | group_by(.status) | map("\(.[0].status) \(length)") | join("、"))
              + (if .shadow.diff_rate == null then "；無 diff_rate（\(.shadow.source)）" else "；diff_rate \(.shadow.diff_rate * 10000 | round / 100)%" end))},
    {item: "3 1 小時隔離壓測：無 goroutine 洩漏、無死鎖、記憶體穩定",
     status: "未達",
     detail: "尚無壓測產出（P3-6c 後續段）"}
  ]
| .readiness = [
    {item: "RuntimeSet ports 全接", status: (if (.wiring.pending_ports | length) == 0 then "通過" else "未達" end), detail: "剩 \(.wiring.pending_ports | length)"},
    {item: "events 輸入全接", status: (if (.wiring.pending_event_inputs | length) == 0 then "通過" else "未達" end), detail: "剩 \(.wiring.pending_event_inputs | length)"},
    {item: "各領域 Wiring.Missing() 清空", status: (if .wiring.wiring_missing_distinct == 0 then "通過" else "未達" end), detail: "剩 \(.wiring.wiring_missing_distinct)"},
    {item: "P3 路由全由 Go 接手", status: (if ($rl.pending // .routes.pending.total // 1) == 0 then "通過" else "未達" end), detail: "Go \($rl.go // "?")／共 \($rl.total // "?")，pending \($rl.pending // .routes.pending.total // "?")"},
    {item: "3g supervisor 六場景", status: (if $sup_pass == 6 then "通過" else "未達" end), detail: ("\($sup_pass)/6 通過" + (if $sup_build_failed then "（套件未編譯或分支未合入）" else "" end))},
    {item: "--shadow-db／--shadow-run 起關", status: (if .startup.build_ok and .startup.start_ok and (.startup.shutdown_left | length) == 0 and .startup.deny_calls == 0 then "通過" else "未達" end),
     detail: "迴圈 \(.startup.loops | length)/\(.startup.known_loops)、復原步驟 \(.startup.recover_steps | length)、denyPort 呼叫 \(.startup.deny_calls // "?")"}
  ]
| .missing_branches = ($merges | map(select(.status == "conflict" or .status == "build_break" or .status == "missing")) | map(.branch))
| .summary = {
    pending_ports: (.wiring.pending_ports | length),
    pending_event_inputs: (.wiring.pending_event_inputs | length),
    wiring_missing: .wiring.wiring_missing_distinct,
    unported: (.wiring.unported | map(.count) | add // 0),
    routes_go: ($rl.go // null),
    routes_pending: ($rl.pending // .routes.pending.total // null),
    matrix: "scope=\($scope) ws=\($ws)",
    shadow_zero_diff: "\($sc | map(select(.status == "zero_diff")) | length)/\($sc | length)",
    diff_rate: .shadow.diff_rate,
    supervisor_scenarios: "\($sup_pass)/6",
    loops: "\(.startup.loops | length)/\(.startup.known_loops)",
    recover_steps: (.startup.recover_steps | length),
    gate2: "\(.gate | map(select(.status == "通過")) | length)/\(.gate | length)",
    merge_conflicts: ($merges | map(select(.status == "conflict")) | length),
    build_break_excluded: ($merges | map(select(.status == "build_break")) | length)
  }
