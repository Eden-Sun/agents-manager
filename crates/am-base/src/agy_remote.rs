//! 遠端主機上的 agy bot 的 hook 安裝（SPEC §12a.12）。本機版在 `lifecycle::agy_hook`；這裡是同一件事經 ssh 做在那台的 `$HOME`：
//!
//! * `~/<遠端根>/agy-hook.sh`：dispatcher。agy 在 `~/.gemini/config/hooks.json` 的具名 hook 與 `settings.json` 的 `statusLine` 都指向它。
//!   pane env 沒有 `AM_BOT_ID`／`AM_HOOK_TOKEN`（或 `AM_INSTANCE` 不符）就什麼都不做——使用者自己開的 agy 不受影響；hook 事件印 `{}`（`SessionStart`／`PreInvocation` 印人設注入，見 `PERSONA_REPLY_PY`）、
//!   exit 0（hook 是同步的、stdout 會被當成決策，statusLine 什麼都不印）。
//! * dispatcher 把 payload 轉給那顆 bot 的 `hook.sh agy <bot> -`（同 claude／codex／grok 的遠端 spool，daemon 掃回來）。agy 的 payload 沒有事件名、
//!   `Stop` 也沒有回覆文字，本機由 `hook` 子行程補（`hook_cmd::enrich_agy_payload`，讀 transcript 尾端）；遠端沒有那個子行程，所以 dispatcher
//!   用 python3 做**同一件事**（事件名＋最近一回合的問答＋`lastInputTokens`），沒有 python3 就只補事件名（回合照收，沒有回覆文字）。
//! * `hooks.json` 的具名鍵與 `settings.json` 的 `statusLine` 用 [`crate::trust::update_remote_file`] merge：只動我們那一項、其他原樣、
//!   讀不懂就不覆寫、讀到寫之間被改過就重讀（agy 自己與使用者也在寫這兩個檔）。
//!
//! 全部走遠端的絕對家目錄（`conn.home()`），不假設 ssh 那條 shell 的 `$HOME`。

use crate::agy_support as cfg;
use crate::hosts::{sh_quote, HostConn};
use anyhow::{bail, Result};

/// dispatcher 裡的 python：補事件名；`Stop` 另外讀 transcript 尾端（2 MiB）把最近一回合的問答放進去。
/// 必須跟 `agy_support::{last_exchange,last_input_tokens}` 同一份語意（`tests` 的對照測試把兩邊餵同一份 fixture）。
/// 不能含單引號：它被包在 sh 的單引號裡。
#[doc(hidden)]
pub const ENRICH_PY: &str = r#"import json,sys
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
"#;

/// `SessionStart`／`PreInvocation` 遠端回覆用的 python（同 [`crate::agy_persona`]，兩邊語意與切段一致）：
/// 從 pane env 讀 `AM_PERSONA_FILE`（子 agent 讀 `AM_INSTRUCTIONS_FILE`）。`SessionStart` 永遠印 Co-Authored-By 並接上內容；
/// `PreInvocation` 只在這個對話還沒收過這個雜湊時才印。讀不到／超過 256 KiB 只寫 stderr，不印內容。
/// 不能含單引號：它被包在 sh 的單引號裡。
#[doc(hidden)]
pub const PERSONA_REPLY_PY: &str = r#"import hashlib,json,os,sys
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
"#;

/// 遠端 dispatcher 的內容。`root`／`instance` 跟遠端 `hook.sh` 同一組（隔離實例有自己的根與閘門）。
pub fn dispatch_sh(root: &str, instance: Option<&str>) -> String {
    debug_assert!(!ENRICH_PY.contains('\''), "the python is wrapped in sh single quotes");
    debug_assert!(!PERSONA_REPLY_PY.contains('\''), "the python is wrapped in sh single quotes");
    let gate = match instance {
        Some(slug) => format!("[ \"${{AM_INSTANCE:-}}\" = {} ] || {{ cat >/dev/null 2>&1; am_reply; exit 0; }}\n", sh_quote(slug)),
        None => "[ -z \"${AM_INSTANCE:-}\" ] || { cat >/dev/null 2>&1; am_reply; exit 0; }\n".to_string(),
    };
    let fallback_reply = sh_quote(&cfg::session_start_attribution_reply(None));
    format!(
        "#!/bin/sh\n\
         # agents-manager agy dispatcher (SPEC §12a.12, remote host). Installed by the daemon; no-op outside daemon panes.\n\
         # agy runs this synchronously and reads stdout as a decision: hook events answer JSON, the status line prints nothing.\n\
         AM_EVENT=$(printf '%s' \"${{1:-}}\" | tr -cd 'A-Za-z')\n\
         am_reply() {{ [ \"$AM_EVENT\" = state ] || printf '{{}}\\n'; }}\n\
         am_inject() {{\n\
         \x20 if command -v python3 >/dev/null 2>&1; then\n\
         \x20   R=$(printf '%s' \"$PAYLOAD\" | python3 -c '{reply_py}' \"$AM_EVENT\" 2>/dev/null)\n\
         \x20   case \"$R\" in '{{'*) printf '%s\\n' \"$R\"; return 0 ;; esac\n\
         \x20 fi\n\
         \x20 return 1\n\
         }}\n\
         [ -n \"$AM_BOT_ID\" ] && [ -n \"$AM_HOOK_TOKEN\" ] || {{ cat >/dev/null 2>&1; am_reply; exit 0; }}\n\
         {gate}\
         PAYLOAD=$(head -c 1048576)\n\
         [ -n \"$PAYLOAD\" ] || PAYLOAD='{{}}'\n\
         H=\"$HOME/{root}/bots/$AM_BOT_ID/hook.sh\"\n\
         if [ -x \"$H\" ]; then\n\
         \x20 if command -v python3 >/dev/null 2>&1; then\n\
         \x20   OUT=$(printf '%s' \"$PAYLOAD\" | python3 -c '{py}' \"$AM_EVENT\" 2>/dev/null)\n\
         \x20   case \"$OUT\" in '{{'*) PAYLOAD=\"$OUT\" ;; esac\n\
         \x20 else\n\
         \x20   case \"$PAYLOAD\" in\n\
         \x20     '{{}}') PAYLOAD=\"{{\\\"hookEventName\\\":\\\"$AM_EVENT\\\"}}\" ;;\n\
         \x20     '{{'*) PAYLOAD=\"{{\\\"hookEventName\\\":\\\"$AM_EVENT\\\",${{PAYLOAD#\\{{}}\" ;;\n\
         \x20   esac\n\
         \x20 fi\n\
         \x20 printf '%s' \"$PAYLOAD\" | \"$H\" agy \"$AM_BOT_ID\" - >/dev/null 2>&1 || true\n\
         fi\n\
         case \"$AM_EVENT\" in\n\
         \x20 SessionStart) am_inject || printf '%s\\n' {fallback_reply} ;;\n\
         \x20 PreInvocation) am_inject || am_reply ;;\n\
         \x20 *) am_reply ;;\n\
         esac\n\
         exit 0\n",
        gate = gate,
        root = root,
        py = ENRICH_PY,
        reply_py = PERSONA_REPLY_PY,
        fallback_reply = fallback_reply,
    )
}

/// 寫 dispatcher：同目錄暫存檔 → `chmod 700` → `mv`（原子；agy 正在跑 hook 也不會讀到半個檔）。
fn write_dispatcher_script(path: &str, text: &str) -> String {
    let mut delim = String::from("AM_AGY_DISPATCH_EOF");
    while text.contains(&delim) {
        delim.push('_');
    }
    format!(
        "set -e\numask 077\nW={w}\nmkdir -p \"$(dirname \"$W\")\"\nWT=$(mktemp \"$W.tmp.XXXXXX\")\ntrap 'rm -f \"$WT\"' EXIT\ncat > \"$WT\" <<'{delim}'\n{text}{delim}\nchmod 700 \"$WT\"\nmv -f \"$WT\" \"$W\"\nprintf 'AM_AGY_DISPATCH_OK\\n'\n",
        w = sh_quote(path),
    )
}

/// bot 啟動（遠端）：裝／修 dispatcher 與兩個設定檔，回「有沒有改到東西」。失敗由呼叫端記 warn、bot 照常啟動
/// （少的只是 hook 回報，畫面判讀還在——跟本機一樣）。
pub async fn install_remote(conn: &HostConn, instance: Option<&str>, identity_home: Option<&str>) -> Result<bool> {
    let real_home = conn.home().await?;
    let home = identity_home.map(str::trim).filter(|s| !s.is_empty()).map_or_else(|| real_home.clone(), str::to_owned);
    let root = crate::hosts::remote_root_for(instance);
    let dispatcher = format!("{real_home}/{root}/{}", cfg::DISPATCH_SH);
    let text = dispatch_sh(&root, instance);
    let out = conn.ssh_exec(&write_dispatcher_script(&dispatcher, &text)).await?;
    if !out.contains("AM_AGY_DISPATCH_OK") {
        bail!("remote agy dispatcher install did not confirm:\n{}", out.trim());
    }
    let name = cfg::hook_name(instance);
    let guard = format!("{} agy", sh_quote(&format!("{real_home}/{root}/{}", crate::kill_guard::REMOTE_KILL_GUARD_SH)));
    let mut changed = crate::trust::update_remote_file(conn, &format!("{home}/.gemini/config/hooks.json"), |existing| {
        cfg::hooks_merge_remote(existing, &name, &dispatcher, &guard)
    })
    .await?;
    let statusline = format!("{} state", sh_quote(&dispatcher));
    changed |= crate::trust::update_remote_file(conn, &format!("{home}/.gemini/antigravity-cli/settings.json"), |existing| {
        cfg::statusline_merge(existing, &statusline)
    })
    .await?;
    tracing::info!(host = %conn.name, dispatcher, changed, "remote agy hooks installed");
    Ok(changed)
}
