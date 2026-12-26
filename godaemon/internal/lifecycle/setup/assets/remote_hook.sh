#!/bin/sh
# 子 agent 的 pane（帶 AM_CHILD_OF）繼承的是母 bot 的身份：不送、也不 spool（#1004 本機、#1031 遠端）。
[ -z "${AM_CHILD_OF:-}" ] || exit 0
PROVIDER="$1"; BOT="$2"; TOKEN="$3"; shift 3
if [ "$PROVIDER" = "muse" ] && [ -n "${1:-}" ]; then
  if [ -r "$1" ]; then
    while IFS= read -r AM_LINE; do
      case "$AM_LINE" in AM_*=*|HERDR_*=*|XDG_DATA_HOME=*) export "$AM_LINE" ;; esac
    done < "$1"
  fi
  AM_RUN_ID=${1##*/}
fi
[ "$PROVIDER" != "muse" ] || [ -z "${MUSE_THREAD_ID:-}" ] || [ -z "${MUSE_SESSION_ID:-}" ] || [ "$MUSE_THREAD_ID" = "$MUSE_SESSION_ID" ] || exit 0
LIMIT=1048576
DIR="$HOME/__AM_REMOTE_ROOT__/bots/$BOT"
# spool 裡是完整的 hook payload（prompt、工具輸入、回覆）：目錄 0700、檔案 0600，不交給那台機器的
# umask 決定（issue #494）。使用者自己的 statusLine 指令跑之前會還原，不改它建檔的權限。
AM_UMASK=$(umask)
umask 077
mkdir -p "$DIR" 2>/dev/null
# Argument 3 is the token slot. It is never used here (the spool file is already only ours to
# read), and the daemon passes `-` in it: a real token on codex's argv would be visible to
# every user of the host through `ps`.
: "$TOKEN"

# v4.0 statusLine mode: the rate limits arrive on every repaint, so they go to a single-slot
# file the daemon picks up with the next drain (§11.4.5) — never the spool, which is a queue.
# Then run the user's own statusLine command on the same input so the pane looks unchanged.
if [ "$PROVIDER" = "statusline" ]; then
  INPUT=$(head -c $LIMIT)
  am_slot() {
    case "$INPUT" in
      '{}'|'') ;;
      '{'*)
        printf '{"hook_event_name":"StatusLine",%s%s' "$1" "${INPUT#\{}" > "$DIR/hook-status.json.tmp.$$" 2>/dev/null \
          && mv -f "$DIR/hook-status.json.tmp.$$" "$DIR/hook-status.json" 2>/dev/null ;;
    esac
  }
  CFG="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/settings.json"
  CMD=""
  if [ -f "$CFG" ]; then
    if command -v jq >/dev/null 2>&1; then
      CMD=$(jq -r 'if (.statusLine.type // "command") == "command" then (.statusLine.command // empty) else empty end' "$CFG" 2>/dev/null)
    elif command -v python3 >/dev/null 2>&1; then
      CMD=$(python3 -c 'import json,sys
s=(json.load(open(sys.argv[1])).get("statusLine") or {})
print(s.get("command","") if s.get("type","command")=="command" else "")' "$CFG" 2>/dev/null)
    fi
  fi
  case "$CMD" in *"hook.sh statusline"*|*"agents-managerd statusline"*) CMD="" ;; esac
  printf '%s' "$$" > "$DIR/hook-status.owner" 2>/dev/null
  am_slot "${CMD:+\"status_line_pending\":true,}"
  if [ -n "$CMD" ]; then
    OUT=$(umask "$AM_UMASK"; printf '%s' "$INPUT" | sh -c "$CMD" 2>/dev/null; printf x)
    OUT=${OUT%x}
    printf '%s' "$OUT"
    TEXT=""
    if [ "$(cat "$DIR/hook-status.owner" 2>/dev/null)" = "$$" ]; then
      ESC=$(printf '\033')
      BEL=$(printf '\007')
      [ "${#OUT}" -gt 65536 ] || TEXT=$(printf '%s\n' "$OUT" | LC_ALL=C sed -e "s,$ESC\[[0-?]*[ -/]*[@-~],,g" -e "s,$ESC\][^$BEL$ESC]*$BEL,,g" -e "s,$ESC\][^$BEL$ESC]*$ESC\\\\,,g" -e "s,$ESC.,,g" \
        | LC_ALL=C tr '\011' ' ' | LC_ALL=C tr -d '\000-\010\013-\037' \
        | LC_ALL=C sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' | LC_ALL=C awk '{printf "%s%s", sep, $0; sep="\\n"}')
      am_slot "${TEXT:+\"status_line\":\"$TEXT\",}"
    fi
  fi
  exit 0
fi
if [ "$PROVIDER" = "codex" ] && [ "$#" -gt 0 ]; then PAYLOAD="$1"; else PAYLOAD=$(head -c $LIMIT); fi
LEN=$(printf '%s' "$PAYLOAD" | wc -c | tr -d ' ')
if { [ "$PROVIDER" != "codex" ] || [ "$#" -eq 0 ]; } && [ "$LEN" -ge "$LIMIT" ]; then TRUNC=true; else TRUNC=false; fi
# The payload is spliced into JSON verbatim, so it must BE valid JSON: empty stdin becomes
# null and anything that is not an object is wrapped as a string, otherwise the daemon would
# reject the body and the line would sit in the spool forever.
# A cut-off object still starts with `{`. Splicing it raw makes the whole spool line invalid
# JSON, and drain drops it — `truncated:true` never gets read (#653). Same wrap as a non-object.
am_raw() {
  ESC=$(printf '%s' "$1" | tr -d '\015' | tr '\011' ' ' | tr -d '\000-\010\013\014\016-\037' \
       | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' | awk '{printf "%s\\n", $0}')
  printf '{"raw":"%s"}' "$ESC"
}
# A remote spool line must stay valid UTF-8, single-line JSON. Parse the complete input so leading
# JSON whitespace, malformed objects, and truncated objects cannot bypass the normalizer.
if command -v python3 >/dev/null 2>&1; then
  NORMALIZED=$(printf '%s' "$PAYLOAD" | python3 -c 'import json,sys
raw=sys.stdin.buffer.read()
if not raw:
    sys.stdout.write("null")
    raise SystemExit
text=raw.decode("utf-8","replace")
def reject_constant(value):
    raise ValueError("non-standard JSON constant")
def finite_float(value):
    import math
    result=float(value)
    if not math.isfinite(result):
        raise ValueError("non-finite JSON number")
    return result
if sys.argv[1]=="true":
    value={"raw":text}
else:
    try:
        value=json.loads(text,parse_constant=reject_constant,parse_float=finite_float)
        if not isinstance(value,dict):
            value={"raw":text}
    except Exception:
        value={"raw":text}
def clean(v):
    if isinstance(v,str):
        out=[]
        i=0
        while i<len(v):
            cp=ord(v[i])
            if 0xd800<=cp<=0xdbff:
                if i+1<len(v) and 0xdc00<=ord(v[i+1])<=0xdfff:
                    low=ord(v[i+1])
                    out.append(chr(0x10000+((cp-0xd800)<<10)+(low-0xdc00)))
                    i+=2
                    continue
                out.append("\ufffd")
            elif 0xdc00<=cp<=0xdfff:
                out.append("\ufffd")
            else:
                out.append(v[i])
            i+=1
        return "".join(out)
    if isinstance(v,list):
        return [clean(x) for x in v]
    if isinstance(v,dict):
        return {clean(k):clean(x) for k,x in v.items()}
    return v
safe=clean(value)
sys.stdout.buffer.write(json.dumps(safe,separators=(",",":"),ensure_ascii=False).encode("utf-8"))' "$TRUNC" 2>/dev/null)
  [ -n "$NORMALIZED" ] && PAYLOAD="$NORMALIZED"
else
  # Without Python, keep the prior POSIX path but recognize objects preceded by JSON whitespace.
  if [ -z "$PAYLOAD" ]; then
    PAYLOAD=null
  elif [ "$TRUNC" = true ]; then
    PAYLOAD=$(am_raw "$PAYLOAD")
  else
    LEADING=${PAYLOAD%%[![:space:]]*}
    REST=${PAYLOAD#"$LEADING"}
    case "$REST" in
      '{'*) ;;
      *) PAYLOAD=$(am_raw "$PAYLOAD") ;;
    esac
    # JSON whitespace may span physical lines; JSONL stores one complete event per line.
    PAYLOAD=$(printf '%s' "$PAYLOAD" | tr -d '\011\012\015')
  fi
  if command -v iconv >/dev/null 2>&1 && ! printf '%s' "$PAYLOAD" | iconv -f UTF-8 -t UTF-8 >/dev/null 2>&1; then
    PAYLOAD='{"raw":"invalid UTF-8 hook payload"}'
  fi
fi
# issue #753: a Stop hook carries no user message, and the daemon cannot read this machine's
# transcript, so a Stop that arrives after the daemon's terminal fallback closed the turn could not
# be shown to belong to that turn. Read the last human message out of the LOCAL transcript here and
# carry it as `agm_user_text` (plus `agm_origin_kind`, issue #754: who started the turn, `origin.kind`
# of the newest entry that has one; the daemon stores the carried text only when it is `human`).
# 2026-10-02: the same read carries the finished `AskUserQuestion` answers of the last 512 KiB as
# `agm_asks` (Stop and StopFailure). issue #1759: claude compacting its conversation sends no Stop, only
# `SessionStart` with `source: "compact"`, so the newest `compact_boundary` goes out as `agm_compact`.
# All of it runs in ONE python3 and reads the transcript ONCE. Best effort: no python3, an unreadable
# transcript, or a stage that finds nothing leaves the payload as it was (the daemon then falls back as before).
if [ "$PROVIDER" = "claude" ] && [ "$TRUNC" = false ]; then
  case "$PAYLOAD" in
    *'"hook_event_name":"Stop"'*|*'"hook_event_name": "Stop"'*|*'"hook_event_name":"StopFailure"'*|*'"hook_event_name": "StopFailure"'*|*'"source":"compact"'*|*'"source": "compact"'*)
      if command -v python3 >/dev/null 2>&1; then
        WITH=$(printf '%s' "$PAYLOAD" | python3 -c 'import json,os,stat,sys
def _am_transcript(path):
    cfg=os.environ.get("CLAUDE_CONFIG_DIR") or os.path.expanduser("~/.claude")
    proj=os.path.join(os.path.realpath(cfg),"projects")
    nofollow=getattr(os,"O_NOFOLLOW",None)
    directory=getattr(os,"O_DIRECTORY",0)
    if not isinstance(path,str) or not os.path.isabs(path) or nofollow is None:
        raise SystemExit
    project_stat=os.lstat(proj)
    if stat.S_ISLNK(project_stat.st_mode) or not stat.S_ISDIR(project_stat.st_mode) or os.path.islink(path):
        raise SystemExit
    dir_flags=os.O_RDONLY|directory|nofollow|os.O_NONBLOCK
    dirfd=os.open(proj,dir_flags)
    try:
        opened=os.fstat(dirfd)
        if not stat.S_ISDIR(opened.st_mode) or (opened.st_dev,opened.st_ino)!=(project_stat.st_dev,project_stat.st_ino):
            raise SystemExit
        absolute=os.path.abspath(path)
        ancestor=absolute
        rel=None
        while True:
            if os.path.realpath(ancestor)==proj:
                rel=os.path.relpath(absolute,ancestor)
                break
            parent=os.path.dirname(ancestor)
            if parent==ancestor:
                break
            ancestor=parent
        if rel in (None,"", "."):
            raise SystemExit
        parts=rel.split(os.sep)
        if not parts or any(part in ("",".","..") for part in parts):
            raise SystemExit
        for part in parts[:-1]:
            nextfd=os.open(part,dir_flags,dir_fd=dirfd)
            if not stat.S_ISDIR(os.fstat(nextfd).st_mode):
                os.close(nextfd)
                raise SystemExit
            os.close(dirfd)
            dirfd=nextfd
        fd=os.open(parts[-1],os.O_RDONLY|os.O_NONBLOCK|nofollow,dir_fd=dirfd)
    finally:
        os.close(dirfd)
    try:
        st=os.fstat(fd)
        if not stat.S_ISREG(st.st_mode) or st.st_nlink!=1:
            raise SystemExit
        with os.fdopen(fd,"rb") as f:
            fd=None
            f.seek(max(0,st.st_size-524288))
            return f.read(524288).decode("utf-8","replace")
    finally:
        if fd is not None:
            os.close(fd)
def _am_user(p,data):
    users=[]
    for line in reversed(data.splitlines()):
        try:
            v=json.loads(line)
        except Exception:
            continue
        if isinstance(v,dict) and v.get("type")=="user":
            users.append(v)
    kind=None
    kat=None
    for v in users:
        o=v.get("origin")
        if isinstance(o,dict) and isinstance(o.get("kind"),str):
            kind=o["kind"]
            t=v.get("timestamp")
            kat=t if isinstance(t,str) else None
            break
    echo=("<command-name>","<command-message>","<command-args>","<local-command-","<system-reminder>","Caveat: The messages below")
    for v in users:
        if v.get("isMeta") is True or v.get("isSidechain") is True or v.get("isCompactSummary") is True or v.get("isVisibleInTranscriptOnly") is True:
            continue
        c=(v.get("message") or {}).get("content")
        if isinstance(c,list):
            if any(not isinstance(x,dict) or x.get("type")!="text" for x in c):
                continue
            c="\n".join(x["text"] for x in c if isinstance(x.get("text"),str))
        if not isinstance(c,str) or not c.strip():
            continue
        if c.lstrip().startswith(echo):
            continue
        if len(c)<=65536:
            c.encode("utf-8")  # a lone surrogate would be written back out as an escape serde_json cannot read
            p["agm_user_text"]=c
            if kind is not None:
                p["agm_origin_kind"]=kind
                if kat is not None:
                    p["agm_origin_at"]=kat
            return True
        break
    return False
def _am_asks(p,data):
    asked={}
    out=[]
    def ans(a):
        if isinstance(a,str):
            return a
        if isinstance(a,list):
            xs=[x for x in a if isinstance(x,str)]
            return "、".join(xs) if xs else None
        return None
    for line in data.splitlines():
        try:
            v=json.loads(line)
        except Exception:
            continue
        c=(v.get("message") or {}).get("content") if isinstance(v,dict) else None
        if not isinstance(c,list):
            continue
        for b in c:
            if not isinstance(b,dict):
                continue
            if b.get("type")=="tool_use" and b.get("name")=="AskUserQuestion" and isinstance(b.get("id"),str):
                asked[b["id"]]=b.get("input") or {}
            elif b.get("type")=="tool_result" and b.get("tool_use_id") in asked:
                r=v.get("toolUseResult")
                inp=asked[b["tool_use_id"]]
                a=r.get("answers") if isinstance(r,dict) else None
                if isinstance(a,dict):
                    qs=r.get("questions") if isinstance(r.get("questions"),list) else inp.get("questions")
                    notes=r.get("annotations") if isinstance(r.get("annotations"),dict) else {}
                else:
                    t=b.get("content")
                    if isinstance(t,list):
                        t="\n".join(x.get("text","") for x in t if isinstance(x,dict))
                    t=t if isinstance(t,str) else ""
                    rejected=isinstance(r,str) and "reject" in r.lower()
                    if not (rejected or t.startswith("The user did not answer") or t.startswith("The user doesn"+chr(39)+"t want to proceed")):
                        continue
                    a={}
                    qs=inp.get("questions")
                    notes={}
                items=[]
                for q in (qs if isinstance(qs,list) else []):
                    if not isinstance(q,dict) or not isinstance(q.get("question"),str):
                        continue
                    it={"question":q["question"],"answer":ans(a.get(q["question"]))}
                    if isinstance(q.get("header"),str):
                        it["header"]=q["header"]
                    nt=(notes.get(q["question"]) or {}).get("notes") if isinstance(notes.get(q["question"]),dict) else None
                    if isinstance(nt,str) and nt.strip():
                        it["notes"]=nt.strip()
                    items.append(it)
                if items:
                    out.append({"id":b["tool_use_id"],"at":v.get("timestamp"),"items":items})
    out=out[-20:]
    if out and len(json.dumps(out,ensure_ascii=False).encode("utf-8"))<=262144:  # a lone surrogate raises here: carry nothing rather than a line serde_json cannot read
        p["agm_asks"]=out
        return True
    return False
def _am_compact(p,path):
    found=None
    for line in _am_transcript(path).splitlines():
        try:
            v=json.loads(line)
        except Exception:
            continue
        if not isinstance(v,dict) or v.get("type")!="system":
            continue
        if v.get("subtype")=="compact_boundary":
            m=v.get("compactMetadata") if isinstance(v.get("compactMetadata"),dict) else {}
            found={"idle":False}
            if isinstance(m.get("trigger"),str):
                found["trigger"]=m["trigger"]
            for k,o in (("preTokens","pre_tokens"),("postTokens","post_tokens")):
                if isinstance(m.get(k),int):
                    found[o]=m[k]
        elif found is not None and isinstance(v.get("content"),str) and v["content"].startswith("Compacted while idle"):
            found["idle"]=True
    if found is None:
        return False
    p["agm_compact"]=found
    return True
def _am_try(fn,*args):
    try:
        return fn(*args)
    except (Exception,SystemExit):
        return None
try:
    p=json.loads(sys.stdin.buffer.read().decode("utf-8","replace"))
    ev=p.get("hook_event_name")
    path=p.get("transcript_path") or p.get("transcriptPath")
    changed=False
    if path and ev in ("Stop","StopFailure"):
        data=_am_try(_am_transcript,path)
        if data is not None:
            if ev=="Stop" and _am_try(_am_user,p,data):
                changed=True
            if _am_try(_am_asks,p,data):
                changed=True
    if path and ev=="SessionStart" and p.get("source")=="compact":
        if _am_try(_am_compact,p,path):
            changed=True
    if changed:
        sys.stdout.buffer.write(json.dumps(p,separators=(",",":")).encode("ascii"))
except Exception:
    pass' 2>/dev/null)
        case "$WITH" in '{'*) PAYLOAD="$WITH" ;; esac
      fi ;;
  esac
fi
NOW=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# The run this CLI process was started for: `--resume` makes an old and a new process report the
# same session, so this is how the daemon tells their late hooks apart (issue #92). Only id-safe
# characters survive, so an odd value can never break the JSON line.
RUN=$(printf '%s' "${AM_RUN_ID:-}" | tr -cd 'A-Za-z0-9_-')
BODY=$(printf '{"bot_id":"%s","provider":"%s","payload":%s,"received_at":"%s","truncated":%s,"run_id":"%s"}' "$BOT" "$PROVIDER" "$PAYLOAD" "$NOW" "$TRUNC" "$RUN")
# Spool FIRST: the daemon reads this file the moment it sees the state change below, so the
# line has to be there before herdr is told anything.
# One file per event (#652). `printf >> jsonl` is several write()s once the line passes ~4 KiB
# (bash) or splits the newline off (dash). O_APPEND only makes a single write atomic, so two
# hooks interleave and drain drops both lines. A private temp plus rename is one event or none.
SD="$DIR/hook-spool.d"
mkdir -p "$SD" 2>/dev/null
TMP=$(mktemp "$SD/.tmp.XXXXXX" 2>/dev/null) || TMP=""
if [ -n "$TMP" ]; then
  if command -v python3 >/dev/null 2>&1; then
    ID=$(python3 -c 'import time,os; print("%d-%d" % (time.time_ns(), os.getpid()))' 2>/dev/null)
  else
    ID=""
  fi
  [ -n "$ID" ] || ID="$(date +%s)-$$-$(basename "$TMP")"
  if printf '%s\n' "$BODY" > "$TMP" 2>/dev/null; then
    mv -f "$TMP" "$SD/$ID.json" 2>/dev/null || rm -f "$TMP"
  else
    rm -f "$TMP"
  fi
fi

# ---- tell this host's herdr what the agent is doing (SPEC §11.4.2)
[ -n "${HERDR_PANE_ID:-}" ] || exit 0
HERDR="${AM_REAL_HERDR:-}"
if [ -z "$HERDR" ] || [ ! -x "$HERDR" ]; then HERDR=$(command -v herdr 2>/dev/null); fi
if [ -z "$HERDR" ]; then printf '%s herdr not found; spooled only\n' "$NOW" >> "$DIR/hook.log"; exit 0; fi
am_herdr() {
  if [ -n "${HERDR_SESSION:-}" ]; then "$HERDR" --session "$HERDR_SESSION" "$@"; else "$HERDR" "$@"; fi
}
# `--seq` is monotonic per (pane, source) and anything <= the last one is dropped, so this has
# to keep climbing: nanoseconds where python3 exists (herdr's own integration does the same),
# else <epoch seconds><3-digit counter>, which is still seconds*1000 + n.
am_seq() {
  if command -v python3 >/dev/null 2>&1; then
    python3 -c 'import time; print(time.time_ns())' 2>/dev/null && return 0
  fi
  _n=0
  [ -f "$DIR/hook-seq" ] && _n=$(cat "$DIR/hook-seq" 2>/dev/null)
  case "$_n" in ''|*[!0-9]*) _n=0 ;; esac
  _n=$(( (_n + 1) % 1000 ))
  printf '%s\n' "$_n" > "$DIR/hook-seq" 2>/dev/null
  printf '%s%03d\n' "$(date +%s)" "$_n"
}
# Read a top-level string field from the normalized JSON object. Missing, nested, or wrong-type
# fields produce no argument; user-controlled nested tool data cannot masquerade as event metadata.
am_str() {
  command -v python3 >/dev/null 2>&1 || return 0
  printf '%s' "$PAYLOAD" | python3 -c 'import json,sys
try:
    p=json.loads(sys.stdin.buffer.read().decode("utf-8"))
    v=p.get(sys.argv[1]) if isinstance(p,dict) else None
    if isinstance(v,str):
        sys.stdout.buffer.write(v.encode("utf-8"))
except Exception:
    pass' "$1" 2>/dev/null
}
# The authoritative classification lives in the daemon. This parsed top-level hint only wakes
# the host promptly; missing fields or invalid payloads leave the spool intact for normal polling.
STATE=""
START=0
if command -v python3 >/dev/null 2>&1; then
  EVENT=$(printf '%s' "$PAYLOAD" | python3 -c 'import json,sys
try:
    p=json.loads(sys.stdin.buffer.read().decode("utf-8"))
    if not isinstance(p,dict):
        raise SystemExit
    provider=sys.argv[1]
    if provider in ("claude","muse"):
        event=p.get("hook_event_name")
        if event=="SessionStart":
            print("session")
        elif event in ("Stop","StopFailure") and p.get("stop_hook_active") is not True:
            print("idle")
    elif provider=="codex":
        if p.get("type")=="agent-turn-complete" or (p.get("hook_event_name")=="Stop" and p.get("stop_hook_active") is not True):
            print("idle")
    elif provider=="grok":
        event=p.get("hookEventName",p.get("hook_event_name"))
        if isinstance(event,str):
            event=event.lower()
            if event in ("session_start","sessionstart"):
                print("session")
            elif event=="stop" and p.get("reason","end_turn")=="end_turn" and p.get("stopHookActive",p.get("stop_hook_active")) is not True:
                print("idle")
    elif provider=="agy":
        # agy 的 payload 沒有事件名：遠端 dispatcher（`agy_remote`）先放進 `hookEventName`。
        event=p.get("hookEventName")
        if event in ("SessionStart","PreInvocation"):
            print("session")
        elif event=="Stop" and p.get("fullyIdle") is not False:
            print("idle")
except Exception:
    pass' "$PROVIDER" 2>/dev/null)
  case "$EVENT" in
    session) START=1 ;;
    idle) STATE=idle ;;
  esac
fi
[ "$START" = 1 ] || [ -n "$STATE" ] || exit 0
SID=$(am_str session_id)
[ -n "$SID" ] || SID=$(am_str sessionId)
[ -n "$SID" ] || SID=$(am_str thread-id)
[ -n "$SID" ] || SID=$(am_str conversationId)
TP=$(am_str transcript_path)
[ -n "$TP" ] || TP=$(am_str transcriptPath)
SEQ=$(am_seq)
if [ "$START" = 1 ]; then
  # herdr 0.8.2 emits no event for this and does not surface it; best effort, for herdr's own
  # bookkeeping. The daemon still learns the session id from the spooled payload.
  set -- pane report-agent-session "$HERDR_PANE_ID" --source "agents-manager:$BOT" --agent "$PROVIDER" --seq "$SEQ"
else
  # Only ever `idle`: there is no "the agent started" hook, and herdr's own terminal detection
  # already reports `working` / `blocked`. Reporting those here would just fight it.
  set -- pane report-agent "$HERDR_PANE_ID" --source "agents-manager:$BOT" --agent "$PROVIDER" --state "$STATE" --seq "$SEQ"
fi
[ -n "$SID" ] && set -- "$@" --agent-session-id "$SID"
[ -n "$TP" ] && set -- "$@" --agent-session-path "$TP"
# Herdr's client-side RPC deadline is 15 s, longer than provider hook budgets. The durable spool
# is already visible; let the report wake the drain in the background so a slow socket cannot
# hold Claude, Codex, or Grok open. The scanner and terminal poller cover a missed report.
am_herdr "$@" </dev/null >/dev/null 2>>"$DIR/hook.log" &
exit 0
