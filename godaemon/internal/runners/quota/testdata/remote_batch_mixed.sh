set -- 'cc0' '/home/u/.claude' '100' 'cc1' '/home/u/.claude-1' ''
if command -v python3 >/dev/null 2>&1; then
python3 - "$@" <<'PY'
import json, os, sys
args = sys.argv[1:]
for i in range(0, len(args), 3):
acc, d, prev = args[i], args[i+1], args[i+2]
path = os.path.join(d, '.credentials.json')
try:
mt = str(os.stat(path).st_mtime_ns)
except OSError:
print(f'{acc}\t\tNONE')
continue
if prev and mt == prev:
print(f'{acc}\t{mt}\tKEEP')
continue
val = ''
try:
with open(path) as f:
data = json.load(f)
v = (data.get('claudeAiOauth') or {}).get('refreshTokenExpiresAt')
if isinstance(v, (int, float)) and v > 0:
val = str(int(v))
except Exception:
pass
if val:
print(f'{acc}\t{mt}\tSET\t{val}')
else:
print(f'{acc}\t{mt}\tNONE')
PY
exit 0
fi
check_one() {
ACC="$1"
FILE="$2/.credentials.json"
PREV="$3"
if [ ! -r "$FILE" ]; then
printf '%s\t\tNONE\n' "$ACC"
return
fi
MT=$(stat -c '%Y' "$FILE" 2>/dev/null || stat -f '%m' "$FILE" 2>/dev/null || true)
if [ -n "$PREV" ] && [ "$MT" = "$PREV" ]; then
printf '%s\t%s\tKEEP\n' "$ACC" "$MT"
return
fi
VAL=""
if command -v jq >/dev/null 2>&1; then
VAL=$(jq -r '.claudeAiOauth.refreshTokenExpiresAt // empty | floor' "$FILE" 2>/dev/null || true)
fi
if [ -n "$VAL" ]; then
printf '%s\t%s\tSET\t%s\n' "$ACC" "$MT" "$VAL"
else
printf '%s\t%s\tNONE\n' "$ACC" "$MT"
fi
}
while [ $# -ge 3 ]; do
check_one "$1" "$2" "$3"
shift 3
done
