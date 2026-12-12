#!/bin/bash
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
. "${HERE}/daemon-guard.sh"

N="${1:-3000}"
CHURN="${2:-4}"
case "${N}" in '' | *[!0-9]* | 0) echo "usage: daemon-guard-lock-stress.sh [iterations>0] [churners]" >&2; exit 2 ;; esac
case "${CHURN}" in '' | *[!0-9]*) echo "usage: daemon-guard-lock-stress.sh [iterations>0] [churners]" >&2; exit 2 ;; esac

TMP="$(mktemp -d "${TMPDIR:-/tmp}/daemon-guard-lock-stress.XXXXXX")" || exit 1
PIDS=""
cleanup() {
    for p in ${PIDS}; do kill -KILL "${p}" 2>/dev/null || true; done
    rm -rf "${TMP}"
}
trap cleanup EXIT

LOCK="${TMP}/data/daemon.lock"
mkdir -p "${TMP}/data" || exit 1
: > "${LOCK}" || exit 1

python3 -c '
import fcntl, sys, time
f = open(sys.argv[1], "a+")
fcntl.flock(f.fileno(), fcntl.LOCK_EX)
print("held", flush=True)
time.sleep(3600)
' "${LOCK}" > "${TMP}/holder.out" 2>&1 &
HOLDER=$!
PIDS="${PIDS} ${HOLDER}"

HELD=0
for _ in $(seq 1 100); do
    if [ "$(cat "${TMP}/holder.out" 2>/dev/null)" = held ]; then HELD=1; break; fi
    sleep 0.1
done
[ "${HELD}" = 1 ] || { echo "holder never took the lock" >&2; exit 1; }

for c in $(seq 1 "${CHURN}"); do
    python3 -c '
import fcntl, os, sys, time
d = sys.argv[1]
os.makedirs(d, exist_ok=True)
fs = [open(os.path.join(d, str(i)), "a+") for i in range(64)]
end = time.time() + 3000
while time.time() < end:
    for f in fs:
        fcntl.flock(f.fileno(), fcntl.LOCK_EX)
        fcntl.flock(f.fileno(), fcntl.LOCK_UN)
' "${TMP}/churn-${c}" &
    PIDS="${PIDS} $!"
done
sleep 1

KEY="$(dg_lock_key "${LOCK}")" || { echo "cannot key lock file" >&2; exit 1; }
OLD_MISS=0
FDINFO_MISS=0
NEW_MISS=0
for _ in $(seq 1 "${N}"); do
    old="$(dg_proc_locks_holders "${KEY}")"
    [ "${old}" = "${HOLDER}" ] || OLD_MISS=$((OLD_MISS + 1))
    dg_fdinfo_holds "${HOLDER}" "${KEY}" || FDINFO_MISS=$((FDINFO_MISS + 1))
    new="$(dg_lock_holders "${LOCK}" "${HOLDER}")"
    [ "${new}" = "${HOLDER}" ] || NEW_MISS=$((NEW_MISS + 1))
done

echo "iterations=${N} churners=${CHURN} holder=${HOLDER}"
echo "old_single_read_misses=${OLD_MISS} fdinfo_misses=${FDINFO_MISS} new_lookup_misses=${NEW_MISS}"
