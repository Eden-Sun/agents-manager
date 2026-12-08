package memproc

const psTreeEnv = `ps -Awwo pid=,ppid=,rss=,args= 2>/dev/null
echo '---AM-START---'
ps -Awwo pid=,lstart= 2>/dev/null
echo '---AM-ENV---'
if [ "$(uname -s)" = Linux ]; then
  printf '%s\n' '---AM-LINUX-ENV---'
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import glob, base64
for p in glob.glob("/proc/[0-9]*/environ"):
    try:
        with open(p, "rb") as f:
            b = f.read()
        if b:
            print(p[6:-8] + " NUL:" + base64.b64encode(b).decode("ascii"))
    except Exception:
        pass
'
  else
    for f in /proc/[0-9]*/environ; do
      [ -r "$f" ] || continue
      p=${f%/environ}; p=${p#/proc/}
      b=$(base64 "$f" 2>/dev/null) || continue
      e=$(printf '%s' "$b" | tr -d '\n') || continue
      [ -n "$e" ] || continue
      printf '%s NUL:%s\n' "$p" "$e"
    done
  fi
else
  ps -AEwwo pid=,args= 2>/dev/null || true
fi
`
