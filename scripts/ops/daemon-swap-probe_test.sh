#!/bin/bash
set -u
REAL_HERE="$(cd "$(dirname "$0")" && pwd)"
. "$REAL_HERE/ops-test-guard.sh"
ops_test_guard
. "$REAL_HERE/daemon-swap-testlib.sh"

setup 10 10
export STUB_SUPERVISOR_BEFORE="waiting_quota" STUB_SUPERVISOR="idle"
rc=$(run)
check_eq "換版前 waiting_quota、換版後已恢復 idle：放行（rc=0）" "0" "$rc"
check_no "額度恢復不走 waiting_quota 放行那條" "額度等待與這顆 binary 無關" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="waiting_quota" STUB_SUPERVISOR="waiting_quota" STUB_SESSION_OK=""
rc=$(run)
check_eq "waiting_quota 放行不蓋過 /api/session 起不來（rc=7）" "7" "$rc"
check "講的是 session 沒起來" "/api/session 30 秒內沒起來" "$SWAP_LOG"
check_eq "session 起不來還原舊 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="waiting_quota" STUB_SUPERVISOR="waiting_quota" STUB_HEALTH_OK=""
rc=$(run)
check_eq "waiting_quota 放行不蓋過 health 失敗（rc=7）" "7" "$rc"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="waiting_quota" STUB_SUPERVISOR="waiting_quota" STUB_NAMES_AFTER='["a"]'
rc=$(run)
check_eq "waiting_quota 放行不蓋過 bot 不見（rc=7）" "7" "$rc"
check "講的是 bot 不見了" "有 bot 不見了" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE="waiting_quota" STUB_SUPERVISOR="waiting_quota"
rc=$(run)
check_eq "前後都 waiting_quota：rc=0，不走往前修" "0" "$rc"
check_no "不講往前修" "forward-fix" "$SWAP_LOG"
teardown

setup 10 10
echo "bad rows" > "$ROOT/integrity"
rc=$(run)
check_eq "備份壞掉就中止（rc=5）" "5" "$rc"
check "講出 integrity_check 的結果" "備份讀不回來" "$SWAP_LOG"
check_no "沒有重啟" "submit" "$AGM_DIR/launchctl.log"
teardown

check "啟動器用 setsid 脫離" "os.setsid()" "$HERE/daemon-start.py"
check "啟動器會 fork，父行程先結束（job 才不會被 remove 殺到）" "os.fork()" "$HERE/daemon-start.py"
check "啟動器丟掉 AM_DATA_DIR 等 pane 變數" "AM_DATA_DIR" "$HERE/daemon-start.py"
STARTER_ROOT=$(mktemp -d)
mkdir -p "$STARTER_ROOT/target/release"
printf '%s\n' '#!/bin/sh' 'env > "$STARTER_ENV_DUMP.tmp" && mv "$STARTER_ENV_DUMP.tmp" "$STARTER_ENV_DUMP"' > "$STARTER_ROOT/target/release/agents-managerd-go"
chmod +x "$STARTER_ROOT/target/release/agents-managerd-go"
# canary-gap: 這一行就是在測「啟動器自己推出來的 PATH」，帶進 canary 目錄會讓下面那條
STARTER_ENV_DUMP="$STARTER_ROOT/env" AM_DATA_DIR=/should/be/dropped AM_BOT_TOKEN=private-bot-token \
  AM_HOOK_TOKEN=private-hook-token AM_CHILD_OF=parent-agent AM_INSTANCE=instance-7 \
  AM_INSTRUCTIONS_FILE=/private/instructions.md CLAUDE_CONFIG_DIR=/private/claude-home \
  CODEX_HOME=/private/codex-home GROK_HOME=/private/grok-home CLAUDE_CODE_CHILD_SESSION=child-session \
  CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=1 CLAUDE_CODE_DISABLE_CLAUDE_MDS=1 \
  PATH=/usr/bin:/bin:/usr/sbin:/sbin HOME="$STARTER_ROOT/home" \
  /usr/bin/python3 "$HERE/daemon-start.py" "$STARTER_ROOT" "$STARTER_ROOT/daemon.log"
STARTER_WAIT_SECS=${STARTER_WAIT_SECS:-30}
waited=0
while [ ! -s "$STARTER_ROOT/env" ] && [ "$waited" -lt "$((STARTER_WAIT_SECS * 5))" ]; do
  waited=$((waited + 1))
  sleep 0.2
done
if [ -s "$STARTER_ROOT/env" ]; then
  echo "ok   - 啟動器在 ${STARTER_WAIT_SECS} 秒內寫出 env dump"; PASS=$((PASS + 1))
  check "啟動器帶出的 PATH 含 /opt/homebrew/bin" "^PATH=$STARTER_ROOT/home/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin$" "$STARTER_ROOT/env"
  for key in AM_DATA_DIR AM_BOT_TOKEN AM_HOOK_TOKEN AM_CHILD_OF AM_INSTANCE AM_INSTRUCTIONS_FILE \
      CLAUDE_CONFIG_DIR CODEX_HOME GROK_HOME CLAUDE_CODE_CHILD_SESSION \
      CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION CLAUDE_CODE_DISABLE_CLAUDE_MDS; do
    check_no "啟動器真的丟掉 ${key}" "^${key}=" "$STARTER_ROOT/env"
  done
else
  echo "FAIL - 啟動器沒有在 ${STARTER_WAIT_SECS} 秒內寫出 env dump（$STARTER_ROOT/env）"
  echo "      fork+setsid 的孫行程可能還沒排到 CPU（機器忙），或根本沒起來。daemon.log："
  if [ -s "$STARTER_ROOT/daemon.log" ]; then sed 's/^/      /' "$STARTER_ROOT/daemon.log"; else echo "      （空的或不存在）"; fi
  FAIL=$((FAIL + 1))
fi
rm -rf "$STARTER_ROOT"

setup 10 10
export HERDR_PANE_ID="w9:pSTALE"
rc=$(run)
check_eq "pane 讀不到就中止（rc=3）" "3" "$rc"
check "log 講出 pane_not_found" "pane_not_found" "$SWAP_LOG"
check_no "沒有動 binary" "submit" "$AGM_DIR/launchctl.log"
check_eq "線上 binary 沒被換掉" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
unset HERDR_PANE_ID
rc=$(run)
check_eq "問得到 current 就能往下走（rc=0）" "0" "$rc"
check "有去問 pane current" "pane current" "$AGM_DIR/herdr.log"
check "讀的是 current 回的那顆" "pane read w1:pA" "$AGM_DIR/herdr.log"
teardown

setup 10 10
rc=$(bash "$SCRIPT" --sha "$SHA" --old "$OLD" --old-hash "$OLDHASH" --owner bot-me --checkout "$CHECKOUT" --pane w9:pSTALE >/dev/null 2>&1; echo $?)
check_eq "帶 --pane 會被拒（rc=2）" "2" "$rc"
teardown
setup 10 10
rc=$(run)
check "讀的是環境變數那顆，不是舊的寫死值" "pane read w1:pA" "$AGM_DIR/herdr.log"
check_no "不會去讀寫死的舊 id" "w169:pN" "$AGM_DIR/herdr.log"
teardown

setup 10 10
export STUB_PROBE='409 {"error":"conflict","reason":"composer_unreadable"}'
rc=$(run)
check_eq "送不出去就中止（rc=3）" "3" "$rc"
check "log 帶上回應" "composer_unreadable" "$SWAP_LOG"
check_no "沒有動 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_PROBE_FIRST_INFLIGHT=1
rc=$(run)
check_eq "in flight 會重送並繼續（rc=0）" "0" "$rc"
check "重送過（送了兩次）" "bot-probe" "$AGM_DIR/probe.log"
check "自測最後是通的" "3b self probe ok" "$SWAP_LOG"
teardown

check "agm 維運請求用 daemon-swap service principal" "AM_SERVICE_ID=daemon-swap" "$SCRIPT"
check "自測送到固定 service route" "/api/services/daemon-swap/probe/" "$SCRIPT"
check_no "自測不再自行宣告 relay_from" "relay_from" "$SCRIPT"
check "舊 daemon bootstrap 自測使用 User session token" 'with opener.open(base + "/api/session")' "$SCRIPT"

setup 10 10
rm -rf "$AM_DATA/service-tokens"
rc=$(run)
check_eq "service 能力無法判定時 fail closed，而且是設定錯誤不是「有人在忙」的 4（rc=3）" "3" "$rc"
check_no "能力不明時不取得維運租約" "lease acquire restart" "$AGM_DIR/calls.log"
check_no "能力不明時不替換 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
rc=$(run)
check_eq "沒有核准單也能換版（rc=0）" "0" "$rc"
check "窗口帶的是 owner 與 commit" "lease acquire restart --owner bot-me --commit $SHA" "$AGM_DIR/calls.log"
check "3a 複查綁 restart-window 開窗口的那張核准" "lease safety --approval ap-auto-1 --owner bot-me" "$AGM_DIR/calls.log"
teardown

setup 10 10
rc=$(run ap-1)
check_eq "新 daemon 接受舊 task 傳入的 --approval（rc=0）" "0" "$rc"
check_no "restart-window 模式忽略舊 approval" "lease acquire restart.*--approval" "$AGM_DIR/calls.log"
check_no "複查也不拿舊 task 的 approval" "lease safety.*--approval ap-1" "$AGM_DIR/calls.log"
teardown

setup 10 10
export STUB_PHONE=before
rc=$(run)
check_eq "手機使用中：延後（rc=4）" "4" "$rc"
check "log 寫明是手機" "DEFER: 有人正在用手機" "$SWAP_LOG"
check_no "手機使用中不送自測，不吵協調者" "." "$AGM_DIR/probe.log"
check_no "手機使用中不拿窗口" "lease acquire restart" "$AGM_DIR/calls.log"
check_no "手機使用中不換 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_PHONE=window
rc=$(run)
check_eq "自測後才拿起手機：延後（rc=4）" "4" "$rc"
check_eq "手機擋著就不連試窗口" "1" "$(grep -c 'lease acquire restart' "$AGM_DIR/calls.log")"
check "log 的原因帶 phone" "reason=not_idle phone" "$SWAP_LOG"
teardown

setup 10 10
export STUB_PHONE=old-daemon
rc=$(run)
check_eq "線上的舊 daemon 不認得 preflight：照常換版（rc=0）" "0" "$rc"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_RECHECK_PHONE=1 STUB_WINDOW_ESCALATED_BY=ap-auto-1
rc=$(run)
check_eq "拿到窗口後才拿起手機：複查照擋，不沿用放寬（rc=4）" "4" "$rc"
check "手機擋下時交還窗口" "lease release restart" "$AGM_DIR/calls.log"
check_no "手機擋下時不換 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_ESCALATED_APPROVAL=ap-auto-1
rc=$(run)
check_eq "放寬生效時有 bot working 仍能換版（rc=0）" "0" "$rc"
check "複查 log 看得出是放寬後的判斷" "3a recheck: True \['busy-bot'\] \[\] escalated=True" "$SWAP_LOG"
check "放寬後真的換了 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_RECHECK_DELIVERING=typing-bot STUB_ESCALATED_APPROVAL=ap-auto-1
rc=$(run)
check_eq "放寬了但有人在送達臨界區：照擋（rc=4）" "4" "$rc"
check "送達中擋下時 log 寫明複查不安全" "ABORT: 換 binary 前複查不安全" "$SWAP_LOG"
check "送達中擋下時交還窗口" "lease release restart" "$AGM_DIR/calls.log"
check_no "送達中擋下時不換 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot
rc=$(run)
check_eq "沒放寬時 working 照樣擋（rc=4）" "4" "$rc"
check_no "沒放寬時不換 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_ESCALATED_APPROVAL=ap-other
rc=$(run)
check_eq "放寬的是別張核准：不替這張開門（rc=4）" "4" "$rc"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_WINDOW_ESCALATED_BY=ap-auto-1
rc=$(run)
check_eq "舊 daemon：acquire 已放寬、複查說沒放寬，有 working 仍能換版（rc=0）" "0" "$rc"
check "log 寫明沿用 acquire 的放寬" "3a recheck: True \['busy-bot'\] \[\] escalated=False (沿用 acquire 的放寬)" "$SWAP_LOG"
check "沿用放寬後真的換了 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_WINDOW_ESCALATED_BY=ap-auto-1 STUB_RECHECK_DELIVERING=typing-bot
rc=$(run)
check_eq "沿用放寬時送達臨界區照擋（rc=4）" "4" "$rc"
check_no "送達中不換 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_WINDOW_ESCALATED_BY=ap-auto-1 STUB_RECHECK_OTHER_LEASE=someone-else
rc=$(run)
check_eq "沿用放寬時別人的租約照擋（rc=4）" "4" "$rc"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_WINDOW_ESCALATED_BY=ap-auto-1 STUB_RECHECK_UNREADABLE=ghost
rc=$(run)
check_eq "沿用放寬時讀不到狀態照擋（rc=4）" "4" "$rc"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_WINDOW_ESCALATED_BY=ap-other
rc=$(run)
check_eq "acquire 的放寬計時綁的不是開窗口那張：不沿用（rc=4）" "4" "$rc"
teardown

setup 10 10
export STUB_RECHECK_WORKING=busy-bot STUB_WINDOW_ESCALATED_BY=ap-auto-1 STUB_RECHECK_NO_FIELDS=1
rc=$(run)
check_eq "複查缺 unreadable／held_leases 欄位：不沿用（fail closed，rc=4）" "4" "$rc"
teardown

setup 10 10
export STUB_WINDOW_APPROVAL=""
rc=$(run)
check_eq "舊 daemon 窗口回應沒有 approval 也照常換版（rc=0）" "0" "$rc"
check_no "沒有 approval 時複查不帶 --approval" "lease safety.*--approval" "$AGM_DIR/calls.log"
teardown

setup 10 10
export STUB_CAP=service_old
rc=$(run ap-1)
check_eq "舊 daemon 用 approval bootstrap 完成 swap（rc=0）" "0" "$rc"
check "舊路徑以 approval 取得 restart lease" "lease acquire restart --owner bot-me --approval ap-1 --commit $SHA --ttl 900 --exclude-bot bot-me" "$AGM_DIR/calls.log"
check "舊路徑 safety 綁定同一 approval" "lease safety --approval ap-1 --owner bot-me --exclude-bot bot-me" "$AGM_DIR/calls.log"
check "舊路徑清掉 service/bot 身份，使用本機 User token" "identity service= bot=" "$AGM_DIR/identity.log"
teardown

setup 10 10
export STUB_CAP=bootstrap
rm -rf "$AM_DATA/service-tokens"
rc=$(run ap-1)
check_eq "不支援 service principal 的舊 daemon 可用核准 bootstrap（rc=0）" "0" "$rc"
check "bootstrap 使用舊式核准 acquire" "lease acquire restart --owner bot-me --approval ap-1" "$AGM_DIR/calls.log"
teardown

setup 10 10
export STUB_CAP=service_old
rm -rf "$AM_DATA/service-tokens"
rc=$(run ap-1)
check_eq "daemon 宣告 service principal 卻缺 token 時不降級，回設定錯誤（rc=3）" "3" "$rc"
check_no "缺 service token 時不取得 User 租約" "lease acquire restart" "$AGM_DIR/calls.log"
teardown

setup 10 10
ORIGINAL_SCRIPT="$SCRIPT"
mkdir -p "$ROOT/without-starter"
cp "$SCRIPT" "$ROOT/without-starter/daemon-swap.sh"
SCRIPT="$ROOT/without-starter/daemon-swap.sh"
sleep 60 &
OLD_PID=$!
export STUB_PID="$OLD_PID"
rc=$(run)
if kill -0 "$OLD_PID" 2>/dev/null; then old_alive=yes; else old_alive=no; fi
kill "$OLD_PID" 2>/dev/null || true
wait "$OLD_PID" 2>/dev/null || true
SCRIPT="$ORIGINAL_SCRIPT"
check_eq "缺 daemon-start.py 時 swap rc=3" "3" "$rc"
check_eq "缺啟動器時舊 daemon 未被停止" "yes" "$old_alive"
check_no "缺啟動器時沒有送出重新啟動" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_PROBE='409 {"error":"conflict","reason":"bot has no active run"}'
rc=$(run)
check_eq "自測對象沒在跑就略過（rc=0）" "0" "$rc"
check "log 講清楚略過的原因" "3b 自測略過" "$SWAP_LOG"
check "照樣換了 binary" "new-binary" "$AGM_DIR/started-binary.log"
teardown

setup 10 10
export STUB_PROBE='404 {"error":"not_found","reason":"no active run"}'
rc=$(run)
check_eq "略過計數：第一趟 rc=0" "0" "$rc"
check_eq "略過計數：第一趟是 1" "1" "$(cat "$AGM_DIR/daemon-swap.probe-skips" 2>/dev/null)"
SKIPS=$(cat "$AGM_DIR/daemon-swap.probe-skips")
teardown
setup 10 10
echo "$SKIPS" > "$AGM_DIR/daemon-swap.probe-skips"
export STUB_PROBE='404 {"error":"not_found","reason":"no active run"}'
rc=$(run)
check_eq "略過計數：第二趟 rc=0" "0" "$rc"
check_eq "略過計數：第二趟是 2" "2" "$(cat "$AGM_DIR/daemon-swap.probe-skips" 2>/dev/null)"
SKIPS=$(cat "$AGM_DIR/daemon-swap.probe-skips")
teardown
setup 10 10
echo "$SKIPS" > "$AGM_DIR/daemon-swap.probe-skips"
export STUB_PROBE='200 {"delivery":"ok"}'
rc=$(run)
check_eq "略過計數：自測成功 rc=0" "0" "$rc"
check_file "自測 200 成功就清掉計數檔" no "$AGM_DIR/daemon-swap.probe-skips"
teardown

setup 10 10
unset SWAP_PROBE_BOT
printf '{"swap_probe_bot_id": "bot-from-runtime"}\n' > "$AGM_DIR/runtime.json"
rc=$(run)
check_eq "runtime.json 指定自測對象：rc=0" "0" "$rc"
check "自測送給 runtime.json 的 bot" "bot-from-runtime" "$AGM_DIR/probe.log"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"swap_probe_bot_id": "", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
rc=$(run)
check_eq "runtime.json 的值是空：rc=0" "0" "$rc"
check "空值退回 manager_bot_id（AGM 本人）" "bot-agm-self" "$AGM_DIR/probe.log"
check_no "不再用寫死的 browser-gc id" "01M248GA4H1TAHJCZRKVR73S3C" "$AGM_DIR/probe.log"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
rc=$(run)
check_eq "沒有 swap_probe_bot_id：rc=0" "0" "$rc"
check "沒設就用 manager_bot_id" "bot-agm-self" "$AGM_DIR/probe.log"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"responder_bot_id": "bot-responder", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
rc=$(run)
check_eq "responder 與 manager 並存：rc=0" "0" "$rc"
check "自測送給協調者" "bot-responder" "$AGM_DIR/probe.log"
check_no "不叫醒巡檢" "bot-agm-self" "$AGM_DIR/probe.log"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"swap_probe_bot_id": "bot-from-runtime", "responder_bot_id": "bot-responder", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
rc=$(run)
check "swap_probe_bot_id 仍最優先" "bot-from-runtime" "$AGM_DIR/probe.log"
check_no "有指定就不碰協調者" "bot-responder" "$AGM_DIR/probe.log"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"responder_bot_id": "bot-responder", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
export STUB_PROBE_NO_RUN_BOT=bot-responder
rc=$(run)
unset STUB_PROBE_NO_RUN_BOT
check_eq "協調者沒在跑：退回巡檢、照樣換版（rc=0）" "0" "$rc"
check "先試協調者" "bot-responder" "$AGM_DIR/probe.log"
check "再退回 manager_bot_id" "bot-agm-self" "$AGM_DIR/probe.log"
check "log 講明改送誰" "改送 bot-agm-self" "$SWAP_LOG"
check_file "退回後自測成功，不算略過" no "$AGM_DIR/daemon-swap.probe-skips"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"responder_bot_id": "bot-responder", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
export STUB_PROBE_DRAFT_BOTS="bot-responder"
rc=$(run)
unset STUB_PROBE_DRAFT_BOTS
check_eq "主對象輸入框有字：改送 fallback、照樣換版（rc=0）" "0" "$rc"
check "先試協調者" "bot-responder" "$AGM_DIR/probe.log"
check "再改送 manager_bot_id" "bot-agm-self" "$AGM_DIR/probe.log"
check "log 講明是輸入框有字" "輸入框有未送出的字，改送 fallback bot-agm-self" "$SWAP_LOG"
check_file "fallback 成功不算略過" no "$AGM_DIR/daemon-swap.probe-skips"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"responder_bot_id": "bot-responder", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
export STUB_PROBE_DRAFT_BOTS="bot-responder bot-agm-self"
rc=$(run)
unset STUB_PROBE_DRAFT_BOTS
check_eq "兩顆輸入框都有字：略過、不是 ABORT（rc=0）" "0" "$rc"
check "log 寫輸入框有字，不是 no active run" "輸入框有未送出的字（draft）" "$SWAP_LOG"
check_no "不誤報 no active run" "沒有在跑（no active run）" "$SWAP_LOG"
check_no "不 ABORT" "ABORT" "$SWAP_LOG"
check_file "略過要計數" yes "$AGM_DIR/daemon-swap.probe-skips"
check "原因檔記輸入框有字" "輸入框有字" "$AGM_DIR/daemon-swap.probe-skips.why"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"swap_probe_bot_id": "bot-solo"}\n' > "$AGM_DIR/runtime.json"
export STUB_PROBE_DRAFT_BOTS="bot-solo"
rc=$(run)
unset STUB_PROBE_DRAFT_BOTS
check_eq "沒有 fallback 且有字：略過（rc=0）" "0" "$rc"
check_file "有計數" yes "$AGM_DIR/daemon-swap.probe-skips"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"responder_bot_id": "bot-responder", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
export STUB_PROBE_BLOCKED_BOTS="bot-responder"
rc=$(run)
unset STUB_PROBE_BLOCKED_BOTS
check_eq "協調者 blocked：退回巡檢、照樣換版（rc=0）" "0" "$rc"
check "再退回 manager_bot_id" "bot-agm-self" "$AGM_DIR/probe.log"
check "log 講明暫時不能收 prompt、改送誰" "暫時不能收 prompt" "$SWAP_LOG"
check "log 改送 bot-agm-self" "改送 fallback bot-agm-self" "$SWAP_LOG"
check_no "不 ABORT" "ABORT" "$SWAP_LOG"
check_file "fallback 成功不算略過" no "$AGM_DIR/daemon-swap.probe-skips"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"responder_bot_id": "bot-responder", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
export STUB_PROBE_BLOCKED_BOTS="bot-responder bot-agm-self"
rc=$(run)
unset STUB_PROBE_BLOCKED_BOTS
check_eq "兩顆都 blocked：略過、不是 ABORT（rc=0）" "0" "$rc"
check "log 寫暫時不能收 prompt" "3b 自測略過：bot-agm-self 暫時不能收 prompt" "$SWAP_LOG"
check_no "不 ABORT" "ABORT" "$SWAP_LOG"
check_file "略過要計數" yes "$AGM_DIR/daemon-swap.probe-skips"
check "原因檔記目標不能收 prompt" "目標不能收 prompt" "$AGM_DIR/daemon-swap.probe-skips.why"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"swap_probe_bot_id": "bot-solo"}\n' > "$AGM_DIR/runtime.json"
export STUB_PROBE_BLOCKED_BOTS="bot-solo"
rc=$(run)
unset STUB_PROBE_BLOCKED_BOTS
check_eq "沒有 fallback 且 blocked：略過（rc=0）" "0" "$rc"
check_file "有計數" yes "$AGM_DIR/daemon-swap.probe-skips"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"responder_bot_id": "bot-responder", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
export STUB_PROBE_NOTRUNNING_BOTS="bot-responder"
rc=$(run)
unset STUB_PROBE_NOTRUNNING_BOTS
check_eq "協調者 run 還沒進 running：退回巡檢（rc=0）" "0" "$rc"
check "改送 bot-agm-self" "改送 fallback bot-agm-self" "$SWAP_LOG"
teardown
setup 10 10
unset SWAP_PROBE_BOT
printf '{"responder_bot_id": "bot-responder", "manager_bot_id": "bot-agm-self"}\n' > "$AGM_DIR/runtime.json"
export STUB_PROBE_OTHER409_BOTS="bot-responder"
rc=$(run)
unset STUB_PROBE_OTHER409_BOTS
check_eq "非 draft 的 409 仍 ABORT（rc=3）" "3" "$rc"
check "log 有 ABORT" "ABORT: 自測 prompt 回" "$SWAP_LOG"
teardown
setup 10 10
unset SWAP_PROBE_BOT
rm -f "$AGM_DIR/runtime.json" "$AGM_DIR/probe.log"
rc=$(run)
check_eq "完全沒有自測對象：略過、照樣換版（rc=0）" "0" "$rc"
check "log 講明是略過" "3b 自測略過" "$SWAP_LOG"
check_file "沒有對象就不送自測" no "$AGM_DIR/probe.log"
check_file "略過要計數" yes "$AGM_DIR/daemon-swap.probe-skips"
teardown
setup 10 10
printf '{"swap_probe_bot_id": "bot-from-runtime"}\n' > "$AGM_DIR/runtime.json"
rc=$(run)
check_eq "環境變數與 runtime.json 並存：rc=0" "0" "$rc"
check "環境變數 SWAP_PROBE_BOT 優先" "bot-probe" "$AGM_DIR/probe.log"
check_no "不用 runtime.json 的值" "bot-from-runtime" "$AGM_DIR/probe.log"
teardown

setup 10 10
echo 5 > "$AGM_DIR/daemon-swap.probe-skips"
rm -f "$AGM_DIR/probe.log"
export SWAP_SKIP_PROBE=1
rc=$(run)
unset SWAP_SKIP_PROBE
check_eq "SWAP_SKIP_PROBE=1 停用自測並正常換版（rc=0）" "0" "$rc"
check "log 標示停用自測" "3b self probe disabled" "$SWAP_LOG"
check_file "停用自測不送 prompt" no "$AGM_DIR/probe.log"
check_file "停用自測清掉舊 probe-skips" no "$AGM_DIR/daemon-swap.probe-skips"
teardown

setup 10 10
unset SWAP_PROBE_BOT
echo 4 > "$AGM_DIR/daemon-swap.probe-skips"
printf '{"swap_probe_bot_id": false, "responder_bot_id": "bot-resp"}\n' > "$AGM_DIR/runtime.json"
rm -f "$AGM_DIR/probe.log"
rc=$(run)
check_eq "runtime.json swap_probe_bot_id=false 停用自測（rc=0）" "0" "$rc"
check "log 標示停用自測" "3b self probe disabled" "$SWAP_LOG"
check_file "不退回 responder_bot_id" no "$AGM_DIR/probe.log"
check_file "清掉舊 probe-skips" no "$AGM_DIR/daemon-swap.probe-skips"
teardown

setup 10 10
unset HERDR_PANE_ID
export STUB_PANE_CURRENT=""
rc=$(run)
check_eq "沒有自己的 pane 也能往下走（rc=0）" "0" "$rc"
check "改問 pane list" "pane list" "$AGM_DIR/herdr.log"
check "log 講明是排程執行" "3b herdr pane list ok" "$SWAP_LOG"
teardown
setup 10 10
unset HERDR_PANE_ID
export STUB_PANE_CURRENT="" STUB_PANE_LIST_FAIL=1
rc=$(run)
check_eq "herdr 不通就中止（rc=3）" "3" "$rc"
check_no "沒有動 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

setup 10 10
export STUB_CAP=service_old
rc=$(run)
check_eq "缺 approval 的舊 daemon 安全中止（rc=9）" "9" "$rc"
check_no "沒有動 binary" "submit" "$AGM_DIR/launchctl.log"
check_no "沒有要窗口" "lease acquire restart" "$AGM_DIR/calls.log"
teardown

if LC_ALL=C grep -nE '\$[A-Za-z_][A-Za-z0-9_]*[^ -~]' "$SCRIPT" > /tmp/daemon-swap-unbraced.$$ 2>/dev/null; then
  echo "FAIL - 變數後面接非 ASCII 字元要用 \${VAR}"; sed 's/^/      /' /tmp/daemon-swap-unbraced.$$; FAIL=$((FAIL + 1))
else
  echo "ok   - 變數後面接非 ASCII 字元都有大括號"; PASS=$((PASS + 1))
fi
rm -f /tmp/daemon-swap-unbraced.$$

setup 10 10
export STUB_ACQUIRE_FAIL_TIMES=1
rc=$(run)
check_eq "重試後成功（rc=0）" "0" "$rc"
check "被拒那次有記下 reason" "no window yet (try 1/3) reason=not_idle" "$SWAP_LOG"
check "reason 帶上是誰在跑" "working=busy-bot" "$SWAP_LOG"
check "第二次就拿到窗口" "restart lease fence=9" "$SWAP_LOG"
teardown

setup 10 10
export STUB_ACQUIRE_FAIL_TIMES=99
rc=$(run)
check_eq "一直拿不到就 DEFER（rc=4）" "4" "$rc"
check "DEFER 記下最後的 reason" "DEFER: 拿不到 restart 窗口（試了 3 次，最後 reason=not_idle" "$SWAP_LOG"
check "試滿設定的次數" "try 3/3" "$SWAP_LOG"
check_no "沒有動 binary" "submit" "$AGM_DIR/launchctl.log"
teardown

check "SWAP_WINDOW_TRIES 預設 12" 'SWAP_WINDOW_TRIES:-12' "$SCRIPT"
check "間隔預設 15 秒" 'SWAP_WINDOW_WAIT_SECS:-15' "$SCRIPT"

setup 10 10
export STUB_PROBE_INFLIGHT_TIMES=2
rc=$(run)
check_eq "等自測回合收尾後成功（rc=0）" "0" "$rc"
check "有等自測回合" "等自測回合收尾（bot-probe 還在飛）" "$SWAP_LOG"
check "第 3 次查就收尾了" "3b self probe turn settled (check 3/5)" "$SWAP_LOG"
check_no "沒有吃 409" "no window yet" "$SWAP_LOG"
check_eq "窗口只要了一次" "1" "$(grep -c "lease acquire restart" "$AGM_DIR/calls.log")"
teardown

setup 10 10
export STUB_ACQUIRE_FAIL_TIMES=1 STUB_ACQUIRE_EMPTY_WORKING=1
rc=$(run)
check_eq "重試後成功（rc=0）" "0" "$rc"
check "空名單註明可能是自測回合" "reason=not_idle working=(空，可能是自測回合 in_flight=bot-probe)" "$SWAP_LOG"
teardown

setup 10 10
export STUB_PROBE_INFLIGHT_TIMES=6
rc=$(run)
check_eq "上限用完仍繼續，窗口重試接手（rc=0）" "0" "$rc"
check "講清楚等滿了" "自測回合等了 5 次還在飛" "$SWAP_LOG"
check "那次 409 有註明可能是自測回合" "no window yet (try 1/3) reason=not_idle working=(空，可能是自測回合" "$SWAP_LOG"
check "預設等 12 次" 'SWAP_PROBE_SETTLE_TRIES:-12' "$SCRIPT"
teardown

setup 10 10
export STUB_RESTART_HELD=true
rc=$(run)
check_eq "順利時 rc=0" "0" "$rc"
check "交還窗口走 --lease-token-file" "lease release restart .*--lease-token-file" "$AGM_DIR/calls.log"
check_no "token 本身不出現在 argv" "tok-1" "$AGM_DIR/calls.log"
check "agm 真的從檔案讀到那顆 token" "mode=600 token=tok-1" "$AGM_DIR/tokenfile.log"
check_eq "token 檔收尾要刪掉" "0" "$(ls "$AGM_DIR"/daemon-swap.lease-token.* 2>/dev/null | wc -l | tr -d ' ')"
check "token 檔用 mktemp，不是可預測路徑" 'mktemp "$AGM_DIR/daemon-swap.lease-token.XXXXXX"' "$SCRIPT"
teardown

setup 10 10
export STUB_RESTART_HELD=true STUB_RELEASE_FAIL=1
rc=$(run)
check_eq "換版成功但窗口沒還：rc=8" "8" "$rc"
check "log 說交還失敗" "交還 restart 窗口失敗 rc=" "$SWAP_LOG"
check "log 說窗口還被握著" "窗口仍被握著" "$SWAP_LOG"
check_no "不准謊報已交還" "restart 窗口已交還" "$SWAP_LOG"
check "換版本身有做完" "new-binary" "$AGM_DIR/started-binary.log"
teardown

setup 10 10
export STUB_SAFE=false STUB_RELEASE_FAIL=1
rc=$(run)
check_eq "複查不安全仍以 rc=4 結束" "4" "$rc"
check "log 說交還失敗" "交還 restart 窗口失敗 rc=" "$SWAP_LOG"
check_no "不准謊報已交還" "restart 窗口已交還" "$SWAP_LOG"
teardown

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
