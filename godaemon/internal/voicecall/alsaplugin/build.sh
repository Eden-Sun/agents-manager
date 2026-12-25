#!/usr/bin/env bash
set -euo pipefail

usage="usage: build.sh [--check]   rebuild the voice call ALSA plugin; --check only compares with the committed files"
check=
case "${1:-}" in
    "") ;;
    --check) check=1 ;;
    *) echo "$usage" >&2; exit 2 ;;
esac

here="$(cd "$(dirname "$0")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "${work:?}"' EXIT

fetch() {
    curl -sfL -m 300 "$1" -o "$work/$3"
    echo "$2  $work/$3" | sha256sum -c --quiet
}
fetch https://ziglang.org/download/0.16.0/zig-x86_64-linux-0.16.0.tar.xz 70e49664a74374b48b51e6f3fdfbf437f6395d42509050588bd49abe52ba3d00 zig.txz
fetch https://www.alsa-project.org/files/pub/lib/alsa-lib-1.2.11.tar.bz2 9f3f2f69b995f9ad37359072fbc69a3a88bfba081fc83e9be30e14662795bb4d alsa.tbz
mkdir "$work/zig" "$work/alsa" "$work/out"
tar xJf "$work/zig.txz" -C "$work/zig" --strip-components=1
tar xjf "$work/alsa.tbz" -C "$work/alsa" --strip-components=1
export ZIG_GLOBAL_CACHE_DIR="$work/cache" ZIG_LOCAL_CACHE_DIR="$work/cache"

cp "$here/agm.c" "$here/libasound.map" "$work/"
cd "$work"
for f in snd_config_get_id snd_config_get_string snd_config_iterator_entry snd_config_iterator_first \
    snd_config_iterator_next snd_config_iterator_end snd_pcm_sw_params_get_avail_min snd_pcm_ioplug_create \
    snd_pcm_ioplug_delete snd_pcm_ioplug_set_param_list snd_pcm_ioplug_set_param_minmax snd_pcm_ioplug_set_state; do
    echo "void $f(void) {}"
done > stub.c
for pair in amd64:x86_64 arm64:aarch64; do
    cc=(zig/zig cc -target "${pair#*:}-linux-gnu.2.17" -shared -fPIC)
    mkdir "lib-${pair%%:*}"
    "${cc[@]}" -Wl,-soname,libasound.so.2 -Wl,--version-script=libasound.map stub.c -o "lib-${pair%%:*}/libasound.so"
    "${cc[@]}" -Os -s -DPIC -Wall -Wextra -Werror -isystem alsa/include agm.c "-Llib-${pair%%:*}" -lasound -o "out/agm_linux_${pair%%:*}.so"
done
cp agm.c libasound.map out/
(cd out && sha256sum agm.c libasound.map agm_linux_amd64.so agm_linux_arm64.so) > out/SHA256SUMS
if [[ -n "$check" ]]; then
    diff "$here/SHA256SUMS" out/SHA256SUMS && (cd "$here" && sha256sum -c --quiet SHA256SUMS) && echo "the committed plugin matches its source"
else
    cp out/agm_linux_*.so out/SHA256SUMS "$here/"
fi
