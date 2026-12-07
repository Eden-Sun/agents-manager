set -u
trap '' HUP PIPE
root=@ROOT@; hash=@HASH@; job=@JOB@; token=@TOKEN@
max=@MAX@; jobs=@JOBS@; swait=@SWAIT@; qwait=@QWAIT@; pool=@POOL@; try=@TRY@; maxload=@MAXLOAD@
maxkb=@MAXKB@; lowpct=@LOWPCT@
if ! command -v flock >/dev/null 2>&1 || [ ! -r /proc/self/stat ]; then
  echo 'agents-manager: remote Cargo 的遠端要有 flock（util-linux）與 /proc（Linux）' >&2; exit 2
fi
mkdir -p "$root" && cd "$root" && root=$(pwd -P) || exit 2
# 名額數 0＝依這台的核數與 RAM 算（算式與理由見 helper 的 `Admission::max`）。
if [ "$max" -eq 0 ]; then
  cpu=$(getconf _NPROCESSORS_ONLN 2>/dev/null); case "$cpu" in ''|*[!0-9]*) cpu=1 ;; esac
  mem=$(awk '/^MemTotal:/ { print $2 }' /proc/meminfo 2>/dev/null); case "$mem" in ''|*[!0-9]*) mem=0 ;; esac
  max=$((cpu * 3 / jobs)); b=$(((mem - @RESERVE_KB@) / @PER_JOB_KB@))
  [ "$b" -lt "$max" ] && max=$b
  [ "$max" -ge 1 ] || max=1
fi
# 共用 target 池的份數（#1956）：0＝跟名額數一樣。
[ "$pool" -ge 1 ] || pool=$max
# `$$` 只做行程簿記（自己的 process group 不能被收、`/proc/$$/fd`）；租約身份是本機給的 $token，PID 會被回收重用。
me=$(ps -o pgid= -p $$ | tr -d ' ')
# 只碰自己命名規則的目錄：remote_root 設錯（例如設成家目錄）也不會去刪別人的東西。
ours() {
  r=${1#"$root"/}
  [ "$r" != "$1" ] || return 1
  case "$r" in */*/*) return 1 ;; */*) ;; *) return 1 ;; esac
  case "${r%/*}" in @HEX16@) ;; *) return 1 ;; esac
  x=${r#*/}
  case "$x" in
    shared) return 0 ;;
    shared-*) x=${x#shared-}; case "$x" in ''|*[!0-9]*) return 1 ;; esac; return 0 ;;
    job-*) x=${x#job-}; case "$x" in ''|*[!0-9-]*) return 1 ;; esac; return 0 ;;
  esac
  case "$x" in ''|*[!0-9]*) return 1 ;; esac
  return 0
}
cwds() { for p in /proc/[0-9]*; do readlink "$p/cwd"; done 2>/dev/null | sed 's|$|/|'; }
# 鎖檔在 open 與 flock 之間被回收刪掉的話，鎖到的是一個沒有名字的 inode：要確認路徑還指著自己鎖的那個。
same() { a=$(stat -L -c %d:%i "$1" 2>/dev/null) && [ -n "$a" ] && [ "$a" = "$(stat -L -c %d:%i "/proc/$$/fd/$2" 2>/dev/null)" ]; }
inventory() {
  C=$(cwds); now=$(date +%s)
  for d in "$root"/*/*; do
    [ -d "$d" ] && [ ! -L "$d" ] && [ "$d" != "$1" ] && ours "$d" || continue
    t=$(stat -c %Z "$d" 2>/dev/null) || continue
    k=0; b=0
    if [ -e "$d.lock" ]; then
      m=$(stat -c %Y "$d.lock" 2>/dev/null) && [ "$m" -gt "$t" ] && t=$m
      flock -n "$d.lock" true || k=1
    fi
    printf '%s\n' "$C" | grep -qF "$d/" && b=1
    printf 'D\t%s\t%s\t%s\t%s\n' "$d" "$k" "$b" "$((now - t))"
  done
  df -Pk "$root" | awk 'NR == 2 { printf "F\t%s\t%s\n", $4, $2 }'
}
gc_rm() {
  [ "$1" != "$2" ] && ours "$1" && [ -d "$1" ] && [ ! -L "$1" ] || return 0
  { flock -n 9 && same "$1.lock" 9 && ! cwds | grep -qF "$1/" && rm -rf "$1" && rm -f "$1.owner" "$1".pgid-* "$1.lock" "$1.source-manifest" "$1".source-manifest.tmp-*; } 9>>"$1.lock"
  rmdir "${1%/*}" 2>/dev/null
  return 0
}
kb() { du -sk "$1" 2>/dev/null | awk '{ s = $1 } END { print s + 0 }'; }
low_disk() { [ "$lowpct" -gt 0 ] && df -Pk "$root" | awk -v p="$lowpct" 'NR == 2 { exit !($2 > 0 && $4 * 100 < $2 * p) }'; }
trim() {
  tt="$1/target"
  [ -d "$tt" ] && [ ! -L "$tt" ] || return 0
  tb=$(kb "$tt"); tw=
  if [ "$2" = 1 ]; then
    for tp in "$tt"/* "$tt"/*/*; do
      [ -d "$tp/.fingerprint" ] && [ ! -L "$tp" ] || continue
      case "${tp##*/}" in debug|release) continue ;; esac
      rm -rf "$tp"; tw="磁碟剩不到 $lowpct%：刪自訂 profile"
    done
  fi
  if [ "$maxkb" -gt 0 ] && [ "$(kb "$tt")" -gt "$maxkb" ]; then
    rm -rf "$tt"/*/incremental "$tt"/*/*/incremental
    tw="${tw:+$tw；}超過上限 $((maxkb / 1024))M：刪 incremental"
    if [ "$(kb "$tt")" -gt "$maxkb" ]; then rm -rf "$tt"; tw="$tw；仍超過：刪整個 target"; fi
  fi
  [ -z "$tw" ] || echo "agents-manager: 修剪共用 target ${1#"$root"/}：$((tb / 1024))M → $(($(kb "$tt") / 1024))M（$tw）" >&2
  return 0
}
trim_idle() {
  for c in "$root"/*/shared "$root"/*/shared-*; do
    [ "$c" != "$1" ] && [ -d "$c" ] && [ ! -L "$c" ] && ours "$c" || continue
    { flock -n 9 && same "$c.lock" 9 && trim "$c" 1; } 9>>"$c.lock"
  done
  return 0
}
reap() {
  f="$1.pgid-$token"
  [ -s "$f" ] || return 0
  g=$(cat "$f"); rm -f "$f"
  case "$g" in ''|*[!0-9]*) return 0 ;; esac
  [ "$g" -gt 1 ] && [ "$g" != "$me" ] || return 0
  kill -TERM -"$g" 2>/dev/null || return 0
  i=0
  while kill -0 -"$g" 2>/dev/null; do
    i=$((i + 1)); [ $i -ge 50 ] && { kill -KILL -"$g" 2>/dev/null; break; }; sleep 0.1
  done
  i=0
  while kill -0 -"$g" 2>/dev/null && [ $i -lt 50 ]; do i=$((i + 1)); sleep 0.1; done
}
# 離開了 process group 的殘留（自己 `setsid` 的測試輔助行程之類，`reap` 追不到）：還把 cwd 放在這個目錄裡的一併收掉（issue #201）。
# 這個目錄是這次租約獨佔的（flock），裡面的行程不是這次的就是上一代留下的孤兒；自己（cwd 在 $root）不會被打到。
sweep() {
  for p in /proc/[0-9]*; do
    c=$(readlink "$p/cwd" 2>/dev/null) || continue
    case "$c/" in "$1"/*) kill -KILL "${p#/proc/}" 2>/dev/null ;; esac
  done
}
# 排隊中每秒問一次本機那端還在不在（順便當作這一秒的等待）；不在了就不再佔著 shared 的鎖空等。
# helper 被砍、Ctrl-C、網路斷時，遠端 sshd 會關掉守門的 stdin，stdout 卻照樣寫得進去（2026-09-19 實測）——所以看 stdin：
# 讀到 EOF＝斷了。helper 交握之前不寫 stdin，這裡讀不到東西、也不會吃掉資料：讀了一秒還在等＝還活著。
# 另外對 stdout 打一行心跳（`Q`），寫不出去也算斷了。沒有 `timeout` 的機器只剩心跳這條，等待改用 sleep。
has_timeout=$(command -v timeout)
alive() {
  printf 'Q\n' 2>/dev/null || return 1
  if [ -n "$has_timeout" ]; then
    timeout 1 dd bs=1 count=1 >/dev/null 2>&1
    [ $? -eq 124 ]
  else
    sleep 1
  fi
}
# 目錄的鎖（fd 8）：拿不到就每秒再試，最多等 $1 秒（0＝不等），還是拿不到回 75。
lock_dir() {
  flock -n 8 && return 0
  [ "$1" -gt 0 ] || return 75
  echo "agents-manager: 這棵 worktree 的共用遠端 target 正被另一次呼叫使用，等它用完（最多 $1 秒；增量編譯比冷編譯划算）…" >&2
  h0=$(date +%s)
  while :; do
    alive || return 73
    if flock -n 8; then
      hw=$(($(date +%s) - h0)); [ "$hw" -eq 0 ] || echo "agents-manager: 等了 $hw 秒拿到共用遠端 target" >&2
      return 0
    fi
    [ $(($(date +%s) - h0)) -lt "$1" ] || return 75
  done
}
# 遠端名額（issue #104）：`$root/.slots/<n>` 的 flock，fd 7，拿著直到守門結束（怎麼死都會放）。
# 同一個 remote_root 不分 worktree 最多 $max 個；全滿就每秒再試，排超過 $qwait 秒回 74。
slot=0
take_slot() {
  # 試用輪已經先拿到名額（才播種）：hold 不再拿第二次。
  [ "$slot" -eq 0 ] || return 0
  mkdir -p "$root/.slots" || return 2
  q0=$(date +%s); said=
  while :; do
    i=1
    while [ "$i" -le "$max" ]; do
      exec 7>>"$root/.slots/$i"
      if flock -n 7; then
        slot=$i
        qw=${q0:+$(($(date +%s) - q0))}
        qw=${qw:-0}
        [ -z "$said" ] || echo "agents-manager: 排到遠端名額 $i/$max（等了 $(($(date +%s) - q0)) 秒）" >&2
        return 0
      fi
      exec 7>&-
      i=$((i + 1))
    done
    # `-le` 不是 `-lt`（issue #486）：`date +%s` truncate 到整秒，`now - q0` 會比真實經過的時間**多算最多 1 秒**
    # （`q0` 落在某一秒的最後 10ms 時，真的過了 1.01 秒就已經算成 2）。用 `-lt` 的話 `qwait=2` 實際只等了約 1 秒。
    # 改成等到「算出來的秒數**超過** qwait」才放棄：truncate 的誤差只會讓它多等，不會少等（最多多等 1 秒）。
    [ "$try" = 0 ] || return 74
    [ $(($(date +%s) - q0)) -le "$qwait" ] || return 74
    [ -n "$said" ] || { echo "agents-manager: 遠端同時編譯已滿（$max 個，[build.remote] max_concurrent），排隊等名額（最多 $qwait 秒）…" >&2; said=1; }
    alive || return 73
  done
}
# 目錄先、名額後：等 shared 的人不佔名額；拿著名額的人不會再等任何鎖（順序一致，不會互等）。
hold() {
  lock_dir "$2" || return $?
  same "$1.lock" 8 || return 76
  lo=0; low_disk && lo=1
  case "${1##*/}" in shared|shared-*) trim "$1" "$lo" ;; esac
  [ "$lo" = 0 ] || trim_idle "$1"
  take_slot || return $?
  # 不再排隊了：撤掉排隊號碼牌（`.queue/<token>`，挑主機時數人頭用）。
  exec 6>&-; rm -f "$qf"
  mkdir -p "$1" && touch "$1.lock" && printf '%s\n' "$token" > "$1.owner" || return 2
  printf 'ROOT\t%s\nDIR\t%s\t%s\nSLOT\t%s\t%s\n' "$root" "$1" "$token" "$slot" "$max"
  inventory "$1"
  case "${1##*/}" in shared|shared-*) out=shared ;; *) out=isolated ;; esac
  printf 'OUTCOME\t%s\t%s\t%s\n' "$out" "${hw:-}" "${qw:-}"
  echo END
  # 本機隨時可能已經斷線：之後再寫 stdout/stderr 會 EPIPE，清理不能因此半途而廢。
  exec >/dev/null 2>&1
  while read -r op p; do [ "$op" = rm ] && gc_rm "$p" "$1"; done
  # 先撤 owner 再收 pgid：晚到的 run 若通過了 owner 檢查，它的 pgid 一定已經寫好了。
  rm -f "$1.owner"
  reap "$1"
  sweep "$1"
  rm -f "$1".pgid-*
  case "${1##*/}" in shared|shared-*) keep=1 ;; *) keep= ;; esac
  if [ -n "$keep" ]; then touch "$1.lock"; else rm -rf "$1"; rm -f "$1.lock" "$1.source-manifest" "$1".source-manifest.tmp-*; fi
  return 0
}
queue_full() {
  # 印**量到的**秒數，不是設定值（issue #486）：log 自報「等了 2 秒」而外面量到 1.04 秒，
  # 比慢一秒難查得多。`q0` 還沒設過（沒排隊就走到這裡）時退回設定值。
  waited=${q0:+$(($(date +%s) - q0))}
  printf 'OUTCOME\tqueue_full\t%s\t%s\n' "${hw:-}" "${waited:-}"
  echo "agents-manager: 等遠端名額等了 ${waited:-$qwait} 秒還是全滿（$max 個），這次改在本機排隊" >&2
  exit 75
}
# 共用 target 池（#1956）：`shared`、`shared-2` … `shared-$max`，一份一把鎖、各自增量；池的大小＝名額數，
# 所以「池全忙」就是「名額全滿」，在那之前不會有人等。
member() { if [ "$1" -le 1 ]; then printf '%s/%s/shared' "$root" "$hash"; else printf '%s/%s/shared-%s' "$root" "$hash" "$1"; fi; }
try_pool() {
  i=1
  while [ "$i" -le "$pool" ]; do
    d=$(member "$i")
    exec 8>>"$d.lock"
    flock -n 8 && return 0
    exec 8>&-
    i=$((i + 1))
  done
  return 1
}
# 拿池裡一份的鎖（fd 8，拿到的那份在 $d）：都忙就每秒輪詢**每一份**，任何一份空出來就拿；最多等 $1 秒，還是沒有回 75。
lock_pool() {
  if try_pool; then hw=${hw:-0}; return 0; fi
  [ "$1" -gt 0 ] || return 75
  echo "agents-manager: 這個 repo 的共用遠端 target（$pool 份）都在用，等任何一份空出來（最多 $1 秒；增量編譯比冷編譯划算）…" >&2
  h0=$(date +%s)
  while :; do
    alive || return 73
    if try_pool; then
      this_hw=$(($(date +%s) - h0))
      hw=$((${hw:-0} + this_hw))
      [ "$this_hw" -eq 0 ] || echo "agents-manager: 等了 $this_hw 秒拿到共用遠端 target（${d##*/}）" >&2
      return 0
    fi
    if [ $(($(date +%s) - h0)) -ge "$1" ]; then
      this_hw=$(($(date +%s) - h0))
      hw=$((${hw:-0} + this_hw))
      return 75
    fi
  done
}
# 第一次用到池裡的某一份（目錄還不存在）：從另一份複製，不冷編。先挑沒人持鎖的（一致的快照，拷的時候拿著它的鎖），
# 都在用才從最近用過的那份拷。各 profile 的 `.fingerprint/` 先拷、其餘後拷且不覆蓋：拷到的指紋不會比產物新
# （舊指紋＝多重編一次，不會把舊產物誤判成新鮮）。拷進 `<份>.seed` 再 rename，半途死掉不會留下一份殘缺的。
seed() {
  [ -e "$1" ] && return 0
  src=; busy_src=; best=-1; i=1
  while [ "$i" -le "$pool" ]; do
    c=$(member "$i"); i=$((i + 1))
    [ "$c" != "$1" ] && [ -d "$c/target" ] && [ ! -L "$c" ] || continue
    exec 5>>"$c.lock"
    if flock -n 5; then src=$c; break; fi
    exec 5>&-
    m=$(stat -c %Y "$c.lock" 2>/dev/null) || m=0
    [ "$m" -gt "$best" ] && { best=$m; busy_src=$c; }
  done
  [ -n "$src" ] || src=$busy_src
  [ -n "$src" ] || return 0
  echo "agents-manager: 第一次用 ${1##*/}：從 ${src##*/} 複製共用 target 再增量編（不冷編）…" >&2
  t0=$(date +%s); tmp="$1.seed"
  rm -rf "$tmp"
  ok=1
  mkdir -p "$tmp/target" || ok=
  for fp in "$src"/target/*/.fingerprint "$src"/target/*/*/.fingerprint; do
    [ -n "$ok" ] && [ -d "$fp" ] || continue
    rel=${fp#"$src"/}; mkdir -p "$tmp/${rel%/*}" && cp -a --reflink=auto "$fp" "$tmp/${rel%/*}/" || ok=
  done
  # 不覆蓋已經拷好的指紋；舊版 coreutils（< 9.3）沒有 `--update=none` 就改用 rsync 補完。
  if [ -n "$ok" ] && { cp -a --reflink=auto --update=none "$src/." "$tmp/" 2>/dev/null || rsync -a --ignore-existing "$src/" "$tmp/"; } && mv "$tmp" "$1"; then
    [ -f "$src.source-manifest" ] && cp -p "$src.source-manifest" "$1.source-manifest"
    echo "agents-manager: 複製完成（$(($(date +%s) - t0)) 秒）" >&2
  else
    rm -rf "$tmp"
    echo "agents-manager: 從 ${src##*/} 複製失敗，${1##*/} 這次冷編" >&2
  fi
  exec 5>&-
  return 0
}
# 排隊號碼牌（#1956）：等鎖期間 flock 住 `.queue/<token>`（fd 6），拿到名額就撤；守門怎麼死鎖都會放，
# 數人頭時鎖沒被持有的殘檔順手刪。只是挑主機用的估計，不影響誰拿到鎖。
mkdir -p "$root/.queue" || exit 2
qf="$root/.queue/$token"
qftmp="$qf.tmp.$$"
trap 'rm -f "$qf" "$qftmp"' EXIT
# 試用（多台挑主機的第一輪）：池裡沒有空的份、或名額全滿就不等、不改走冷目錄；拿不到就回 `BUSY\t<排隊人數>`、exit 77。
busy() {
  q=0
  for f in "$root"/.queue/*; do
    [ -f "$f" ] || continue
    case "$f" in
      *.tmp.*)
        find "$f" -mmin +1 -exec flock -n {} rm -f {} \; 2>/dev/null
        continue
        ;;
    esac
    if flock -n "$f" true 2>/dev/null; then rm -f "$f"; else q=$((q + 1)); fi
  done
  printf 'BUSY\t%s\n' "$q"
  exit 77
}
if [ "$try" = 1 ]; then
  if [ "$maxload" != 0 ] && awk -v m="$maxload" '{ exit !($1 > m) }' @LOADAVG@ 2>/dev/null; then
    echo "agents-manager: 這台 1 分鐘負載超過 $maxload，當作沒有空槽" >&2; busy
  fi
  mkdir -p "$root/$hash" || exit 2
  lock_pool 0 || busy
  # 先確定有名額再播種：沒名額就回忙，不要先拷完一整份 target 才發現（拿著的名額在 hold 裡直接用）。
  take_slot; rc=$?
  case $rc in 0) ;; 74) busy ;; *) exit $rc ;; esac
  seed "$d"
  hold "$d" 0; rc=$?
  # 76＝鎖檔在 open 與 flock 之間被回收：正常守門會重試，試用就當這台忙、讓 helper 換下一台。
  case $rc in
    0|73) exit 0 ;;
    74|75|76) busy ;;
  esac
  exit $rc
fi
if exec 6>>"$qftmp" && flock -n 6; then
  mv -f "$qftmp" "$qf"
else
  rm -f "$qftmp"
fi
# 73＝排隊中發現本機已經斷線：沒人要結果了，直接結束（鎖跟著放）。
n=0; s0=$(date +%s)
while :; do
  mkdir -p "$root/$hash" || exit 2
  w=$((swait - ($(date +%s) - s0))); [ "$w" -gt 0 ] || w=0
  lock_pool "$w"; rc=$?
  case $rc in
    0) ;;
    73) exit 0 ;;
    75) break ;;
    *) exit $rc ;;
  esac
  seed "$d"
  hold "$d" 0; rc=$?
  exec 8>&-
  case $rc in
    0|73) exit 0 ;;
    74) queue_full ;;
  esac
  n=$((n + 1)); [ $n -lt 5 ] || exit $rc
done
[ "$swait" -eq 0 ] || echo "agents-manager: 等了 $swait 秒共用遠端 target 還沒空出來（$pool 份都在用）" >&2
echo 'agents-manager: 這棵 worktree 的共用遠端 target 正被另一次呼叫使用，這次改用獨立目錄（冷編譯，結束就刪）' >&2
hold "$root/$hash/$job" 0 8>>"$root/$hash/$job.lock"; rc=$?
# 重導向先把 $job.lock 建出來，只有 hold 成功的尾端會刪它；73／74／75 路徑不刪就永遠留著、沒人 GC（#326）。
rm -f "$root/$hash/$job.lock"
case $rc in
  73) exit 0 ;;
  74) queue_full ;;
  75) exit 2 ;;
esac
exit $rc
