package clihooks

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"
)

func decodeUTF16LEBase64(t *testing.T, s string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw)%2 != 0 {
		t.Fatalf("odd byte length %d", len(raw))
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return string(utf16.Decode(units))
}

func encodeUTF16LEForTest(s string) string {
	units := utf16.Encode([]rune(s))
	buf := make([]byte, 2*len(units))
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[2*i:], u)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func TestWindowsHookCommandDecodes(t *testing.T) {
	const dataDir = `C:\Users\test\AppData\Roaming\agents-manager`
	const prefix = "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand "
	dir := encodeUTF16LEForTest(dataDir)
	scopes := map[bool]string{
		false: "if ($env:AM_CHILD_OF -or !$env:AM_HOOK_TOKEN -or !$env:AM_DAEMON_EXE -or !$env:AM_PORT -or $env:AM_DATA_DIR -cne $dir) {exit 0};",
		true:  "if (!$env:AM_DAEMON_EXE -or !$env:AM_PORT) {exit 2};",
	}
	for guard, scope := range scopes {
		cmd := WindowsHookCommand(dataDir, guard)
		if !strings.HasPrefix(cmd, prefix) {
			t.Fatalf("guard=%v command %q missing prefix", guard, cmd)
		}
		script := decodeUTF16LEBase64(t, strings.TrimPrefix(cmd, prefix))
		want := "$ErrorActionPreference='Stop'; if (!$env:AM_BOT_ID) {exit 0}; $dir=[Text.Encoding]::Unicode.GetString([Convert]::FromBase64String('" + dir + "')); " + scope + " & $env:AM_DAEMON_EXE hook codex --bot $env:AM_BOT_ID --port $env:AM_PORT --data-dir $dir; exit $LASTEXITCODE"
		if script != want {
			t.Fatalf("guard=%v script:\n got %q\nwant %q", guard, script, want)
		}
		const marker = "[Convert]::FromBase64String('"
		start := strings.Index(script, marker)
		if start < 0 {
			t.Fatalf("guard=%v script missing dir chunk: %q", guard, script)
		}
		rest := script[start+len(marker):]
		end := strings.Index(rest, "'")
		if got := decodeUTF16LEBase64(t, rest[:end]); got != dataDir {
			t.Fatalf("guard=%v embedded dir %q, want %q", guard, got, dataDir)
		}
	}
}
