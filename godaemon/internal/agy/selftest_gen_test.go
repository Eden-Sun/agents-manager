package agy

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
)

const (
	selfTestScriptPath = "../../../scripts/agy-guard-selftest.sh"
	selfTestGuard      = "__AM_SELFTEST_GUARD__"
	selfTestKillGuard  = "__AM_SELFTEST_KG__"
)

var printSelfTest = flag.Bool("print-agy-guard-selftest", false, "print the generated scripts/agy-guard-selftest.sh between AM_SELFTEST_BEGIN/END lines")

func selfTestHeredoc(t *testing.T, target, tag, text string) string {
	t.Helper()
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	if strings.Contains(text, tag) {
		t.Fatalf("heredoc tag %s occurs in the embedded text", tag)
	}
	return "cat > \"$T/" + target + "\" <<'" + tag + "'\n" + text + tag + "\n"
}

func selfTestScript(t *testing.T) string {
	t.Helper()
	hooks := mustMerge(t, func() (string, bool, error) {
		return HooksMergeRemote("{}", "agents-manager", "/h/"+DispatchSH, "'"+selfTestKillGuard+"' agy")
	})
	pre := decode(t, hooks)["agents-manager"].(map[string]any)["PreToolUse"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)
	wrapper := pre["command"].(string)
	outer := fmt.Sprint(pre["timeout"])
	dispatch := DispatchScript(selfTestGuard, "/nonexistent/agy-guard-selftest-data", "")
	for name, text := range map[string]string{"dispatcher": dispatch, "wrapper": wrapper} {
		if strings.Count(text, selfTestGuard)+strings.Count(text, selfTestKillGuard) == 0 {
			t.Fatalf("the %s lost its placeholder", name)
		}
	}
	return strings.NewReplacer(
		"@@EMBED@@", selfTestHeredoc(t, "disp.tpl", "AM_SELFTEST_EOF_DISPATCH", dispatch)+
			selfTestHeredoc(t, "kg.sh", "AM_SELFTEST_EOF_KILLGUARD", killguard.RemoteScript())+
			selfTestHeredoc(t, "wrap.tpl", "AM_SELFTEST_EOF_WRAPPER", wrapper)+
			selfTestHeredoc(t, "exp_unavail", "AM_SELFTEST_EOF_UNAVAILABLE", UnavailableDecision()),
		"@@GUARD@@", selfTestGuard,
		"@@KG@@", selfTestKillGuard,
		"@@BOUND@@", GuardBoundSecs,
		"@@OUTER@@", outer,
	).Replace(selfTestTemplate)
}

func TestTheCheckedInAgyGuardSelftestIsWhatTheGeneratorRenders(t *testing.T) {
	want := selfTestScript(t)
	if *printSelfTest {
		fmt.Print("AM_SELFTEST_BEGIN\n" + want + "AM_SELFTEST_END\n")
		return
	}
	got, err := os.ReadFile(selfTestScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		i := 0
		for i < len(got) && i < len(want) && got[i] == want[i] {
			i++
		}
		t.Fatalf("scripts/agy-guard-selftest.sh drifted from the generator at byte %d; regenerate with: go test ./internal/agy -run TestTheCheckedInAgyGuardSelftestIsWhatTheGeneratorRenders -v -args -print-agy-guard-selftest", i)
	}
}

const selfTestTemplate = `#!/bin/sh
set -u
AM_SH=${AM_SELFTEST_SH:-/bin/sh}
case $AM_SH in /*) ;; *) AM_SH=$(command -v "$AM_SH") || { printf 'FAIL setup shell not found\n'; exit 2; } ;; esac
T=$(mktemp -d "${TMPDIR:-/tmp}/agy-guard-selftest.XXXXXX") || { printf 'FAIL setup mktemp -d\n'; exit 2; }
HOLD=
cleanup() { [ -z "$HOLD" ] || kill "$HOLD" 2>/dev/null; rm -rf "$T"; }
trap cleanup EXIT
trap 'exit 130' INT TERM
PASS=0
FAIL=0
BOUND=@@BOUND@@
OUTER=@@OUTER@@
SYS=/usr/bin:/bin:/usr/sbin:/sbin
report() {
  if [ "$2" = 1 ]; then PASS=$((PASS + 1)); printf 'PASS %s %ss %s\n' "$1" "$3" "$4"
  else FAIL=$((FAIL + 1)); printf 'FAIL %s %ss %s\n' "$1" "$3" "$4"; fi
}
link() {
  AM_P=$(command -v "$2") || return 1
  case $AM_P in /*) ln -s "$AM_P" "$1/$2" ;; *) return 1 ;; esac
}
mkdir "$T/tools" "$T/tools_to" "$T/tmp" || exit 2
for AM_T in sleep mktemp cat rm; do
  link "$T/tools" "$AM_T" && link "$T/tools_to" "$AM_T" || { printf 'FAIL setup no %s on PATH\n' "$AM_T"; exit 2; }
done
@@EMBED@@sed "s|@@GUARD@@|$T/guard|g" "$T/disp.tpl" > "$T/disp.sh"
chmod 700 "$T/disp.sh" "$T/kg.sh"
if [ -n "${AM_SELFTEST_SH:-}" ]; then AM_KG="$AM_SH' '$T/kg.sh"; else AM_KG="$T/kg.sh"; fi
sed "s|@@KG@@|$AM_KG|g" "$T/wrap.tpl" > "$T/wrap.cmd"
WRAP=$(cat "$T/wrap.cmd")
cat > "$T/guard" <<'AM_SELFTEST_EOF_STUB'
#!/bin/sh
case $(cat "$AM_ST/mode") in
  deny) cat > "$AM_ST/seen"; printf '%s\n' '{"decision":"deny","reason":"stub"}' ;;
  deny3) cat > /dev/null; printf '%s\n' '{"decision":"deny","reason":"stub"}'; exit 3 ;;
  allow) cat > /dev/null ;;
  garbage) cat > /dev/null; printf '%s\n' 'this is not json' ;;
  hang) printf '%s\n' "$$" > "$AM_ST/guard.pid"; exec sleep 30 ;;
esac
AM_SELFTEST_EOF_STUB
chmod 700 "$T/guard"
printf '%s\n' '{"decision":"deny","reason":"stub"}' > "$T/exp_deny"
: > "$T/empty"
awk 'BEGIN { for (i = 0; i < 6000; i++) printf "{\"toolCall\":{\"name\":\"run_command\",\"args\":{\"n\":%d,\"s\":\"a \\\\ \\\" \047 $HOME * \303\251\"}}}\n", i }' > "$T/payload"
run_disp() {
  printf '%s\n' "$2" > "$T/mode"
  rm -f "$T/seen" "$T/guard.pid"
  AM_S=$(date +%s)
  env -i PATH="$1" TMPDIR="$T/tmp" AM_BOT_ID=b AM_HOOK_TOKEN=t AM_ST="$T" "$AM_SH" "$T/disp.sh" PreToolUse < "$T/payload" > "$T/out" 2> "$T/err"
  RC=$?
  SECS=$(($(date +%s) - AM_S))
}
is() { cmp -s "$T/out" "$T/$1"; }
tmp_clean() { [ -z "$(ls -A "$T/tmp")" ]; }
disp_suite() {
  run_disp "$2" deny
  OK=0; is exp_deny && [ "$RC" = 0 ] && [ "$SECS" -lt "$BOUND" ] && tmp_clean && OK=1
  report "$1/deny_passed_through" "$OK" "$SECS" "rc=$RC out=$(cat "$T/out")"
  OK=0; [ -f "$T/seen" ] && [ "$(cksum < "$T/payload")" = "$(cksum < "$T/seen")" ] && OK=1
  report "$1/payload_reaches_guard_intact" "$OK" "$SECS" "cksum sent=$(cksum < "$T/payload" | tr ' ' /) seen=$( [ -f "$T/seen" ] && cksum < "$T/seen" | tr ' ' / )"
  run_disp "$2" deny3
  OK=0; is exp_unavail && [ "$RC" = 0 ] && [ "$SECS" -lt "$BOUND" ] && tmp_clean && OK=1
  report "$1/guard_exit_3_kept_so_dispatcher_denies" "$OK" "$SECS" "rc=$RC out=$(cat "$T/out")"
  run_disp "$2" allow
  OK=0; is empty && [ "$RC" = 0 ] && [ "$SECS" -lt "$BOUND" ] && tmp_clean && OK=1
  report "$1/allow_prints_nothing" "$OK" "$SECS" "rc=$RC bytes=$(wc -c < "$T/out" | tr -d ' ')"
  run_disp "$2" garbage
  OK=0; is empty && [ "$RC" = 0 ] && [ "$SECS" -lt "$BOUND" ] && tmp_clean && OK=1
  report "$1/garbage_with_exit_0_prints_nothing_so_agy_allows" "$OK" "$SECS" "rc=$RC out=$(cat "$T/out")"
  run_disp "$2" hang
  AM_GP=$(cat "$T/guard.pid" 2>/dev/null)
  AM_ALIVE=no
  [ -n "$AM_GP" ] && kill -0 "$AM_GP" 2>/dev/null && AM_ALIVE=yes
  OK=0; is exp_unavail && [ "$RC" = 0 ] && [ "$SECS" -ge $((BOUND - 1)) ] && [ "$SECS" -lt "$OUTER" ] && OK=1
  report "$1/hang_30s_denied_inside_agy_limit" "$OK" "$SECS" "rc=$RC bound=${BOUND}s agy_limit=${OUTER}s out=$(cat "$T/out")"
  OK=0; [ -n "$AM_GP" ] && [ "$AM_ALIVE" = no ] && OK=1
  report "$1/hang_leaves_no_guard_process" "$OK" "$SECS" "guard_pid=${AM_GP:-none} alive=$AM_ALIVE"
  [ "$AM_ALIVE" = no ] || kill "$AM_GP" 2>/dev/null
  OK=0; tmp_clean && OK=1
  report "$1/no_leftover_temp_file" "$OK" 0 "TMPDIR entries=$(ls -A "$T/tmp" | wc -l | tr -d ' ')"
}
disp_suite dispatcher_no_timeout "$T/tools"
AM_TO=$(command -v timeout 2>/dev/null || command -v gtimeout 2>/dev/null)
case $AM_TO in
  /*)
    ln -s "$AM_TO" "$T/tools_to/$(basename "$AM_TO")"
    printf 'INFO timeout binary found: %s\n' "$AM_TO"
    disp_suite "dispatcher_with_$(basename "$AM_TO")" "$T/tools_to" ;;
  *) printf 'INFO no timeout or gtimeout on PATH; only the no-timeout branch was run\n' ;;
esac
run_wrap() {
  AM_S=$(date +%s)
  env -i PATH="$SYS" AM_BOT_ID=b "$AM_SH" -c "$WRAP" < "$1" > "$T/out" 2> "$T/err"
  RC=$?
  SECS=$(($(date +%s) - AM_S))
}
printf '%s' '{"toolCall":{"name":"run_command","args":{"CommandLine":"pkill -f node"}}}' > "$T/p_deny"
printf '%s' '{"toolCall":{"name":"run_command","args":{"CommandLine":"ls -la"}}}' > "$T/p_allow"
run_wrap "$T/p_deny"
OK=0; [ "$(grep -c '"decision":"deny"' "$T/out")" = 1 ] && [ "$(wc -l < "$T/out" | tr -d ' ')" = 1 ] && ! is exp_unavail && [ "$RC" = 0 ] && [ "$SECS" -lt "$BOUND" ] && OK=1
report kill_guard_agy/fast_deny "$OK" "$SECS" "rc=$RC lines=$(wc -l < "$T/out" | tr -d ' ')"
run_wrap "$T/p_allow"
OK=0; is empty && [ "$RC" = 0 ] && [ "$SECS" -lt "$BOUND" ] && OK=1
report kill_guard_agy/fast_allow "$OK" "$SECS" "rc=$RC bytes=$(wc -c < "$T/out" | tr -d ' ')"
mkfifo "$T/fifo" "$T/fifo2" || exit 2
sleep 30 > "$T/fifo" &
HOLD=$!
run_wrap "$T/fifo"
kill "$HOLD" 2>/dev/null
wait "$HOLD" 2>/dev/null
HOLD=
OK=0; is exp_unavail && [ "$RC" = 0 ] && [ "$SECS" -ge $((BOUND - 1)) ] && [ "$SECS" -lt "$OUTER" ] && OK=1
report kill_guard_agy/hang_30s_killed_and_wrapper_denies "$OK" "$SECS" "rc=$RC bound=${BOUND}s agy_limit=${OUTER}s out=$(cat "$T/out")"
sleep 30 > "$T/fifo2" &
HOLD=$!
AM_S=$(date +%s)
env -i PATH="$SYS" AM_BOT_ID=b "$AM_SH" "$T/kg.sh" claude < "$T/fifo2" > "$T/out" 2> "$T/err" &
AM_KP=$!
sleep $((BOUND + 3))
AM_ALIVE=no
kill -0 "$AM_KP" 2>/dev/null && AM_ALIVE=yes
SECS=$(($(date +%s) - AM_S))
kill "$HOLD" 2>/dev/null
wait "$HOLD" 2>/dev/null
HOLD=
wait "$AM_KP" 2>/dev/null
OK=0; [ "$AM_ALIVE" = yes ] && OK=1
report kill_guard_claude/no_bound_for_other_providers "$OK" "$SECS" "still_waiting_after_${SECS}s=$AM_ALIVE"
AM_SHV=$("$AM_SH" --version 2>/dev/null | sed -n 1p)
printf 'AGY_GUARD_SELFTEST pass=%s fail=%s os=%s sh=%s\n' "$PASS" "$FAIL" "$(uname -sr)" "${AM_SHV:-$AM_SH}"
[ "$FAIL" = 0 ]
`
