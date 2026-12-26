#!/bin/bash
set -u
REAL_HERE="$(cd "$(dirname "$0")" && pwd)"
. "$REAL_HERE/ops-test-guard.sh"
ops_test_guard
. "$REAL_HERE/daemon-swap-testlib.sh"

export STUB_PROBE_FIRST_INFLIGHT=1

setup 10 10
export STUB_NAMES_BEFORE='["a","b","kid"]' STUB_NAMES_AFTER='["a","b"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-kid','kid','p1','2099-01-01T00:00:01.000Z');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','delete_bot','id-kid','{\"bots\":[],\"requested_by\":\"agm\"}','done','2099-01-01T00:00:00.000Z');"
rc=$(run)
check_eq "窗口內刻意刪掉的不回滾（rc=0）" "0" "$rc"
check "log 列出窗口內刪掉的" "missing=\[\] deleted_in_window=\[kid \]" "$SWAP_LOG"
check_no "沒有回滾" "ROLLBACK" "$SWAP_LOG"
check_file "不是唯讀開 DB 的查詢一筆都沒有" no "$AGM_DIR/sqlite-rw.log"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-mom','mom','p1','2099-01-01T00:00:01.000Z'), ('id-kid','kid','p1','2099-01-01T00:00:02.000Z');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','delete_bot','id-mom','{\"bots\":[{\"id\":\"id-kid\",\"managed_by\":\"child\"}]}','done','2099-01-01T00:00:00.000Z');"
rc=$(run)
check_eq "連帶刪掉的 child 也不回滾（rc=0）" "0" "$rc"
check "兩顆都算刻意刪除" "deleted_in_window=\[kid mom \]" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","b","kid"]' STUB_NAMES_AFTER='["a","b"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-kid','kid','p1','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "沒有刪除紀錄就回滾（rc=7）" "7" "$rc"
check "log 講是沒有刪除紀錄" "有 bot 不見了（沒有刪除紀錄）：kid" "$SWAP_LOG"
check_eq "binary 換回舊的" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","kid"]' STUB_NAMES_AFTER='["a"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-kid','kid','p1','2099-01-01T00:00:01.000Z');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it0','delete_bot','id-kid','{}','done','2000-01-01T00:00:00.000Z');"
rc=$(run)
check_eq "窗口外的刪除紀錄不算（rc=7）" "7" "$rc"
check "log 講是沒有刪除紀錄" "有 bot 不見了（沒有刪除紀錄）：kid" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","kid"]' STUB_NAMES_AFTER='["a"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-kid','kid','p1','2099-01-01T00:00:01.000Z');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it-in-flight','delete_bot','id-kid','{}','running','2000-01-01T00:00:00.000Z');"
rc=$(run)
check_eq "換版前開始、窗口內定案的刪除不回滾（rc=0）" "0" "$rc"
check "窗口內定案由 open delete intent 證明" "deleted_in_window=\[kid \]" "$SWAP_LOG"
check_no "跨窗口 delete intent 不誤回滾" "ROLLBACK" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","kid"]' STUB_NAMES_AFTER='["a"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-kid','kid','p1','2099-01-01T00:00:01.000Z');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it-finished','delete_bot','id-kid','{}','done','2000-01-01T00:00:00.000Z');
  UPDATE intents SET updated_at='2099-01-01T00:00:01.000Z' WHERE id='it-finished';"
rc=$(run)
check_eq "換版前開始、窗口內完成的刪除不回滾（rc=0）" "0" "$rc"
check "窗口內完成時間由 updated_at 證明" "deleted_in_window=\[kid \]" "$SWAP_LOG"
check_no "完成時間在窗口內不誤回滾" "ROLLBACK" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","kid","pro"]' STUB_NAMES_AFTER='["a"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-kid','kid','p1','2099-01-01T00:00:01.000Z'), ('id-pro','pro','p1','2099-01-01T00:00:02.000Z');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"reconcile_run_already_ended\",\"cause\":\"pane_closed\"}','done','2099-01-01T00:00:01.000Z'),
    ('it2','retire_child','id-pro','{\"why\":\"promoted\",\"cause\":\"promoted\"}','done','2099-01-01T00:00:02.000Z');"
rc=$(run)
check_eq "pane 被關掉而退役的 child 不回滾（rc=0）" "0" "$rc"
check "兩顆都算刻意收掉" "missing=\[\] deleted_in_window=\[kid pro \]" "$SWAP_LOG"
check_no "沒有回滾" "ROLLBACK" "$SWAP_LOG"
check_file "不是唯讀開 DB 的查詢一筆都沒有" no "$AGM_DIR/sqlite-rw.log"
teardown

for c in agent_missing unconfirmed herdr_restarted; do
  setup 10 10
  export STUB_NAMES_BEFORE='["a","kid"]' STUB_NAMES_AFTER='["a"]'
  seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-kid','kid','p1','2099-01-01T00:00:01.000Z');
    INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"reconcile_agent_gone\",\"cause\":\"$c\"}','done','2099-01-01T00:00:01.000Z');"
  rc=$(run)
  check_eq "cause=${c} 的退役照樣回滾（rc=7）" "7" "$rc"
  check "cause=${c}：log 講是沒有刪除紀錄" "有 bot 不見了（沒有刪除紀錄）：kid" "$SWAP_LOG"
  teardown
done

setup 10 10
export STUB_NAMES_BEFORE='["a","kid"]' STUB_NAMES_AFTER='["a"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-kid','kid','p1','2099-01-01T00:00:01.000Z');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it0','retire_child','id-kid','{\"cause\":\"pane_closed\"}','done','2000-01-01T00:00:00.000Z'),
    ('it1','retire_child','id-grandkid','{\"cause\":\"pane_closed\",\"parent_bot_id\":\"id-kid\"}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "窗口外、或別顆的退役紀錄都不算（rc=7）" "7" "$rc"
check "log 講是沒有刪除紀錄" "有 bot 不見了（沒有刪除紀錄）：kid" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["mom","kid"]' STUB_NAMES_AFTER='["mom","new-kid"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-mom','mom','p1',NULL), ('id-kid','kid','p1','2099-01-01T00:00:01.000Z');
  UPDATE bots SET managed_by='child', parent_bot_id='id-mom' WHERE id='id-kid';
  INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-new-kid','new-kid','p1',NULL,'child','id-mom','2099-01-01T00:00:02.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"reconcile_agent_gone\",\"cause\":\"unconfirmed\",\"parent_bot_id\":\"id-mom\"}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "父 bot 活著且有窗口內 successor 的 unconfirmed child 不回滾（rc=0）" "0" "$rc"
check_no "有 successor 時不回滾" "ROLLBACK" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
export STUB_DELAY_RETIRE_INTENT_FOR=id-kid
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');"
rc=$(run)
check_eq "reconcile intent 晚到但父仍活著：不回滾（rc=0）" "0" "$rc"
check "延後出現的 intent 被認成 expected retire" 'missing=\[\] deleted_in_window=\[kid \]' "$SWAP_LOG"
check_no "intent 競態不誤回滾" "ROLLBACK" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"reconcile_agent_gone\",\"cause\":\"unconfirmed\",\"mode\":\"implicit\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\"}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "母 bot 消失仍回滾（rc=7）" "7" "$rc"
check "母 bot 仍列在 missing" 'missing=\[kid mom \]' "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1',NULL,'child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');"
rc=$(run)
check_eq "intent 永遠不來：滿 5 次重查後回滾（rc=7）" "7" "$rc"
check "重查停在 5/5" "rechecking state and intent (5/5)" "$SWAP_LOG"
check_no "不會有第 6 次重查" "rechecking state and intent (6/5)" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"reconcile_agent_gone\",\"cause\":\"agent_missing\",\"mode\":\"implicit\",\"pane\":\"present\",\"parent_bot_id\":\"id-mom\"}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "已看見 agent_missing：立刻回滾（rc=7）" "7" "$rc"
check_no "不合格的 intent 不該進入重查" "rechecking state and intent" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]' STUB_NAMES_AFTER_LATER='["a"]' STUB_AFTER_READS_BEFORE_DROP=1
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1',NULL,'child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');"
rc=$(run)
check_eq "重查中母子一起消失：回滾（rc=7）" "7" "$rc"
check "母與 child 都在 missing" 'missing=\[kid mom \]' "$SWAP_LOG"
teardown
unset STUB_NAMES_AFTER_LATER STUB_AFTER_READS_BEFORE_DROP

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"reconcile_agent_gone\",\"cause\":\"unconfirmed\",\"mode\":\"implicit\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\"}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "父 row 存在但沒有 active run：child 仍回滾（rc=7）" "7" "$rc"
check "沒有 active parent run 時 child 保持 missing" 'missing=\[kid \]' "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"reconcile_run_already_ended\",\"cause\":\"agent_missing\",\"mode\":\"implicit\",\"pane\":\"present\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"state\":\"exited\",\"ended_at\":\"2000-01-01T00:00:01.000Z\",\"exit_reason\":\"pane gone\"}}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "換版前就結束的 child 被退役：不回滾（rc=0）" "0" "$rc"
check "被認成預期退役" 'missing=\[\] deleted_in_window=\[kid \]' "$SWAP_LOG"
teardown

for c in ended_late no_last_run agent_gone live_run; do
  setup 10 10
  export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
  why=reconcile_run_already_ended; last=',\"last_run\":{\"state\":\"exited\",\"ended_at\":\"2000-01-01T00:00:01.000Z\"}'; extra=""
  case "$c" in
    ended_late) last=',\"last_run\":{\"state\":\"exited\",\"ended_at\":\"2099-01-01T00:00:00.500Z\"}' ;;
    no_last_run) last="" ;;
    agent_gone) why=reconcile_agent_gone ;;
    live_run) extra="INSERT INTO runs VALUES ('id-kid','running');" ;;
  esac
  seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
      VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
             ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
    INSERT INTO runs VALUES ('id-mom','running'); $extra
    INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"$why\",\"cause\":\"agent_missing\",\"mode\":\"implicit\",\"pane\":\"present\",\"parent_bot_id\":\"id-mom\"$last}','done','2099-01-01T00:00:01.000Z');"
  rc=$(run)
  check_eq "34d 對照 ${c}：照樣回滾（rc=7）" "7" "$rc"
  check "34d 對照 ${c}：child 列在 missing" 'missing=\[kid \]' "$SWAP_LOG"
  teardown
done

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"parent_replaced_child\",\"cause\":\"parent_replaced_child\",\"mode\":\"implicit\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"state\":\"exited\",\"ended_at\":\"2099-01-01T00:00:00.900Z\",\"exit_reason\":\"pane exited\"}}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "父 bot 收掉 child（pane exited）：不回滾（rc=0）" "0" "$rc"
check "被認成預期退役" 'missing=\[\] deleted_in_window=\[kid \]' "$SWAP_LOG"
teardown

for c in still_running not_observed pane_present parent_idle; do
  setup 10 10
  export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
  state=exited; reason='pane exited'; pane=gone; momrun="INSERT INTO runs VALUES ('id-mom','running');"
  case "$c" in
    still_running) state=running ;;
    not_observed) reason='pane gone' ;;
    pane_present) pane=present ;;
    parent_idle) momrun="" ;;
  esac
  seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
      VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
             ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
    $momrun
    INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"parent_replaced_child\",\"cause\":\"parent_replaced_child\",\"mode\":\"implicit\",\"pane\":\"$pane\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"state\":\"$state\",\"ended_at\":\"2099-01-01T00:00:00.900Z\",\"exit_reason\":\"$reason\"}}','done','2099-01-01T00:00:01.000Z');"
  rc=$(run)
  check_eq "34e 對照 ${c}：照樣回滾（rc=7）" "7" "$rc"
  check "34e 對照 ${c}：child 列在 missing" 'missing=\[kid \]' "$SWAP_LOG"
  teardown
done

for c in pane_closed unconfirmed agent_missing parent_idle no_successor old_retire pending_retire; do
  setup 10 10
  export STUB_NAMES_BEFORE='["mom","kid"]' STUB_NAMES_AFTER='["mom"]'
  old_reason='crashed'; [ "$c" = pane_closed ] && old_reason='agent not found during reconcile'
  successor_cause=pane_closed; successor_status=done; successor_retired_at='2099-01-01T12:27:27.000Z'
  parent_run_sql="INSERT INTO runs VALUES ('id-mom','running');"
  case "$c" in
    unconfirmed|agent_missing) successor_cause="$c" ;;
    parent_idle) parent_run_sql="" ;;
    old_retire) successor_retired_at='2000-01-01T00:00:00.000Z' ;;
    pending_retire) successor_status=pending ;;
  esac
  successor_sql="INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-new-kid','new-kid','p1','2099-01-01T12:27:27.000Z','child','id-mom','2099-01-01T12:27:20.000Z');
    INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it-new','retire_child','id-new-kid','{\"why\":\"reconcile_run_already_ended\",\"cause\":\"$successor_cause\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"pane_id\":\"wBVC:pUX\",\"state\":\"exited\",\"exit_reason\":\"pane exited\"}}','$successor_status','$successor_retired_at');"
  [ "$c" = no_successor ] && successor_sql=""
  seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
      VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
             ('id-kid','kid','p1','2099-01-01T12:27:17.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
    $parent_run_sql
    $successor_sql
    INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it-old','retire_child','id-kid','{\"why\":\"parent_replaced_child\",\"cause\":\"parent_replaced_child\",\"mode\":\"implicit\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"pane_id\":\"wBVC:pUX\",\"state\":\"exited\",\"ended_at\":\"2099-01-01T12:27:17.000Z\",\"exit_reason\":\"$old_reason\"}}','done','2099-01-01T12:27:17.000Z');"
  rc=$(run)
  if [ "$c" = pane_closed ]; then
    check_eq "1895 同 pane successor 正常退役且父 active：不回滾（rc=0）" "0" "$rc"
    check "1895 舊 child 被認成預期退役" 'missing=\[\] deleted_in_window=\[kid \]' "$SWAP_LOG"
    check_no "1895 正常替換與收尾不回滾" "ROLLBACK" "$SWAP_LOG"
  else
    check_eq "1895 對照 ${c}：照樣回滾（rc=7）" "7" "$rc"
    check "1895 對照 ${c}：舊 child 保持 missing" 'missing=\[kid \]' "$SWAP_LOG"
  fi
  teardown
done

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"parent_replaced_child\",\"cause\":\"parent_replaced_child\",\"mode\":\"implicit\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"state\":\"exited\",\"ended_at\":\"2099-01-01T00:00:00.900Z\",\"exit_reason\":\"agent not found during reconcile\"}}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "34g a 本次型（agent not found during reconcile，父 active）：不回滾（rc=0）" "0" "$rc"
check "34g a 被認成預期退役" 'missing=\[\] deleted_in_window=\[kid \]' "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','user',NULL,'2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"parent_replaced_child\",\"cause\":\"parent_replaced_child\",\"mode\":\"implicit\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"state\":\"exited\",\"ended_at\":\"2099-01-01T00:00:00.900Z\",\"exit_reason\":\"agent not found during reconcile\"}}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "34g c 頂層 bot 不見：回滾（rc=7）" "7" "$rc"
check "34g c 頂層 bot 列在 missing" 'missing=\[kid \]' "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1','2099-01-01T00:00:01.000Z','user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"parent_replaced_child\",\"cause\":\"parent_replaced_child\",\"mode\":\"implicit\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"state\":\"exited\",\"ended_at\":\"2099-01-01T00:00:00.900Z\",\"exit_reason\":\"agent not found during reconcile\"}}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "34g d 父 bot 已刪：回滾（rc=7）" "7" "$rc"
check "34g d child 列在 missing" 'missing=\[.*kid' "$SWAP_LOG"
teardown

for c in parent_idle pane_present; do
  setup 10 10
  export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
  pane=gone; momrun="INSERT INTO runs VALUES ('id-mom','running');"
  case "$c" in
    parent_idle) momrun="" ;;
    pane_present) pane=present ;;
  esac
  seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
      VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
             ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
    $momrun
    INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"parent_replaced_child\",\"cause\":\"parent_replaced_child\",\"mode\":\"implicit\",\"pane\":\"$pane\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"state\":\"exited\",\"ended_at\":\"2099-01-01T00:00:00.900Z\",\"exit_reason\":\"agent not found during reconcile\"}}','done','2099-01-01T00:00:01.000Z');"
  rc=$(run)
  check_eq "34g 對照 ${c}：照樣回滾（rc=7）" "7" "$rc"
  check "34g 對照 ${c}：child 列在 missing" 'missing=\[kid \]' "$SWAP_LOG"
  teardown
done

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"boot_id\":\"boot-test\",\"call_site\":\"daemon/src/reconcile.rs:423:12\",\"cause\":\"parent_replaced_child\",\"last_run\":{\"ended_at\":\"2099-01-01T00:00:00.900Z\",\"exit_reason\":\"agent not found during reconcile\",\"id\":\"run-test\",\"pane_id\":\"w0:pRG\",\"state\":\"exited\"},\"mode\":\"implicit\",\"name\":\"kid\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\",\"project_id\":\"p1\",\"requested_by\":\"-\",\"why\":\"parent_replaced_child\"}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "34h wait1937 真實形狀：不回滾（rc=0）" "0" "$rc"
check "34h 被認成預期退役" 'missing=\[\] deleted_in_window=\[kid \]' "$SWAP_LOG"
teardown

setup 10 10
export STUB_NAMES_BEFORE='["a","mom","kid"]' STUB_NAMES_AFTER='["a","mom"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-mom','mom','p1',NULL,'user',NULL,'2000-01-01T00:00:00.000Z'),
           ('id-kid','kid','p1','2099-01-01T00:00:02.000Z','child','id-mom','2000-01-01T00:00:00.000Z');
  INSERT INTO runs VALUES ('id-mom','running');
  INSERT INTO intents (id,kind,subject_id,payload_json,status,created_at) VALUES ('it1','retire_child','id-kid','{\"why\":\"parent_replaced_child\",\"cause\":\"parent_replaced_child\",\"mode\":\"implicit\",\"pane\":\"gone\",\"parent_bot_id\":\"id-mom\",\"last_run\":{\"state\":\"exited\",\"ended_at\":\"2099-01-01T00:00:00.900Z\",\"exit_reason\":\"crashed\"}}','done','2099-01-01T00:00:01.000Z');"
rc=$(run)
check_eq "34i exit_reason=crashed：回滾（rc=7）" "7" "$rc"
check "34i child 列在 missing" 'missing=\[kid \]' "$SWAP_LOG"
teardown

setup 11 10
export STUB_SESSION_OK_AFTER_FORWARD=""
export STUB_NAMES_BEFORE='["mom","kid"]' STUB_NAMES_AFTER='["mom","new-kid"]'
seed_audit "INSERT INTO bots (id,name,project_id,deleted_at) VALUES ('id-mom','mom','p1',NULL), ('id-kid','kid','p1',NULL);
  INSERT INTO bots (id,name,project_id,deleted_at,managed_by,parent_bot_id,created_at)
    VALUES ('id-new-kid','new-kid','p1',NULL,'child','id-mom','2099-01-01T00:00:02.000Z');"
rc=$(run)
check_eq "舊 child 無明確 successor 退役證據仍回滾（rc=7）" "7" "$rc"
check "DB 還原前記下的新收編 child 在回滾後有警示" "WARN: rollback restored the DB but these newly adopted children may still have live panes: new-kid (id-new-kid)" "$SWAP_LOG"
check_eq "binary 照常還原" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped
rc=$(run_capture)
check_eq "forced rollback 完成（rc=7）" "7" "$rc"
check_no "rollback 時 helper 已定義" "rollback_new_children: command not found" "$ROOT/swap.out"
check_no "rollback 不會因缺 helper 遺漏 child 對帳" "could not determine whether newly adopted children" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped
: > "$AGM_DIR/kills.log"
kill() {
  echo "kill $*" >> "$AGM_DIR/kills.log"
  if [ "$1" = -0 ]; then
    [ "$(grep -c '^kill -TERM' "$AGM_DIR/kills.log")" -ge 2 ] && ! grep -q '^kill -KILL' "$AGM_DIR/kills.log" && return 0
    return 1
  fi
  return 0
}
export -f kill
rc=$(run_capture)
unset -f kill
check_eq "daemon 裝死的 rollback 仍完成（rc=7）" "7" "$rc"
check "rollback 停不掉新 daemon 時補 KILL" "^kill -KILL" "$AGM_DIR/kills.log"
check_eq "只補一次 KILL（換版主線那次 daemon 正常退出）" "1" "$(grep -c '^kill -KILL' "$AGM_DIR/kills.log")"
check_eq "KILL 之後 binary 才還原" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
: > "$AGM_DIR/kills.log"
kill() {
  echo "kill $*" >> "$AGM_DIR/kills.log"
  [ "$1" = -0 ] && return 0
  return 0
}
export -f kill
rc=$(run_capture)
unset -f kill
check_eq "KILL 後仍存活就以 rc=11 中止" "11" "$rc"
check_eq "KILL 後仍存活時正式 binary 不動" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check_eq "KILL 後仍存活時不啟動另一顆 daemon" "0" "$(wc -l < "$AGM_DIR/starts.log" | tr -d ' ')"
check "KILL 後仍存活時明確記錄拒絕換檔" "daemon is still alive after SIGKILL" "$SWAP_LOG"
teardown

setup 10 10
export STUB_NO_PID=1
rc=$(run_capture)
check_eq "舊 daemon pid 找不到就以 rc=11 中止" "11" "$rc"
check_eq "舊 daemon pid 找不到時正式 binary 不動" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check_eq "舊 daemon pid 找不到時不啟動另一顆 daemon" "0" "$(wc -l < "$AGM_DIR/starts.log" | tr -d ' ')"
check "舊 daemon pid 找不到時記錄拒絕換檔" "could not identify the running daemon pid" "$SWAP_LOG"
teardown

setup 10 10
export STUB_PID=$'99999\n99998'
rc=$(run_capture)
check_eq "有多個 matching daemon pid 就以 rc=11 中止" "11" "$rc"
check_eq "有多個 daemon pid 時正式 binary 不動" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check_eq "有多個 daemon pid 時不啟動另一顆 daemon" "0" "$(wc -l < "$AGM_DIR/starts.log" | tr -d ' ')"
check "多個 daemon pid 時記錄拒絕換檔" "found 2 matching daemon processes" "$SWAP_LOG"
teardown

ps_row() { printf '%s %s Sat Dec 26 14:46:2%s 2026 %s' "$1" "$2" "$3" "/opt/agents-managerd-go"; }

record_kills() {
  : > "$AGM_DIR/kills.log"
  kill() {
    echo "kill $*" >> "$AGM_DIR/kills.log"
    [ "$1" != -0 ]
  }
  export -f kill
}

setup 10 10
export STUB_PID_FIRST=$'99998\n99999' STUB_PID_FIRST_LOOKS=2
record_kills
rc=$(run_capture)
unset -f kill
check_eq "短命的第二個 pid（ps 已查不到）：再看幾次後照常換版" "0" "$rc"
check "短命的第二個 pid：停的是真 daemon" "^kill -TERM 99999$" "$AGM_DIR/kills.log"
check_no "短命的第二個 pid：不會送訊號給它" "99998" "$AGM_DIR/kills.log"
check_no "短命的第二個 pid：沒有中止" "matching daemon process" "$SWAP_LOG"
teardown

setup 10 10
export STUB_PID=$'99998\n99999'
STUB_PS_ROWS="$(ps_row 99999 1 0)
$(ps_row 99998 99999 5)"
export STUB_PS_ROWS
record_kills
rc=$(run_capture)
unset -f kill
check_eq "一直都在的子行程排在前面：照常換版" "0" "$rc"
check "一直都在的子行程：停的是父行程" "^kill -TERM 99999$" "$AGM_DIR/kills.log"
check_no "一直都在的子行程：不會送訊號給它" "99998" "$AGM_DIR/kills.log"
check "一直都在的子行程：new pid 是父行程" "new pid 99999 " "$SWAP_LOG"
teardown

setup 10 10
bash -c 'sleep 300 & echo $! > "$1"; wait' _ "$ROOT/child.pid" &
REAL_PARENT=$!
while [ ! -s "$ROOT/child.pid" ]; do sleep 0.1; done
REAL_CHILD=$(cat "$ROOT/child.pid")
export STUB_PID="$REAL_CHILD
$REAL_PARENT"
record_kills
rc=$(run_capture)
unset -f kill
kill "$REAL_CHILD" "$REAL_PARENT" 2>/dev/null
wait "$REAL_PARENT" 2>/dev/null
check_eq "真行程與真 ps：認得出父子，照常換版" "0" "$rc"
check "真行程與真 ps：停的是父行程" "^kill -TERM $REAL_PARENT$" "$AGM_DIR/kills.log"
check_no "真行程與真 ps：不會送訊號給子行程" " $REAL_CHILD$" "$AGM_DIR/kills.log"
teardown

setup 10 10
export STUB_PID=$'99998\n99999'
STUB_PS_ROWS="$(ps_row 99999 1 0) --token top-secret
$(ps_row 99998 1 5)"
export STUB_PS_ROWS
record_kills
rc=$(run_capture)
unset -f kill
check_eq "兩顆不相干的 daemon：rc=11" "11" "$rc"
check "兩顆不相干的 daemon：記下第一顆" "matching daemon process: pid=99999 ppid=1 start=Sat Dec 26 14:46:20 2026 program=/opt/agents-managerd-go$" "$SWAP_LOG"
check "兩顆不相干的 daemon：記下第二顆" "matching daemon process: pid=99998 ppid=1 start=Sat Dec 26 14:46:25 2026 program=/opt/agents-managerd-go$" "$SWAP_LOG"
check_no "兩顆不相干的 daemon：log 不帶參數" "top-secret" "$SWAP_LOG"
check_eq "兩顆不相干的 daemon：沒有送任何訊號" "0" "$(grep -c 'TERM\|KILL' "$AGM_DIR/kills.log")"
teardown

for custom_bin in "" /opt/custom/agents-managerd-go; do
  setup 10 10
  [ -z "$custom_bin" ] || cp "$AGM_REPO/target/release/agents-managerd-go" "$ROOT/custom-go"
  go_bin="${custom_bin:+$ROOT/custom-go}"
  hook_bin="${go_bin:-$AGM_REPO/target/release/agents-managerd-go}"
  export STUB_CMDLINES="99997 $hook_bin hook claude --bot b --port 7788 --data-dir /d
99998 $hook_bin statusline --bot b --port 7788 --data-dir /d
99999 ${go_bin:-./target/release/agents-managerd-go} --live"
  record_kills
  rc=$([ -z "$go_bin" ] || export AM_GO_BIN="$go_bin"; run_capture)
  unset -f kill
  check_eq "bot 的 hook／statusline 一直在跑（AM_GO_BIN=${custom_bin:-未設}）：照常換版" "0" "$rc"
  check "hook／statusline 在跑：停的是 daemon" "^kill -TERM 99999$" "$AGM_DIR/kills.log"
  check_no "hook／statusline 在跑：不會送訊號給它們" "9999[78]" "$AGM_DIR/kills.log"
  teardown
done

for daemon_args in "" " serve" " serve --config /c/config.toml" " --live --port 7788"; do
  setup 10 10
  export STUB_CMDLINES="99998 $AGM_REPO/target/release/agents-managerd-go$daemon_args
99999 ./target/release/agents-managerd-go --live"
  rc=$(run_capture)
  check_eq "第二顆 daemon（參數「${daemon_args}」）仍然中止" "11" "$rc"
  check "第二顆 daemon（參數「${daemon_args}」）有記下來" "found 2 matching daemon processes" "$SWAP_LOG"
  teardown
done

setup 10 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_PID_AFTER_START=$'99997\n99998'
STUB_PS_ROWS="$(ps_row 99998 1 0)
$(ps_row 99997 99998 5)"
export STUB_PS_ROWS
record_kills
rc=$(run_capture)
unset -f kill
check_eq "rollback 時有子行程：照常回滾（rc=7）" "7" "$rc"
check "rollback 時有子行程：停的是父行程" "^kill -TERM 99998$" "$AGM_DIR/kills.log"
check_no "rollback 時有子行程：不會送訊號給它" "99997" "$AGM_DIR/kills.log"
check_eq "rollback 時有子行程：舊 binary 已還原" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_MUTATE_DB=1
: > "$AGM_DIR/kills.log"
kill() {
  echo "kill $*" >> "$AGM_DIR/kills.log"
  if [ "$1" = -0 ]; then
    [ "$(grep -c '^kill -TERM' "$AGM_DIR/kills.log")" -ge 2 ] && return 0
    return 1
  fi
  return 0
}
export -f kill
rc=$(run_capture)
unset -f kill
check_eq "rollback KILL 後仍存活就以 rc=11 停手" "11" "$rc"
check "rollback KILL 後仍存活時新版 binary 留在原位" "new-binary" "$AGM_REPO/target/release/agents-managerd-go"
check_eq "rollback KILL 後仍存活時新版 DB 不被還原" "mutated-by-new-binary" "$(cat "$DAEMON_DB")"
check_no "rollback KILL 後仍存活時不進行 DB restore" "db restored from" "$SWAP_LOG"
teardown

setup 10 10
export STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped STUB_MUTATE_DB=1 STUB_PID_AFTER_START=$'99998\n99997'
rc=$(run_capture)
check_eq "rollback 發現多顆 daemon 就以 rc=11 停手" "11" "$rc"
check_eq "rollback 多顆 daemon 時正式 binary 不還原" "$(shasum -a 256 "$CHECKOUT/target/release/agents-managerd-go" | awk '{print $1}')" "$(shasum -a 256 "$AGM_REPO/target/release/agents-managerd-go" | awk '{print $1}')"
check_eq "rollback 多顆 daemon 時新版 DB 不被還原" "mutated-by-new-binary" "$(cat "$DAEMON_DB")"
check_no "rollback 多顆 daemon 時不進行 DB restore" "db restored from" "$SWAP_LOG"
check "rollback 多顆 daemon 時記下每一顆" "matching daemon process: pid=99997 " "$SWAP_LOG"
teardown

setup 11 10
export AGM_OPS_PLATFORM=linux STUB_SUPERVISOR_BEFORE=idle STUB_SUPERVISOR=stopped
rc=$(run)
check_eq "Linux 往前修 rc=6" "6" "$rc"
check "第一次啟動 unit -1" "--unit=am-daemon-swap-[0-9]*-1 " "$AGM_DIR/systemd-run.log"
check "往前修那次換成 unit -2" "--unit=am-daemon-swap-[0-9]*-2 " "$AGM_DIR/systemd-run.log"
teardown

setup 10 10
export AGM_OPS_PLATFORM=linux
rc=$(run)
check_eq "Linux 上順利換版 rc=0" "0" "$rc"
check "Linux 走 systemd-run --user 的 transient unit" "^--user --collect --unit=am-daemon-swap-[0-9]*-1 -p Type=forking -p KillMode=process -- /" "$AGM_DIR/systemd-run.log"
check "啟動器用絕對路徑（transient unit 的 cwd 是 HOME）" " $HERE/daemon-start.py --engine go --data-dir $AM_DATA $AGM_REPO $DAEMON_LOG\$" "$AGM_DIR/systemd-run.log"
check_eq "Linux 上完全沒叫 launchctl" "" "$(cat "$AGM_DIR/launchctl.log")"
check "有換上新 binary" "new-binary" "$AGM_DIR/started-binary.log"
teardown

setup 10 10
export AGM_OPS_PLATFORM=linux STUB_SYSTEMD_RUN_RC=1 STUB_SESSION_OK=""
rc=$( unset XDG_RUNTIME_DIR; run )
check "沒有 XDG_RUNTIME_DIR 時補成 /run/user/<uid>" "^XDG_RUNTIME_DIR=/run/user/$(id -u)\$" "$AGM_DIR/systemd-run.env"
check "systemd-run 失敗有留 log" "WARN: systemd-run rc=1" "$SWAP_LOG"
check_eq "起不來就照舊回滾（rc=7）" "7" "$rc"
teardown

for case_ in "other:0000000000000000000000000000000000000000" "dirty:DIRTY" "unknown:unknown" "old:NONE"; do
  name=${case_%%:*}; val=${case_#*:}
  setup 10 10
  case "$val" in
    DIRTY) export STUB_BIN_VERSION_SHA="${SHA}-dirty" ;;
    NONE)  export STUB_BIN_VERSION_SHA="" ;;
    *)     export STUB_BIN_VERSION_SHA="$val" ;;
  esac
  rc=$(run)
  check_eq "新 binary 的 sha 不對（${name}）→ rc=10" "10" "$rc"
  check "log 講明 binary 內嵌的 sha 對不上" "內嵌" "$SWAP_LOG"
  check_no "沒有去拿窗口" "lease acquire restart" "$AGM_DIR/calls.log"
  check_file "沒有啟動任何東西" no "$AGM_DIR/started"
  check_eq "線上 binary 沒動" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
  check_file "沒有寫 .built" no "$AGM_DIR/daemon-update.built"
  teardown
done

setup 10 10
PREFIX_SHA=$(printf '%s' "$SHA" | cut -c1-7)
rc=$(run "" "$PREFIX_SHA")
check_eq "只給 7 碼前綴就拒絕（rc=10）" "10" "$rc"
check_no "短前綴沒有去拿窗口" "lease acquire restart" "$AGM_DIR/calls.log"
check_file "短前綴沒有啟動任何東西" no "$AGM_DIR/started"
check_eq "短前綴沒有換正式 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_BIN_VERSION_SHA="$SHA"
rc=$(run)
check_eq "binary 的 sha 對上 → 照常換版（rc=0）" "0" "$rc"
check "log 記下驗過的 sha" "binary sha ok" "$SWAP_LOG"
teardown

setup 10 10
export STUB_BIN_VERSION_SHA="${SHA}f"
rc=$(run)
check_eq "binary sha 後面多一碼要拒絕（rc=10）" "10" "$rc"
check_no "binary sha 多一碼沒有去拿窗口" "lease acquire restart" "$AGM_DIR/calls.log"
check_eq "binary sha 多一碼沒有換正式 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
teardown

setup 10 10
export STUB_DAEMON_SHA="1111111111111111111111111111111111111111"
rc=$(run)
check_eq "新 daemon 回報的 sha 不是核准的 → 回滾（rc=7）" "7" "$rc"
check "log 講明是 sha 複核失敗" "回報的 sha" "$SWAP_LOG"
teardown

setup 10 10
export STUB_DAEMON_SHA="${SHA}f"
rc=$(run)
check_eq "daemon 回報的 sha 多一碼要 rollback（rc=7）" "7" "$rc"
check_eq "daemon 回報多一碼後還原舊 binary" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check "daemon 回報多一碼講明 sha 不符" "回報的 sha" "$SWAP_LOG"
teardown

setup 10 10
export STUB_DAEMON_DIRTY=true
rc=$(run)
check_eq "新 daemon 說自己是髒樹建的 → 回滾（rc=7）" "7" "$rc"
unset STUB_DAEMON_DIRTY
teardown

setup_go_bin() {
  mkdir -p "$CHECKOUT/godaemon/internal/schemaguard"
  printf 'package schemaguard\nconst PinnedVersion int64 = %s\n' "$1" > "$CHECKOUT/godaemon/internal/schemaguard/pinned_gen.go"
  { echo '#!/bin/sh'
    echo '[ "$1" = --version ] && printf "agents-managerd-go go1.27.4 %s\n" "$STUB_BIN_VERSION_SHA"; exit 0'
    echo 'new-go-binary'; } > "$CHECKOUT/target/release/agents-managerd-go"
  chmod +x "$CHECKOUT/target/release/agents-managerd-go"
}

setup 10 10
export AGM_OPS_PLATFORM=linux
setup_go_bin 10
rc=$( (sleep() { :; }; export -f sleep; bash "$SCRIPT" --sha "$SHA" --old "$OLD" --old-hash "$OLDHASH" --owner bot-me --checkout "$CHECKOUT" --engine go >/dev/null 2>&1 ); echo $? )
check_eq "Go 換版（--engine go）成功 rc=0" "0" "$rc"
check_file "Go 換版不寫 daemon.engine（預設即 go）" no "$AM_DATA/daemon.engine"
check "systemd-run 帶 --engine go" " $HERE/daemon-start.py --engine go --data-dir $AM_DATA $AGM_REPO $DAEMON_LOG\$" "$AGM_DIR/systemd-run.log"
check "有安裝並啟動 agents-managerd-go" "new-go-binary" "$AGM_DIR/started-binary.log"
check_eq "換版保留原本的舊 Go binary 以供退回" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go.bak-$OLD")"
teardown

setup 10 9
export AGM_OPS_PLATFORM=linux
setup_go_bin 10
rc=$( (sleep() { :; }; export -f sleep; bash "$SCRIPT" --sha "$SHA" --old "$OLD" --old-hash "$OLDHASH" --owner bot-me --checkout "$CHECKOUT" --engine go >/dev/null 2>&1 ); echo $? )
check_eq "DB 落後 pinned schema：新 daemon 自行升版後換版成功 rc=0" "0" "$rc"
check "log 講明 DB 較舊、備份驗證後由新 daemon 升級" "換版前備份會先過驗證，新 daemon 啟動時自行升到 10" "$SWAP_LOG"
check "log 驗過備份版本是舊版" "db backup .*user_version=9" "$SWAP_LOG"
check "換版後 user_version 已升到 10" "user_version=10 (expected 10)" "$SWAP_LOG"
check_file "升版換版不建 daemon.engine（預設即 go）" no "$AM_DATA/daemon.engine"
check "有換上新 agents-managerd-go" "new-go-binary" "$AGM_DIR/started-binary.log"
teardown

setup 10 10
export AGM_OPS_PLATFORM=linux STUB_DAEMON_DIRTY=true
setup_go_bin 10
rc=$( (sleep() { :; }; export -f sleep; bash "$SCRIPT" --sha "$SHA" --old "$OLD" --old-hash "$OLDHASH" --owner bot-me --checkout "$CHECKOUT" --engine go >/dev/null 2>&1 ); echo $? )
check_eq "換版後驗證失敗 → 自動回滾回舊 Go build（rc=7）" "7" "$rc"
check_file "回滾後清除原本不存在的 daemon.engine" no "$AM_DATA/daemon.engine"
check_eq "回滾後舊 Go binary 完整還原" "old-binary" "$(cat "$AGM_REPO/target/release/agents-managerd-go")"
check "回滾後改回啟動 Go" " $HERE/daemon-start.py --engine go" "$AGM_DIR/systemd-run.log"
teardown

setup 10 10
SWAP_PORT=7788
guard_fake_install "$AGM_REPO/target/release/agents-managerd-go" "$ROOT/fakeserve"
export OLDHASH=$(shasum -a 256 "$AGM_REPO/target/release/agents-managerd-go" | cut -c1-16)
mkdir -p "$AM_DATA" "$AGM_DIR"
printf 'rust\n' > "$AM_DATA/daemon.engine"
printf 'built-before\n' > "$AGM_DIR/daemon-update.built"
cp -p "$AGM_REPO/target/release/agents-managerd-go" "$ROOT/before.bin"
cp -p "$AM_DATA/daemon.engine" "$ROOT/before.engine"
cp -p "$AGM_DIR/daemon-update.built" "$ROOT/before.built"
SWAP_MARKS="$ROOT/fake-marks.log"
if guard_fake_start "$AGM_REPO/target/release/agents-managerd-go" "$ROOT/fakeserve" "$AM_DATA" "$SWAP_PORT" "$SWAP_MARKS"; then
  SWAP_FAKE_PID="$GUARD_FAKE_PID"
  unset AM_PORT_SWAP
  export STUB_PID="$SWAP_FAKE_PID"
  rc=$( (sleep() { :; }; export -f sleep; bash "$REAL_HERE/daemon-swap.sh" --sha "$SHA" --old "$OLD" --old-hash "$OLDHASH" --owner bot-me --checkout "$CHECKOUT" >"$ROOT/swap.out" 2>&1); echo $? )
  check_eq "真的守門時換版被擋下（rc 非 0）" "yes" "$([ "$rc" -ne 0 ] && echo yes || echo "no:$rc")"
  check "守門訊息寫進換版輸出" "daemon-guard: 拒絕停" "$ROOT/swap.out"
  check_file "假 daemon 沒有收到任何 signal" no "$SWAP_MARKS"
  if cmp -s "$ROOT/before.bin" "$AGM_REPO/target/release/agents-managerd-go"; then
    echo "ok   - 守門拒絕時執行檔逐位元組不變"; PASS=$((PASS + 1))
  else
    echo "FAIL - 守門拒絕時執行檔被改動"; FAIL=$((FAIL + 1))
  fi
  if cmp -s "$ROOT/before.engine" "$AM_DATA/daemon.engine"; then
    echo "ok   - 守門拒絕時選擇檔逐位元組不變"; PASS=$((PASS + 1))
  else
    echo "FAIL - 守門拒絕時選擇檔被改動"; FAIL=$((FAIL + 1))
  fi
  if cmp -s "$ROOT/before.built" "$AGM_DIR/daemon-update.built"; then
    echo "ok   - 守門拒絕時 .built 標記逐位元組不變"; PASS=$((PASS + 1))
  else
    echo "FAIL - 守門拒絕時 .built 標記被改動"; FAIL=$((FAIL + 1))
  fi
  if kill -0 "$SWAP_FAKE_PID" 2>/dev/null; then
    echo "ok   - 假 daemon 仍活著"; PASS=$((PASS + 1))
  else
    echo "FAIL - 假 daemon 被換版殺掉了"; FAIL=$((FAIL + 1))
  fi
  kill -KILL "$SWAP_FAKE_PID" 2>/dev/null || true
else
  echo "FAIL - 換版守門測試的假 daemon 沒起來"; FAIL=$((FAIL + 1))
fi
teardown

unbalanced=$(cd "$REAL_HERE" && awk 'FNR == 1 { if (open) print file ":" last; open = 0; file = FILENAME }
                  /^ *setup( |$|;)/ { if (open) print file ":" last; open = 1; last = FNR }
                  /^ *teardown( *$|;| *#)|; *teardown *$/ { open = 0 }' daemon-swap_test.sh daemon-swap-probe_test.sh daemon-swap-roster_test.sh | tr '\n' ' ')
check_eq "每個 setup 都有 teardown（沒收的 setup 行號）" "" "$unbalanced"

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
