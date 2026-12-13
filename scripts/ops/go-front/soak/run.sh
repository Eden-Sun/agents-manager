#!/bin/sh
set -eu
dir="$(cd "$(dirname "$0")" && pwd)"
label="${1:?usage: run.sh LABEL [PHASES] [soak.py args...]}"
phases="${2:-ready,idle,api,shutdown}"
if [ $# -gt 0 ]; then shift; fi
if [ $# -gt 0 ]; then shift; fi
db="${AGM_SOAK_DB:-$HOME/agm-soak/agents-manager.sqlite3}"
go_bin="${AGM_SOAK_GO_BIN:-$HOME/agm-soak/agm-go-soak}"
rust_bin="${AGM_SOAK_RUST_BIN:-$HOME/agm-rust-cmp/target/debug/agents-managerd}"
work="${AGM_SOAK_WORK:-$HOME/agm-soak/runs}"
out="${AGM_SOAK_OUT:-$HOME/agm-soak/results}/$label"
mkdir -p "$out" "$work"
for target in go rust; do
    bin="$go_bin"
    if [ "$target" = rust ]; then bin="$rust_bin"; fi
    if python3 "$dir/soak.py" --target "$target" --bin "$bin" --db "$db" --work "$work" \
        --out "$out/$target.json" --phases "$phases" "$@" > "$out/$target.stdout" 2>&1; then
        echo "$target ok" >> "$out/status"
    else
        echo "$target failed rc=$?" >> "$out/status"
    fi
done
echo finished >> "$out/status"
