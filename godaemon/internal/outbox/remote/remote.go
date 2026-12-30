package remote

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

const (
	ListTimeout     = 30 * time.Second
	FileHeadTimeout = 30 * time.Second
	FileIdleTimeout = 60 * time.Second
	FileSlots       = 4
	defaultLsof     = "/usr/sbin/lsof"
	walkMaxDepth    = 32
	shareKeepDays   = 14
)

//go:embed delete_remote.py
var deleteRemotePy string

//go:embed restore_remote.py
var restoreRemotePy string

var (
	slotsMu sync.Mutex
	slots   = map[string]chan struct{}{}
)

func FileSlot(host string) chan struct{} {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	s, ok := slots[host]
	if !ok {
		s = make(chan struct{}, FileSlots)
		slots[host] = s
	}
	return s
}

func RemoteDir(home, instance string, hasInstance bool, botID string) (string, bool) {
	return remoteBotDir(home, instance, hasInstance, botID, "outbox")
}

func RemoteExpiredDir(home, instance string, hasInstance bool, botID string) (string, bool) {
	return remoteBotDir(home, instance, hasInstance, botID, "outbox-expired")
}

func remoteBotDir(home, instance string, hasInstance bool, botID, leaf string) (string, bool) {
	if botID == "" || !strings.HasPrefix(home, "/") {
		return "", false
	}
	for _, r := range home {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	for i := 0; i < len(botID); i++ {
		c := botID[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return "", false
		}
	}
	var parts []string
	for _, part := range strings.Split(home, "/") {
		if part == "" {
			continue
		}
		if part == "." || part == ".." {
			return "", false
		}
		parts = append(parts, part)
	}
	prefix := ""
	if len(parts) > 0 {
		prefix = "/" + strings.Join(parts, "/")
	}
	return prefix + "/" + hosts.RemoteRootFor(instance, hasInstance) + "/" + leaf + "/" + botID, true
}

func UnreachableBody(host string) map[string]any {
	return map[string]any{"reason": "outbox_remote_unreachable", "host": host}
}

func DirectoryIdentityHelpers() string {
	return `am_enter_dir() {
  case "$D" in /*) ;; *) return 1 ;; esac
  CDPATH= cd -P / 2>/dev/null || return 1
  rest=${D#/}
  physical=/
  while [ -n "$rest" ]; do
    case "$rest" in
      */*) part=${rest%%/*}; rest=${rest#*/} ;;
      *) part=$rest; rest= ;;
    esac
    [ -n "$part" ] || continue
    if [ ! -d "$part" ]; then
      if [ -e "$part" ] || [ -L "$part" ]; then return 1; else return 2; fi
    fi
    [ ! -L "$part" ] || return 1
    if [ "$physical" = "/" ]; then expected="/$part"; else expected="$physical/$part"; fi
    CDPATH= cd -P "$part" 2>/dev/null || return 1
    physical=$(pwd -P) || return 1
    [ "$physical" = "$expected" ] || return 1
  done
  [ "$D" -ef . ]
}
am_dir_same() {
  [ ! -L "$D" ] && [ "$D" -ef . ]
}
`
}

func ListScript(dir string, keepDays int) string {
	return listScriptInner(dir, "", "", defaultLsof, false, keepDays, false)
}

func ListScriptKeep(dir string) string {
	return listScriptInner(dir, "", "", defaultLsof, true, 0, false)
}

func ListExpiredScript(expiredDir string, keepDays int) string {
	return listScriptInner(expiredDir, "", "", defaultLsof, false, keepDays, true)
}

func ListScriptRaceWithLsof(dir, beforeOpen, afterOpen, lsofPath string) string {
	return listScriptInner(dir, beforeOpen, afterOpen, lsofPath, false, 0, false)
}

const expiredPurgeShell = `if [ ! -L "$EB" ] && [ ! -L "$ED" ] && [ -d "$ED" ]; then
  find "$ED" -mindepth 1 -type f -mmin +%d -cmin +%d -delete 2>/dev/null
  find "$ED" -mindepth 1 -type d -empty -delete 2>/dev/null
fi
`

const blockedShell = `am_blocked() {
  am_low=$(printf '/%s/' "$1" | LC_ALL=C tr 'A-Z' 'a-z')
  case "$am_low" in
    */.*|*.sqlite*|*.db/*|*.db-*|*.db.*) return 0 ;;
    *.pem/*|*.key/*|*.p12/*|*.pfx/*|*.jks/*|*.keystore/*|*.ppk/*|*.kdbx/*|*.env/*|*.token/*|*.keychain/*|*.keychain-db/*) return 0 ;;
    */auth.json/*|*/credentials.json/*|*/application_default_credentials.json/*|*/hosts.yml/*|*/ui-token/*) return 0 ;;
    */id_rsa*|*/id_ed25519*|*/id_ecdsa*|*/id_dsa*) return 0 ;;
  esac
  am_head=$(head -c 64 < "$2" 2>/dev/null | od -An -v -tx1 | tr -s ' \n' ' ')
  case "$am_head" in
    " 53 51 4c 69 74 65 20 66 6f 72 6d 61 74 20 33 00 "*) return 0 ;;
    " 2d 2d 2d 2d 2d 42 45 47 49 4e"*" 50 52 49 56 41 54 45 20 4b 45 59 "*) return 0 ;;
  esac
  return 1
}
`

func moveExpiredPreamble(ttlMin, keepDays int) string {
	keepMin := outbox.ExpiredKeepDaysOrDefault(keepDays) * 1440
	return blockedShell + fmt.Sprintf(`umask 077
EB=${D%%/*/*}/outbox-expired
ED=$EB/${D##*/}
am_prepare_expired() {
  if [ -L "$EB" ] || [ -L "$ED" ]; then return 1; fi
  if [ ! -d "$EB" ]; then mkdir "$EB" 2>/dev/null || [ -d "$EB" ] || return 1; fi
  if [ ! -d "$ED" ]; then mkdir "$ED" 2>/dev/null || [ -d "$ED" ] || return 1; fi
  [ ! -L "$EB" ] && [ ! -L "$ED" ] && [ -d "$ED" ]
}
am_ensure_subdir() {
  am_dst_dir=$ED
  rest=$1
  while [ -n "$rest" ]; do
    case "$rest" in
      */*) comp=${rest%%%%/*}; rest=${rest#*/} ;;
      *) comp=$rest; rest= ;;
    esac
    am_dst_dir=$am_dst_dir/$comp
    if [ -L "$am_dst_dir" ]; then return 1; fi
    if [ ! -d "$am_dst_dir" ]; then mkdir "$am_dst_dir" 2>/dev/null || [ -d "$am_dst_dir" ] || return 1; fi
  done
}
am_move_one() {
  f=$1
  rel=${f#./}
  case "$rel" in *[[:cntrl:]]*) return 0 ;; esac
  sub=${rel%%/*}
  if [ "$sub" = "$rel" ]; then sub=; fi
  am_ensure_subdir "$sub" || return 0
  base=${rel##*/}
  stem=$base; ext=
  case "$base" in
    *.*) stem=${base%%.*}; ext=.${base##*.} ;;
  esac
  case "$stem" in '') stem=$base; ext= ;; esac
  dst=$am_dst_dir/$base
  n=1
  while [ -e "$dst" ] || [ -L "$dst" ]; do n=$((n + 1)); dst=$am_dst_dir/$stem" ($n)"$ext; done
  mv "$f" "$dst" 2>/dev/null || return 0
  chmod 600 "$dst" 2>/dev/null
  touch "$dst" 2>/dev/null
}
am_ready=
if am_prepare_expired; then am_ready=1; fi
am_nl='
'
find . -mindepth 1 -type f -mmin +%d -cmin +%d -path "*$am_nl*" -delete 2>/dev/null
am_old=$(mktemp 2>/dev/null) || { printf 'AM_OUTBOX_UNTRUSTED\n'; exit 0; }
if ! find . -mindepth 1 -type f -mmin +%d -cmin +%d -print > "$am_old" 2>/dev/null; then
  rm -f "$am_old"
  printf 'AM_OUTBOX_UNTRUSTED\n'
  exit 0
fi
while IFS= read -r f; do
  if am_blocked "${f#./}" "$f"; then rm -f -- "$f"; elif [ -n "$am_ready" ]; then am_move_one "$f"; fi
done < "$am_old"
rm -f "$am_old"
find . -mindepth 1 -type d -empty -delete 2>/dev/null
`+fmt.Sprintf(expiredPurgeShell, keepMin, keepMin), ttlMin, ttlMin, ttlMin, ttlMin)
}

func purgeExpiredPreamble(keepDays int) string {
	keepMin := outbox.ExpiredKeepDaysOrDefault(keepDays) * 1440
	return "EB=${D%/*}\nED=$D\n" + fmt.Sprintf(expiredPurgeShell, keepMin, keepMin)
}

func listScriptInner(dir, beforeOpen, afterOpen, lsofPath string, keep bool, keepDays int, expiredOnly bool) string {
	gc := ""
	if expiredOnly {
		gc = purgeExpiredPreamble(keepDays)
	} else if !keep {
		gc = moveExpiredPreamble(outbox.TTLSecs/60, keepDays)
	}
	return "D=" + hosts.SHQuote(dir) + "\n" + DirectoryIdentityHelpers() + `
am_enter_dir
enter_status=$?
case "$enter_status" in
  0) ;;
  2) printf 'AM_OUTBOX_OK\nAM_OUTBOX_DONE\n'; exit 0 ;;
  *) printf 'AM_OUTBOX_UNTRUSTED\n'; exit 0 ;;
esac
` + gc + `
if stat -c %Y . >/dev/null 2>&1; then G=1; elif [ -n "$(stat -L -f '%z %m %c' . 2>/dev/null)" ]; then G=; else printf 'AM_OUTBOX_UNTRUSTED\n'; exit 0; fi
if [ -n "$G" ] && stat -L -c '%.9Y' . >/dev/null 2>&1; then MF=ns; elif [ -n "$G" ]; then MF=gnu; else MF=bsd; fi
printf 'AM_OUTBOX_OK\n'
am_list_entry() {
  exec 3<&-
  exec 3< "$F" || return 0
  ` + afterOpen + `
  if ! am_dir_same || [ -L "$F" ] || [ ! -f "$F" ]; then exec 3<&-; return 0; fi
  cur=.
  rest=${F#./}
  while case "$rest" in */*) true;; *) false;; esac; do
    comp=${rest%%/*}
    rest=${rest#*/}
    cur="$cur/$comp"
    if [ -L "$cur" ] || [ ! -d "$cur" ]; then exec 3<&-; return 0; fi
  done
  ` + admin.FileIdentityHelpers(lsofPath) + `
  if ! am_same; then exec 3<&-; return 0; fi
  case "$MF" in
    ns) m=$(stat -L -c '%s %Y %Z %.9Y %.9Z' /dev/fd/3) || { exec 3<&-; return 0; } ;;
    gnu) m=$(stat -L -c '%s %Y %Z' /dev/fd/3) || { exec 3<&-; return 0; } ;;
    *) m=$(stat -L -f '%z %m %c' /dev/fd/3) || { exec 3<&-; return 0; } ;;
  esac
  if ! am_singlelink; then exec 3<&-; return 0; fi
  h=$(head -c 64 <&3 | od -An -tx1 | tr -d ' \n')
  printf '%s\t%s\t%s\n' "$m" "$h" "$N"
  exec 3<&-
}
find . -mindepth 1 -maxdepth 33 \( -name '.*' -prune \) -o \( -type f ! -name '.*' -print \) 2>/dev/null | while IFS= read -r f; do
  [ -f "$f" ] && [ ! -L "$f" ] || continue
  N=${f#./}
  case "$N" in *[[:cntrl:]]*) continue;; esac
  F="$f"
  ` + beforeOpen + `
  am_list_entry 2>/dev/null
done
printf 'AM_OUTBOX_DONE\n'
`
}

func HexBytes(hex string) []byte {
	out := []byte{}
	for i := 0; i < len(hex)/2; i++ {
		v, err := strconv.ParseUint(hex[i*2:i*2+2], 16, 8)
		if err != nil {
			continue
		}
		out = append(out, byte(v))
	}
	return out
}

func agyOutboxName(name string) bool {
	_, _, ok := outbox.AgyOutboxName(name)
	return ok
}

type Entry struct {
	Name          string  `json:"name"`
	Size          uint64  `json:"size"`
	Modified      uint64  `json:"modified"`
	Landed        uint64  `json:"landed"`
	Version       string  `json:"version,omitempty"`
	VersionNs     string  `json:"version_ns,omitempty"`
	ExpiresAt     *uint64 `json:"expires_at"`
	RemainingSecs *uint64 `json:"remaining_secs"`
}

func ParseList(out string, now uint64) ([]Entry, bool) { return parseListWith(out, now, false) }

func ParseListKeep(out string, now uint64) ([]Entry, bool) { return parseListWith(out, now, true) }

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func parseSecNs(s string) (uint64, bool) {
	sec, frac, _ := strings.Cut(s, ".")
	if len(frac) > 9 {
		return 0, false
	}
	secs, err := strconv.ParseUint(sec, 10, 64)
	if err != nil || secs > 9_000_000_000 {
		return 0, false
	}
	var nanos uint64
	if frac != "" {
		n, err := strconv.ParseUint(frac+strings.Repeat("0", 9-len(frac)), 10, 64)
		if err != nil {
			return 0, false
		}
		nanos = n
	}
	return secs*1_000_000_000 + nanos, true
}

type listRow struct {
	name                   string
	size, modified, landed uint64
	version, versionNs     string
}

func parseListRows(out string) ([]listRow, bool) {
	payload, ok := strings.CutPrefix(out, "AM_OUTBOX_OK\n")
	if !ok {
		return nil, false
	}
	payload, ok = strings.CutSuffix(payload, "AM_OUTBOX_DONE\n")
	if !ok {
		return nil, false
	}
	var files []listRow
	for _, line := range rustLines(payload) {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) < 3 {
			continue
		}
		meta := strings.Fields(parts[0])
		if len(meta) < 2 {
			continue
		}
		size, err1 := strconv.ParseUint(meta[0], 10, 64)
		modified, err2 := strconv.ParseUint(meta[1], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		var changed uint64
		if len(meta) > 2 {
			if c, err := strconv.ParseUint(meta[2], 10, 64); err == nil {
				changed = c
			}
		}
		var version, versionNs string
		if len(meta) > 4 {
			mtimeNs, ok1 := parseSecNs(meta[3])
			ctimeNs, ok2 := parseSecNs(meta[4])
			if ok1 && ok2 {
				version = fmt.Sprintf("%d-%d-%d", size, mtimeNs, ctimeNs)
				versionNs = strconv.FormatUint(max(mtimeNs, ctimeNs), 10)
			}
		}
		name := parts[2]
		if _, ok := SafeName("", name); !ok || agyOutboxName(name) || outbox.ContentIsWithheld(HexBytes(parts[1])) {
			continue
		}
		files = append(files, listRow{name, size, modified, max(modified, changed), version, versionNs})
	}
	return files, true
}

func parseListWith(out string, now uint64, keep bool) ([]Entry, bool) {
	files, ok := parseListRows(out)
	if !ok {
		return nil, false
	}
	sort.SliceStable(files, func(i, j int) bool {
		a, b := files[i], files[j]
		return outbox.ListOrderLess(int64(a.landed), int64(a.modified), int64(b.landed), int64(b.modified), a.name, b.name)
	})
	if len(files) > outbox.MaxEntries {
		files = files[:outbox.MaxEntries]
	}
	entries := make([]Entry, 0, len(files))
	for _, f := range files {
		e := Entry{Name: f.name, Size: f.size, Modified: f.modified, Landed: f.landed, Version: f.version, VersionNs: f.versionNs}
		if !keep {
			exp := f.landed + outbox.TTLSecs
			rem := uint64(0)
			if exp > now {
				rem = exp - now
			}
			e.ExpiresAt, e.RemainingSecs = &exp, &rem
		}
		entries = append(entries, e)
	}
	return entries, true
}

func ParseExpiredList(out string, keepDays int) ([]outbox.ExpiredFile, bool) {
	rows, ok := parseListRows(out)
	if !ok {
		return nil, false
	}
	keep := int64(outbox.ExpiredKeepDaysOrDefault(keepDays)) * 86400
	files := make([]outbox.ExpiredFile, 0, len(rows))
	for _, r := range rows {
		files = append(files, outbox.ExpiredFile{Name: r.name, Size: int64(r.size), ExpiredAt: int64(r.landed), DeleteAt: int64(r.landed) + keep})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].ExpiredAt != files[j].ExpiredAt {
			return files[i].ExpiredAt > files[j].ExpiredAt
		}
		return files[i].Name < files[j].Name
	})
	if len(files) > outbox.MaxEntries {
		files = files[:outbox.MaxEntries]
	}
	return files, true
}

func ExpiredListBody(host string, keepDays int, out string, execErr error) map[string]any {
	keepDays = outbox.ExpiredKeepDaysOrDefault(keepDays)
	if execErr != nil {
		return map[string]any{"files": []any{}, "keep_days": keepDays, "reason": "outbox_remote_unreachable", "host": host}
	}
	files, ok := ParseExpiredList(out, keepDays)
	if !ok {
		return map[string]any{"files": []any{}, "keep_days": keepDays, "reason": "outbox_untrusted"}
	}
	return map[string]any{"files": files, "keep_days": keepDays}
}

func ListBody(dir, host string, keep bool, out string, execErr error, now uint64) map[string]any {
	var ttl any = uint64(outbox.TTLSecs)
	if keep {
		ttl = nil
	}
	if execErr != nil {
		return map[string]any{"files": []Entry{}, "ttl_secs": ttl, "reason": "outbox_remote_unreachable", "host": host}
	}
	files, ok := parseListWith(out, now, keep)
	if !ok {
		return map[string]any{"files": []Entry{}, "ttl_secs": ttl, "reason": "outbox_untrusted"}
	}
	if keep {
		return map[string]any{"dir": dir, "host": host, "ttl_secs": nil, "kept": true, "keep_days": shareKeepDays, "files": files}
	}
	return map[string]any{"dir": dir, "host": host, "ttl_secs": uint64(outbox.TTLSecs), "files": files}
}

func DisconnectedListBody(host string, keep bool) map[string]any {
	b := UnreachableBody(host)
	b["files"] = []Entry{}
	if keep {
		b["ttl_secs"] = nil
	} else {
		b["ttl_secs"] = uint64(outbox.TTLSecs)
	}
	return b
}

func SafeName(dir, requested string) (string, bool) {
	name := requested
	if dir != "" {
		if rest, ok := strings.CutPrefix(requested, dir); ok {
			if r, ok := strings.CutPrefix(rest, "/"); ok {
				name = r
			}
		}
	}
	if name == "" || strings.ContainsAny(name, "\x00\n\r\\") {
		return "", false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	parts := strings.Split(name, "/")
	if len(parts) > walkMaxDepth+1 {
		return "", false
	}
	for _, p := range parts {
		if p == "" || strings.HasPrefix(p, ".") || p == ".." || outbox.WithheldName(p) {
			return "", false
		}
	}
	return name, true
}

func FileScript(dir, name string) string {
	return FileScriptRaceWithLsof(dir, name, "", "", defaultLsof)
}

func FileScriptRaceWithLsof(dir, name, gap, afterPathChecks, lsofPath string) string {
	return fileScript(dir, name, gap, afterPathChecks, lsofPath, `printf 'AM_OUTBOX_FILE %s\n' "$sz"
if [ "$sz" -gt 0 ]; then head -c "$sz" <&3; fi`)
}

func RangeScript(dir, name string, spec outbox.RangeSpec) string {
	return RangeScriptRace(dir, name, spec, "", defaultLsof)
}

func RangeScriptRace(dir, name string, spec outbox.RangeSpec, afterProbe, lsofPath string) string {
	bound := func(v, most int64) string {
		if v < 0 {
			return ""
		}
		return strconv.FormatInt(min(v, most), 10)
	}
	return fileScript(dir, name, "", "", lsofPath, `if [ -n "$G" ]; then
  mt=$(stat -L -c '%Y' /dev/fd/3 2>/dev/null)
else
  mt=$(stat -L -f '%m' /dev/fd/3 2>/dev/null)
fi
case "$mt" in ''|*[!0-9]*) printf 'AM_OUTBOX_MISSING\n'; exit 0;; esac
A=`+bound(spec.First, outbox.MaxBytes+1)+`
B=`+bound(spec.Last, outbox.MaxBytes)+`
hl=$sz
if [ "$hl" -gt 64 ]; then hl=64; fi
off=0
len=0
if [ -z "$A" ]; then
  if [ "$B" -gt 0 ] && [ "$sz" -gt 0 ]; then
    len=$B
    if [ "$len" -gt "$sz" ]; then len=$sz; fi
    off=$((sz - len))
  fi
elif [ "$A" -lt "$sz" ]; then
  off=$A
  end=$((sz - 1))
  if [ -n "$B" ] && [ "$B" -lt "$end" ]; then end=$B; fi
  len=$((end - off + 1))
fi
printf 'AM_OUTBOX_RANGE %s %s %s %s\n' "$sz" "$mt" "$off" "$len"
`+afterProbe+`
if [ "$hl" -gt 0 ]; then dd bs=64 count=1 <&3; fi
from=$off
if [ "$from" -lt "$hl" ]; then from=$hl; fi
n=$((off + len - from))
if [ "$n" -gt 0 ]; then
  rel=$((from - hl))
  q=$((rel / 65536))
  if [ "$q" -gt 0 ]; then dd bs=65536 count="$q" of=/dev/null <&3; fi
  dd bs=65536 <&3 | tail -c +$((rel % 65536 + 1)) | head -c "$n"
fi`)
}

func fileScript(dir, name, gap, afterPathChecks, lsofPath, emit string) string {
	return "D=" + hosts.SHQuote(dir) + "\n" + DirectoryIdentityHelpers() + `
if ! am_enter_dir; then printf 'AM_OUTBOX_MISSING\n'; exit 0; fi
F=./` + hosts.SHQuote(name) + `
cur=.
rest=${F#./}
while case "$rest" in */*) true;; *) false;; esac; do
  comp=${rest%%/*}
  rest=${rest#*/}
  cur="$cur/$comp"
  if [ -L "$cur" ] || [ ! -d "$cur" ]; then printf 'AM_OUTBOX_MISSING\n'; exit 0; fi
done
if stat -c %Y . >/dev/null 2>&1; then G=1; else G=; fi
` + admin.FileIdentityHelpers(lsofPath) + `
{
` + gap + `
if ! am_dir_same || [ -L "$F" ] || [ ! -f "$F" ]; then printf 'AM_OUTBOX_MISSING\n'; exit 0; fi
` + afterPathChecks + `
if ! am_same || ! am_singlelink; then printf 'AM_OUTBOX_MISSING\n'; exit 0; fi
if [ -n "$G" ]; then
  sz=$(stat -L -c '%s' /dev/fd/3 2>/dev/null)
else
  sz=$(stat -L -f '%z' /dev/fd/3 2>/dev/null)
fi
case "$sz" in ''|*[!0-9]*) printf 'AM_OUTBOX_MISSING\n'; exit 0;; esac
if [ "$sz" -gt ` + strconv.FormatUint(outbox.MaxBytes, 10) + ` ]; then printf 'AM_OUTBOX_TOO_LARGE %s\n' "$sz"; exit 0; fi
` + emit + `
exit 0
} 2>/dev/null 3< "$F" || printf 'AM_OUTBOX_MISSING\n'
`
}

type OpeningKind int

const (
	OpeningMissing OpeningKind = iota
	OpeningTooLarge
	OpeningFile
	OpeningRange
)

type Opening struct {
	Kind OpeningKind
	Len  uint64
	Head []byte

	Modified uint64
	Start    uint64
	Count    uint64
}

func digits(s string) (uint64, bool) {
	if s == "" || len(s) > 20 {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

var errProtocol = errors.New("outbox remote: protocol error")

func ReadOpening(r *bufio.Reader) (Opening, error) {
	var line []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			return Opening{}, err
		}
		if b == '\n' {
			break
		}
		if len(line) >= 64 {
			return Opening{}, errProtocol
		}
		line = append(line, b)
	}
	s := string(line)
	if !utf8.Valid(line) {
		return Opening{}, errProtocol
	}
	s = strings.TrimRightFunc(s, unicode.IsSpace)
	if s == "AM_OUTBOX_MISSING" {
		return Opening{Kind: OpeningMissing}, nil
	}
	if n, ok := strings.CutPrefix(s, "AM_OUTBOX_TOO_LARGE "); ok {
		v, ok := digits(n)
		if !ok {
			return Opening{}, errProtocol
		}
		return Opening{Kind: OpeningTooLarge, Len: v}, nil
	}
	if n, ok := strings.CutPrefix(s, "AM_OUTBOX_RANGE "); ok {
		f := strings.Split(n, " ")
		if len(f) != 4 {
			return Opening{}, errProtocol
		}
		var v [4]uint64
		for i, part := range f {
			if v[i], ok = digits(part); !ok {
				return Opening{}, errProtocol
			}
		}
		if v[0] > outbox.MaxBytes || v[2] > v[0] || v[3] > v[0]-v[2] {
			return Opening{}, errProtocol
		}
		head := make([]byte, min(v[0], 64))
		if _, err := io.ReadFull(r, head); err != nil {
			return Opening{}, err
		}
		return Opening{Kind: OpeningRange, Len: v[0], Head: head, Modified: v[1], Start: v[2], Count: v[3]}, nil
	}
	n, ok := strings.CutPrefix(s, "AM_OUTBOX_FILE ")
	if !ok {
		return Opening{}, errProtocol
	}
	l, ok := digits(n)
	if !ok || l > outbox.MaxBytes {
		return Opening{}, errProtocol
	}
	head := make([]byte, min(l, 64))
	if _, err := io.ReadFull(r, head); err != nil {
		return Opening{}, err
	}
	return Opening{Kind: OpeningFile, Len: l, Head: head}, nil
}

func DeleteCommand() string {
	return "if command -v python3 >/dev/null 2>&1; then exec python3 -I -c " + hosts.SHQuote(deleteRemotePy) + "; fi; printf 'unavailable\\n'"
}

func RestoreCommand() string {
	return "if command -v python3 >/dev/null 2>&1; then exec python3 -I -c " + hosts.SHQuote(restoreRemotePy) + "; fi; printf 'unavailable\\n'"
}

func RestorePayload(expiredDir, liveDir, name string) ([]byte, error) {
	return json.Marshal([]string{expiredDir, liveDir, name})
}

type RestoreOutcome int

const (
	RestoreDone RestoreOutcome = iota
	RestoreGone
	RestoreInvalid
	RestoreChanged
	RestoreUnavailable
	RestoreFailed
)

func ParseRestoreResult(out string) (string, RestoreOutcome, string) {
	s := strings.TrimSpace(out)
	if rest, ok := strings.CutPrefix(s, "restored "); ok && rest != "" {
		return rest, RestoreDone, ""
	}
	switch s {
	case "gone":
		return "", RestoreGone, ""
	case "untrusted":
		return "", RestoreInvalid, ""
	case "changed":
		return "", RestoreChanged, ""
	case "unavailable":
		return "", RestoreUnavailable, ""
	default:
		if m, ok := strings.CutPrefix(s, "failed: "); ok {
			return "", RestoreFailed, m
		}
		return "", RestoreFailed, "remote outbox restore failed"
	}
}

func DeletePayload(dir, name string) ([]byte, error) {
	return json.Marshal([]string{dir, name})
}

type DeleteOutcome int

const (
	DeleteDone DeleteOutcome = iota
	DeleteGone
	DeleteInvalid
	DeleteChanged
	DeleteUnavailable
	DeleteFailed
)

func ParseDeleteResult(out string) (DeleteOutcome, string) {
	switch s := strings.TrimSpace(out); s {
	case "deleted":
		return DeleteDone, ""
	case "gone":
		return DeleteGone, ""
	case "untrusted":
		return DeleteInvalid, ""
	case "changed":
		return DeleteChanged, ""
	case "unavailable":
		return DeleteUnavailable, ""
	default:
		if m, ok := strings.CutPrefix(s, "failed: "); ok {
			return DeleteFailed, m
		}
		return DeleteFailed, "remote outbox delete failed"
	}
}
