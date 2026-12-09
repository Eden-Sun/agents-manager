package hosts

import (
	"net/netip"
	"strconv"
	"strings"
	"time"
)

const (
	RemoteSessionWaitRounds = 20
	RemoteSessionTimeout    = 60 * time.Second
)

const remoteSessionTemplate = `printf 'AM_HOME=%s\nAM_SSH_CONNECTION=%s\n' "$HOME" "${SSH_CONNECTION:-}"
# #887：暫存檔與 log 一律只有自己讀得到；server 本身要用回原本的 umask（見 nohup 分支）。
AM_UMASK=$(umask); umask 077
S=@SESSION@
SHARED=@SHARED@
SOCK="$HOME/.config/herdr/sessions/$S/herdr.sock"
LABEL="dev.agents-manager.herdr-$S"
mkdir -p "$HOME/.config/agents-manager"
LOG="$HOME/.config/agents-manager/herdr-$S.log"
# 錯誤輸出暫存：mktemp 的隨機檔名（不用 /tmp 底下可預測的固定檔名）；建不起來就丟掉。
new_err() { ERR=$(mktemp "${TMPDIR:-/tmp}/am-err.XXXXXX") || ERR=/dev/null; }
drop_err() { [ "$ERR" = /dev/null ] || rm -f "$ERR"; }
xml_escape() { printf '%s' "$1" | sed 's/&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g'; }
running() { herdr session list 2>/dev/null | grep -q "^$S[[:space:]].*running"; }
HERDR_BIN=$(command -v herdr 2>/dev/null)
CONSOLE_USER=$(stat -f %Su /dev/console 2>/dev/null || true)
MODE=nohup
if [ "$SHARED" = 1 ] && running; then
  # #709：這個 session 也是別顆 daemon 的（共用），server 在跑就一點都不碰：不 stop、不交給 launchd。
  MODE=shared
  printf 'AM_MODE=shared-running\n'
elif [ "$(uname -s)" = Darwin ] && [ -n "$HERDR_BIN" ] && [ "$CONSOLE_USER" = "$(id -un)" ] && command -v launchctl >/dev/null 2>&1; then
  MODE=launchd
elif [ "$(uname -s)" = Linux ] && command -v systemctl >/dev/null 2>&1; then
  # issue #677：Linux 裝了 herdr@.service（scripts/ops/systemd/）就交給它看管；沒有 user bus 時補 runtime dir。
  : "${XDG_RUNTIME_DIR:=/run/user/$(id -u)}"; export XDG_RUNTIME_DIR
  systemctl --user cat "herdr@$S.service" >/dev/null 2>&1 && MODE=systemd
fi
if [ "$MODE" = systemd ]; then
  if running; then
    # 已經在跑（不管是誰起的）就不動：停它會收掉每個 pane 裡的 agent。
    printf 'AM_MODE=systemd-existing\n'
  else
    new_err
    if systemctl --user start "herdr@$S.service" 2>"$ERR"; then
      printf 'AM_MODE=systemd\n'
    else
      printf 'AM_MODE=nohup-fallback systemctl: %s\n' "$(tr '\n' ' ' <"$ERR")"
      MODE=nohup
    fi
    drop_err
  fi
fi
if [ "$MODE" = launchd ]; then
  PL="$HOME/Library/LaunchAgents/$LABEL.plist"
  umask 077
  mkdir -p "$HOME/Library/LaunchAgents"
  if launchctl print "gui/$(id -u)/$LABEL" >/dev/null 2>&1; then
    printf 'AM_MODE=launchd-existing\n'
  else
    XML_LABEL=$(xml_escape "$LABEL")
    XML_HERDR_BIN=$(xml_escape "$HERDR_BIN")
    XML_PATH=$(xml_escape "$PATH")
    XML_LOG=$(xml_escape "$LOG")
    cat > "$PL" <<AM_PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>$XML_LABEL</string>
  <key>ProgramArguments</key><array><string>$XML_HERDR_BIN</string><string>--session</string><string>$S</string><string>server</string></array>
  <key>EnvironmentVariables</key><dict><key>PATH</key><string>$XML_PATH</string></dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Interactive</string>
  <key>StandardOutPath</key><string>$XML_LOG</string>
  <key>StandardErrorPath</key><string>$XML_LOG</string>
</dict></plist>
AM_PLIST
    if chmod 600 "$PL" 2>/dev/null; then
      if running; then
        # A server started the old way (nohup) is still up: stop it so launchd owns the next one.
        herdr --session "$S" server stop >/dev/null 2>&1 || true
        sleep 1
      fi
      new_err
      if launchctl bootstrap "gui/$(id -u)" "$PL" 2>"$ERR"; then
        printf 'AM_MODE=launchd\n'
      else
        printf 'AM_MODE=nohup-fallback launchctl: %s\n' "$(tr '\n' ' ' <"$ERR")"
        MODE=nohup
      fi
      drop_err
    else
      printf 'AM_MODE=nohup-fallback launchd plist permissions\n'
      MODE=nohup
    fi
  fi
fi
if [ "$MODE" = nohup ] && ! running; then
  # @BT@nohup@BT@ refuses to detach when stderr is not a console on some macOS builds,
  # so ignore SIGHUP in a subshell instead.
  # log 先在 umask 077 下建好（0600）；server 自己用回原本的 umask，不然它底下每個 pane 的 agent 都會繼承 077。
  : >"$LOG"
  ( trap '' HUP; umask "$AM_UMASK"; herdr --session "$S" server </dev/null >"$LOG" 2>&1 & )
  printf 'AM_MODE=nohup\n'
  sleep 1
fi
i=0
while [ $i -lt @ROUNDS@ ]; do
  if [ -S "$SOCK" ] && running; then
    printf 'AM_OK=1\n'; break
  fi
  i=$((i+1)); sleep 1
done
printf 'AM_SOCK=%s\n' "$SOCK"
herdr session list 2>&1 | sed 's/^/AM_LIST /'
`

func RemoteSessionScript(cfg HostCfg, shared bool) string {
	sharedFlag := "0"
	if shared {
		sharedFlag = "1"
	}
	return strings.NewReplacer(
		"@SESSION@", SHQuote(cfg.HerdrSession),
		"@SHARED@", sharedFlag,
		"@ROUNDS@", strconv.Itoa(RemoteSessionWaitRounds),
		"@BT@", "`",
	).Replace(remoteSessionTemplate)
}

type RemoteSession struct {
	Home      string
	SSHSource netip.Addr
	Sock      string
	Mode      string
	OK        bool
}

func ParseRemoteSession(out string) RemoteSession {
	s := RemoteSession{Mode: "?"}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case strings.HasPrefix(line, "AM_HOME="):
			s.Home = strings.TrimSpace(strings.TrimPrefix(line, "AM_HOME="))
		case strings.HasPrefix(line, "AM_SSH_CONNECTION="):
			s.SSHSource, _ = ParseSSHConnection(strings.TrimPrefix(line, "AM_SSH_CONNECTION="))
		case strings.HasPrefix(line, "AM_SOCK="):
			s.Sock = strings.TrimSpace(strings.TrimPrefix(line, "AM_SOCK="))
		case strings.HasPrefix(line, "AM_MODE="):
			s.Mode = strings.TrimSpace(strings.TrimPrefix(line, "AM_MODE="))
		case strings.HasPrefix(line, "AM_OK=1"):
			s.OK = true
		}
	}
	return s
}
