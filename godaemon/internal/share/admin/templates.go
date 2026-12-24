package admin

const (
	tplCommonHeader = `umask 077
LC_ALL=C; export LC_ALL
if stat -c %Y . >/dev/null 2>&1; then G=1; else G=; fi
{dir_helpers}
{file_helpers}
`
	tplResolveFolder = `{header}
D={d}
am_enter_dir
case "$?" in
  0) ;;
  2) printf 'AM_RFS1\nERR 8\nNOTFOUND\nAM_RFS_DONE\n'; exit 0 ;;
  *) printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0 ;;
esac
P=$(pwd -P)
H=$(cd -P "$HOME" 2>/dev/null && pwd -P || printf '%s' "$HOME")
R=$(cd -P "$HOME/{root_rel}" 2>/dev/null && pwd -P || printf '%s' "$HOME/{root_rel}")
if [ -O . ]; then O=1; else O=0; fi
printf 'AM_RFS1\n'
printf 'PHYSICAL %d\n%s\n' "${{#P}}" "$P"
printf 'HOME %d\n%s\n' "${{#H}}" "$H"
printf 'ROOT %d\n%s\n' "${{#R}}" "$R"
printf 'OWNED %d\n%s\n' "${{#O}}" "$O"
printf 'AM_RFS_DONE\n'
`
	tplCreateFolder = `{header}
mkdir -m 700 -p {root_quoted} 2>/dev/null
D={root_quoted}
am_enter_dir || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
N={name_quoted}
if [ -e "$N" ] || [ -L "$N" ]; then
  printf 'AM_RFS1\nERR 6\nEXISTS\nAM_RFS_DONE\n'; exit 0
fi
if ! mkdir -m 700 -- "$N" 2>/dev/null; then
  if [ -e "$N" ] || [ -L "$N" ]; then
    printf 'AM_RFS1\nERR 6\nEXISTS\nAM_RFS_DONE\n'; exit 0
  else
    printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
  fi
fi
P=$(cd -P -- "$N" 2>/dev/null && pwd -P)
if [ -z "$P" ]; then
  printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
fi
printf 'AM_RFS1\n'
printf 'PATH %d\n%s\n' "${{#P}}" "$P"
printf 'AM_RFS_DONE\n'
`
	tplRemoveCreatedFolder = `{header}
D={ws_quoted}
am_enter_dir || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
rmdir inbox 2>/dev/null || true
cd -P .. 2>/dev/null || true
rmdir {base_quoted} 2>/dev/null || true
printf 'AM_RFS1\nOK 0\n\nAM_RFS_DONE\n'
`
	tplEnsureInbox = `{header}
D={ws_quoted}
am_enter_dir
case "$?" in
  0) ;;
  2) printf 'AM_RFS1\nERR 8\nNOTFOUND\nAM_RFS_DONE\n'; exit 0 ;;
  *) printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0 ;;
esac
if [ -e inbox ] || [ -L inbox ]; then
  if [ -L inbox ] || [ ! -d inbox ]; then
    printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
  fi
  chmod 700 inbox 2>/dev/null || true
else
  mkdir -m 700 inbox 2>/dev/null || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
fi
cd -P inbox 2>/dev/null || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
if [ ! "$D/inbox" -ef . ]; then
  printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
fi
printf 'AM_RFS1\nOK 0\n\nAM_RFS_DONE\n'
`
	tplInstructions = `{header}
D={ws_quoted}
am_enter_dir || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
printf 'AM_RFS1\n'

read_one() {{
  label=$1
  rel=$2
  F=$rel
  if [ ! -f "$F" ] || [ -L "$F" ]; then return 0; fi
  exec 3< "$F" || return 0
  if ! am_same; then exec 3<&-; return 0; fi
  if ! am_singlelink; then exec 3<&-; return 0; fi
  content=$(head -c 32768 <&3)
  exec 3<&-
  [ -n "$content" ] || return 0
  payload=$(printf '%s\t%s' "$label" "$content")
  len=$(printf '%s' "$payload" | wc -c | tr -d ' ')
  printf 'FILE %d\n%s\n' "$len" "$payload"
}}

for f in CLAUDE.md .claude/CLAUDE.md AGENTS.md; do
  [ -f "$f" ] && read_one "資料夾的指示:$f" "$f"
done

read_mem_dir() {{
  mdir=$1
  [ -d "$mdir" ] || return 0
  if [ -f "$mdir/MEMORY.md" ]; then
    read_one "記憶:$mdir/MEMORY.md" "$mdir/MEMORY.md"
  fi
  cnt=0
  for f in "$mdir"/*.md; do
    [ -f "$f" ] || continue
    bn=${{f##*/}}
    [ "$bn" = "MEMORY.md" ] && continue
    case "$bn" in .*|'*') continue;; esac
    cnt=$((cnt+1))
    if [ "$cnt" -gt 64 ]; then break; fi
    read_one "記憶:$mdir/$bn" "$f"
  done
}}

read_mem_dir "memory"
read_mem_dir ".claude/memory"

printf 'AM_RFS_DONE\n'
`
	tplWritePrivateFiles = `{header}
mkdir -m 700 -p {dir_quoted} 2>/dev/null
D={dir_quoted}
am_enter_dir || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}

if command -v sha256sum >/dev/null 2>&1; then
  shacmd="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  shacmd="shasum -a 256"
else
  printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
fi

# 解碼 stdin 的 AM_RFS1 框並寫入
IFS= read -r line
[ "$line" = "{ver}" ] || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}

printf 'AM_RFS1\n'
while IFS= read -r line; do
  [ "$line" = "{done_tag}" ] && break
  case "$line" in
    FILE\ *)
      len=${{line#FILE }}
      # ` + "`" + `dd bs=1` + "`" + ` 剛好讀 $len 位元組：BSD（macOS）的 ` + "`" + `head -c` + "`" + ` 會從 pipe 多讀一整塊，後面的檔案框就被吃掉
      # （#1964：macOS 上只有第一個檔回 HASH，其餘 Untrusted）。
      payload=$(dd bs=1 count="$len" 2>/dev/null)
      name=${{payload%%	*}}
      data=${{payload#*	}}
      tmp=$(mktemp ./tmp.XXXXXX 2>/dev/null) || {{ printf 'ERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
      chmod 600 "$tmp"
      printf '%s' "$data" > "$tmp"
      mv -f "$tmp" "$name"
      chmod 600 "$name"
      hash=$($shacmd "$name" | awk '{{print $1}}')
      res=$(printf '%s\t%s' "$name" "$hash")
      rlen=$(printf '%s' "$res" | wc -c | tr -d ' ')
      printf 'HASH %d\n%s\n' "$rlen" "$res"
      # 跳過 payload 後的換行
      dd bs=1 count=1 >/dev/null 2>&1
      ;;
    *)
      printf 'ERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
      ;;
  esac
done
printf 'AM_RFS_DONE\n'
`
	tplMarkShareKeep = `{header}
D={outbox_quoted}
if [ "{keep_flag}" = "1" ]; then
  mkdir -m 700 -p "$D" 2>/dev/null
  am_enter_dir || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
  # outbox 是 bot 能寫的地方：標記檔若被換成符號連結，` + "`" + `touch` + "`" + `／` + "`" + `chmod` + "`" + ` 會改到別的檔。先拆掉連結，再用 noclobber 建（O_EXCL，不寫穿）。
  [ -L .am-share-keep ] && rm -f .am-share-keep
  if [ ! -e .am-share-keep ]; then
    ( set -C; printf 'share bot outbox: share retention policy (SPEC 20, #850)\n' > .am-share-keep ) 2>/dev/null
  fi
else
  if am_enter_dir; then
    rm -f .am-share-keep
  fi
fi
printf 'AM_RFS1\nOK 0\n\nAM_RFS_DONE\n'
`
	tplInboxWrite = `{header}
D={ws_quoted}/inbox
am_enter_dir || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}

total_size=0
file_count=0
for f in ./*; do
  [ -f "$f" ] && [ ! -L "$f" ] || continue
  file_count=$((file_count + 1))
  if [ -n "$G" ]; then
    sz=$(stat -L -c '%s' "$f" 2>/dev/null) || continue
  else
    sz=$(stat -L -f '%z' "$f" 2>/dev/null) || continue
  fi
  total_size=$((total_size + sz))
done

new_size=$((total_size + {data_len}))
new_count=$((file_count + 1))
if [ "$new_size" -gt {max_bytes} ] || [ "$new_count" -gt {max_files} ]; then
  printf 'AM_RFS1\nERR 4\nFULL\nAM_RFS_DONE\n'; exit 0
fi

N={name_quoted}
if [ -e "$N" ] || [ -L "$N" ]; then
  printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
fi

# 從建檔到寫完只用同一個可寫 fd（#1030）：` + "`" + `set -C` + "`" + ` 下的 ` + "`" + `exec 3>` + "`" + ` 是 O_CREAT|O_EXCL（不跟符號連結），
# 之後不再用路徑重開——以前這裡驗完關掉讀取 fd，再 ` + "`" + `head > "$N"` + "`" + ` 用名字寫，中間被換成符號連結就會寫穿到 workspace 外。
# 權限靠標頭的 ` + "`" + `umask 077` + "`" + ` 在建檔當下就是 0600。
set -C
exec 3>"$N" || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
set +C
F="$N"
# 刪檔只在名稱仍指向我們建立的那個 inode 時才做（攻擊者換進來的檔不碰）。要在關 fd 之前做，` + "`" + `-ef /dev/fd/3` + "`" + ` 才比得到。
am_drop_own() {{
  if [ ! -L "$N" ] && [ "$N" -ef /dev/fd/3 ]; then rm -f "$N"; fi
}}
am_give_up() {{
  am_drop_own
  exec 3>&-
  printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
}}
if ! am_same || ! am_singlelink; then am_give_up; fi
{race}
head -c {data_len} >&3
if [ -n "$G" ]; then sz=$(stat -L -c '%s' /dev/fd/3 2>/dev/null); else sz=$(stat -L -f '%z' /dev/fd/3 2>/dev/null); fi
if [ "$sz" != {data_len} ] || ! am_same || ! am_singlelink; then am_give_up; fi
exec 3>&-

printf 'AM_RFS1\nOK 0\n\nAM_RFS_DONE\n'
`
	tplInboxHasCheck = `F={qn}
if [ -f "$F" ] && [ ! -L "$F" ]; then
  exec 3< "$F" 2>/dev/null
  if [ $? -eq 0 ]; then
    if am_same && am_singlelink; then res="${{res}}1"; else res="${{res}}0"; fi
    exec 3<&-
  else
    res="${{res}}0"
  fi
else
  res="${{res}}0"
fi
`
	tplInboxHas = `{header}
D={ws_quoted}/inbox
am_enter_dir || {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
res=""
{checks}
len=${{#res}}
printf 'AM_RFS1\n'
printf 'HAS %d\n%s\n' "$len" "$res"
printf 'AM_RFS_DONE\n'
`
	tplOutboxList = `{header}
D={outbox_quoted}
am_enter_dir
case "$?" in
  0) ;;
  2) printf 'AM_RFS1\nAM_RFS_DONE\n'; exit 0 ;;
  *) printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0 ;;
esac

printf 'AM_RFS1\n'
for f in ./*; do
  [ -f "$f" ] && [ ! -L "$f" ] || continue
  N=${{f##*/}}
  case "$N" in *[[:cntrl:]]*) continue;; esac
  F="$f"
  exec 3< "$F" || continue
  if ! am_same || ! am_singlelink; then exec 3<&-; continue; fi
  if [ -n "$G" ]; then
    m=$(stat -L -c '%s %Y %Z %i %.9Y %.9Z' /dev/fd/3 2>/dev/null) || {{ exec 3<&-; continue; }}
  else
    m=$(stat -L -f '%z %m %c %i %Fm %Fc' /dev/fd/3 2>/dev/null) || {{ exec 3<&-; continue; }}
  fi
  h=$(head -c 64 <&3 | od -An -tx1 | tr -d ' \n')
  exec 3<&-
  payload=$(printf '%s\t%s\t%s' "$m" "$h" "$N")
  len=$(printf '%s' "$payload" | wc -c | tr -d ' ')
  printf 'ENTRY %d\n%s\n' "$len" "$payload"
done
printf 'AM_RFS_DONE\n'
`
	tplOutboxStream = `{header}
D={outbox_quoted}
am_enter_dir
case "$?" in
  0) ;;
  2) printf 'AM_RFS1\nERR 8\nNOTFOUND\nAM_RFS_DONE\n'; exit 0 ;;
  *) printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0 ;;
esac
F={name_quoted}
if [ ! -f "$F" ] || [ -L "$F" ]; then
  printf 'AM_RFS1\nERR 8\nNOTFOUND\nAM_RFS_DONE\n'; exit 0
fi
exec 3< "$F" || {{ printf 'AM_RFS1\nERR 8\nNOTFOUND\nAM_RFS_DONE\n'; exit 0; }}
if ! am_same || ! am_singlelink; then
  exec 3<&-
  printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
fi
if [ -n "$G" ]; then
  sz=$(stat -L -c '%s' /dev/fd/3 2>/dev/null) || {{ exec 3<&-; printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
else
  sz=$(stat -L -f '%z' /dev/fd/3 2>/dev/null) || {{ exec 3<&-; printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
fi
if [ "$sz" -gt {max} ]; then
  exec 3<&-
  printf 'AM_RFS1\nERR 8\nTOOLARGE\nAM_RFS_DONE\n'; exit 0
fi
printf 'AM_RFS1\nFILE %d\n' "$sz"
head -c "$sz" <&3
exec 3<&-
`
	tplOutboxRead = `{header}
D={outbox_quoted}
am_enter_dir
case "$?" in
  0) ;;
  2) printf 'AM_RFS1\nERR 8\nNOTFOUND\nAM_RFS_DONE\n'; exit 0 ;;
  *) printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0 ;;
esac
F={name_quoted}
if [ ! -f "$F" ] || [ -L "$F" ]; then
  printf 'AM_RFS1\nERR 8\nNOTFOUND\nAM_RFS_DONE\n'; exit 0
fi
exec 3< "$F" || {{ printf 'AM_RFS1\nERR 8\nNOTFOUND\nAM_RFS_DONE\n'; exit 0; }}
if ! am_same || ! am_singlelink; then
  exec 3<&-
  printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0
fi
if [ -n "$G" ]; then
  st=$(stat -L -c '%i %s %Y000000000 %Z000000000' /dev/fd/3 2>/dev/null) || {{ exec 3<&-; printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
  sz=$(stat -L -c '%s' /dev/fd/3 2>/dev/null) || {{ exec 3<&-; printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
else
  st=$(stat -L -f '%i %z %m000000000 %c000000000' /dev/fd/3 2>/dev/null) || {{ exec 3<&-; printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
  sz=$(stat -L -f '%z' /dev/fd/3 2>/dev/null) || {{ exec 3<&-; printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
fi
if [ "$sz" -gt {max} ]; then
  exec 3<&-
  printf 'AM_RFS1\nERR 8\nTOOLARGE\nAM_RFS_DONE\n'; exit 0
fi
st_len=$(printf '%s' "$st" | wc -c | tr -d ' ')
printf 'AM_RFS1\n'
printf 'STAT %d\n%s\n' "$st_len" "$st"
printf 'DATA %d\n' "$sz"
head -c "$sz" <&3
printf '\n'
exec 3<&-
printf 'AM_RFS_DONE\n'
`
	tplPhotoStats = `{header}
if command -v python3 >/dev/null 2>&1; then
python3 - {ws_quoted} {rels_quoted} << 'AMPY'
import os, sys, json, stat

workspace = sys.argv[1]
rels = json.loads(sys.argv[2])

sys.stdout.write("AM_RFS1\n")
try:
    root_fd = os.open(workspace, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0) | getattr(os, "O_CLOEXEC", 0))
except Exception:
    root_fd = None

for idx, rel in enumerate(rels):
    st = None
    if root_fd is not None and rel:
        cur_fd = None
        try:
            cur_fd = os.dup(root_fd)
            for part in rel[:-1]:
                if not part or part in (".", "..") or "/" in part or "\0" in part:
                    raise ValueError("invalid component")
                next_fd = os.open(part, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0) | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_CLOEXEC", 0), dir_fd=cur_fd)
                os.close(cur_fd)
                cur_fd = next_fd
            leaf = rel[-1]
            if not leaf or leaf in (".", "..") or "/" in leaf or "\0" in leaf:
                raise ValueError("invalid leaf")
            file_fd = os.open(leaf, os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0) | getattr(os, "O_CLOEXEC", 0), dir_fd=cur_fd)
            os.close(cur_fd)
            cur_fd = None
            try:
                s = os.fstat(file_fd)
                if stat.S_ISREG(s.st_mode) and s.st_nlink == 1:
                    st = s
            finally:
                os.close(file_fd)
        except Exception:
            if cur_fd is not None:
                try:
                    os.close(cur_fd)
                except Exception:
                    pass
    if st is not None:
        payload = "%d\t%d %d %d" % (idx, st.st_ino, st.st_size, st.st_mtime_ns)
    else:
        payload = "%d\tNONE" % idx
    b_payload = payload.encode("utf-8")
    sys.stdout.write("STAT %d\n%s\n" % (len(b_payload), payload))

if root_fd is not None:
    try:
        os.close(root_fd)
    except Exception:
        pass
sys.stdout.write("AM_RFS_DONE\n")
AMPY
else
printf 'AM_RFS1\n'
{fallback_body}printf 'AM_RFS_DONE\n'
fi
`
	tplPhotoFetch = `{header}
if command -v python3 >/dev/null 2>&1; then
python3 - {ws_quoted} {rels_quoted} {each_max} {total_max} << 'AMPY'
import os, sys, json, stat

workspace = sys.argv[1]
rels = json.loads(sys.argv[2])
each_max = int(sys.argv[3])
total_max = int(sys.argv[4])

sys.stdout.buffer.write(b"AM_RFS1\n")
try:
    root_fd = os.open(workspace, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0) | getattr(os, "O_CLOEXEC", 0))
except Exception:
    root_fd = None

used = 0
for idx, rel in enumerate(rels):
    file_fd = None
    if root_fd is not None and rel:
        cur_fd = None
        try:
            cur_fd = os.dup(root_fd)
            for part in rel[:-1]:
                if not part or part in (".", "..") or "/" in part or "\0" in part:
                    raise ValueError("invalid component")
                next_fd = os.open(part, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0) | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_CLOEXEC", 0), dir_fd=cur_fd)
                os.close(cur_fd)
                cur_fd = next_fd
            leaf = rel[-1]
            if not leaf or leaf in (".", "..") or "/" in leaf or "\0" in leaf:
                raise ValueError("invalid leaf")
            f_fd = os.open(leaf, os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0) | getattr(os, "O_CLOEXEC", 0), dir_fd=cur_fd)
            os.close(cur_fd)
            cur_fd = None
            s = os.fstat(f_fd)
            if stat.S_ISREG(s.st_mode) and s.st_nlink == 1:
                file_fd = f_fd
            else:
                os.close(f_fd)
        except Exception:
            if cur_fd is not None:
                try:
                    os.close(cur_fd)
                except Exception:
                    pass

    if file_fd is not None:
        try:
            s = os.fstat(file_fd)
            sz = s.st_size
            if sz > each_max or (used + sz) > total_max:
                prefix = "%d\tERR\tsource_too_large" % idx
                b_prefix = prefix.encode("utf-8")
                sys.stdout.buffer.write(("PHOTO %d\n%s\n" % (len(b_prefix), prefix)).encode("utf-8"))
            else:
                content = bytearray()
                to_read = sz
                while to_read > 0:
                    chunk = os.read(file_fd, min(to_read, 65536))
                    if not chunk:
                        break
                    content.extend(chunk)
                    to_read -= len(chunk)
                if len(content) == sz:
                    used += sz
                    header_line = ("%d\tOK\n" % idx).encode("utf-8")
                    total_len = len(header_line) + len(content)
                    sys.stdout.buffer.write(("PHOTO %d\n" % total_len).encode("utf-8"))
                    sys.stdout.buffer.write(header_line)
                    sys.stdout.buffer.write(content)
                    sys.stdout.buffer.write(b"\n")
                else:
                    prefix = "%d\tERR\tchanged" % idx
                    b_prefix = prefix.encode("utf-8")
                    sys.stdout.buffer.write(("PHOTO %d\n%s\n" % (len(b_prefix), prefix)).encode("utf-8"))
        finally:
            os.close(file_fd)
    else:
        prefix = "%d\tERR\tnot_found" % idx
        b_prefix = prefix.encode("utf-8")
        sys.stdout.buffer.write(("PHOTO %d\n%s\n" % (len(b_prefix), prefix)).encode("utf-8"))

if root_fd is not None:
    try:
        os.close(root_fd)
    except Exception:
        pass
sys.stdout.buffer.write(b"AM_RFS_DONE\n")
AMPY
else
printf 'AM_RFS1\n'
{fallback_body}printf 'AM_RFS_DONE\n'
fi
`
	tplMeasure = `{header}
fail() {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
tmp_dir=$(mktemp -d "${{TMPDIR:-/tmp}}/am-rfs-meas.XXXXXX") || fail
trap 'rm -rf "$tmp_dir"' EXIT

am_measure_dir() {{
  du -skx . > "$tmp_dir/du_out" 2> "$tmp_dir/du_err" || fail
  if [ -s "$tmp_dir/du_err" ]; then fail; fi
  m_kib=$(awk '{{print $1}}' "$tmp_dir/du_out")
  case "$m_kib" in ''|*[!0-9]*) fail ;; esac

  {race_hook}
  rm -f "$tmp_dir/fifo" "$tmp_dir/find_err" "$tmp_dir/find_rc"
  mkfifo "$tmp_dir/fifo" || fail
  ( find . -xdev -type f 2>"$tmp_dir/find_err"; echo $? > "$tmp_dir/find_rc" ) > "$tmp_dir/fifo" &
  f_pid=$!
  m_files=$(head -n 200001 "$tmp_dir/fifo" | wc -l | tr -d ' ')
  wait "$f_pid" 2>/dev/null
  f_rc=$(cat "$tmp_dir/find_rc" 2>/dev/null || echo 1)
  if [ -s "$tmp_dir/find_err" ]; then fail; fi
  if [ "$m_files" -le 200000 ] && [ "$f_rc" -ne 0 ]; then fail; fi
  case "$m_files" in ''|*[!0-9]*) fail ;; esac
}}

ws_kib=0
ws_files=0
D={ws_quoted}
am_enter_dir
case "$?" in
  0)
    am_measure_dir
    ws_kib=$m_kib
    ws_files=$m_files
    ;;
  2) ;; # 工作目錄不見了：算 0（跟本機一樣）
  *) fail ;;
esac
ob_kib=0
ob_files=0
D={ob_quoted}
am_enter_dir
case "$?" in
  0)
    am_measure_dir
    ob_kib=$m_kib
    ob_files=$m_files
    # 標記檔是 daemon 放的，不算使用者的量（連同它佔的區塊一起扣）。
    if [ -f .am-share-keep ] && [ ! -L .am-share-keep ]; then
      du -sk .am-share-keep > "$tmp_dir/kk_out" 2> "$tmp_dir/kk_err" || fail
      if [ -s "$tmp_dir/kk_err" ]; then fail; fi
      kk=$(awk '{{print $1}}' "$tmp_dir/kk_out")
      case "$kk" in ''|*[!0-9]*) fail ;; esac
      if [ "$kk" -gt "$ob_kib" ]; then ob_kib=0; else ob_kib=$(( ob_kib - kk )); fi
      [ "$ob_files" -gt 0 ] && ob_files=$(( ob_files - 1 ))
    fi
    ;;
  2) ;;
  *) fail ;;
esac
for v in "$ws_kib" "$ws_files" "$ob_kib" "$ob_files"; do
  case "$v" in ''|*[!0-9]*) fail ;; esac
done
trunc=0
if [ "$ws_files" -gt 200000 ] || [ "$ob_files" -gt 200000 ]; then trunc=1; fi
tot_files=$(( ws_files + ob_files ))
payload="$(( ws_kib * 1024 )) $(( ob_kib * 1024 )) $tot_files $trunc"
printf 'AM_RFS1\n'
printf 'MEASURE %d\n%s\n' "${{#payload}}" "$payload"
printf 'AM_RFS_DONE\n'
`
	tplPruneOutbox = `{header}
D={ob_quoted}
am_enter_dir
case "$?" in
  0) ;;
  2) printf 'AM_RFS1\nPRUNED 1\n0\nAM_RFS_DONE\n'; exit 0 ;;
  *) printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0 ;;
esac
# 分享保留政策（#850，跟 ` + "`" + `outbox-gc.sh` + "`" + ` 的 ` + "`" + `share_prune` + "`" + ` 同語意）：遠端從不遞迴刪目錄，只刪一般檔；符號連結不跟、不算。
# 輸出的刪除數靠 ` + "`" + `echo x` + "`" + ` 計（檔名含換行也數得對）。
removed=0
NL=$(printf '\n.'); NL=${{NL%.}}
rm_each='for f; do rm -f -- "$f" && echo x; done'
fail() {{ printf 'AM_RFS1\nERR 9\nUNTRUSTED\nAM_RFS_DONE\n'; exit 0; }}
# 1. 檔名含換行的直接刪（清單與下載都不收這種名字）。
n=$(find . -type f -path "*${{NL}}*" -exec sh -c "$rm_each" sh {{}} + 2>/dev/null | wc -l | tr -d ' ')
removed=$(( removed + ${{n:-0}} ))
# 2. mtime 與 ctime 都超過保留天數的刪（標記檔不動）：用參考檔比，GNU／BSD 的 find 都有 -newer 與 -newercm。
now={now_expr}
cutoff=$(( now - {keep_days} * 86400 ))
tmp=$(mktemp "${{TMPDIR:-/tmp}}/am-rfs-prune.XXXXXX") || fail
over="$tmp.over"
trap 'rm -f "$tmp" "$over"' EXIT
# GNU ` + "`" + `date -d @N` + "`" + ` 先試：BSD 的 ` + "`" + `date -r N` + "`" + ` 在 GNU 上是「讀檔案 N 的 mtime」，而 cwd 就是 bot 能寫的 outbox（檔名可以叫 ` + "`" + `1760000000` + "`" + `）。
touch -t "$(date -d "@$cutoff" +%Y%m%d%H%M.%S 2>/dev/null || date -r "$cutoff" +%Y%m%d%H%M.%S)" "$tmp" || fail
n=$(find . -type f ! -name .am-share-keep ! -newer "$tmp" ! -newercm "$tmp" -exec sh -c "$rm_each" sh {{}} + 2>/dev/null | wc -l | tr -d ' ')
removed=$(( removed + ${{n:-0}} ))
# 3. 超量：新的排前面累計，數量或位元組一超過上限，那一個和更舊的都刪。
if [ -n "$G" ]; then
  find . -type f ! -name .am-share-keep ! -path "*${{NL}}*" -exec stat -c '%Y %s %n' {{}} + 2>/dev/null > "$tmp"
else
  find . -type f ! -name .am-share-keep ! -path "*${{NL}}*" -exec stat -f '%m %z %N' {{}} + 2>/dev/null > "$tmp"
fi
sort -rn -k1,1 "$tmp" | awk -v cb={cap_bytes} -v cf={cap_files} '{{ n++; t += $2; if (n > cf || t > cb) {{ sub(/^[0-9]+ [0-9]+ /, ""); print }} }}' > "$over"
while IFS= read -r f; do
  case "$f" in ./?*) ;; *) continue ;; esac
  rm -f -- "$f" && removed=$(( removed + 1 ))
done < "$over"
printf 'AM_RFS1\n'
printf 'PRUNED %d\n%s\n' "${{#removed}}" "$removed"
printf 'AM_RFS_DONE\n'
`
	managedSettingsScript = `umask 077
for f in /etc/claude-code/managed-settings.json "/Library/Application Support/ClaudeCode/managed-settings.json"; do
  if [ -f "$f" ]; then echo AM_MS=FOUND; exit 0; fi
done
for d in /etc/claude-code/managed-settings.d "/Library/Application Support/ClaudeCode/managed-settings.d"; do
  if [ -d "$d" ] && [ -n "$(ls -A "$d" 2>/dev/null)" ]; then echo AM_MS=FOUND; exit 0; fi
done
echo AM_MS=NONE
`
	tplFileIdentityHelpers = `am_same() {
  expected=$(pwd -P)/${F#./}
  if [ -n "$G" ]; then
    actual=$(readlink "/proc/self/fd/3") || return 1
    [ "$actual" = "$expected" ] && [ "$F" -ef /dev/fd/3 ]
    return $?
  fi
  exec 4< "$F" || return 1
  if ! am_dir_same || [ -L "$F" ] || [ ! -f "$F" ]; then exec 4<&-; return 1; fi
  lsof_bin=__AM_LSOF_PATH__
  [ -x "$lsof_bin" ] || lsof_bin=__AM_LSOF_FALLBACK__
  [ -x "$lsof_bin" ] || { exec 4<&-; return 1; }
  # $$ stays the parent shell PID in a pipeline subshell; ask a child for its parent. ` + "`" + `exec` + "`" + ` makes the
  # command-substitution subshell become that child, so its PPID is this shell and not a subshell that
  # already exited (whether sh forks there depends on how it was started; macOS sh -c forks).
  fd_pid=$(exec /bin/sh -c 'printf "%s\n" "$PPID"') || { exec 4<&-; return 1; }
  case "$fd_pid" in ''|*[!0-9]*) exec 4<&-; return 1 ;; esac
  lsof_out=$("$lsof_bin" -a -p "$fd_pid" -d 3,4 -FfDin 2>/dev/null) || { exec 4<&-; return 1; }
  # LC_ALL=C 下 lsof 把非 ASCII 位元組印成 ` + "`" + `\xNN` + "`" + `（中文檔名，2026-11-04 mac_builder 分享頁看不到檔案）：期望值也照這個寫法換一份來比。
  ids=$(printf '%s\n' "$lsof_out" | /usr/bin/awk -v expected="$expected" '
    BEGIN {
      for (i = 128; i < 256; i++) ord[sprintf("%c", i)] = i
      esc = ""
      for (i = 1; i <= length(expected); i++) { c = substr(expected, i, 1); esc = esc ((c in ord) ? sprintf("\\x%02x", ord[c]) : c) }
    }
    /^f3$/ || /^f3[^0-9]/ { if (seen3++) bad=1; fd=3; next }
    /^f4$/ || /^f4[^0-9]/ { if (seen4++) bad=1; fd=4; next }
    /^f[0-9]/ { bad=1; fd=0; next }
    /^D/ && fd { if (seen_dev[fd]++) bad=1; dev[fd]=substr($0,2); next }
    /^i/ && fd { if (seen_ino[fd]++) bad=1; ino[fd]=substr($0,2); next }
    /^n/ && fd { if (seen_name[fd]++) bad=1; name[fd]=substr($0,2); next }
    END {
      if (seen3 == 1 && seen4 == 1 && !bad && seen_dev[3] == 1 && seen_ino[3] == 1 && seen_name[3] == 1 &&
          seen_dev[4] == 1 && seen_ino[4] == 1 && seen_name[4] == 1 &&
          dev[3] ~ /^0x[[:xdigit:]]+$/ && dev[4] ~ /^0x[[:xdigit:]]+$/ && ino[3] ~ /^[0-9]+$/ && ino[4] ~ /^[0-9]+$/ &&
          dev[3] == dev[4] && ino[3] == ino[4] && (name[3] == expected || name[3] == esc) && (name[4] == expected || name[4] == esc)) print "same"
      else exit 1
    }')
  ok=$?
  exec 4<&-
  [ "$ok" -eq 0 ] && [ "$ids" = same ]
}
am_singlelink() {
  if [ -n "$G" ]; then l=$(stat -L -c '%h' /dev/fd/3 2>/dev/null) || return 1
  else l=$(stat -L -f '%l' /dev/fd/3 2>/dev/null) || return 1; fi
  [ "$l" = 1 ]
}
`
	dirIdentityHelpers = `am_enter_dir() {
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
)
