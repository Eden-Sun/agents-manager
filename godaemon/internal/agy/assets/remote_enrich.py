import json,sys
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
