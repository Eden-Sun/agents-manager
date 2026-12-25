#!/usr/bin/env bash
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "${work:?}"' EXIT

curl -sfL -m 300 https://www.alsa-project.org/files/pub/lib/alsa-lib-1.2.11.tar.bz2 -o "$work/alsa.tbz"
echo "9f3f2f69b995f9ad37359072fbc69a3a88bfba081fc83e9be30e14662795bb4d  $work/alsa.tbz" | sha256sum -c --quiet
mkdir "$work/alsa"
tar xjf "$work/alsa.tbz" -C "$work/alsa" --strip-components=1

flags=(-g -O1 -Wall -fsanitize=address,undefined -fno-sanitize-recover=undefined -fno-omit-frame-pointer -isystem "$work/alsa/include")
gcc "${flags[@]}" -shared -fPIC -DPIC "$here/agm.c" -l:libasound.so.2 -o "$work/agm.so"
gcc "${flags[@]}" "$here/agm_check.c" -l:libasound.so.2 -lpthread -o "$work/check"

pids=()
for mode in 0 1 2 3 4 5 6 7; do
    cat > "$work/conf$mode" <<EOF
</usr/share/alsa/alsa.conf>
pcm_type.agm { lib "$work/agm.so" }
pcm.agmcall { type agm socket "$work/s$mode" }
pcm.!default { type plug slave.pcm "agmcall" }
EOF
    ALSA_CONFIG_PATH="$work/conf$mode" timeout 90 "$work/check" "$work/s$mode" "$mode" > "$work/out$mode" 2>&1 &
    pids+=($!)
done
bad=0
for mode in 0 1 2 3 4 5 6 7; do
    wait "${pids[$mode]}" || { bad=1; echo "scenario $mode failed or never ended"; }
    cat "$work/out$mode"
done
exit "$bad"
