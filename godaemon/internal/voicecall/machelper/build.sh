#!/usr/bin/env bash
set -euo pipefail

usage="usage: build.sh [--check]   rebuild agm-call on a Mac; --check only compares with the committed files"
check=
case "${1:-}" in
    "") ;;
    --check) check=1 ;;
    *) echo "$usage" >&2; exit 2 ;;
esac

swift_version="Apple Swift version 6.4.4"
sources="audio.swift common.swift guard.swift main.swift serve.swift wire.swift"
here="$(cd "$(dirname "$0")" && pwd)"
swiftc --version 2>&1 | grep -qF "$swift_version" || { echo "build.sh needs $swift_version" >&2; exit 2; }
work="$(mktemp -d)"
trap 'rm -rf "${work:?}"' EXIT

cd "$here"
source_hash="$(shasum -a 256 $sources build.sh | shasum -a 256 | cut -c1-16)"
cp $sources "$work/"
cd "$work"
printf 'let buildID = "%s"\n' "$source_hash" > build.swift
export ZERO_AR_DATE=1
for arch in arm64 x86_64; do
    swiftc -O -swift-version 5 -module-name agmcall -target "$arch-apple-macos13.0" \
        -file-prefix-map "$work=." -Xlinker -no_adhoc_codesign -Xlinker -reproducible \
        -o "agm-call.$arch" build.swift $sources
done
lipo -create -output agm-call agm-call.arm64 agm-call.x86_64
strip -x agm-call 2>/dev/null
codesign --force --sign - --identifier dev.agman.agm-call agm-call

if [[ -n "$check" ]]; then
    cmp agm-call "$here/agm-call" || { echo "agm-call differs from the committed binary" >&2; exit 1; }
    (cd "$here" && shasum -a 256 -c --quiet SHA256SUMS)
    echo "agm-call matches the committed binary"
    exit 0
fi
cp agm-call "$here/agm-call"
cd "$here"
shasum -a 256 $sources build.sh agm-call > SHA256SUMS
echo "built agm-call $source_hash"
