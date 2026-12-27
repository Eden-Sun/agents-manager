# shellcheck shell=bash
. "$REAL_HERE/daemon-guard-fake.sh"
TMP_BASE="${TMPDIR:-/tmp}"
HERE="$(mktemp -d "${TMP_BASE%/}/daemon-swap-test.XXXXXX")"
trap 'rm -rf "$HERE"' EXIT
cp "$REAL_HERE/daemon-swap.sh" "$HERE/daemon-swap.sh"
ln -s "$REAL_HERE/daemon-start.py" "$HERE/daemon-start.py"
ln -s "$REAL_HERE/daemon-recovery.py" "$HERE/daemon-recovery.py"
{ cat "$REAL_HERE/daemon-guard.sh"; printf '\ndg_verify() { return 0; }\n'; } > "$HERE/daemon-guard.sh"
SCRIPT="$HERE/daemon-swap.sh"
PASS=0
FAIL=0

check() {
  if grep -q -- "$2" "$3" 2>/dev/null; then
    echo "ok   - $1"; PASS=$((PASS + 1))
  else
    echo "FAIL - $1"; echo "      找不到 '$2'，實際內容："; sed 's/^/      /' "$3"; FAIL=$((FAIL + 1))
  fi
}

check_no() {
  if grep -q -- "$2" "$3" 2>/dev/null; then
    echo "FAIL - $1"; echo "      不該出現 '$2'"; sed 's/^/      /' "$3"; FAIL=$((FAIL + 1))
  else
    echo "ok   - $1"; PASS=$((PASS + 1))
  fi
}

check_file() {
  got=no
  [ -e "$3" ] && got=yes
  if [ "$got" = "$2" ]; then
    echo "ok   - $1"; PASS=$((PASS + 1))
  else
    echo "FAIL - $1（存在=${got}，預期=$2：$3）"; FAIL=$((FAIL + 1))
  fi
}

check_eq() {
  if [ "$2" = "$3" ]; then
    echo "ok   - $1"; PASS=$((PASS + 1))
  else
    echo "FAIL - $1（預期 '$2'，實際 '$3'）"; FAIL=$((FAIL + 1))
  fi
}

db_backup_count() {
  n=0
  for f in "$DAEMON_DB".bak-*; do
    [ -f "$f" ] || continue
    case "$f" in *.uv) continue ;; esac
    n=$((n + 1))
  done
  echo "$n"
}

last_attempt() {
  jq -r "$1" "$AGM_DIR/daemon-swap.last.json" 2>/dev/null
}

logged_db_backup() {
  sed -n 's/.*db backup \(.*\) integrity=.*/\1/p' "$SWAP_LOG" | tail -1
}

setup() {
  if [ -n "${ROOT:-}" ] && [ -d "$ROOT" ]; then rm -rf "$ROOT"; fi
  ROOT=$(mktemp -d); export ROOT
  export AGM_DIR="$ROOT/agm" AGM_REPO="$ROOT/repo" CHECKOUT="$ROOT/checkout"
  export AM_DATA="$ROOT/data" DAEMON_DB="$ROOT/am.sqlite3" DAEMON_LOG="$ROOT/daemon.log" SWAP_LOG="$ROOT/swap.log"
  export SWAP_SETTLE_SECS=0 SWAP_WINDOW_TRIES=3 SWAP_WINDOW_WAIT_SECS=0
  export AM_PORT_SWAP=1
  export STUB_ACQUIRE_FAIL_TIMES=0
  export STUB_ACQUIRE_EMPTY_WORKING=""
  export STUB_PROBE_INFLIGHT_TIMES=0
  export STUB_SWAP_BINARY_ON_ACQUIRE=""
  export SWAP_PROBE_SETTLE_TRIES=5 SWAP_PROBE_SETTLE_WAIT_SECS=0
  export STUB_AGM_STATE_FAIL="" STUB_AGM_SUPERVISOR_FAIL=""
  export STUB_AGM_SUPERVISOR_FAIL_AT=0
  export STUB_DELAY_RETIRE_INTENT_FOR=""
  export STUB_PID=99999
  export STUB_PID_AFTER_START=""
  export STUB_NO_PID="" STUB_PID_FIRST="" STUB_PID_FIRST_LOOKS=0 STUB_PS_ROWS="" STUB_CMDLINES=""
  export AGM_BIN="$ROOT/bin/agm" SQLITE_BIN="$ROOT/bin/sqlite3" CURL_BIN="$ROOT/bin/curl"
  export LAUNCHCTL_BIN="$ROOT/bin/launchctl" PGREP_BIN="$ROOT/bin/pgrep" PS_BIN="$ROOT/bin/ps" HERDR_BIN="$ROOT/bin/herdr"
  export SYSTEMD_RUN_BIN="$ROOT/bin/systemd-run" AGM_OPS_PLATFORM=darwin
  export SWAP_PROBE_TRIES=2 SWAP_PROBE_BOT=bot-probe
  export HERDR_PANE_ID="w1:pA"
  export STUB_CAP=service STUB_PANE_LIST_FAIL=""
  export STUB_PANE_READ_OK=1 STUB_PANE_CURRENT="w1:pA" STUB_PROBE='200 {"delivery":"ok"}' 
  mkdir -p "$AGM_DIR" "$AM_DATA/service-tokens" "$AGM_REPO/target/release" "$CHECKOUT/godaemon/internal/schemaguard" "$CHECKOUT/target/release" "$ROOT/bin"
  printf 'test-daemon-swap-service-token\n' > "$AM_DATA/service-tokens/daemon-swap.token"
  chmod 600 "$AM_DATA/service-tokens/daemon-swap.token"

  if [ "$1" -ge 11 ]; then SCHEMA_V="$1"; else SCHEMA_V=10; fi
  printf 'package schemaguard\nconst PinnedVersion int64 = %s\n' "$SCHEMA_V" > "$CHECKOUT/godaemon/internal/schemaguard/pinned_gen.go"
  { echo '#!/bin/sh'
    echo '[ "$1" = --version ] && printf "agents-managerd-go go1.27.4 %s\n" "$STUB_BIN_VERSION_SHA"; exit 0'
    echo 'new-binary'; } > "$CHECKOUT/target/release/agents-managerd-go"; chmod +x "$CHECKOUT/target/release/agents-managerd-go"
  /usr/bin/git init -q "$CHECKOUT"
  ( cd "$CHECKOUT" && /usr/bin/git config user.email t@t && /usr/bin/git config user.name t \
      && /usr/bin/git add -A && /usr/bin/git commit -qm live \
      && /usr/bin/git commit -q --allow-empty -m target ) >/dev/null 2>&1
  export SHA=$(/usr/bin/git -C "$CHECKOUT" rev-parse HEAD)
  export STUB_BIN_VERSION_SHA="$SHA"
  export STUB_DAEMON_SHA="$SHA"
  export OLD=$(/usr/bin/git -C "$CHECKOUT" rev-parse HEAD~1)

  printf 'old-binary\n' > "$AGM_REPO/target/release/agents-managerd-go"; chmod +x "$AGM_REPO/target/release/agents-managerd-go"
  export OLDHASH=$(shasum -a 256 "$AGM_REPO/target/release/agents-managerd-go" | cut -c1-16)

  printf 'db@%s\n' "$2" > "$DAEMON_DB"
  printf 'stale-wal\n' > "$DAEMON_DB-wal"
  printf 'stale-shm\n' > "$DAEMON_DB-shm"
  echo "$2" > "$ROOT/uv"
  echo ok > "$ROOT/integrity"
  : > "$DAEMON_LOG"
  export STUB_UV_AFTER_START="$1"
  export STUB_SESSION_OK=1 STUB_SESSION_OK_AFTER_FORWARD=1 STUB_SESSION_OK_AFTER_ROLLBACK=1 STUB_HEALTH_OK=1
  export STUB_ACQUIRE_HELD=true STUB_SAFE=true STUB_SUPERVISOR=idle
  export STUB_WINDOW_APPROVAL=ap-auto-1
  export STUB_RECHECK_WORKING="" STUB_RECHECK_DELIVERING="" STUB_ESCALATED_APPROVAL=""
  export STUB_WINDOW_ESCALATED_BY="" STUB_RECHECK_UNREADABLE="" STUB_RECHECK_OTHER_LEASE="" STUB_RECHECK_NO_FIELDS=""
  export STUB_RECHECK_CALL="" STUB_RECHECK_CALL_ALLOWED="" STUB_ACQUIRE_BLOCKERS=""
  unset STUB_SUPERVISOR_BEFORE STUB_QUOTA_RESET_AT STUB_DESIRED_BEFORE STUB_DESIRED STUB_CONFIGURED SWAP_SKIP_SUPERVISOR STUB_PID_AFTER_SOAK STUB_HEALTH_OK_CALLS
  export SWAP_SETTLE_SECS=0
  export STUB_RELEASE_FAIL="" STUB_PHONE="" STUB_RECHECK_PHONE=""
  export STUB_RENEW_FAIL=""
  export STUB_NAMES_BEFORE='["a","b"]' STUB_NAMES_AFTER='["a","b"]'
  export STUB_RESTART_HELD=false
  export REAL_SQLITE="${REAL_SQLITE:-$(command -v sqlite3)}"
  "$REAL_SQLITE" "$ROOT/audit.sqlite3" "CREATE TABLE bots (id TEXT PRIMARY KEY, name TEXT, project_id TEXT, deleted_at TEXT);
    ALTER TABLE bots ADD COLUMN managed_by TEXT;
    ALTER TABLE bots ADD COLUMN parent_bot_id TEXT;
    ALTER TABLE bots ADD COLUMN created_at TEXT;
    CREATE TABLE intents (id TEXT PRIMARY KEY, kind TEXT, subject_id TEXT, payload_json TEXT NOT NULL DEFAULT '{}',
      status TEXT NOT NULL DEFAULT 'done', created_at TEXT NOT NULL,
      updated_at TEXT NOT NULL DEFAULT '2000-01-01T00:00:00.000Z');
    CREATE TABLE runs (bot_id TEXT NOT NULL, state TEXT NOT NULL);"

  cat > "$ROOT/bin/agm" <<'STUB'
#!/bin/bash
echo "$*" >> "$AGM_DIR/calls.log"
echo "identity service=${AM_SERVICE_ID:-} bot=${AM_BOT_ID:-}" >> "$AGM_DIR/identity.log"
sub=""; op=""
for a in "$@"; do
  case "$a" in --*) continue ;; esac
  if [ -z "$sub" ]; then sub="$a"; elif [ -z "$op" ]; then op="$a"; fi
done
case "$sub:$op" in
  lease:safety)  n=$(grep -cE "lease (safety|acquire restart)" "$AGM_DIR/calls.log"); fl=""
                 [ "${STUB_PROBE_INFLIGHT_TIMES:-0}" -ge "$n" ] && fl='{"bot_id":"bot-probe","turn_id":"t-1"}'
                 if [ -n "${STUB_RECHECK_WORKING:-}${STUB_RECHECK_DELIVERING:-}${STUB_RECHECK_CALL:-}" ]; then
                   # 照 daemon `safety_as` 的判斷：全靜止 || （放寬 && 沒人在送達臨界區）。放寬綁 `--approval` 那一張。
                   ap=""; nxt=0
                   for a in "$@"; do
                     [ "$nxt" = 1 ] && { ap="$a"; nxt=0; continue; }
                     [ "$a" = "--approval" ] && nxt=1
                   done
                   esc=false; [ -n "$ap" ] && [ "$ap" = "${STUB_ESCALATED_APPROVAL:-}" ] && esc=true
                   wk=""; [ -n "${STUB_RECHECK_WORKING:-}" ] && wk="{\"bot_id\":\"id-$STUB_RECHECK_WORKING\",\"name\":\"$STUB_RECHECK_WORKING\"}"
                   dl=""; [ -n "${STUB_RECHECK_DELIVERING:-}" ] && dl="{\"bot_id\":\"id-$STUB_RECHECK_DELIVERING\",\"name\":\"$STUB_RECHECK_DELIVERING\",\"turn_id\":\"t-9\"}"
                   cl=""; [ -n "${STUB_RECHECK_CALL:-}" ] && cl="{\"bot_id\":\"id-$STUB_RECHECK_CALL\",\"name\":\"$STUB_RECHECK_CALL\"}"
                   ca=false; [ -n "${STUB_RECHECK_CALL_ALLOWED:-}" ] && ca=true
                   ur=""; [ -n "${STUB_RECHECK_UNREADABLE:-}" ] && ur="{\"bot_id\":\"id-$STUB_RECHECK_UNREADABLE\",\"name\":\"$STUB_RECHECK_UNREADABLE\"}"
                   hl='{"resource":"restart","owner":"bot-me","own":true,"fence":9}'
                   [ -n "${STUB_RECHECK_OTHER_LEASE:-}" ] && hl="$hl,{\"resource\":\"rebuild\",\"owner\":\"$STUB_RECHECK_OTHER_LEASE\",\"own\":false,\"fence\":3}"
                   safe=false; ph=false; [ -n "${STUB_RECHECK_PHONE:-}" ] && ph=true
                   if [ -z "$dl" ] && [ -z "$ur" ] && [ -z "${STUB_RECHECK_OTHER_LEASE:-}" ] && { [ -z "$cl" ] || [ "$ca" = true ]; } && [ "$ph" = false ] && { [ -z "$wk" ] || [ "$esc" = true ]; }; then safe=true; fi
                   if [ -n "${STUB_RECHECK_NO_FIELDS:-}" ]; then
                     printf '{"safe":%s,"escalated":%s,"working":[%s],"delivering":[%s],"in_flight":[%s]}' "$safe" "$esc" "$wk" "$dl" "$fl"
                   else
                     printf '{"safe":%s,"escalated":%s,"call_interrupt_allowed":%s,"phone_blocks":%s,"working":[%s],"delivering":[%s],"calls":[%s],"unreadable":[%s],"held_leases":[%s],"in_flight":[%s]}' "$safe" "$esc" "$ca" "$ph" "$wk" "$dl" "$cl" "$ur" "$hl" "$fl"
                   fi
                 else
                   printf '{"safe":%s,"working":[],"delivering":[],"calls":[],"in_flight":[%s]}' "$STUB_SAFE" "$fl"
                 fi ;;
  lease:acquire) printf '{"lease":{"held":true,"fence":9},"lease_token":"tok-legacy"}' ;;
  lease:renew)
      echo "lease renew restart --owner bot-me --fence 9 --ttl 900" >> "$AGM_DIR/calls.log"
      [ -z "$STUB_RENEW_FAIL" ] || { printf '{"error":"lease_lost"}'; exit 1; }
      printf '{"renewed":true}' ;;
  lease:status)  printf '{"leases":[{"resource":"restart","held":%s}]}' "$STUB_RESTART_HELD" ;;
  lease:release)
      # token 是怎麼進來的：記下檔案路徑、權限與讀到的內容，測試才驗得到「agm 真的讀到了
      # 那顆 token，而且它只待在一個 600 的檔裡」。
      tf=""; nxt=0
      for a in "$@"; do
        [ "$nxt" = 1 ] && { tf="$a"; nxt=0; continue; }
        [ "$a" = "--lease-token-file" ] && nxt=1
      done
      if [ -n "$tf" ]; then
        printf '%s mode=%s token=%s\n' "$tf" "$(stat -c '%a' "$tf" 2>/dev/null || stat -f '%Lp' "$tf")" "$(cat "$tf")" \
          >> "$AGM_DIR/tokenfile.log"
      fi
      [ -n "${STUB_RELEASE_FAIL:-}" ] && { printf '{"error":"http_error","status":409,"detail":{"error":"conflict","reason":"fence_mismatch"}}'; exit 1; }
      printf '{"released":true}' ;;
  health:*)      [ -n "$STUB_HEALTH_OK" ] || exit 1
                 if [ -n "${STUB_HEALTH_OK_CALLS:-}" ] && [ "$(grep -cE '(^| )health( |$)' "$AGM_DIR/calls.log")" -gt "$STUB_HEALTH_OK_CALLS" ]; then exit 1; fi
                 printf '{"status":"healthy"}' ;;
  supervisor:*)  sup_calls=$(grep -c ' supervisor' "$AGM_DIR/calls.log" 2>/dev/null || true); sup_calls=${sup_calls:-0}
                 if [ -n "$STUB_AGM_SUPERVISOR_FAIL" ] || [ "${STUB_AGM_SUPERVISOR_FAIL_AT:-0}" = "$sup_calls" ]; then printf '{"status":"idle"}'; exit 1; fi
                 # 換版前（started 還沒出現）可用 STUB_SUPERVISOR_BEFORE 單獨指定；沒設就跟換版後同一個值。
                 if [ ! -e "$AGM_DIR/started" ] && [ -n "${STUB_SUPERVISOR_BEFORE+x}" ]; then printf '{"status":"%s"%s}' "$STUB_SUPERVISOR_BEFORE" "${STUB_DESIRED_BEFORE:+,\"desired_running\":$STUB_DESIRED_BEFORE}"; exit 0; fi
                 printf '{"status":"%s"%s,"quota_reset_at":%s,"last_deploy":{"sha":"x","sha_full":"%s","dirty":%s}}' "$STUB_SUPERVISOR" "${STUB_DESIRED:+,\"desired_running\":$STUB_DESIRED}${STUB_CONFIGURED:+,\"configured\":$STUB_CONFIGURED}" "$( [ -n "${STUB_QUOTA_RESET_AT:-}" ] && printf '"%s"' "$STUB_QUOTA_RESET_AT" || printf null )" "$STUB_DAEMON_SHA" "${STUB_DAEMON_DIRTY:-false}" ;;
  state:*)       if [ -e "$AGM_DIR/started" ]; then
                   phase=after
                   n=$(cat "$ROOT/after-state-reads" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" > "$ROOT/after-state-reads"
                   if [ -n "${STUB_AFTER_READS_BEFORE_DROP:-}" ] && [ "$n" -gt "$STUB_AFTER_READS_BEFORE_DROP" ]; then
                     names="$STUB_NAMES_AFTER_LATER"
                   else
                     names="$STUB_NAMES_AFTER"
                   fi
                 else phase=before; names="$STUB_NAMES_BEFORE"; fi
                 [ "$STUB_AGM_STATE_FAIL" != "$phase" ] || { printf '{}'; exit 1; }
                 printf '{"bots":['; sep=""
                 for n in $(printf '%s' "$names" | tr -d '[]"' | tr ',' ' '); do printf '%s{"id":"id-%s","name":"%s"}' "$sep" "$n" "$n"; sep=","; done
                 printf ']}' ;;
  *)             printf '{}' ;;
esac
STUB

  cat > "$ROOT/bin/window" <<'STUB'
#!/bin/bash
phone='{"error":"http_error","status":409,"detail":{"error":"conflict","reason":"not_idle","safety":{"escalated":true,"phone_blocks":true,"working":[{"name":"busy-bot"}]}}}'
if [ "${3:-}" = preflight ]; then
  echo "window preflight" >> "$AGM_DIR/calls.log"
  case "${STUB_PHONE:-}" in
    before) printf '%s' "$phone" ;;
    old-daemon) printf 'Failed to deserialize the JSON body into the target type: unknown field `preflight`' ;;
    *) printf '{"preflight":true,"ready":true}' ;;
  esac
  exit 0
fi
echo "lease acquire restart --owner $1 --commit $2" >> "$AGM_DIR/calls.log"
[ -z "${STUB_ACQUIRE_WRITES_DB:-}" ] || printf 'old-daemon-late-write\n' >> "$DAEMON_DB"
# 自測回合還在飛就拿不到窗口（跟正式 daemon 一樣：in_flight 擋，working 名單是空的）。
# 時間用「查過幾次 safety＋要過幾次窗口」來代表：每問一次，自測回合就往收尾推進一步。
safeties=$(grep -cE "lease (safety|acquire restart)" "$AGM_DIR/calls.log" 2>/dev/null); safeties=${safeties:-0}
if [ "${STUB_PROBE_INFLIGHT_TIMES:-0}" -ge "$safeties" ] && [ "${STUB_PROBE_INFLIGHT_TIMES:-0}" -gt 0 ]; then
  printf '{"error":"http_error","status":409,"detail":{"error":"conflict","reason":"not_idle","safety":{"working":[],"in_flight":[{"bot_id":"bot-probe"}]}}}'
  exit 0
fi
tries=$(grep -c "lease acquire restart" "$AGM_DIR/calls.log" 2>/dev/null); tries=${tries:-0}
[ "${STUB_PHONE:-}" != window ] || { printf '%s' "$phone"; exit 0; }
if [ "${STUB_ACQUIRE_FAIL_TIMES:-0}" -ge "$tries" ] && [ "${STUB_ACQUIRE_FAIL_TIMES:-0}" -gt 0 ]; then
  if [ -n "${STUB_ACQUIRE_BLOCKERS:-}" ]; then
    printf '{"error":"http_error","status":409,"detail":{"error":"conflict","reason":"not_idle","safety":%s}}' "$STUB_ACQUIRE_BLOCKERS"
  elif [ -n "$STUB_ACQUIRE_EMPTY_WORKING" ]; then
    printf '{"error":"http_error","status":409,"detail":{"error":"conflict","reason":"not_idle","safety":{"working":[],"in_flight":[{"bot_id":"bot-probe"}]}}}'
  else
    printf '{"error":"http_error","status":409,"detail":{"error":"conflict","reason":"not_idle","escalates_at":"2026-09-21T01:31:00Z","safety":{"working":[{"name":"busy-bot"}]}}}'
  fi
  exit 0
fi
if [ -n "${STUB_SWAP_BINARY_ON_ACQUIRE:-}" ] && [ ! -e "$AGM_DIR/changed-live" ]; then
  printf 'newer-live-binary\n' > "$AGM_REPO/target/release/agents-managerd-go"
  : > "$AGM_DIR/changed-live"
fi
if [ -n "${STUB_WINDOW_ESCALATED_BY:-}" ]; then
  # acquire 在鎖內判定放寬時，回應的 safety 帶 escalated 與計時用的那張核准（舊 daemon 97803818 起就有）。
  printf '{"lease":{"held":%s,"fence":9},"lease_token":"tok-1","approval":{"id":"%s"},"safety":{"safe":true,"escalated":true,"escalation_approval_id":"%s"}}' \
    "$STUB_ACQUIRE_HELD" "$STUB_WINDOW_APPROVAL" "$STUB_WINDOW_ESCALATED_BY"
elif [ -n "${STUB_WINDOW_APPROVAL:-}" ]; then
  printf '{"lease":{"held":%s,"fence":9},"lease_token":"tok-1","approval":{"id":"%s"}}' "$STUB_ACQUIRE_HELD" "$STUB_WINDOW_APPROVAL"
else
  printf '{"lease":{"held":%s,"fence":9},"lease_token":"tok-1"}' "$STUB_ACQUIRE_HELD"
fi
STUB
  cat > "$ROOT/bin/cap" <<'STUB'
#!/bin/bash
printf '%s' "${STUB_CAP:-service}"
STUB
  export SWAP_WINDOW_CMD="$ROOT/bin/window" SWAP_CAP_CMD="$ROOT/bin/cap"

  cat > "$ROOT/bin/sqlite3" <<'STUB'
#!/bin/bash
ro=""; [ "$1" = -readonly ] && { ro=-readonly; shift; }
db="$1"; q="$2"
case "$q" in
  "pragma user_version")
      if [ "$db" = "$DAEMON_DB" ]; then cat "$ROOT/uv"; else cat "$db.uv" 2>/dev/null || cat "$ROOT/uv"; fi ;;
  "pragma integrity_check") cat "$ROOT/integrity" ;;
  .backup*) [ -z "${STUB_BACKUP_FAIL:-}" ] || exit 1; dest=${q#.backup }; cp "$db" "$dest"; cp "$ROOT/uv" "$dest.uv" ;;
  *) # 其他查詢（換版後比對刪除紀錄）交給真的 sqlite3，查 seed_audit 種的那份；要求一定是唯讀開的。
     [ "$db" = "$DAEMON_DB" ] && [ -n "$ro" ] || { echo "non-readonly query: $q" >> "$AGM_DIR/sqlite-rw.log"; exit 1; }
     # Regression fixture: a reconcile retire intent becomes visible after the first
     # deleted_on_purpose lookup, matching the boot-time race from issue #834.
     case "$q" in
       "SELECT count(*) FROM bots b WHERE b.id = '$STUB_DELAY_RETIRE_INTENT_FOR'"*)
         if [ -n "$STUB_DELAY_RETIRE_INTENT_FOR" ]; then
           n=$(cat "$ROOT/delayed-retire-lookups" 2>/dev/null || echo 0); n=$((n + 1))
           echo "$n" > "$ROOT/delayed-retire-lookups"
           if [ "$n" -ge 2 ] && [ ! -e "$ROOT/delayed-retire-inserted" ]; then
             "$REAL_SQLITE" "$ROOT/audit.sqlite3" "INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it-delayed','retire_child','id-kid','{\"why\":\"reconcile_agent_gone\",\"cause\":\"unconfirmed\",\"mode\":\"implicit\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\"}','done','2099-01-01T00:00:01.000Z');"
             : > "$ROOT/delayed-retire-inserted"
           fi
         fi ;;
     esac
     "$REAL_SQLITE" -readonly "$ROOT/audit.sqlite3" "$q" ;;
esac
STUB

  cat > "$ROOT/bin/curl" <<'STUB'
#!/bin/bash
# 回滾起回的舊 binary（內容是 old-binary）：成不成功由 STUB_SESSION_OK_AFTER_ROLLBACK 決定（issue #1102：回滾後也要驗它起得來）。
if [ "$(cat "$AGM_REPO/target/release/agents-managerd-go" 2>/dev/null)" = old-binary ]; then [ -n "$STUB_SESSION_OK_AFTER_ROLLBACK" ] && exit 0 || exit 7; fi
# 第二次啟動（launchctl submit 或 systemd-run）之後＝往前修那次重啟；成不成功由 STUB_SESSION_OK_AFTER_FORWARD 決定。
starts=$(wc -l < "$AGM_DIR/starts.log" 2>/dev/null | tr -d ' '); starts=${starts:-0}
if [ "$starts" -ge 2 ]; then [ -n "$STUB_SESSION_OK_AFTER_FORWARD" ] && exit 0 || exit 7; fi
[ -n "$STUB_SESSION_OK" ] && exit 0 || exit 7
STUB

  cat > "$ROOT/bin/launchctl" <<'STUB'
#!/bin/bash
echo "$*" >> "$AGM_DIR/launchctl.log"
case "$1" in
  submit) : > "$AGM_DIR/started"; echo launchctl >> "$AGM_DIR/starts.log"
          [ -z "${STUB_MUTATE_DB:-}" ] || [ -e "$AGM_DIR/mutated" ] || { printf 'mutated-by-new-binary\n' > "$DAEMON_DB"; : > "$AGM_DIR/mutated"; }
          if [ "$(tr -d '[:space:]' < "$AM_DATA/daemon.engine" 2>/dev/null)" = go ]; then
            echo "$(cat "$AGM_REPO/target/release/agents-managerd-go")" >> "$AGM_DIR/started-binary.log"
          else
            echo "$(cat "$AGM_REPO/target/release/agents-managerd-go")" >> "$AGM_DIR/started-binary.log"
          fi
          echo "$STUB_UV_AFTER_START" > "$ROOT/uv" ;;
esac
exit 0
STUB

  cat > "$ROOT/bin/systemd-run" <<'STUB'
#!/bin/bash
echo "$*" >> "$AGM_DIR/systemd-run.log"
echo "XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-}" >> "$AGM_DIR/systemd-run.env"
echo systemd-run >> "$AGM_DIR/starts.log"
if [ "$(tr -d '[:space:]' < "$AM_DATA/daemon.engine" 2>/dev/null)" = go ]; then
  echo "$(cat "$AGM_REPO/target/release/agents-managerd-go")" >> "$AGM_DIR/started-binary.log"
else
  echo "$(cat "$AGM_REPO/target/release/agents-managerd-go")" >> "$AGM_DIR/started-binary.log"
fi
echo "$STUB_UV_AFTER_START" > "$ROOT/uv"
exit "${STUB_SYSTEMD_RUN_RC:-0}"
STUB

cat > "$ROOT/bin/pgrep" <<'STUB'
#!/bin/bash
[ -z "${STUB_NO_PID:-}" ] || exit 1
if [ -n "${STUB_CMDLINES:-}" ]; then
  printf '%s\n' "$STUB_CMDLINES" | while read -r pid cmd; do
    if printf '%s\n' "$cmd" | grep -Eq -- "$2"; then echo "$pid"; fi
  done
  exit 0
fi
if [ -n "${STUB_PID_FIRST:-}" ]; then
  n=$(cat "$AGM_DIR/pgrep-first" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" > "$AGM_DIR/pgrep-first"
  if [ "$n" -le "$STUB_PID_FIRST_LOOKS" ]; then printf '%s\n' "$STUB_PID_FIRST"; exit 0; fi
fi
if [ -n "${STUB_PID_AFTER_SOAK:-}" ] && [ -e "$AGM_DIR/started" ]; then
  n=$(cat "$AGM_DIR/pgrep-after" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" > "$AGM_DIR/pgrep-after"
  if [ "$n" -gt 1 ]; then printf '%s\n' "$STUB_PID_AFTER_SOAK"; exit 0; fi
fi
if [ -n "${STUB_PID_AFTER_START:-}" ] && [ -e "$AGM_DIR/started" ]; then
  printf '%s\n' "$STUB_PID_AFTER_START"
else
  printf '%s\n' "${STUB_PID:-99999}"
fi
STUB

  cat > "$ROOT/bin/ps" <<'STUB'
#!/bin/bash
[ -n "${STUB_PS_ROWS:-}" ] || exec /bin/ps "$@"
printf '%s\n' "$STUB_PS_ROWS"
STUB

  cat > "$ROOT/bin/probe" <<'STUB'
#!/bin/bash
echo "$*" >> "$AGM_DIR/probe.log"
n=$(wc -l < "$AGM_DIR/probe.log" | tr -d ' ')
if [ -n "$STUB_PROBE_FIRST_INFLIGHT" ] && [ "$n" = 1 ]; then
  printf '409 {"error":"conflict","reason":"a turn is already in flight"}'; exit 0
fi
case " $STUB_PROBE_DRAFT_BOTS " in *" $1 "*) printf '409 {"draft":"0","draft_actions":["submit","clear"],"draft_token":"t"}'; exit 0 ;; esac
case " $STUB_PROBE_BLOCKED_BOTS " in *" $1 "*) printf '409 {"error":"conflict","reason":"agent is blocked; answer the prompt first","run_id":"r1"}'; exit 0 ;; esac
case " $STUB_PROBE_NOTRUNNING_BOTS " in *" $1 "*) printf '409 {"error":"conflict","reason":"run is not running","state":"starting"}'; exit 0 ;; esac
case " $STUB_PROBE_OTHER409_BOTS " in *" $1 "*) printf '409 {"error":"conflict","reason":"something else"}'; exit 0 ;; esac
if [ -n "$STUB_PROBE_NO_RUN_BOT" ] && [ "$1" = "$STUB_PROBE_NO_RUN_BOT" ]; then
  printf '404 {"error":"not_found","reason":"no active run"}'; exit 0
fi
printf '%s' "$STUB_PROBE"
STUB
  export SWAP_PROBE_CMD="$ROOT/bin/probe"

  cat > "$ROOT/bin/herdr" <<'STUB'
#!/bin/bash
echo "$*" >> "$AGM_DIR/herdr.log"
case "$1 $2" in
  "pane list") [ -z "${STUB_PANE_LIST_FAIL:-}" ] || { printf '{"error":"socket down"}'; exit 1; }; printf '{"result":{"panes":[]}}' ;;
  "pane current") [ -n "$STUB_PANE_CURRENT" ] || exit 1; printf '{"result":{"pane":{"pane_id":"%s"}}}' "$STUB_PANE_CURRENT" ;;
  "pane read")
      # 只有「當下真的存在」的那個 pane 讀得到：預設是 HERDR_PANE_ID／current 回的那顆。
      want="$STUB_PANE_CURRENT"   # 當下真的存在的那顆；別的 id（例如被寫死的舊 id）一律 not found
      if [ -z "$STUB_PANE_READ_OK" ] || [ "$3" != "$want" ]; then
        printf '{"error":{"code":"pane_not_found","message":"pane %s not found"}}' "$3"; exit 1
      fi
      printf 'some pane text' ;;
esac
STUB
  chmod +x "$ROOT/bin/"*
  : > "$AGM_DIR/calls.log"; : > "$AGM_DIR/launchctl.log"; : > "$AGM_DIR/herdr.log"; : > "$AGM_DIR/probe.log"
  : > "$AGM_DIR/systemd-run.log"; : > "$AGM_DIR/starts.log"
}

teardown() { rm -rf "$ROOT"; }
seed_audit() { "$REAL_SQLITE" "$ROOT/audit.sqlite3" "$1"; }

run() {
  local approval="${1:-}"
  local sha="${2:-$SHA}"
  (
    sleep() { :; }
    export -f sleep
    if [ -n "$approval" ]; then
      bash "$SCRIPT" --sha "$sha" --old "$OLD" --old-hash "$OLDHASH" --approval "$approval" --owner bot-me --checkout "$CHECKOUT" >/dev/null 2>&1
    else
      bash "$SCRIPT" --sha "$sha" --old "$OLD" --old-hash "$OLDHASH" --owner bot-me --checkout "$CHECKOUT" >/dev/null 2>&1
    fi
  )
  echo $?
}

run_capture() {
  (
    sleep() { :; }
    export -f sleep
    bash "$SCRIPT" --sha "$SHA" --old "$OLD" --old-hash "$OLDHASH" --owner bot-me --checkout "$CHECKOUT" >"$ROOT/swap.out" 2>&1
  )
  echo $?
}
