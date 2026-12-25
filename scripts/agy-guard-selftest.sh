#!/bin/sh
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
BOUND=3
OUTER=5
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
cat > "$T/disp.tpl" <<'AM_SELFTEST_EOF_DISPATCH'
#!/bin/sh
# agents-manager agy dispatcher (SPEC agy). Rewritten by the daemon on every agy bot start; no-op outside daemon panes.
# agy runs this synchronously and reads stdout as a decision: hook events answer `{}`, the status line prints nothing.
# PreToolUse 放行也是空的：1.4.7 把 `{}` 判成拒絕（tool call denied by pre-tool hook），空 stdout 才是「沒有決定」。
AM_EVENT=${1:-}
am_reply() { case $AM_EVENT in state|PreToolUse) ;; *) printf '{}\n' ;; esac; }
[ -n "$AM_BOT_ID" ] && [ -n "$AM_HOOK_TOKEN" ] || { am_reply; exit 0; }
[ -z "${AM_INSTANCE:-}" ] || { am_reply; exit 0; }
if [ "$AM_EVENT" = PreToolUse ]; then
# 廣域 kill 守門（#1884）：只有「要擋」時 hook 才印決策 JSON（以 `{` 開頭），原樣交給 agy；其餘一律 `{}`。
AM_TO=$(command -v timeout 2>/dev/null || command -v gtimeout 2>/dev/null)
am_guard() { if [ -n "$AM_TO" ]; then "$AM_TO" 3 '__AM_SELFTEST_GUARD__' hook agy --bot "$AM_BOT_ID" --port "${AM_PORT:-7788}" --data-dir '/nonexistent/agy-guard-selftest-data' --event PreToolUse; else exec 3<&0; AM_TF=$(mktemp) || return 1; '__AM_SELFTEST_GUARD__' hook agy --bot "$AM_BOT_ID" --port "${AM_PORT:-7788}" --data-dir '/nonexistent/agy-guard-selftest-data' --event PreToolUse <&3 >"$AM_TF" & AM_GP=$!; ( sleep 3; kill -9 "$AM_GP" ) >/dev/null 2>&1 & AM_WD=$!; wait "$AM_GP"; AM_GRC=$?; kill "$AM_WD" 2>/dev/null; cat "$AM_TF"; rm -f "$AM_TF"; return "$AM_GRC"; fi 2>/dev/null; }
AM_OUT=$(am_guard); AM_RC=$?
[ "$AM_RC" -eq 0 ] || { printf '%s\n' '{"decision":"deny","reason":"擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。"}'; exit 0; }
case $AM_OUT in '{'*) printf '%s\n' "$AM_OUT"; exit 0 ;; esac
am_reply; exit 0
fi
if [ "$AM_EVENT" = SessionStart ] || [ "$AM_EVENT" = PreInvocation ]; then
AM_OUT=$('__AM_SELFTEST_GUARD__' hook agy --bot "$AM_BOT_ID" --port "${AM_PORT:-7788}" --data-dir '/nonexistent/agy-guard-selftest-data' --event "$AM_EVENT" 2>/dev/null) || AM_OUT=
case $AM_OUT in '{'*) printf '%s\n' "$AM_OUT"; exit 0 ;; esac
am_reply; exit 0
fi
'__AM_SELFTEST_GUARD__' hook agy --bot "$AM_BOT_ID" --port "${AM_PORT:-7788}" --data-dir '/nonexistent/agy-guard-selftest-data' --event "$AM_EVENT" >/dev/null || true
am_reply
exit 0
AM_SELFTEST_EOF_DISPATCH
cat > "$T/kg.sh" <<'AM_SELFTEST_EOF_KILLGUARD'
#!/bin/sh
AM_PROVIDER=${1:-claude}
case $AM_PROVIDER in
  grok|agy) [ -n "${AM_BOT_ID:-}" ] || { cat >/dev/null 2>&1; exit 0; } ;;
esac
am_unavailable() {
  printf '%s\n' '擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。' >&2
  case $AM_PROVIDER in
    agy) printf '%s\n' '{"decision":"deny","reason":"擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。"}'; exit 0 ;;
    grok) printf '%s\n' '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。"}}'; exit 0 ;;
  esac
  exit 2
}
am_watch() {
  AM_N=0
  while :; do
    sleep 1 || [ "$AM_PROVIDER" = agy ] || return 0
    AM_N=$((AM_N + 1))
    if [ "$AM_PROVIDER$AM_N" = agy3 ]; then kill -s KILL $$; break; fi
    kill -0 $$ && kill -0 "$AM_UP" || break
  done
  kill -s KILL "$AM_AWK"
}
AM_UP=$PPID
kill -0 "$AM_UP" 2>/dev/null || AM_UP=$$
exec 3<&0
AM_OUT=$(
ulimit -t 10 2>/dev/null
AM_AWK=
AM_WD=
AM_INT=
am_stop() {
  kill -s KILL $AM_AWK $AM_WD 2>/dev/null
  exec /bin/sh -c "kill -s INT \$\$"
}
trap 'AM_INT=1' INT QUIT
head -c 1048576 <&3 | LC_ALL=C awk -v provider="$AM_PROVIDER" -v SQ="'" '
function note(m) {
  if (NOTES < 16) { NOTES++; printf "agents-managerd hook: kill_guard: %s\n", m > "/dev/stderr" }
}
function hexval(h,    k, v, d) {
  v = 0
  for (k = 1; k <= 4; k++) {
    d = index("0123456789abcdef", substr(h, k, 1))
    if (d == 0) return -1
    v = v * 16 + d - 1
  }
  return v
}
function junesc(p,    m, U, j, v, out) {
  gsub(/\\n/, "\n", p); gsub(/\\t/, "\t", p); gsub(/\\r/, "\r", p); gsub(/\\b/, "\b", p); gsub(/\\f/, "\f", p)
  gsub(/\\"/, "\"", p); gsub(/\\\//, "/", p)
  if (index(p, "\\u") == 0) return p
  m = split(p, U, /\\u/); out = U[1]
  for (j = 2; j <= m; j++) {
    v = hexval(tolower(substr(U[j], 1, 4)))
    out = out ((v > 0 && v < 128) ? sprintf("%c", v) : "?") substr(U[j], 5)
  }
  return out
}
function jstring(s, i,    n, w, t, h, m, u, e, nq, Q, k, buf, mid, nb, out) {
  JOK = 0; n = length(s); mid = ""; nb = 0
  for (w = i; w <= n && !JOK; w += h) {
    t = substr(s, w, 4096); h = length(t)
    if (w + h <= n && match(t, /\\+(u[0-9A-Fa-f]?[0-9A-Fa-f]?[0-9A-Fa-f]?)?$/)) {
      m = index(substr(t, RSTART), "u"); m = m ? m - 1 : RLENGTH
      if (m % 2) { h = RSTART + m - 2; t = substr(t, 1, h) }
    }
    u = t; gsub(/\\\\/, "xx", u); gsub(/\\"/, "xx", u)
    e = index(u, "\"")
    if (e) { JOK = 1; t = substr(t, 1, e - 1) }
    nq = split(t, Q, /\\\\/); buf = ""
    for (k = 1; k <= nq; k++) buf = buf (k > 1 ? "\\" : "") junesc(Q[k])
    mid = mid buf
    if (length(mid) > 262144) { nb++; JB[nb] = mid; mid = "" }
  }
  if (!JOK) return ""
  out = ""
  for (k = 1; k <= nb; k++) out = out JB[k]
  return out mid
}
function payload_command(s,    r) {
  if (!match(s, /"([cC][oO][mM][mM][aA][nN][dD]([lL][iI][nN][eE])?|[cC][mM][dD])"[ \t\r\n]*:[ \t\r\n]*"/)) return ""
  FOUND = 1
  r = jstring(s, RSTART + RLENGTH)
  if (!JOK) { FOUND = 0; note("PreToolUse payload 不是合法 JSON，放行"); return "" }
  return r
}
function base(p) { sub(/.*\//, "", p); return p }
function isassign(w) { return w ~ /^[A-Za-z_][A-Za-z0-9_]*=/ }
function flush() {
  if (HAS) { WBN++; WB[WBN] = CUR; CUR = ""; HAS = 0 }
}
function pushraw(D,    j, k) {
  RN[D]++; k = RN[D]
  RWN[D, k] = WBN; RDN[D, k] = 0
  for (j = 1; j <= WBN; j++) RW[D, k, j] = WB[j]
  WBN = 0
}
function btick(n, i,    j) {
  j = i + 1
  while (j <= n) {
    if (CH[j] == "\\") j++
    else if (CH[j] == "`") { PEND = j + 1; return 1 }
    j++
  }
  return 0
}
function dparen(n, i,    j, c, sp, top) {
  sp = 1; STK[1] = "C"; j = i + 2
  while (j <= n) {
    c = CH[j]; top = STK[sp]
    if (top == "S") { if (c == SQ) sp-- }
    else if (top == "D") {
      if (c == "\"") sp--
      else if (c == "\\") j++
      else if (c == "$" && CH[j + 1] == "(") { sp++; STK[sp] = "C"; j++ }
    } else {
      if (c == SQ) { sp++; STK[sp] = "S" }
      else if (c == "\"") { sp++; STK[sp] = "D" }
      else if (c == "\\") j++
      else if (c == "$" && CH[j + 1] == "(") { sp++; STK[sp] = "C"; j++ }
      else if (c == "(") { sp++; STK[sp] = "C" }
      else if (c == ")") sp--
      else if (c == "`") { if (!btick(n, j)) return 0; j = PEND - 1 }
    }
    j++
    if (sp == 0) { PEND = j; return 1 }
  }
  return 0
}
function hdelim(n, j,    c) {
  HSTRIP = (CH[j] == "-"); if (HSTRIP) j++
  while (j <= n && (CH[j] == " " || CH[j] == "\t")) j++
  HD = ""; HQ = 0
  while (j <= n) {
    c = CH[j]
    if (c == SQ || c == "\"") {
      HQ = 1; j++
      while (j <= n && CH[j] != c) { HD = HD CH[j]; j++ }
      j++
    } else if (c == "\\") {
      HQ = 1; j++
      if (j <= n) { HD = HD CH[j]; j++ }
    } else if (c == " " || c == "\t" || c == "\n" || c == ";" || c == "&" || c == "|" || c == "(" || c == ")" || c == "<" || c == ">") break
    else { HD = HD c; j++ }
  }
  HNEXT = (j > n + 1) ? n + 1 : j
  return HD != ""
}
function nextch(s, i, n, c,    w, k, t) {
  for (w = i; w <= n; w += 8192) { t = substr(s, w, 8192); k = index(t, c); if (k) return w + k - 1 }
  return n + 1
}
function nextdq(s, i, n,    w, t) {
  for (w = i; w <= n; w += 8192) { t = substr(s, w, 8192); if (match(t, /["\\$`]/)) return w + RSTART - 1 }
  return n + 1
}
function nextline(s, pos, n, d,    nd, L, w, k, t) {
  nd = "\n" d "\n"; L = length(nd)
  for (w = pos - 1; w <= n; w += 65536) { t = substr(s, w, 65536 + L); k = index(t, nd); if (k) return w + k - 1 }
  t = substr(s, n - L + 2)
  if (n - L + 2 >= pos - 1 && t == "\n" d) return n - L + 2
  return 0
}
function nokill(s,    n, w, t, tail) {
  n = length(s); tail = ""
  for (w = 1; w <= n; w += 4096) {
    t = substr(s, w, 4096)
    gsub(/["\\]/, "", t); gsub(SQ, "", t)
    t = tail t
    if (index(t, "kill")) return 0
    tail = (length(t) > 3) ? substr(t, length(t) - 2) : t
  }
  return 1
}
function docs(D, s, n, pos,    p, st, e, t, found, body, k, m) {
  for (p = 1; p <= PN; p++) {
    st = pos; body = ""
    found = 0
    if (!PS[p] && pos <= n) {
      e = nextline(s, pos, n, PD[p])
      if (e) { body = substr(s, st, e + 1 - st); pos = e + length(PD[p]) + 2; found = 1 }
      else pos = n + 1
    }
    while (!found && pos <= n) {
      t = pos
      if (PS[p]) while (t <= n && CH[t] == "\t") t++
      e = t
      while (e <= n && CH[e] != "\n") e++
      if (e - t == length(PD[p]) && substr(s, t, e - t) == PD[p]) { body = substr(s, st, pos - st); pos = e + 1; found = 1; break }
      pos = e + 1
    }
    if (pos > n + 1) pos = n + 1
    if (!found) body = substr(s, st, pos - st)
    k = PO[p]
    if (k <= RN[D]) { RDN[D, k]++; m = RDN[D, k]; RDB[D, k, m] = body; RDX[D, k, m] = PX[p] }
  }
  PN = 0
  return pos
}
function finalize(D,    k, j, w, op, nw, m, kk) {
  CN[D] = 0
  for (k = 1; k <= RN[D]; k++) {
    kk = CN[D] + 1; nw = 0; DN[D, kk] = 0
    for (m = 1; m <= RDN[D, k]; m++) { DN[D, kk]++; DB[D, kk, DN[D, kk]] = RDB[D, k, m]; DX[D, kk, DN[D, kk]] = RDX[D, k, m] }
    for (j = 1; j <= RWN[D, k]; j++) {
      w = RW[D, k, j]
      if (w == HS) {
        if (j < RWN[D, k]) { j++; DN[D, kk]++; DB[D, kk, DN[D, kk]] = RW[D, k, j]; DX[D, kk, DN[D, kk]] = 0 }
        continue
      }
      op = w; sub(/^[0-9]+/, "", op)
      if (substr(op, 1, 1) == ">" || substr(op, 1, 1) == "<" || substr(op, 1, 2) == "&>") {
        if (op == ">" || op == ">>" || op == "<" || op == "&>" || op == "&>>" || op == ">|") j++
        continue
      }
      nw++; CW[D, kk, nw] = w
    }
    if (nw > 0) { CN[D] = kk; CWN[D, kk] = nw }
  }
}
function parse(s, D,    n, i, j, c, sq, dq, lc, ls, failed) {
  n = split(s, CH, "")
  RN[D] = 0; SN[D] = 0; WBN = 0; PN = 0; CUR = ""; HAS = 0
  sq = 0; dq = 0; lc = 0; ls = 0; failed = ""
  i = 1
  while (i <= n) {
    c = CH[i]
    if (!sq && c == "$" && CH[i + 1] == "(") {
      if (!dparen(n, i)) { failed = "`$(` 的括號或引號不成對"; break }
      SN[D]++; SB[D, SN[D]] = substr(s, i + 2, PEND - i - 3)
      CUR = CUR "$(..)"; HAS = 1; i = PEND; continue
    }
    if (!sq && c == "`") {
      if (!btick(n, i)) { failed = "反引號不成對"; break }
      SN[D]++; SB[D, SN[D]] = substr(s, i + 1, PEND - i - 2)
      CUR = CUR "$(..)"; HAS = 1; i = PEND; continue
    }
    if (sq) {
      j = nextch(s, i, n, SQ)
      CUR = CUR substr(s, i, j - i)
      if (j <= n) sq = 0
      i = j + 1; continue
    }
    if (dq) {
      if (c == "\"") dq = 0
      else if (c == "\\" && i < n) { i++; CUR = CUR CH[i] }
      else {
        j = nextdq(s, i, n)
        if (j == i) j++
        CUR = CUR substr(s, i, j - i)
        i = j; continue
      }
      i++; continue
    }
    if (c == SQ) { sq = 1; HAS = 1 }
    else if (c == "\"") { dq = 1; HAS = 1 }
    else if (c == "\\" && i < n) { i++; CUR = CUR CH[i]; HAS = 1 }
    else if (c == "#" && !HAS) { while (i <= n && CH[i] != "\n") i++; continue }
    else if (c == " " || c == "\t" || c == "\r") flush()
    else if (c == "<" && CH[i + 1] == "<") {
      flush()
      if (CH[i + 2] == "<") { WBN++; WB[WBN] = HS; i += 3; continue }
      if (hdelim(n, i + 2)) { PN++; PD[PN] = HD; PS[PN] = HSTRIP; PX[PN] = !HQ; PO[PN] = RN[D] + 1; i = HNEXT; continue }
      CUR = CUR c; HAS = 1
    }
    else if (c == "&" && (CUR ~ /[<>]$/ || CH[i + 1] == ">")) { CUR = CUR c; HAS = 1 }
    else if (c == ";" || c == "&" || c == "|" || c == "\n" || c == "(" || c == ")") {
      flush()
      if (WBN > 0) pushraw(D)
      if (c == "\n") {
        i = (PN == 0) ? i + 1 : docs(D, s, n, i + 1)
        lc = RN[D]; ls = SN[D]; continue
      }
    }
    else { CUR = CUR c; HAS = 1 }
    i++
  }
  if (failed == "" && (sq || dq)) failed = "引號沒有閉合"
  if (failed != "") {
    RN[D] = lc; SN[D] = ls; WBN = 0
    if (D != 99) note("指令解析失敗（" failed "），那一行起不判斷、放行")
  } else {
    flush()
    if (WBN > 0) pushraw(D)
  }
  finalize(D)
}
function envsplit(i,    a, cl, k, pre) {
  a = U[i]
  if (substr(a, 1, 15) == "--split-string=") { ESV = substr(a, 16); EUSED = 1; return 1 }
  if (a == "--split-string") { if (i + 1 > UN) return 0; ESV = U[i + 1]; EUSED = 2; return 1 }
  if (substr(a, 1, 1) != "-" || substr(a, 2, 1) == "-") return 0
  cl = substr(a, 2); k = index(cl, "S")
  if (k == 0) return 0
  pre = substr(cl, 1, k - 1)
  gsub(/[i0v]/, "", pre)
  if (pre != "") return 0
  if (k == length(cl)) { if (i + 1 > UN) return 0; ESV = U[i + 1]; EUSED = 2; return 1 }
  ESV = substr(cl, k + 1); EUSED = 1
  return 1
}
function unwrap(D, k,    j, st, h, nm, valued, i, a, ex, again, nt, T2) {
  UN = CWN[D, k]
  for (j = 1; j <= UN; j++) U[j] = CW[D, k, j]
  st = 1; ex = 0
  while (1) {
    if (st > UN) { UON = 0; return 1 }
    h = U[st]
    if (isassign(h) || h == "!" || h == "{" || h == "then" || h == "do" || h == "else" || h == "elif" || h == "if" || h == "while" || h == "until") { st++; continue }
    nm = base(h)
    if (nm == "sudo" || nm == "doas") valued = " -u -g -h -p -C -D -R -T -U "
    else if (nm == "env") valued = " -u -C --unset --chdir "
    else if (nm == "nice") valued = " -n "
    else if (nm == "ionice") valued = " -c -n -p "
    else if (nm == "timeout") valued = " -s -k "
    else if (nm == "xargs") valued = " -n -I -P -L -d -E -s -a -J "
    else if (nm == "command" || nm == "exec" || nm == "builtin" || nm == "nohup" || nm == "time" || nm == "setsid" || nm == "stdbuf") valued = " "
    else break
    i = st + 1; again = 0
    while (i <= UN) {
      a = U[i]
      if (a == "--") { i++; break }
      if (nm == "env" && envsplit(i)) {
        ex++
        if (ex > 16) return 0
        nt = 0
        for (j = i + EUSED; j <= UN; j++) { nt++; T2[nt] = U[j] }
        parse(ESV, 99)
        UN = 0
        if (CN[99] > 0) for (j = 1; j <= CWN[99, 1]; j++) { UN++; U[UN] = CW[99, 1, j] }
        for (j = 1; j <= nt; j++) { UN++; U[UN] = T2[j] }
        st = 1; again = 1
        break
      }
      if (index(valued, " " a " ")) i += 2
      else if ((substr(a, 1, 1) == "-" && length(a) > 1) || (nm == "env" && isassign(a))) i++
      else break
    }
    if (again) continue
    if (nm == "timeout" && i <= UN) i++
    if (i > UN) { UON = 0; return 1 }
    st = i
  }
  UON = 0
  for (j = st; j <= UN; j++) { UON++; UO[UON] = U[j] }
  return 1
}
function portspec(s,    k, p, host, port) {
  p = 0
  for (k = length(s); k >= 1; k--) if (substr(s, k, 1) == ":") { p = k; break }
  if (p == 0) return 0
  host = substr(s, 1, p - 1); port = substr(s, p + 1)
  if (port !~ /^[0-9]+$/) return 0
  gsub(/[A-Za-z0-9@.-]/, "", host); gsub(/\[/, "", host); gsub(/\]/, "", host)
  return host == ""
}
function lsof_ok(    t, ports, i, a, cl, p, ch, rest, spec) {
  t = 0; ports = 0; i = 2
  while (i <= UON) {
    a = UO[i]; i++
    if (substr(a, 1, 1) != "-" || length(a) < 2 || substr(a, 2, 1) == "-") return 0
    cl = substr(a, 2)
    for (p = 1; p <= length(cl); p++) {
      ch = substr(cl, p, 1)
      if (ch == "t") t = 1
      else if (ch == "i") {
        rest = substr(cl, p + 1)
        if (rest == "") { spec = (i <= UON) ? UO[i] : ""; i++ } else spec = rest
        if (!portspec(spec)) return 0
        ports++
        break
      }
      else if (ch != "n" && ch != "P" && ch != "a") return 0
    }
  }
  return t && ports > 0
}
function xargs_check(D,    k, j, hd, fw, from) {
  for (k = 1; k <= CN[D]; k++) {
    if (!unwrap(D, k) || UON == 0) continue
    hd = base(UO[1])
    fw = ""
    for (j = 1; j <= CWN[D, k]; j++) if (!isassign(CW[D, k, j])) { fw = CW[D, k, j]; break }
    if (!(base(fw) == "xargs" && hd == "kill")) continue
    from = 0
    if (k > 1 && unwrap(D, k - 1) && UON > 0 && base(UO[1]) == "lsof" && lsof_ok()) from = 1
    if (!from) return "擋下 kill：`xargs kill` 的 PID 只准來自 `lsof -ti :PORT`（`lsof -ti :PORT | xargs kill`）；pgrep、ps 等比對出來的 PID 一律不准。" HOW_TO
  }
  return ""
}
function sigspec(a,    r) {
  if (substr(a, 1, 1) != "-") return 0
  r = substr(a, 2)
  if (substr(r, 1, 3) == "SIG") r = substr(r, 4)
  return r ~ /^[A-Z0-9]+$/
}
function killcheck(d,    nt, sig, dd, s0, i, a, n) {
  nt = 0; sig = 0; dd = 0; s0 = 0; n = AN[d]
  for (i = 2; i <= n; i++) {
    a = A[d, i]
    if (dd) { nt++; T[nt] = a }
    else if (a == "--") dd = 1
    else if (a == "-l" || a == "-L" || a == "-t") return ""
    else if ((a == "-s" || a == "-n") && nt == 0) { sig = 1; s0 = (i + 1 <= n && A[d, i + 1] == "0"); i++ }
    else if (!sig && nt == 0 && sigspec(a)) { sig = 1; s0 = (a == "-0") }
    else { nt++; T[nt] = a }
  }
  if (s0) return ""
  if (n == 2 && A[d, 2] == "-1") return "擋下廣域 kill：`kill -1` 是 pid -1（這個使用者的所有行程）的寫法。" HOW_TO
  for (i = 1; i <= nt; i++) {
    if (T[i] == "0") return "擋下廣域 kill：目標是 pid 0（呼叫端整個行程群組，包含 agent 自己和上層的 shell）。" HOW_TO
    if (T[i] == "-1") return "擋下廣域 kill：目標是 pid -1（這個使用者的所有行程）。" HOW_TO
  }
  for (i = 1; i <= nt; i++) {
    if (LENIENT && (substr(T[i], 1, 1) == "$" || substr(T[i], 1, 1) == "%")) continue
    if (!(T[i] == "$!" || T[i] == "${!}" || T[i] ~ /^[0-9]+$/)) return "擋下 kill：目標 `" T[i] "` 不是數字 PID。只准 `kill <數字PID>`（多個也行）或 `kill $!`；要殺的行程請在啟動時就把 PID 記下來（`cmd & echo $!`）。" HOW_TO
  }
  return ""
}
function arg(d, x) { return A[d, x + 2] }
function shopts(d,    len, i, a, on, lg, consumed, p, ch, v, nx, c, unsure, cancel, noexec) {
  len = AN[d] - 1
  ONX = 0; OCMD = -1; OSTDIN = 0; OPOS = len
  noexec = 0; c = 0; i = 0; unsure = 0; cancel = 0
  while (i < len) {
    a = arg(d, i)
    if (a == "--") { i++; break }
    on = (substr(a, 1, 1) == "-")
    if (!(on || substr(a, 1, 1) == "+") || length(a) < 2) break
    if (substr(a, 1, 2) == "--") {
      lg = substr(a, 3)
      if (lg == "rcfile" || lg == "init-file") i += 2
      else if (index(" posix noediting noprofile norc restricted verbose login debugger dump-strings dump-po-strings help version ", " " lg " ")) i++
      else { unsure = 1; i++ }
      continue
    }
    consumed = 1
    for (p = 2; p <= length(a); p++) {
      ch = substr(a, p, 1)
      if (ch == "n") noexec = on
      else if (ch == "c") c = on
      else if (ch == "s") OSTDIN = on
      else if (ch == "o") {
        nx = i + consumed
        if (nx < len) { v = tolower(arg(d, nx)); gsub(/_/, "", v); if (v == "noexec") noexec = on; else cancel = 1 }
        else cancel = 1
        consumed++
      }
      else if (ch == "O") {
        nx = i + consumed
        if (nx < len) { v = tolower(arg(d, nx)); gsub(/_/, "", v); if (v == "exec") cancel = 1 }
        consumed++
      }
      else if (!index("abefhikmnprstuvxBCDEHIJLPTclsX", ch)) unsure = 1
    }
    i += consumed
  }
  OPOS = (i < len) ? i : len
  if (c) {
    OCMD = (i < len) ? i : -1
    if (OCMD >= 0) OPOS = i + 1
  }
  if (unsure) {
    OCMD = -1
    for (p = 0; p < len; p++) { a = arg(d, p); if (substr(a, 1, 1) == "-" && substr(a, 1, 2) != "--" && index(a, "c")) { OCMD = p + 1; break } }
    if (OCMD >= len) OCMD = -1
    OPOS = len
    for (p = 0; p < len; p++) { a = arg(d, p); if (substr(a, 1, 1) != "-" && substr(a, 1, 1) != "+") { OPOS = p; break } }
  }
  ONX = noexec && !unsure && !cancel
}
function doc_subs_check(body, dep,    n, i, r, c, txt) {
  if (nokill(body)) return ""
  n = split(body, CH, "")
  NDS = 0
  i = 1
  while (i <= n) {
    c = CH[i]
    if (c == "\\") i++
    else if (c == "$" && CH[i + 1] == "(") {
      if (!dparen(n, i)) break
      NDS++; DSB[dep, NDS] = substr(body, i + 2, PEND - i - 3); i = PEND; continue
    } else if (c == "`") {
      if (!btick(n, i)) break
      NDS++; DSB[dep, NDS] = substr(body, i + 1, PEND - i - 2); i = PEND; continue
    }
    i++
  }
  DSN[dep] = NDS
  for (i = 1; i <= DSN[dep]; i++) { r = check(DSB[dep, i], dep + 1); if (r != "") return r }
  return ""
}
function computed(w) { return substr(w, 1, 1) == "$" }
function quoteword(w) { gsub(SQ, SQ "\\" SQ SQ, w); return SQ w SQ }
function trap_arg(d,    i, a) {
  for (i = 2; i <= AN[d]; i++) {
    a = A[d, i]
    if (a == "-p" || a == "-l") return ""
    if (a == "--" || (substr(a, 1, 1) == "-" && length(a) > 1)) continue
    if (computed(a)) return ""
    return a
  }
  return ""
}
function advance_watch(d, i,    a, rest, j, ch) {
  a = A[d, i]
  if (a == "-n" || a == "--interval" || a == "-q" || a == "--equexit") return i + 2
  if (substr(a, 1, 2) == "--" || length(a) < 3) return i + 1
  rest = substr(a, 2)
  for (j = 1; j <= length(rest); j++) {
    ch = substr(rest, j, 1)
    if (ch == "n" || ch == "q") return (j < length(rest)) ? i + 1 : i + 2
  }
  return i + 1
}
function advance_ssh(d, i,    a, rest, j, ch) {
  a = A[d, i]
  if (index(" -p -i -o -l -F -J -L -R -D -W -b -c -m -E -e -I -B -S -O -Q -w ", " " a " ")) return i + 2
  if (substr(a, 1, 2) == "--" || length(a) < 3) return i + 1
  rest = substr(a, 2)
  for (j = 1; j <= length(rest); j++) {
    ch = substr(rest, j, 1)
    if (index("piolFJLRDWbcmEeIBSOQw", ch)) return (j < length(rest)) ? i + 1 : i + 2
  }
  return i + 1
}
function watch_cmd(d,    i, a, out, direct, rest, j, ch) {
  i = 2; direct = 0
  while (i <= AN[d]) {
    a = A[d, i]
    if (a == "--") { i++; break }
    if (substr(a, 1, 1) != "-" || length(a) < 2) break
    if (a == "-x" || a == "--exec") direct = 1
    else if (substr(a, 1, 2) != "--") {
      rest = substr(a, 2)
      for (j = 1; j <= length(rest); j++) {
        ch = substr(rest, j, 1)
        if (ch == "n" || ch == "q") break
        if (ch == "x") direct = 1
      }
    }
    i = advance_watch(d, i)
  }
  if (i > AN[d] || computed(A[d, i])) return ""
  out = ""
  for (; i <= AN[d]; i++) out = out (out == "" ? "" : " ") (direct ? quoteword(A[d, i]) : A[d, i])
  return out
}
function ssh_cmd(d,    i, a, out) {
  i = 2
  while (i <= AN[d]) {
    a = A[d, i]
    if (a == "--") { i++; break }
    if (substr(a, 1, 2) == "--") return ""
    if (substr(a, 1, 1) != "-" || length(a) < 2) break
    i = advance_ssh(d, i)
  }
  if (i > AN[d] || computed(A[d, i])) return ""
  i++
  while (i <= AN[d]) {
    a = A[d, i]
    if (a == "--") { i++; break }
    if (substr(a, 1, 1) != "-" || length(a) < 2) break
    i = advance_ssh(d, i)
  }
  if (i > AN[d] || computed(A[d, i])) return ""
  out = ""
  for (; i <= AN[d]; i++) out = out (out == "" ? "" : " ") A[d, i]
  return out
}
function find_check(d, dep,    i, j, a, inner, term, x, r, budget) {
  budget = 2048
  for (i = 2; i <= AN[d]; i++) {
    a = A[d, i]
    if (a != "-exec" && a != "-execdir") continue
    inner = ""; term = 0
    for (j = i + 1; j <= AN[d]; j++) {
      budget--
      if (budget < 0) return ""
      if (A[d, j] == ";" || A[d, j] == "+") { term = 1; break }
      inner = inner (inner == "" ? "" : " ") quoteword(A[d, j])
    }
    if (!term || inner == "") continue
    x = inner; sub(/ .*/, "", x)
    if (computed(x)) continue
    r = check(inner, dep + 1)
    if (r != "") return r
  }
  return ""
}
function simple(D, k, dep,    j, nm, r, sh, m, as, nargs, x, sv) {
  if (!unwrap(D, k)) { note("`env -S` 展開次數超過上限，放行"); return "" }
  if (UON == 0) return ""
  AN[dep] = UON
  for (j = 1; j <= UON; j++) A[dep, j] = UO[j]
  nargs = UON - 1
  nm = base(A[dep, 1])
  sh = 0; r = ""
  if (nm == "kill") r = killcheck(dep)
  else if (nm == "pkill") r = PKILL
  else if (nm == "killall") r = KILLALL
  else if (nm == "sh" || nm == "bash" || nm == "zsh" || nm == "dash" || nm == "ksh") {
    shopts(dep)
    sh = 1; SNX[dep] = ONX; SCMD[dep] = OCMD; SSTD[dep] = OSTDIN; SPOS[dep] = OPOS
    if (!ONX && OCMD >= 0) r = check(arg(dep, OCMD), dep + 1)
  }
  else if (nm == "eval") {
    x = ""
    for (j = 2; j <= AN[dep]; j++) x = x (j > 2 ? " " : "") A[dep, j]
    r = check(x, dep + 1)
  }
  else if (nm == "trap") { x = trap_arg(dep); if (x != "") { sv = LENIENT; LENIENT = 1; r = check(x, dep + 1); LENIENT = sv } }
  else if (nm == "find") { sv = LENIENT; LENIENT = 1; r = find_check(dep, dep); LENIENT = sv }
  else if (nm == "watch") { x = watch_cmd(dep); if (x != "") { sv = LENIENT; LENIENT = 1; r = check(x, dep + 1); LENIENT = sv } }
  else if (nm == "ssh") { x = ssh_cmd(dep); if (x != "") { sv = LENIENT; LENIENT = 1; r = check(x, dep + 1); LENIENT = sv } }
  if (r != "") return r
  for (m = 1; m <= DN[D, k]; m++) {
    as = sh && !SNX[dep] && SCMD[dep] < 0 && (SSTD[dep] || SPOS[dep] >= nargs)
    if (as) r = check(DB[D, k, m], dep + 1)
    else if (DX[D, k, m]) r = doc_subs_check(DB[D, k, m], dep)
    if (r != "") return r
  }
  return ""
}
function check(cmd, dep,    m, k, r) {
  if (dep > 4) { note("指令巢狀（$()／bash -c／eval）超過上限，放行"); return "" }
  if (nokill(cmd)) return ""
  parse(cmd, dep)
  for (m = 1; m <= SN[dep]; m++) { r = check(SB[dep, m], dep + 1); if (r != "") return r }
  r = xargs_check(dep)
  if (r != "") return r
  for (k = 1; k <= CN[dep]; k++) { r = simple(dep, k, dep); if (r != "") return r }
  return ""
}
function jesc(s,    out, i, c, n) {
  out = ""; n = length(s)
  for (i = 1; i <= n; i++) {
    c = substr(s, i, 1)
    if (c == "\\") out = out "\\\\"
    else if (c == "\"") out = out "\\\""
    else if (c in CC) out = out CC[c]
    else out = out c
  }
  return out
}
BEGIN {
  HS = "\002<<<"
  HOW_TO = "只殺自己記下的 PID 或 port：`lsof -ti :PORT | xargs kill`，或 `kill <自己啟動時記下的 PID>`。不要用 pkill／killall 比對寬鬆的字串。"
  PKILL = "擋下 pkill：pkill 一律不准用（不論 -f、-P、-x 或比對字串；窄的比對也會命中自己的 shell、或別的 agent）。正確做法：啟動時把 PID 記下來（`cmd & echo $!`，或 `$!` 緊接著用），收尾時 `kill $!` 或 `kill <PID>`；dev server 用 port：`lsof -ti :PORT | xargs kill`。"
  KILLALL = "擋下 killall：killall 一律不准用（會殺掉同名的全部行程，包含其他 agent）。正確做法：啟動時把 PID 記下來（`cmd & echo $!`），收尾時 `kill <PID>`；dev server 用 port：`lsof -ti :PORT | xargs kill`。"
  for (i = 1; i < 32; i++) CC[sprintf("%c", i)] = sprintf("\\u%04x", i)
}
{ BUF = BUF $0 "\n" }
END {
  cmd = payload_command(BUF)
  r = FOUND ? check(cmd, 0) : ""
  if (r == "") { print "ALLOW"; exit 0 }
  if (provider == "agy") printf "{\"decision\":\"deny\",\"reason\":\"%s\"}\n", jesc(r)
  else printf "{\"hookSpecificOutput\":{\"hookEventName\":\"PreToolUse\",\"permissionDecision\":\"deny\",\"permissionDecisionReason\":\"%s\"}}\n", jesc(r)
}
' 3<&- &
AM_AWK=$!
am_watch >/dev/null 2>&1 3<&- &
AM_WD=$!
trap 'am_stop' INT QUIT
[ -z "$AM_INT" ] || am_stop
wait "$AM_AWK"
AM_RC=$?
kill "$AM_WD" 2>/dev/null
exit "$AM_RC"
) || am_unavailable
case $AM_OUT in
  ALLOW) exit 0 ;;
  '{'*) printf '%s\n' "$AM_OUT"; exit 0 ;;
esac
am_unavailable
AM_SELFTEST_EOF_KILLGUARD
cat > "$T/wrap.tpl" <<'AM_SELFTEST_EOF_WRAPPER'
'__AM_SELFTEST_KG__' agy || printf '%s\n' '{"decision":"deny","reason":"擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。"}'
AM_SELFTEST_EOF_WRAPPER
cat > "$T/exp_unavail" <<'AM_SELFTEST_EOF_UNAVAILABLE'
{"decision":"deny","reason":"擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。"}
AM_SELFTEST_EOF_UNAVAILABLE
sed "s|__AM_SELFTEST_GUARD__|$T/guard|g" "$T/disp.tpl" > "$T/disp.sh"
chmod 700 "$T/disp.sh" "$T/kg.sh"
if [ -n "${AM_SELFTEST_SH:-}" ]; then AM_KG="$AM_SH' '$T/kg.sh"; else AM_KG="$T/kg.sh"; fi
sed "s|__AM_SELFTEST_KG__|$AM_KG|g" "$T/wrap.tpl" > "$T/wrap.cmd"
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
