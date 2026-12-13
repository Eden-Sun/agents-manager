#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
rules=scripts/ci-rules.tsv
golden=scripts/ci-rules-golden.tsv
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

last=
while IFS='|' read -r pat parts reserved ops extra; do
    case "$pat" in '' | '#'*) continue ;; esac
    [ -z "${extra:-}" ] && [ -n "$parts" ] && [ -n "$reserved" ] && [ -n "$ops" ] || fail "規則列欄位不對：$pat|$parts|$reserved|$ops${extra:+|$extra}"
    [ "$reserved" = '-' ] || fail "第 3 欄保留欄位必須是 -：$pat → $reserved"
    [[ "$parts" == - || "$parts" == FULL || "$parts" =~ ^(web|ops|ob|go)(,(web|ops|ob|go))*$ ]] || fail "parts 值不合法：$pat → $parts"
    case "$ops" in
        @default | __all__) ;;
        *)
            IFS=, read -r -a suites <<<"$ops"
            for suite in "${suites[@]}"; do
                [ -f "$suite" ] || fail "ops 指定的測試檔不存在：$pat → $suite"
            done
            ;;
    esac
    if [ "$pat" = 'scripts/check.sh' ]; then check_parts="$parts"; fi
    if [ "$pat" = 'scripts/race-shards.sh' ]; then race_parts="$parts"; fi
    last="$pat|$parts"
done <"$rules"
[ "$last" = '*|FULL' ] || fail "最後一列必須是 *|FULL，現在是 $last"
[ -n "${check_parts:-}" ] && [ "${race_parts:-}" = "$check_parts" ] || fail "scripts/race-shards.sh 必須跟 scripts/check.sh 觸發相同的部分（check.sh=$check_parts race-shards.sh=${race_parts:-沒有這列}）"

n=0
while IFS='|' read -r f want_parts extra; do
    case "$f" in '' | '#'*) continue ;; esac
    [ -z "${extra:-}" ] || fail "快照列欄位不對：$f|$want_parts|$extra"
    got_parts=$(printf '%s\n' "$f" | bash scripts/ci-changed-parts.sh | paste -sd, -)
    [ "${got_parts:--}" = "$want_parts" ] || fail "parts：$f → [${got_parts:--}]，預期 [$want_parts]"
    n=$((n + 1))
done <"$golden"
[ "$n" -gt 50 ] || fail "快照只讀到 $n 列"
[ "$(printf '%s\n' somewhere/deep/file.rs | bash scripts/ci-changed-parts.sh | paste -sd, -)" = full ] || fail "somewhere/deep/file.rs 已無規則，應走 FULL"
echo "ci-rules_test: ok（$n 個對拍路徑）"
