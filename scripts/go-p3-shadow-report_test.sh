#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$(pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-p3report.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fail=0
bad() { printf 'FAIL: %s\n' "$*" >&2; fail=1; }

# shellcheck source=scripts/go-p3-shadow-report.sh
. scripts/go-p3-shadow-report.sh

cat >"$tmp/wire_dom_host.go" <<'GO'
package main

var other = map[string]string{
	"Nope": "x",
}

var hostPendingPorts = map[string]string{
	"ConfigReader": "W6",
	"Maintenance":  "W3",

	"TurnClose": "W1E（含 \"引號\"）",
}

var after = map[string]string{
	"Late": "y",
}
GO
printf 'package main\n\nvar lifePendingPorts = map[string]string{}\n\nvar lifeLoops = map[string]string{\n\t"keep-warm": "W1E",\n}\n' >"$tmp/wire_dom_life.go"
printf 'package main\n\nvar miscPendingPorts = map[string]string{\n\t"QuotaAccess": "W2",\n}\n\nvar miscLoops = map[string]string{\n\t"memstat": "W2",\n}\n' >"$tmp/wire_dom_misc.go"
got=$(parse_go_map '[a-z]+PendingPorts' "$tmp"/wire_dom_*.go | tsv_to_object | jq -c .)
want='{"ConfigReader":"W6","Maintenance":"W3","TurnClose":"W1E（含 \\\"引號\\\"）","QuotaAccess":"W2"}'
[ "$got" = "$want" ] || bad "parse_go_map: $got"
[ "$(parse_go_map pendingPorts "$tmp/missing.go" | tsv_to_object)" = "{}" ] || bad "parse_go_map on a missing file must be empty"

conflict_needs_skip docs/GO-DAEMON.md scripts/ci-rules.tsv && bad "doc and tsv conflicts are union-resolved"
conflict_needs_skip docs/GO-DAEMON.md godaemon/internal/x/y.go || bad "a Go conflict skips the branch"
conflict_needs_skip godaemon/go.sum || bad "go.sum conflicts skip the branch"

mkdir "$tmp/pending"
printf 'method\tpath\tticket\tnote\nGET\t/a\tP3-1 #1\t\nPOST\t/a\tP3-1 #1\t\n' >"$tmp/pending/a.tsv"
printf 'method\tpath\tticket\tnote\nGET\t/b\trust-405\tx\n' >"$tmp/pending/b.tsv"
got=$(pending_routes "$tmp/pending" | jq -c .)
[ "$got" = '{"total":3,"by_ticket":[{"ticket":"P3-1 #1","count":2},{"ticket":"rust-405","count":1}]}' ] || bad "pending_routes: $got"
[ "$(pending_routes "$tmp/no-such-dir")" = null ] || bad "pending_routes without a directory must be null"
printf 'GET\t/a\trust-405\tx\n' >>"$tmp/pending/b.tsv"
if pending_routes "$tmp/pending" >/dev/null 2>"$tmp/dup.err"; then bad "a route listed in two files must fail"; fi
grep -q 'GET /a' "$tmp/dup.err" || bad "the duplicate route must be named: $(cat "$tmp/dup.err")"
cmd_dir=godaemon/cmd/agents-managerd-go
[ "$(parse_go_map '[a-z]+PendingPorts' "$cmd_dir"/wire_dom_*.go | wc -l)" = "$(awk '/^var [a-z]+PendingPorts = /{on=/\{$/;next} /^}/{on=0} on' "$cmd_dir"/wire_dom_*.go | wc -l)" ] || bad "parse_go_map must read every pending port of the tree"
for d in sup proj bots life host misc; do grep -q "^var ${d}PendingPorts = map" "$cmd_dir/wire_dom_$d.go" || bad "wire_dom_$d.go has no ${d}PendingPorts"; done
real=godaemon/contract/fixtures/p3_pending
[ "$(pending_routes "$real" | jq .total)" = "$(awk 'FNR > 1' "$real"/*.tsv | wc -l)" ] || bad "pending_routes must count every row in $real"

default_events='{"X":"W1D #2529（說明）","Y":"地基缺口：沒有"}'
default_snapshot='{"build_ok":true,"start_ok":true,"shutdown_left":null,"deny_calls":0,"wiring_missing":{"a.x":["P","Q"],"a.y":["P","Q"]},"build_error":"open /home/u/x.db: token=abc","core_tables":[{"db":"shadow_source","tables":3,"changed":[]},{"db":"live","tables":3,"changed":[]}]}'
pass_matrix='[{"test":"TestP3ScopeMatrixAgreesWithRust","status":"pass"},{"test":"TestP3WebSocketMatrixAgreesWithRust","status":"pass"},{"test":"TestP3SSEMatrixAgreesWithRust","status":"pass"}]'
default_queue='[{"branch":"origin/go/1","ticket":"#1","wire":"W0","status":"in_main"},{"branch":"origin/go/2","ticket":"#2","wire":"W8","status":"next"}]'
default_merges='[{"branch":"origin/go/2","sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","status":"merged","conflicts":[]},{"branch":"origin/go/2505","sha":"cccccccccccccccccccccccccccccccccccccccc","status":"merged","conflicts":[]}]'
default_ledger='{"source":"t","rows":[{"gap":"a、b","ticket":"#1","owner":"x","items":2,"tickets":["#1"],"open":true},{"gap":"c","ticket":"#2","owner":"y","items":1,"tickets":["#2"],"open":false}]}'
build() {
    jq -n --arg generated t --arg ref r --arg base_sha "${BASE_IN:-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}" --arg program_tree "${PT_IN:-1111111111111111111111111111111111111111111111111111111111111111}" --arg mode integration --arg main_sha "${MAIN_IN:-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}" \
        --argjson merges "${MERGES_IN:-$default_merges}" --argjson first_errors '[]' --argjson queue "${QUEUE_IN:-$default_queue}" --argjson soak "${SOAK_IN:-null}" \
        --argjson has_core "${HAS_CORE_IN:-1}" --argjson has_scenarios 1 --argjson has_sup 1 --argjson go_rc 0 \
        --argjson ports '{"A":"W6"}' --argjson events "${EVENTS_IN:-$default_events}" \
        --argjson unported '[]' --argjson ledger "${LEDGER_IN:-$default_ledger}" --arg table_selftest "${SELFTEST_IN:-pass}" \
        --argjson routes null --arg routes_line "10 routes: Go 4, pending 6" \
        --argjson snapshot "${SNAPSHOT_IN:-$default_snapshot}" \
        --argjson scenarios '[{"name":"s1","runnable":true},{"name":"s2","runnable":true}]' \
        --argjson matrix_tests "${MATRIX_IN:-$pass_matrix}" \
        --arg matrix_out "" --arg matrix_source integration \
        --argjson shadow "$1" --arg shadow_source AM_P3_SHADOW_REPORT \
        --argjson sup_tests '[]' --argjson sup_build_failed false --arg sup_ref r --argjson sup_rc 0 --argjson build_errors '[]' \
        -f scripts/go-p3-shadow-report-build.jq
}
render() { jq -r -f scripts/go-p3-shadow-report.jq; }
gate() { jq -r --arg i "$1" '.gate[] | select(.item | startswith($i)) | .status'; }
ready() { jq -r --arg i "$1" '.readiness[] | select(.item | startswith($i)) | .status'; }
zero='{"scenarios":[{"name":"s1","status":"zero_diff","report":{"diff_units":0,"total_units":40}},{"name":"s2","status":"zero_diff","report":{"diff_units":0,"total_units":60}}],"diff_rate":0,"diff_units":0,"total_units":100}'
small='{"scenarios":[{"name":"s1","status":"zero_diff"},{"name":"s2","status":"diff"}],"diff_rate":0.004}'
edge='{"scenarios":[{"name":"s1","status":"zero_diff"},{"name":"s2","status":"diff"}],"diff_rate":0.005}'
big='{"scenarios":[{"name":"s1","status":"zero_diff"},{"name":"s2","status":"diff"}],"diff_rate":0.02}'
[ "$(build "$zero" | jq -r '.gate[].status' | tr '\n' ,)" = "通過,通過,通過,通過,未達," ] || bad "all zero_diff and all three matrices pass: $(build "$zero" | jq -c '[.gate[].status]')"
[ "$(build "$small" | gate 2)" = "待簽核" ] || bad "diff under 0.5% waits for sign-off"
[ "$(build "$edge" | gate 2)" = "未達" ] || bad "diff of exactly 0.5% fails"
[ "$(build "$big" | gate 2)" = "未達" ] || bad "diff over 0.5% fails"
[ "$(build null | jq -r '(.gate[] | select(.item | startswith("2")) | .status), .shadow.scenarios[0].status' | tr '\n' ,)" = "未達,no_bundle," ] || bad "no recording is not a pass"

r=$(build "$zero")
[ "$(jq -r '.shadow.scenarios | map("\(.name):\(.diff_units)/\(.total_units)=\(.diff_rate)") | join(",")' <<<"$r")" = "s1:0/40=0,s2:0/60=0" ] || bad "per-scenario units: $(jq -c .shadow.scenarios <<<"$r")"
md=$(render <<<"$r")
grep -q '^| s1 | zero_diff | 0 | 40 | 0% | 是 | — |$' <<<"$md" || bad "per-scenario units row in markdown"
grep -q '^| s1 | no_bundle | 未量測 | 未量測 | 未量測 | 是 | — |$' <<<"$(build null | render)" || bad "unreplayed scenarios show 未量測"

for ws in fail skip; do
    m=$(jq -c --arg s "$ws" 'map(if .test == "TestP3WebSocketMatrixAgreesWithRust" then .status = $s else . end)' <<<"$pass_matrix")
    out=$(MATRIX_IN=$m build "$zero")
    [ "$(gate 1a <<<"$out")" = "通過" ] && [ "$(gate 1b <<<"$out")" != "通過" ] || bad "scope pass + ws $ws must not pass 1b: $(jq -c '[.gate[].status]' <<<"$out")"
    [ "$(jq -r '.p4_risks[0].status' <<<"$out")" != "已解" ] || bad "ws $ws leaves the matrix risk open"
done
m='[{"test":"TestP3ScopeMatrixAgreesWithRust","status":"pass"},{"test":"TestP3WebSocketMatrixAgreesWithRust","status":"pass"},{"test":"TestP3SharePortalSSEIsStillPending","status":"pass"}]'
out=$(MATRIX_IN=$m build "$zero")
[ "$(gate 1c <<<"$out")" = "未量測" ] || bad "pending share SSE is not a pass: $(gate 1c <<<"$out")"
grep -q 'SSE 仍待接' <<<"$(jq -r '.gate[] | select(.item | startswith("1c")) | .detail' <<<"$out")" || bad "pending share SSE detail"
grep -q '分享 SSE 矩陣 `not_run`' <<<"$(render <<<"$out")" || bad "markdown names the SSE matrix status"
[ "$(MATRIX_IN='[]' build "$zero" | gate 1a)" = "未量測" ] || bad "a matrix that did not run is 未量測"

[ "$(SNAPSHOT_IN=$(jq -c '.deny_calls = 1' <<<"$default_snapshot") build "$zero" | ready "--shadow-db")" = "未達" ] || bad "one denyPort call fails startup readiness"
[ "$(SNAPSHOT_IN=$(jq -c '.shutdown_left = ["x"]' <<<"$default_snapshot") build "$zero" | ready "--shadow-db")" = "未達" ] || bad "a loop left after shutdown fails startup readiness"
[ "$(build "$zero" | ready "--shadow-db")" = "通過" ] || bad "clean startup passes"

out=$(HAS_CORE_IN=0 SNAPSHOT_IN=null build "$zero")
[ "$(jq -r '.summary.pending_ports, .summary.wiring_missing' <<<"$out" | tr '\n' ,)" = "未量測,未量測," ] || bad "no W0/snapshot must be 未量測: $(jq -c .summary <<<"$out")"
[ "$(ready RuntimeSet <<<"$out"),$(ready 各領域 <<<"$out"),$(ready "--shadow-db" <<<"$out"),$(ready "零核心表寫入（起關）" <<<"$out")" = "未量測,未量測,未量測,未量測" ] || bad "no W0/snapshot readiness: $(jq -c '[.readiness[].status]' <<<"$out")"
md=$(render <<<"$out")
grep -q 'pendingPorts（`wire_dom_\*.go`）未量測' <<<"$md" || bad "markdown pendingPorts 未量測"
grep -q '剩 0' <<<"$md" && bad "markdown must not say 剩 0 without a snapshot"
out=$(SNAPSHOT_IN='{"build_ok":false,"build_error":"x"}' build "$zero")
[ "$(ready 各領域 <<<"$out")" = "未量測" ] || bad "a failed buildCore leaves Wiring.Missing unmeasured"

changed=$(jq -c '.core_tables[1].changed = [{"table":"bots","before":{"rows":2,"hash":"a"},"after":{"rows":2,"hash":"b"}}]' <<<"$default_snapshot")
[ "$(SNAPSHOT_IN=$changed build "$zero" | ready "零核心表寫入（起關）")" = "未達" ] || bad "a changed core table fails"
grep -q 'live.bots：2 列→2 列、雜湊 a→b' <<<"$(render <<<"$(SNAPSHOT_IN=$changed build "$zero")")" || bad "markdown lists the changed table"
[ "$(SNAPSHOT_IN=$(jq -c '.core_tables[0].error = "after: boom"' <<<"$default_snapshot") build "$zero" | ready "零核心表寫入（起關）")" = "未量測" ] || bad "a table checksum error is 未量測"
[ "$(SELFTEST_IN=fail build "$zero" | ready "零核心表寫入（起關）")" = "未量測" ] || bad "a failed checksum self-test is not trusted"
[ "$(build "$zero" | ready "零核心表寫入（起關）")" = "通過" ] || bad "unchanged core tables pass"

[ "$(build "$zero" | jq -r '.summary.unported_ledger')" = "1/2 列未關" ] || bad "ledger summary"
[ "$(build "$zero" | ready "#2544")" = "未達" ] || bad "an open #2544 row fails"
[ "$(LEDGER_IN=null build "$zero" | ready "#2544")" = "未量測" ] || bad "no ledger is 未量測"
[ "$(build "$zero" | jq -r '.p4_risks | length')" -ge 8 ] || bad "P4 risk list"
grep -q '^## P4 風險清單$' <<<"$(render <<<"$(build "$zero")")" || bad "markdown P4 risk section"

[ "$(jq -r '.summary.wiring_missing, .summary.routes_pending, .summary.routes_go' <<<"$r" | tr '\n' ,)" = "2,6,4," ] || bad "summary numbers: $(jq -c .summary <<<"$r")"
[ "$(jq -r '.wiring.pending_event_inputs_by_owner | map(.owner) | join(",")' <<<"$r")" = "W1D #2529,地基缺口" ] || bad "event input owners"
[ "$(jq -r '.startup.build_error' <<<"$r")" = "open <path>: <redacted>" ] || bad "paths and tokens are scrubbed: $(jq -r .startup.build_error <<<"$r")"
[ "$(MERGES_IN='[{"branch":"b","status":"conflict","conflicts":["x.go"]}]' build "$zero" | jq -r '.missing_branches | join(",")')" = "b" ] || bad "conflicting branches are listed as missing"

soak_ok='{"base_ref":"origin/main","base_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","program_tree":"1111111111111111111111111111111111111111111111111111111111111111","fixture_ref":"origin/go/2504","merges":[{"branch":"origin/go/2","sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","status":"merged","conflicts":[]},{"branch":"origin/go/2504","sha":"dddddddddddddddddddddddddddddddddddddddd","status":"merged","conflicts":[]}],"go_test_exit":0,"duration_seconds":3600,"warmup_seconds":300,"requests":5,"replay_cycles":3,"replay_requests_per_cycle":2,"read_routes":1,"pass":true,"checks":[{"name":"g","value":1,"limit":50,"pass":true,"unit":"個","rule":"r"},{"name":"核心表零寫入","value":0,"limit":0,"pass":true,"unit":"表","rule":"t"}],"core_tables":[{"db":"shadow_source","tables":3,"changed":[]},{"db":"live","tables":3,"changed":[]}],"samples":[{"t":0,"goroutines":1,"rss":1,"heap_inuse":1,"fds":1,"db_bytes":1,"requests":1,"errors":0,"stalls":0}],"fixtures":["shadow/hooks"],"statuses":{"200":5},"error_samples":["GET /x: dial 127.0.0.1:9 refused"],"shutdown_seconds":1}'
s3() { SOAK_IN=$1 build null | gate 3; }
[ "$(build null | gate 3)" = "未達" ] || bad "no soak output fails gate 3"
[ "$(EVENTS_IN=null build null | jq -r '.readiness[1].status, .summary.pending_event_inputs' | tr '\n' ,)" = "未量測,未量測," ] || bad "a missing pendingEventInputs table is not a pass"
[ "$(s3 "$soak_ok")" = "通過" ] || bad "a passing 1h soak on the report tree passes gate 3: $(SOAK_IN=$soak_ok build null | jq -c .soak_problems)"
[ "$(SOAK_IN=$soak_ok build null | ready "零核心表寫入（1 小時壓測）")" = "通過" ] || bad "soak core tables"
for mut in '.duration_seconds = 600' '.pass = false | .checks[0].pass = false' '.checks[0].pass = false' '.go_test_exit = 1' 'del(.go_test_exit)' \
    'del(.base_sha)' '.base_sha = "ffffffffffffffffffffffffffffffffffffffff"' '.merges[0].sha = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"' '.merges = [.merges[1]]' '.merges[0].status = "conflict"' \
    '.checks = [.checks[0]]' '.fixtures = []' '.base_sha = "aaaaaaa"' '.base_sha = "a"' 'del(.program_tree)' '.program_tree = "2222222222222222222222222222222222222222222222222222222222222222"' 'del(.core_tables)' '.core_tables = []' '.core_tables = [.core_tables[0]]' '.core_tables[0].changed = [{"table":"bots"}]' '.core_tables[1].error = "x"' '.replay_requests_per_cycle = 0' 'del(.replay_requests_per_cycle)' '.replay_cycles = 0' '.requests = 0' '.run_error = "x"' '.checks = []'; do
    [ "$(s3 "$(jq -c "$mut" <<<"$soak_ok")")" = "未達" ] || bad "soak mutation must fail gate 3: $mut"
done
[ "$(BASE_IN=ffffffffffffffffffffffffffffffffffffffff SOAK_IN=$soak_ok build null | gate 3)" = "未達" ] || bad "a new report base fails gate 3"
[ "$(BASE_IN=ffffffffffffffffffffffffffffffffffffffff SOAK_IN=$soak_ok build null | ready "零核心表寫入（1 小時壓測）")" = "未量測" ] || bad "an old-base soak must not pass core-table readiness"
[ "$(PT_IN=2222222222222222222222222222222222222222222222222222222222222222 SOAK_IN=$soak_ok build null | ready "零核心表寫入（1 小時壓測）")" = "未量測" ] || bad "a different program tree must not pass core-table readiness"
[ "$(BASE_IN=aaaaaaa SOAK_IN=$(jq -c '.base_sha = "aaaaaaa"' <<<"$soak_ok") build null | gate 3)" = "未達" ] || bad "a short base SHA on both sides is not accepted"
[ "$(MERGES_IN=$(jq -c '.[0].sha = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"' <<<"$default_merges") SOAK_IN=$soak_ok build null | gate 3)" = "未達" ] || bad "a shared overlay at another SHA fails gate 3"
shared=$(jq -c '.merges += [{"branch":"origin/go/2505","sha":"cccccccccccccccccccccccccccccccccccccccc","status":"merged"}]' <<<"$soak_ok")
[ "$(SOAK_IN=$shared build null | gate 3)" = "通過" ] || bad "a shared non-queue overlay at the same SHA still scores"
[ "$(MERGES_IN=$(jq -c '.[1].sha = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"' <<<"$default_merges") SOAK_IN=$shared build null | gate 3)" = "未達" ] || bad "a shared non-queue overlay at another SHA fails gate 3"
r3() { SOAK_IN=$1 build null | ready "零核心表寫入（1 小時壓測）"; }
for mut in 'del(.core_tables[].changed)' '.core_tables[1].changed = "x"' '.core_tables[1] = 7' '.core_tables = "x"'; do
    m=$(jq -c "$mut" <<<"$soak_ok")
    md=$(render <<<"$(SOAK_IN=$m build null)") || { bad "markdown must render with malformed core-table evidence: $mut"; continue; }
    grep -q '證據缺欄位' <<<"$md" || bad "markdown names the missing evidence field: $mut"
    grep -q '^| 3 1 小時隔離壓測：無 goroutine 洩漏、無死鎖、記憶體穩定 | ❌ 未達 |' <<<"$md" || bad "markdown shows gate 3 未達: $mut"
done
md=$(render <<<"$(SNAPSHOT_IN=$(jq -c 'del(.core_tables[1].changed)' <<<"$default_snapshot") build "$zero")") || bad "markdown must render with a startup snapshot missing changed"
grep -q '零核心表寫入（起關） | ⚪ 未量測' <<<"$md" || bad "markdown shows the startup core-table row as 未量測"

pub="$tmp/pub"
mkdir -p "$pub"
printf 'old md\n' >"$pub/go-p3-shadow-report.md"
printf '{"old":true}\n' >"$pub/go-p3-shadow-report.json"
printf '{"summary":1}\n' >"$tmp/broken.json"
publish_report "$tmp/broken.json" "$pub" 2>/dev/null && bad "publish_report must fail when rendering fails"
[ "$(cat "$pub/go-p3-shadow-report.md")" = "old md" ] && [ "$(jq -c . "$pub/go-p3-shadow-report.json")" = '{"old":true}' ] || bad "a failed render must keep the old report intact"
[ "$(find "$pub" -name '.go-p3-shadow-report*' | wc -l)" = 0 ] || bad "a failed render leaves no temp files"
SOAK_IN=$soak_ok build null >"$tmp/good.json"
cp "$pub/go-p3-shadow-report.md" "$tmp/old.md"
cp "$pub/go-p3-shadow-report.json" "$tmp/old.json"
keeps_old() {
    cmp -s "$pub/go-p3-shadow-report.md" "$tmp/old.md" && cmp -s "$pub/go-p3-shadow-report.json" "$tmp/old.json" &&
        [ "$(find "$pub" -name '.go-p3-shadow-report*' | wc -l)" = 0 ]
}
(gate_and_render() { :; }; ! publish_report "$tmp/good.json" "$pub") || bad "a renderer that prints nothing must fail the publish"
keeps_old || bad "an empty render keeps both old files byte for byte and leaves no temp files"
(
    mv() { if [ "${*: -1}" = "$pub/go-p3-shadow-report.md" ] && [ "${MV_FAIL_MD:-1}" = 1 ]; then return 1; fi; command mv "$@"; }
    ! publish_report "$tmp/good.json" "$pub"
) || bad "a failed Markdown replace must fail the publish"
keeps_old || bad "a failed second replace restores the old JSON so both old files stay byte for byte"
(
    mv() { if [ "${*: -1}" = "$pub/go-p3-shadow-report.json" ]; then return 1; fi; command mv "$@"; }
    ! publish_report "$tmp/good.json" "$pub"
) || bad "a failed JSON replace must fail the publish"
keeps_old || bad "a failed first replace keeps both old files"
fresh="$tmp/fresh"
mkdir -p "$fresh"
(
    mv() { if [ "${*: -1}" = "$fresh/go-p3-shadow-report.md" ]; then return 1; fi; command mv "$@"; }
    ! publish_report "$tmp/good.json" "$fresh"
) || bad "a failed first publish must fail"
[ -z "$(ls -A "$fresh")" ] || bad "a failed first publish leaves no half report: $(ls -A "$fresh")"
publish_report "$tmp/good.json" "$pub" || bad "publish_report succeeds on a good report"
[ "$(find "$pub" -name '.go-p3-shadow-report*' | wc -l)" = 0 ] || bad "a successful publish leaves no temp or backup files"
grep -q '^# go-p3 影子驗收報告' "$pub/go-p3-shadow-report.md" && jq -e '.gate' "$pub/go-p3-shadow-report.json" >/dev/null || bad "publish_report replaces both files on success"

risk() { SOAK_IN=$1 build null | jq -r '.p4_risks[] | select(.risk == "shadow 期間寫入核心表") | .status'; }
for mut in 'del(.core_tables[].changed)' 'del(.core_tables[1].changed)' '.core_tables[1].changed = null' '.core_tables[1].changed = "none"' \
    'del(.core_tables[1])' '.core_tables[1].tables = 0' 'del(.core_tables[1].tables)' '.core_tables[1].tables = "3"' '.core_tables = [.core_tables[0], 7]' '.core_tables += [7]'; do
    m=$(jq -c "$mut" <<<"$soak_ok")
    [ "$(s3 "$m")" = "未達" ] || bad "incomplete core-table evidence must fail gate 3: $mut"
    [ "$(r3 "$m")" = "未量測" ] || bad "incomplete core-table evidence is 未量測 in readiness: $mut → $(r3 "$m")"
    [ "$(risk "$m")" != "已解" ] || bad "incomplete core-table evidence must not close the P4 risk: $mut"
done
m=$(jq -c '.core_tables[1].changed = [{"table":"bots"}]' <<<"$soak_ok")
[ "$(s3 "$m"),$(r3 "$m"),$(risk "$m")" = "未達,未達,未解" ] || bad "a changed core table fails gate 3, readiness and the P4 risk alike"
[ "$(r3 "$soak_ok"),$(risk "$soak_ok")" = "通過,已解" ] || bad "complete zero-change evidence passes readiness and closes the risk"
m=$(jq -c '.core_tables[1].tables = 0 | .checks |= map(if .name == "核心表零寫入" then .pass = true else . end)' <<<"$soak_ok")
[ "$(s3 "$m")" = "未達" ] || bad "zero tables alone fails gate 3"
[ "$(SNAPSHOT_IN=$(jq -c '.core_tables[1].tables = 0' <<<"$default_snapshot") build "$zero" | ready "零核心表寫入（起關）")" = "未量測" ] || bad "zero tables in the startup snapshot is 未量測"
[ "$(SNAPSHOT_IN=$(jq -c 'del(.core_tables[1].changed)' <<<"$default_snapshot") build "$zero" | ready "零核心表寫入（起關）")" = "未量測" ] || bad "missing changed in the startup snapshot is 未量測"
for f in replay_requests_per_cycle replay_cycles requests duration_seconds; do
    [ "$(s3 "$(jq -c --arg f "$f" '.[$f] |= tostring' <<<"$soak_ok")")" = "未達" ] || bad "a string $f must not count as positive"
done
m=$(MERGES_IN=$(jq -c '.[1].sha = "ccc3333"' <<<"$default_merges") SOAK_IN=$soak_ok build null | gate 3)
[ "$m" = "未達" ] || bad "a short SHA on a report-only overlay fails gate 3"
m=$(jq -c '.merges[1].sha = "ddd4444"' <<<"$soak_ok")
[ "$(s3 "$m")" = "未達" ] || bad "a short SHA on a soak-only overlay fails gate 3"
grep -q '通過僅適用基底 aaaaaaaaaaaa，最新 main eeeeeeeeeeee 未量測' <<<"$(jq -r '.gate[] | select(.item | startswith("3")) | .detail' <<<"$(MAIN_IN=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee SOAK_IN=$soak_ok build null)")" || bad "gate 3 detail carries the pinned-base note"
out=$(MAIN_IN=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee SOAK_IN=$soak_ok build null)
[ "$(gate 3 <<<"$out")" = "通過" ] || bad "a soak pinned to the report base still scores"
grep -q '通過僅適用基底 aaaaaaaaaaaa，最新 main eeeeeeeeeeee 未量測' <<<"$(jq -r '.summary.soak' <<<"$out")" || bad "pinned-base summary: $(jq -r .summary.soak <<<"$out")"
grep -q '^> ⚠️ 通過僅適用基底' <<<"$(render <<<"$out")" || bad "markdown warns that the pass only covers the pinned base"
[ "$(SOAK_IN=$soak_ok build null | jq -r '.stale_note')" = null ] || bad "no stale note when base is main"
[ "$(SOAK_IN=$soak_ok build null | jq -r '.soak.error_samples[0]')" = "GET /x: dial <addr>:9 refused" ] || bad "soak error samples are scrubbed"
md=$(render <<<"$(SOAK_IN=$soak_ok build null)")
grep -q '^| g | 1 個 | 50 個 | ✅ | r |$' <<<"$md" || bad "soak checks table"
grep -q '^| 壓測樹分支 | commit | 結果 |$' <<<"$md" && grep -q '^| 報告樹分支 | commit | 結果 |$' <<<"$md" || bad "markdown lists both trees"
grep -q '基底 `origin/main`＝`aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa`' <<<"$md" || bad "markdown names the soak base"
failed_soak='{"base_ref":"origin/main","base_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","fixture_ref":"origin/go/2504","merges":[],"pass":false,"go_test_exit":null,"run_error":"整合樹的 daemon 沒有 --shadow-db","duration_seconds":0,"checks":[],"samples":[]}'
md=$(render <<<"$(SOAK_IN=$failed_soak build null)") || bad "a failed soak JSON must still render"
grep -q '關機 — 秒' <<<"$md" || bad "null shutdown_seconds renders as —"
grep -q '不計分' <<<"$md" || bad "failed soak is not scored"

repo="$tmp/repo"
git init -q "$repo"
(
    cd "$repo"
    git config user.email t@example.invalid
    git config user.name t
    git commit -q --allow-empty -m base
    git update-ref refs/remotes/origin/main HEAD
    git update-ref refs/remotes/origin/go/1 HEAD
    echo a >a && git add a && git commit -q -m a
    git update-ref refs/remotes/origin/go/2 HEAD
    git update-ref refs/remotes/origin/go/3 HEAD
    git update-ref refs/remotes/origin/go/4 HEAD
    git checkout -q --detach refs/remotes/origin/main
    echo w0 >w0 && git add w0 && git commit -q -m w0
    git update-ref refs/remotes/origin/go/5 HEAD
    git checkout -q --detach refs/remotes/origin/main
    echo m >m && git add m && git commit -q -m m
    git cherry-pick refs/remotes/origin/go/5 >/dev/null
    git update-ref refs/remotes/origin/main HEAD
)
got=$(cd "$repo" && AM_P3_REPORT_QUEUE="5:W0 2:W8" queue_status | cut -f4 | tr '\n' ,)
[ "$got" = "in_main,next," ] || bad "a branch rebased into main counts as in_main: $got"
got=$(cd "$repo" && AM_P3_REPORT_BASE=refs/remotes/origin/go/1 AM_P3_REPORT_QUEUE="5:W0 1:-" queue_status | cut -f4 | tr '\n' ,)
[ "$got" = "next,in_main," ] || bad "AM_P3_REPORT_BASE pins the base for in_main: $got"
got=$(cd "$repo" && AM_P3_REPORT_QUEUE="1:W0 2:W8 9:W1 3 4:W2" queue_status | cut -f2,3,4 | tr '\t\n' ':,')
[ "$got" = "1:W0:in_main,2:W8:next,9:W1:missing,3:-:waiting,4:W2:waiting," ] || bad "queue_status: $got"
got=$(cd "$repo" && AM_P3_REPORT_DEPTH=2 AM_P3_REPORT_QUEUE="1 2 3" queue_status | cut -f4 | tr '\n' ,)
[ "$got" = "in_main,next,next," ] || bad "queue depth: $got"

md=$(render <<<"$r")
grep -q '^| pendingPorts 剩餘 | 1 |$' <<<"$md" || bad "markdown overview row"
grep -q '✅ 通過' <<<"$md" || bad "markdown gate marks"

cat >"$tmp/ledger.md" <<'MD'
說明文字 | 不是表格
| 缺口 | 負責單 | 負責人 |
|---|---|---|
| a、b（含 c、d）、e | #11 | p |
| f | #12、#13 | q |
| g | 本表下方新單 | r |
MD
got=$(AM_P3_UNPORTED_LEDGER="$tmp/ledger.md" AM_P3_TICKET_STATES='{"#11":"CLOSED","#12":"CLOSED","#13":"OPEN"}' unported_ledger | jq -c '.rows | map([.items, .tickets, .open])')
[ "$got" = '[[3,["#11"],false],[1,["#12","#13"],true],[1,[],true]]' ] || bad "unported_ledger: $got"
[ "$(AM_P3_UNPORTED_LEDGER="$tmp/none.md" unported_ledger 2>/dev/null)" = null ] || bad "an unreadable ledger is null"

fp="$tmp/fp"
git init -q "$fp"
(
    cd "$fp"
    git config user.email t@example.invalid
    git config user.name t
    mkdir -p godaemon/x/testdata
    echo 'package x' >godaemon/x/a.go
    git add . && git commit -q -m base
)
fp0=$(program_tree "$fp")
(cd "$fp" && echo 'package x' >godaemon/x/a_test.go && echo t >godaemon/x/testdata/t.jsonl && echo n >notgo.md && git add . && git commit -q -m tests)
[ "$(program_tree "$fp")" = "$fp0" ] || bad "test-only and testdata changes keep the program tree fingerprint"
(cd "$fp" && echo 'func F() {}' >>godaemon/x/a.go && git commit -qam runtime)
[ "$(program_tree "$fp")" != "$fp0" ] || bad "a runtime Go change alters the program tree fingerprint"
[ "${#fp0}" = 64 ] || bad "program_tree is a full sha256"

pt="$tmp/pt"
mkdir -p "$pt/godaemon/cmd/agents-managerd-go" "$pt/godaemon/contract"
touch "$pt/godaemon/cmd/agents-managerd-go/p3report_snapshot_test.go" "$pt/godaemon/contract/p3report_snapshot_test.go"
prepare_tree "$pt"
[ "$HAS_CORE$HAS_SCENARIOS" = 00 ] || bad "prepare_tree without deps: $HAS_CORE$HAS_SCENARIOS"
[ -e "$pt/godaemon/cmd/agents-managerd-go/p3report_snapshot_test.go" ] && bad "prepare_tree must drop the in-tree snapshot probe without W0"
[ -e "$pt/godaemon/contract/p3report_snapshot_test.go" ] && bad "prepare_tree must drop the in-tree scenario probe without go/2528"
printf 'package main\nfunc buildCore(o options) {}\n' >"$pt/godaemon/cmd/agents-managerd-go/wire.go"
printf 'package main\nfunc shadowOptions(t any) {}\n' >"$pt/godaemon/cmd/agents-managerd-go/wire_test.go"
printf 'package contract\nvar shadowScenarios = 1\n' >"$pt/godaemon/contract/p3_shadow_test.go"
prepare_tree "$pt"
[ "$HAS_CORE$HAS_SCENARIOS" = 11 ] && [ -s "$pt/godaemon/cmd/agents-managerd-go/p3tables_test.go" ] && [ -s "$pt/godaemon/contract/p3report_snapshot_test.go" ] || bad "prepare_tree copies probes when deps exist"

# shellcheck source=scripts/go-p3-soak.sh
. scripts/go-p3-soak.sh
[ "$(soak_seconds 1h)" = 3600 ] || bad "soak_seconds 1h"
[ "$(soak_seconds 1h30m5s)" = 5405 ] || bad "soak_seconds 1h30m5s"
soak_seconds 10x 2>/dev/null && bad "soak_seconds must refuse junk"
soak_seconds 0s 2>/dev/null && bad "soak_seconds must refuse zero"

[ "$fail" = 0 ] && echo "go-p3-shadow-report_test: ok"
exit "$fail"
