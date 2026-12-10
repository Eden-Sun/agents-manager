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

cat >"$tmp/wire_ports.go" <<'GO'
package main

var other = map[string]string{
	"Nope": "x",
}

var pendingPorts = map[string]string{
	"ConfigReader": "W6",
	"Maintenance":  "W3",

	"TurnClose": "W1E（含 \"引號\"）",
}

var after = map[string]string{
	"Late": "y",
}
GO
got=$(parse_go_map "$tmp/wire_ports.go" pendingPorts | tsv_to_object | jq -c .)
want='{"ConfigReader":"W6","Maintenance":"W3","TurnClose":"W1E（含 \\\"引號\\\"）"}'
[ "$got" = "$want" ] || bad "parse_go_map: $got"
[ "$(parse_go_map "$tmp/missing.go" pendingPorts | tsv_to_object)" = "{}" ] || bad "parse_go_map on a missing file must be empty"

conflict_needs_skip docs/GO-DAEMON.md scripts/ci-rules.tsv && bad "doc and tsv conflicts are union-resolved"
conflict_needs_skip docs/GO-DAEMON.md godaemon/internal/x/y.go || bad "a Go conflict skips the branch"
conflict_needs_skip godaemon/go.sum || bad "go.sum conflicts skip the branch"

printf 'method\tpath\tticket\tnote\nGET\t/a\tP3-1 #1\t\nPOST\t/a\tP3-1 #1\t\nGET\t/b\trust-405\tx\n' >"$tmp/p.tsv"
got=$(pending_routes "$tmp/p.tsv" | jq -c .)
[ "$got" = '{"total":3,"by_ticket":[{"ticket":"P3-1 #1","count":2},{"ticket":"rust-405","count":1}]}' ] || bad "pending_routes: $got"

build() {
    jq -n --arg generated t --arg ref r --arg mode integration --arg main_sha m \
        --argjson merges "${MERGES_IN:-[]}" --argjson first_errors '[]' \
        --argjson has_core 1 --argjson has_scenarios 1 --argjson has_sup 1 --argjson go_rc 0 \
        --argjson ports '{"A":"W6"}' --argjson events '{"X":"W1D #2529（說明）","Y":"地基缺口：沒有"}' \
        --argjson unported '[]' --argjson routes null --arg routes_line "10 routes: Go 4, pending 6" \
        --argjson snapshot '{"build_ok":true,"start_ok":true,"shutdown_left":null,"deny_calls":0,"wiring_missing":{"a.x":["P","Q"],"a.y":["P","Q"]},"build_error":"open /home/u/x.db: token=abc"}' \
        --argjson scenarios '[{"name":"s1","runnable":true},{"name":"s2","runnable":true}]' \
        --argjson matrix_tests '[{"test":"TestP3ScopeMatrixAgreesWithRust","status":"pass"},{"test":"TestP3WebSocketMatrixAgreesWithRust","status":"pass"}]' \
        --arg matrix_out "" --arg matrix_source integration \
        --argjson shadow "$1" --arg shadow_source AM_P3_SHADOW_REPORT \
        --argjson sup_tests '[]' --argjson sup_build_failed false --arg sup_ref r --argjson sup_rc 0 --argjson build_errors '[]' \
        -f scripts/go-p3-shadow-report-build.jq
}
zero='{"scenarios":[{"name":"s1","status":"zero_diff"},{"name":"s2","status":"zero_diff"}],"diff_rate":0}'
small='{"scenarios":[{"name":"s1","status":"zero_diff"},{"name":"s2","status":"diff"}],"diff_rate":0.004}'
big='{"scenarios":[{"name":"s1","status":"zero_diff"},{"name":"s2","status":"diff"}],"diff_rate":0.02}'
[ "$(build "$zero" | jq -r '.gate[0].status, .gate[1].status' | tr '\n' ,)" = "通過,通過," ] || bad "all zero_diff and both matrices pass"
[ "$(build "$small" | jq -r '.gate[1].status')" = "待簽核" ] || bad "diff under 0.5% waits for sign-off"
[ "$(build "$big" | jq -r '.gate[1].status')" = "未達" ] || bad "diff over 0.5% fails"
[ "$(build null | jq -r '.gate[1].status, .shadow.scenarios[0].status' | tr '\n' ,)" = "未達,no_bundle," ] || bad "no recording is not a pass"
r=$(build "$zero")
[ "$(jq -r '.summary.wiring_missing, .summary.routes_pending, .summary.routes_go' <<<"$r" | tr '\n' ,)" = "2,6,4," ] || bad "summary numbers: $(jq -c .summary <<<"$r")"
[ "$(jq -r '.wiring.pending_event_inputs_by_owner | map(.owner) | join(",")' <<<"$r")" = "W1D #2529,地基缺口" ] || bad "event input owners"
[ "$(jq -r '.startup.build_error' <<<"$r")" = "open <path>: <redacted>" ] || bad "paths and tokens are scrubbed: $(jq -r .startup.build_error <<<"$r")"
[ "$(MERGES_IN='[{"branch":"b","status":"conflict","conflicts":["x.go"]}]' build "$zero" | jq -r '.missing_branches | join(",")')" = "b" ] || bad "conflicting branches are listed as missing"
md=$(jq -r -f scripts/go-p3-shadow-report.jq <<<"$r")
grep -q '^| pendingPorts 剩餘 | 1 |$' <<<"$md" || bad "markdown overview row"
grep -q '✅ 通過' <<<"$md" || bad "markdown gate marks"

[ "$fail" = 0 ] && echo "go-p3-shadow-report_test: ok"
exit "$fail"
