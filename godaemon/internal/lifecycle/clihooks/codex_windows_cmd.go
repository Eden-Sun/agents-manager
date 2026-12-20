package clihooks

import (
	"encoding/base64"
	"encoding/binary"
	"unicode/utf16"
)

func WindowsHookCommand(dataDir string, guard bool) string {
	dir := encodeUTF16LEBase64(dataDir)
	scope := "if (!$env:AM_DAEMON_EXE -or !$env:AM_PORT) {exit 2};"
	if !guard {
		scope = "if ($env:AM_CHILD_OF -or !$env:AM_HOOK_TOKEN -or !$env:AM_DAEMON_EXE -or !$env:AM_PORT -or $env:AM_DATA_DIR -cne $dir) {exit 0};"
	}
	script := "$ErrorActionPreference='Stop'; if (!$env:AM_BOT_ID) {exit 0}; $dir=[Text.Encoding]::Unicode.GetString([Convert]::FromBase64String('" + dir + "')); " + scope + " & $env:AM_DAEMON_EXE hook codex --bot $env:AM_BOT_ID --port $env:AM_PORT --data-dir $dir; exit $LASTEXITCODE"
	return "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand " + encodeUTF16LEBase64(script)
}

func encodeUTF16LEBase64(s string) string {
	units := utf16.Encode([]rune(s))
	buf := make([]byte, 2*len(units))
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[2*i:], u)
	}
	return base64.StdEncoding.EncodeToString(buf)
}
