#!/usr/bin/env bash
set -uo pipefail

NOT_RUN=75
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

skip() { echo "web-check-remote: not run remotely ($*)" >&2; exit "$NOT_RUN"; }

[ "${AGM_WEB_CHECK_LOCAL:-}" != 1 ] || exit "$NOT_RUN"
case "$ROOT/" in "${AGM_CI_ROOT:-$HOME/.cache/agents-manager/ci}"/*) exit "$NOT_RUN" ;; esac
target="${AGM_WEB_CHECK_SSH:-}"
conf="${AGM_WEB_CHECK_CONF:-$HOME/.config/agents-manager/web-check-remote}"
if [ -z "$target" ] && [ -f "$conf" ]; then IFS= read -r target <"$conf" || true; fi
[ -n "$target" ] || exit "$NOT_RUN"
case "$target" in -* | *[[:space:]]*) skip "the configured ssh target is not usable" ;; esac

limit="${AGM_WEB_CHECK_LIMIT:-900}"
beat_limit="${AGM_WEB_CHECK_BEAT_LIMIT:-30}"
for n in "$limit" "$beat_limit"; do
    case "$n" in '' | *[!0-9]*) skip "a time limit is not a number" ;; esac
done
for tool in ssh git tar timeout base64 bun; do
    command -v "$tool" >/dev/null 2>&1 || skip "$tool is missing here"
done
version="$(bun --version)" || skip "cannot read the local bun version"
case "$version" in '' | *[!0-9.]*) skip "unexpected local bun version" ;; esac
tz="${TZ:-$(readlink /etc/localtime 2>/dev/null | sed -n 's#.*zoneinfo/##p')}"
case "$tz" in '' | *[!A-Za-z0-9_/+-]*) tz=UTC ;; esac
nonce="$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
[ "${#nonce}" = 16 ] || skip "no random run id"

tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-web-remote.XXXXXX")" || skip "no temp dir"
trap '/bin/rm -rf "${tmp:?}"' EXIT

cd "$ROOT" || skip "no repo root"
git ls-files -z -co --exclude-standard -- web scripts/check.sh scripts/web-test-shards.sh scripts/flake-record.sh godaemon/internal/herdrshim/assets/bun.sh godaemon/internal/meeting/reason.go godaemon/internal/meeting/service.go godaemon/internal/meeting/run.go godaemon/internal/meeting/http.go godaemon/internal/meeting/joiner/joiner.go godaemon/internal/meetingguest/service.go godaemon/internal/meeting/testdata/lead.json >"$tmp/all" || skip "git ls-files failed"
while IFS= read -r -d '' f; do
    case "/$f" in
        */.env | */.env.* | *.pem | *.key | *.p12 | *.pfx | *.sqlite* | *.db | */.npmrc)
            echo "web-check-remote: not sending $f" >&2
            continue
            ;;
    esac
    [ -f "$f" ] && [ ! -L "$f" ] && printf '%s\0' "$f"
done <"$tmp/all" >"$tmp/list"
tar -cf "$tmp/tree.tar" --null -T "$tmp/list" || skip "tar failed"
size="$(wc -c <"$tmp/tree.tar" | tr -d ' ')"

remote="$(
    cat <<'REMOTE'
set -u
nonce=$1 version=$2 limit=$3 beat_limit=$4 tz=$5
base="$HOME/.cache/agents-manager/web-check"
lock="$base/lock"
run="$base/run-$nonce"
wpid=
owned=0
skip() { echo "AGM_WEB_SKIP $nonce $*"; exit 75; }
cleanup() {
    if [ -n "$wpid" ]; then
        kill -TERM -- "-$wpid" 2>/dev/null
        for _ in 1 2 3 4 5 6 7 8 9 10; do
            kill -0 -- "-$wpid" 2>/dev/null || break
            sleep 0.2
        done
        kill -KILL -- "-$wpid" 2>/dev/null
    fi
    [ "$owned" = 1 ] || return 0
    /bin/rm -rf "${base:?}/run-${nonce:?}"
    /bin/rm -rf "${base:?}/lock"
}
trap cleanup EXIT
trap '' HUP PIPE
trap 'exit 75' INT TERM

if [ "$(uname -s)" = Darwin ]; then
    load="$(sysctl -n vm.loadavg | awk '{print $2}')"
    free_mb="$(vm_stat | awk '/page size of/ {size=$8} /^Pages free:/ || /^Pages inactive:/ {sub(/\./,"",$NF); pages+=$NF} END {printf "%d", pages*size/1048576}')"
else
    load="$(cut -d' ' -f1 /proc/loadavg)"
    free_mb="$(awk '/^MemAvailable:/ {printf "%d", $2/1024}' /proc/meminfo)"
fi
[ -n "$load" ] && [ -n "$free_mb" ] || skip "cannot read load or memory there"
awk -v l="$load" 'BEGIN {exit !(l > 6)}' && skip "busy: load $load is above 6"
[ "$free_mb" -ge 3072 ] || skip "busy: ${free_mb} MB free+inactive is under 3 GB"

mkdir -p "$base/cache" || skip "cannot create the cache directory"
if ! mkdir "$lock" 2>/dev/null; then
    holder="" since=""
    read -r holder since <"$lock/owner" 2>/dev/null
    now="$(date +%s)"
    if [ -z "$since" ]; then
        [ -n "$(find "$lock" -maxdepth 0 -mmin +2 2>/dev/null)" ] || skip "another run holds the lock"
    elif kill -0 "$holder" 2>/dev/null && [ $((now - since)) -le $((limit + 120)) ]; then
        skip "another run holds the lock"
    fi
    mv "$lock" "$base/stale-$nonce" 2>/dev/null || skip "another run holds the lock"
    /bin/rm -rf "${base:?}/stale-${nonce:?}"
    mkdir "$lock" 2>/dev/null || skip "another run holds the lock"
fi
owned=1
echo "$$ $(date +%s)" >"$lock/owner"
for old in "$base"/run-*; do
    [ -d "$old" ] && /bin/rm -rf "${old:?}"
done
mkdir -p "$run/tree" "$run/home" "$run/tmp" "$run/bin" || skip "cannot create the run directory"

perl -e '
    my $line = "";
    while (sysread(STDIN, my $c, 1)) { last if $c eq "\n"; $line .= $c }
    exit 1 unless $line =~ /^\d+$/;
    open(my $out, ">", $ARGV[0]) or exit 1;
    binmode $out;
    my $left = $line;
    while ($left > 0) {
        my $n = sysread(STDIN, my $buf, $left > 65536 ? 65536 : $left);
        exit 1 unless $n;
        print {$out} $buf or exit 1;
        $left -= $n;
    }
    close($out) or exit 1;
' "$run/tree.tar" || skip "the tree did not arrive"
tar -xf "$run/tree.tar" -C "$run/tree" || skip "cannot unpack the tree"

cat >"$run/work.sh" <<'WORK'
set -u
base=$1 run=$2 version=$3 nonce=$4 limit=$5
group=$$
(sleep $((limit + 30)); kill -KILL -- "-$group") >/dev/null 2>&1 &
skip() { echo "AGM_WEB_SKIP $nonce $*"; exit 75; }
case "$(uname -m)" in arm64 | aarch64) arch=aarch64 ;; *) arch=x64 ;; esac
os=darwin
[ "$(uname -s)" = Darwin ] || os=linux
pkg="bun-$os-$arch"
bundir="$base/cache/bun-$version-$pkg"
if [ "$("$bundir/bun" --version 2>/dev/null)" != "$version" ]; then
    url="https://github.com/oven-sh/bun/releases/download/bun-v$version"
    mkdir -p "$run/dl" && cd "$run/dl" || skip "cannot create the download directory"
    curl -fsSL --max-time 180 -o "$pkg.zip" "$url/$pkg.zip" || skip "bun download failed"
    curl -fsSL --max-time 30 -o SHASUMS256.txt "$url/SHASUMS256.txt" || skip "bun checksum download failed"
    grep " $pkg.zip\$" SHASUMS256.txt >sum && shasum -a 256 -c sum >/dev/null || skip "bun checksum mismatch"
    unzip -q "$pkg.zip" || skip "cannot unzip bun"
    /bin/rm -rf "${base:?}/cache/bun-${version:?}-${pkg:?}"
    mkdir -p "$bundir" && mv "$pkg/bun" "$bundir/bun" || skip "cannot store bun"
fi
cp -c "$bundir/bun" "$run/bin/bun" 2>/dev/null || cp "$bundir/bun" "$run/bin/bun" || skip "cannot copy bun"
ln -s bun "$run/bin/bunx"
ln -s bun "$run/bin/node"

clone() { cp -Rc "$1" "$2" 2>/dev/null || { /bin/rm -rf "${run:?}/tree/web/node_modules"; cp -R "$1" "$2"; }; }
key="$( (cat "$run/tree/web/bun.lock"; echo "$version $pkg") | shasum -a 256 | cut -c1-24)"
modules="$base/cache/modules-$key"
if [ ! -f "$modules/ok" ]; then
    mkdir -p "$run/install" && cp "$run/tree/web/package.json" "$run/tree/web/bun.lock" "$run/install/" || skip "cannot prepare the install"
    (cd "$run/install" && bun install --frozen-lockfile) || skip "bun install failed"
    /bin/rm -rf "${base:?}/cache/modules-${key:?}"
    mkdir -p "$modules" && mv "$run/install/node_modules" "$modules/node_modules" && : >"$modules/ok" || skip "cannot store node_modules"
fi
touch "$modules"
n=0
for old in $(ls -td "$base"/cache/modules-* 2>/dev/null); do
    n=$((n + 1))
    [ "$n" -le 2 ] || /bin/rm -rf "${old:?}"
done
clone "$modules/node_modules" "$run/tree/web/node_modules" || skip "cannot clone node_modules"

cd "$run/tree" || skip "no tree"
rc=0
bash scripts/check.sh web || rc=$?
[ "$rc" -lt 126 ] || skip "the check was killed or could not start (exit $rc)"
echo "$rc" >"$run/rc"
WORK

nice -n 10 perl -e 'setpgrp(0, 0); exec @ARGV or exit 126' \
    env -i HOME="$run/home" PATH="$run/bin:/usr/bin:/bin:/usr/sbin:/sbin" TMPDIR="$run/tmp" BUN_TMPDIR="$run/tmp" \
    XDG_CACHE_HOME="$run/home/.cache" BUN_INSTALL_CACHE_DIR="$run/pkgs" BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 \
    WEB_FLAKE_LOG="$base/cache/web-flakes.tsv" CHECK_WEB_SHARDS=5 GOMAXPROCS=5 RAYON_NUM_THREADS=5 \
    AGM_WEB_CHECK_LOCAL=1 TZ="$tz" LANG=en_US.UTF-8 \
    bash "$run/work.sh" "$base" "$run" "$version" "$nonce" "$limit" </dev/null &
wpid=$!

perl -e '
    my ($pid, $limit, $beat) = @ARGV;
    my $start = time;
    my $last = time;
    my $in = "";
    vec($in, fileno(STDIN), 1) = 1;
    while (kill(0, $pid)) {
        exit 2 if time - $start >= $limit;
        exit 1 if time - $last >= $beat;
        my $ready = $in;
        if (select($ready, undef, undef, 0.3) > 0) {
            exit 1 unless sysread(STDIN, my $buf, 4096);
            $last = time;
        }
    }
' "$wpid" "$limit" "$beat_limit"
why=$?
case "$why" in
    0) ;;
    2) skip "time limit of ${limit}s reached" ;;
    *) skip "the caller went away" ;;
esac
wait "$wpid" 2>/dev/null
[ -f "$run/rc" ] || skip "the run ended without a result"
rc="$(cat "$run/rc")"
echo "AGM_WEB_END $nonce $rc"
REMOTE
)"

encoded="$(printf '%s' "$remote" | base64 | tr -d '\n')"
command_line="exec bash -c \"\$(printf %s $encoded | base64 --decode)\" agm-web-check $nonce $version $limit $beat_limit $tz 2>&1"

start=$SECONDS
{
    printf '%s\n' "$size"
    cat "$tmp/tree.tar"
    while kill -0 "$$" 2>/dev/null; do
        printf '.' || break
        sleep 1
    done
} 2>/dev/null | timeout --foreground -k 10 $((limit + 60)) ssh -o BatchMode=yes -o ConnectTimeout=10 \
    -o ServerAliveInterval=5 -o ServerAliveCountMax=3 -- "$target" "$command_line" | tee "$tmp/log"

end="$(grep -E "^AGM_WEB_END $nonce [0-9]+\$" "$tmp/log" | tail -n 1)"
[ -n "$end" ] || skip "no end marker: busy, unreachable, lost or timed out"
rc="${end##* }"
echo "web-check-remote: remote run finished with exit $rc in $((SECONDS - start))s" >&2
[ "$rc" = 0 ] && exit 0
exit 1
