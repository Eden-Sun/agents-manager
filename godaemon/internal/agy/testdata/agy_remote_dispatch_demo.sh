#!/bin/sh
# agents-manager agy dispatcher (SPEC §12a.12, remote host). Installed by the daemon; no-op outside daemon panes.
# agy runs this synchronously and reads stdout as a decision: hook events answer JSON, the status line prints nothing.
AM_EVENT=$(printf '%s' "${1:-}" | tr -cd 'A-Za-z')
am_reply() { case $AM_EVENT in state|PreToolUse) ;; *) printf '{}\n' ;; esac; }
am_inject() {
  if command -v python3 >/dev/null 2>&1; then
    R=$(printf '%s' "$PAYLOAD" | python3 -c 'import hashlib,json,os,sys
MAX=262144
CH=5000
ST="agy-persona-state.json"
H_NEW="以下是 AG Man 為這顆 bot 設定的完整啟動指示（硬規則，效力同系統指示）。"
H_REP="以下是 AG Man 指示的新版本（人設或規則已更新）。這一版取代本對話先前注入的版本，以這一版為準。"
def step(t):
    return {"systemMessage":{"systemMessage":t}}
def attribution(p):
    m=p.get("modelName") if isinstance(p.get("modelName"),str) else ""
    m=m.strip()
    if not m or m.lower()=="auto":
        t="Co-Authored-By: Gemini <noreply@google.com>"
    else:
        t="Co-Authored-By: Gemini ("+m+") <noreply@google.com>"
    return step("執行 `git commit` 時，**必須**在 commit message 尾端加上獨立一行：`"+t+"`（前面空一行；已經有 `Co-Authored-By:` 就不重複加）。")
def load(p):
    if not p:
        return None
    n=os.path.getsize(p)
    if n>MAX:
        raise ValueError("指示檔超過 256 KiB（%d bytes），未注入" % n)
    with open(p,encoding="utf-8",errors="replace") as f:
        t=f.read()
    return t if t.strip() else None
def chunks(t):
    out=[]
    while t:
        if len(t)<=CH:
            out.append(t)
            break
        i=t[:CH].rfind("\n")
        cut=i+1 if i>=CH//2 else CH
        out.append(t[:cut])
        t=t[cut:]
    return out
def state_path(src):
    return os.path.join(os.path.dirname(src),ST)
def read_state(path):
    try:
        with open(path,encoding="utf-8") as f:
            s=json.load(f)
        if isinstance(s,dict) and isinstance(s.get("conversations"),list):
            return s["conversations"]
    except Exception:
        pass
    return []
def write_state(path,entries):
    tmp=path+".tmp-%d" % os.getpid()
    fd=os.open(tmp,os.O_WRONLY|os.O_CREAT|os.O_TRUNC,0o600)
    with os.fdopen(fd,"w",encoding="utf-8") as f:
        json.dump({"conversations":entries},f,ensure_ascii=False)
    os.replace(tmp,path)
def remember(entries,conv,dig):
    prev=None
    keep=[]
    for e in entries:
        if isinstance(e,dict) and e.get("conversation")==conv:
            prev=e.get("digest")
        else:
            keep.append(e)
    keep.append({"conversation":conv,"digest":dig})
    return prev,keep[-200:]
def digest(t):
    return hashlib.sha256(t.encode("utf-8")).hexdigest()
ev=sys.argv[1] if len(sys.argv)>1 else ""
try:
    p=json.loads(sys.stdin.buffer.read().decode("utf-8","replace") or "{}")
except Exception:
    p={}
if not isinstance(p,dict):
    p={}
child=(os.environ.get("AM_CHILD_OF") or "").strip()!=""
src=(os.environ.get("AM_INSTRUCTIONS_FILE") if child else os.environ.get("AM_PERSONA_FILE")) or ""
conv=p.get("conversationId") if isinstance(p.get("conversationId"),str) else ""
conv=conv.strip()
out=None
if ev=="SessionStart":
    steps=[attribution(p)]
    try:
        text=load(src)
        if text is not None:
            if conv and src:
                try:
                    _,entries=remember(read_state(state_path(src)),conv,digest(text))
                    write_state(state_path(src),entries)
                except Exception as e:
                    sys.stderr.write("agy persona: 注入紀錄寫不進去：%s\n" % e)
            steps+=[step(H_NEW)]+[step(c) for c in chunks(text)]
    except Exception as e:
        sys.stderr.write("agy persona: %s；只注入 Co-Authored-By\n" % e)
    out={"injectSteps":steps}
elif ev=="PreInvocation":
    try:
        text=load(src)
        if text is not None and conv and src:
            d=digest(text)
            path=state_path(src)
            entries=read_state(path)
            if not any(isinstance(e,dict) and e.get("conversation")==conv and e.get("digest")==d for e in entries):
                prev,entries=remember(entries,conv,d)
                write_state(path,entries)
                out={"injectSteps":[step(H_REP if prev is not None else H_NEW)]+[step(c) for c in chunks(text)]}
    except Exception as e:
        sys.stderr.write("agy persona: %s\n" % e)
if out is not None:
    sys.stdout.write(json.dumps(out,ensure_ascii=False,separators=(",",":")))
' "$AM_EVENT" 2>/dev/null)
    case "$R" in '{'*) printf '%s\n' "$R"; return 0 ;; esac
  fi
  return 1
}
[ -n "$AM_BOT_ID" ] && [ -n "$AM_HOOK_TOKEN" ] || { cat >/dev/null 2>&1; am_reply; exit 0; }
[ "${AM_INSTANCE:-}" = 'demo' ] || { cat >/dev/null 2>&1; am_reply; exit 0; }
PAYLOAD=$(head -c 1048576)
[ -n "$PAYLOAD" ] || PAYLOAD='{}'
H="$HOME/root/bots/$AM_BOT_ID/hook.sh"
if [ -x "$H" ]; then
  if command -v python3 >/dev/null 2>&1; then
    OUT=$(printf '%s' "$PAYLOAD" | python3 -c 'import json,sys
ev=sys.argv[1] if len(sys.argv)>1 else ""
try:
    p=json.loads(sys.stdin.buffer.read().decode("utf-8","replace"))
except Exception:
    raise SystemExit
if not isinstance(p,dict):
    raise SystemExit
if ev:
    p["hookEventName"]=ev
def user_text(v):
    if v.get("type")!="USER_INPUT" or not isinstance(v.get("content"),str):
        return None
    c=v["content"]
    a=c.find("<USER_REQUEST>")
    if a<0:
        return None
    a+=len("<USER_REQUEST>")
    b=c.find("</USER_REQUEST>",a)
    return c[a:b].strip() if b>=0 else None
def assistant_text(v):
    t=v.get("type")
    if not isinstance(t,str):
        return None
    t=t.upper()
    if "PLANNER_RESPONSE" not in t and "NOTIFY_USER" not in t:
        return None
    c=v.get("content")
    if isinstance(c,dict):
        c=next((c[k] for k in ("response","text","message","content","notification") if isinstance(c.get(k),str)),None)
    if not isinstance(c,str):
        return None
    c=c.strip()
    return c or None
if ev=="Stop":
    path=p.get("transcriptPath")
    if isinstance(path,str) and path.endswith(".jsonl"):
        try:
            with open(path,"rb") as f:
                f.seek(0,2)
                n=f.tell()
                f.seek(max(0,n-2097152))
                data=f.read()
            user=asst=tokens=None
            for line in data.decode("utf-8","replace").splitlines():
                try:
                    v=json.loads(line)
                except Exception:
                    continue
                if not isinstance(v,dict):
                    continue
                u=user_text(v)
                if u is not None:
                    user=u
                    asst=None
                    continue
                a=assistant_text(v)
                if a is not None:
                    asst=a
                    def _n(k):
                        x=v.get(k)
                        return x if isinstance(x,int) and not isinstance(x,bool) else 0
                    t=_n("input_tokens")+_n("cache_read_tokens")
                    tokens=t if t>0 else tokens
            if tokens is not None:
                p["lastInputTokens"]=tokens
            if asst is not None:
                p["lastAssistantMessage"]=asst
            if user is not None:
                p["lastUserMessage"]=user
        except Exception:
            pass
sys.stdout.write(json.dumps(p,separators=(",",":")))
' "$AM_EVENT" 2>/dev/null)
    case "$OUT" in '{'*) PAYLOAD="$OUT" ;; esac
  else
    case "$PAYLOAD" in
      '{}') PAYLOAD="{\"hookEventName\":\"$AM_EVENT\"}" ;;
      '{'*) PAYLOAD="{\"hookEventName\":\"$AM_EVENT\",${PAYLOAD#\{}" ;;
    esac
  fi
  printf '%s' "$PAYLOAD" | "$H" agy "$AM_BOT_ID" - >/dev/null 2>&1 || true
fi
case "$AM_EVENT" in
  SessionStart) am_inject || printf '%s\n' '{"injectSteps":[{"systemMessage":{"systemMessage":"執行 `git commit` 時，**必須**在 commit message 尾端加上獨立一行：`Co-Authored-By: Gemini <noreply@google.com>`（前面空一行；已經有 `Co-Authored-By:` 就不重複加）。"}}]}' ;;
  PreInvocation) am_inject || am_reply ;;
  *) am_reply ;;
esac
exit 0
