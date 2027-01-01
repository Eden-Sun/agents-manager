package killguard

import (
	"encoding/base64"
	"encoding/binary"
	"math"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func TestMain(m *testing.M) {
	hostOS = "linux"
	os.Exit(m.Run())
}

func encodePSCommand(s string) string {
	u16 := utf16.Encode([]rune(s))
	buf := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(buf[2*i:2*i+2], v)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func TestWindowsKillGuardTable(t *testing.T) {
	encStop := encodePSCommand("Stop-Process -Name node -Force")
	encTaskkill := encodePSCommand("taskkill /F /IM claude.exe")
	encBenign := encodePSCommand("Get-Process node")
	encSafePid := encodePSCommand("Stop-Process -Id 4242 -Force")

	cases := []struct {
		name string
		cmd  string
		deny bool
	}{
		{"taskkill /IM", `taskkill /F /IM node.exe`, true},
		{"taskkill.exe /IM uppercase", `TASKKILL.EXE /F /IM claude.exe`, true},
		{"taskkill //IM Git Bash", `taskkill //F //IM node.exe`, true},
		{"taskkill /FI", `taskkill /FI "IMAGENAME eq node.exe"`, true},
		{"taskkill //FI Git Bash", `taskkill //FI "STATUS eq RUNNING"`, true},
		{"taskkill wildcard pid", `taskkill /F /PID *`, true},
		{"taskkill full Windows path", `C:\Windows\System32\taskkill.exe /F /IM node.exe`, true},
		{"taskkill quoted Windows path", `& "C:\Windows\System32\taskkill.exe" /F /IM node.exe`, true},
		{"taskkill variable pid", `taskkill /F /PID $pid`, true},
		{"taskkill pid 0", `taskkill /F /PID 0`, true},
		{"taskkill literal pid", `taskkill /F /PID 1234`, false},
		{"taskkill literal pids with /T", `taskkill /PID 1234 /PID 5678 /T /F`, false},
		{"taskkill Git Bash literal pid", `taskkill //F //PID 4242`, false},
		{"taskkill help", `taskkill /?`, false},
		{"Stop-Process -Name", `Stop-Process -Name node -Force`, true},
		{"Stop-Process -ProcessName", `Stop-Process -ProcessName claude`, true},
		{"spps -Name", `spps -Name claude`, true},
		{"kill -Name", `kill -Name node`, true},
		{"Get-Process piped to Stop-Process", `Get-Process node | Stop-Process`, true},
		{"Get-Process piped to spps", `Get-Process node | spps -Force`, true},
		{"Get-Process piped to kill", `Get-Process node | kill`, true},
		{"Get-Process ForEach Stop-Process", `Get-Process node | ForEach-Object { Stop-Process -Id $_.Id -Force }`, true},
		{"Get-NetTCPConnection without LocalPort", `Get-NetTCPConnection | ForEach-Object { Stop-Process -Id $_.OwningProcess -Force }`, true},
		{"Stop-Process -Id Get-Process subexpr", `Stop-Process -Id (Get-Process node).Id`, true},
		{"Stop-Process -Id variable", `Stop-Process -Id $pid -Force`, true},
		{"Stop-Process literal pid", `Stop-Process -Id 1234 -Force`, false},
		{"Stop-Process literal pid list", `Stop-Process -Id 1234,5678`, false},
		{"spps literal pid", `spps -Id 4242`, false},
		{"kill -Id literal pid", `kill -Id 4242 -Force`, false},
		{"Stop-Process port owner paren", `Stop-Process -Id (Get-NetTCPConnection -LocalPort 3000).OwningProcess -Force`, false},
		{"Stop-Process port owner dollar paren", `Stop-Process -Id $(Get-NetTCPConnection -LocalPort 3000).OwningProcess -Force`, false},
		{"Get-NetTCPConnection ForEach OwningProcess", `Get-NetTCPConnection -LocalPort 3000 | ForEach-Object { Stop-Process -Id $_.OwningProcess -Force }`, false},
		{"Get-NetTCPConnection Select OwningProcess pipe", `Get-NetTCPConnection -LocalPort 3000 | Select-Object -ExpandProperty OwningProcess | Stop-Process -Force`, false},
		{"taskkill port owner ForEach", `Get-NetTCPConnection -LocalPort 8080 | ForEach-Object { taskkill /F /PID $_.OwningProcess }`, false},
		{"wmic process delete", `wmic process where "name='node.exe'" delete`, true},
		{"wmic process call terminate", `wmic process where name="node.exe" call terminate`, true},
		{"wmic path Win32_Process delete", `wmic path Win32_Process where "CommandLine like '%claude%'" delete`, true},
		{"wmic process literal ProcessId delete", `wmic process where ProcessId=1234 delete`, false},
		{"wmic process read-only get", `wmic process get name,processid`, false},
		{"Invoke-CimMethod Terminate piped", `Get-CimInstance Win32_Process -Filter "Name='node.exe'" | Invoke-CimMethod -MethodName Terminate`, true},
		{"Invoke-CimMethod Terminate query", `Invoke-CimMethod -Query "SELECT * FROM Win32_Process WHERE Name='node.exe'" -MethodName Terminate`, true},
		{"Invoke-CimMethod Terminate literal ProcessId", `Get-CimInstance Win32_Process -Filter "ProcessId=1234" | Invoke-CimMethod -MethodName Terminate`, false},
		{"powershell -Command Stop-Process", `powershell -NoProfile -Command "Stop-Process -Name node -Force"`, true},
		{"pwsh -c taskkill", `pwsh -c "taskkill /F /IM node.exe"`, true},
		{"cmd /c taskkill quoted", `cmd /c "taskkill /F /IM node.exe"`, true},
		{"cmd.exe /c taskkill unquoted", `cmd.exe /c taskkill /F /IM node.exe`, true},
		{"powershell -EncodedCommand Stop-Process", `powershell -NoProfile -EncodedCommand ` + encStop, true},
		{"pwsh -enc taskkill", `pwsh -enc ` + encTaskkill, true},
		{"powershell -EncodedCommand benign", `powershell -NoProfile -EncodedCommand ` + encBenign, false},
		{"powershell -EncodedCommand safe pid", `powershell -NoProfile -EncodedCommand ` + encSafePid, false},
		{"paren Kill method", `(Get-Process node).Kill()`, true},
		{"variable Kill method", `$p = Get-Process node; $p.KILL()`, true},
		{"subexpr Kill method", `$(Get-Process node).Kill()`, true},
		{"ForEach block Kill method", `Get-Process node | ForEach-Object { $_.Kill() }`, true},
		{"glued ForEach block Kill method", `Get-Process node | %{$_.Kill()}`, true},
		{"ForEach member Kill", `Get-Process node | % Kill`, true},
		{"ForEach -MemberName Kill", `Get-Process node | ForEach-Object -MemberName Kill`, true},
		{"WMI Terminate method", `(Get-WmiObject Win32_Process).Terminate()`, true},
		{"InputObject paren", `Stop-Process -InputObject (Get-Process node)`, true},
		{"InputObject short", `spps -Input $procs`, true},
		{"kill InputObject", `kill -InputObject $p`, true},
		{"Stop-Process -N", `Stop-Process -N node`, true},
		{"Stop-Process -Na", `Stop-Process -Na node`, true},
		{"Stop-Process -Nam", `Stop-Process -Nam node`, true},
		{"kill -N", `kill -N node`, true},
		{"kill -Na", `kill -Na node`, true},
		{"kill -Nam", `kill -Nam node`, true},
		{"taskkill dash im", `taskkill -f -im node.exe`, true},
		{"taskkill dash IM mixed case", `TaskKill -F -Im node.exe`, true},
		{"mixed case Stop-Process", `sToP-pRoCeSs -nAmE node`, true},
		{"mixed case wrapper", `PowerShell -COMMAND "STOP-PROCESS -Name node"`, true},
		{"mixed case cmd", `CMD.EXE /C TASKKILL /Im node.exe`, true},
		{"tskill name", `tskill node`, true},
		{"TSKILL.EXE pid", `TSKILL.EXE 1234`, true},
		{"glued block Stop-Process", `Get-Process node | %{Stop-Process -Id $_.Id}`, true},
		{"glued script block", `& {Stop-Process -Name node}`, true},
		{"try block taskkill", `try { taskkill /IM node.exe } catch {}`, true},
		{"literal pid after condition", `if ($x) { Stop-Process -Id 1234 }`, false},
		{"glued literal pid block", `& {Stop-Process -Id 1234}`, false},
		{"literal pid in block", `try { Stop-Process -Id 1234 } catch {}`, false},
		{"search for Kill", `Select-String -Pattern "proc.Kill()" main.go`, false},
		{"commit mentioning Kill", `git commit -m "call cmd.Process.Kill() and $p.Kill()"`, false},
		{"path containing .kill", `cat notes.kill`, false},
		{"backtick n before", "Write-Host \"done`n\"; Stop-Process -Name node", true},
		{"trailing backslash", `cd "C:\proj\"; taskkill /F /IM node.exe`, true},
		{"pipe then backtick newline", "Get-Process node | `\nStop-Process", true},
		{"pipe then newline", "Get-Process node |\nStop-Process", true},
		{"backtick continuation", "Stop-Process `\n -Name node", true},
		{"paren pipe", `(gps node) | kill`, true},
		{"array arg pipe", `Get-Process -Name @('node','claude') | kill`, true},
		{"array subexpr pipe", `@(Get-Process node) | % Kill`, true},
		{"Start-Process taskkill", `Start-Process taskkill -ArgumentList '/F','/IM','node.exe'`, true},
		{"cmd start", `cmd /c start /b taskkill /F /IM node.exe`, true},
		{"Remove-CimInstance", `Get-CimInstance Win32_Process -Filter "Name='node.exe'" | Remove-CimInstance`, true},
		{"ForEach method", `(Get-Process node).ForEach('Kill')`, true},
		{"spaced pid list", `Stop-Process -Id 1234, 5678`, false},
		{"spaced pid list before comma", `Stop-Process -Id 1234 , 5678`, false},
		{"subexpr in string", `Write-Host "x $(Stop-Process -Name node)"`, true},
		{"here string", "git commit -m @'\ntaskkill /IM node.exe\n'@", false},
		{"comment", "Get-Date # Stop-Process -Name node", false},
		{"bash from powershell", `bash -c "pkill -f node"`, true},
		{"pkill", `pkill -f node`, true},
		{"cmd caret", `cmd /c "task^kill /IM node.exe"`, true},
		{"cmd backslash", `cmd /c "cd C:\x\ & taskkill /IM node.exe"`, true},
		{"Get-Process harmless", `Get-Process`, false},
		{"Get-Process node harmless", `Get-Process node | Select-Object Name, Id`, false},
		{"git commit message mentioning taskkill /IM", `git commit -m "fix: guard taskkill /IM and Stop-Process -Name"`, false},
		{"echo mentioning taskkill /IM", `echo "do not run taskkill /IM node.exe"`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := checkIn(ModePowerShell, tc.cmd)
			if v.Denied != tc.deny {
				t.Errorf("cmd=%q: denied=%v, want %v (reason=%q)", tc.cmd, v.Denied, tc.deny, v.Reason)
			}
			if tc.deny && v.Denied && !strings.Contains(tc.cmd, "pkill") {
				if !strings.Contains(v.Reason, "Stop-Process -Id") || !strings.Contains(v.Reason, "Get-NetTCPConnection -LocalPort") {
					t.Errorf("cmd=%q: reason lacks Windows help text: %q", tc.cmd, v.Reason)
				}
			}
		})
	}
}

func TestWindowsBashModeAddsOnlyTheProgramNames(t *testing.T) {
	for cmd, deny := range map[string]bool{
		`taskkill //F //IM node.exe`:                    true,
		`TSKILL node`:                                   true,
		`wmic process where name="node.exe" delete`:     true,
		`powershell -Command "Stop-Process -Name node"`: true,
		`cmd //c "taskkill /IM node.exe"`:               true,
		`start //b taskkill //IM node.exe`:              true,
		`pkill -f node`:                                 true,
		`taskkill //F //PID 4242`:                       false,
		`kill -n 9 1234`:                                false,
		`grep -rn "Stop-Process -Name" .`:               false,
		`x | kill 1234`:                                 false,
		`git commit -m "taskkill /IM"`:                  false,
	} {
		if v, _ := checkIn(ModeWindowsBash, cmd); v.Denied != deny {
			t.Errorf("%q: denied=%v (%s)", cmd, v.Denied, v.Reason)
		}
	}
}

func TestPOSIXModeHasNoWindowsRules(t *testing.T) {
	for cmd, deny := range map[string]bool{
		`echo c:\'; pkill -f node; echo \'`: true,
		`x | kill 1234`:                     false,
		`kill -n TERM 1`:                    false,
		`taskkill /IM node.exe`:             false,
		`Stop-Process -Name node`:           false,
	} {
		if v := CheckCommand(cmd); v.Denied != deny {
			t.Errorf("%q: denied=%v (%s)", cmd, v.Denied, v.Reason)
		}
	}
}

func TestEmptyStringBeforeAmpersandDoesNotPanic(t *testing.T) {
	for _, cmd := range []string{`Write-Host ""&& Stop-Process -Name node`, `git commit -m ""& taskkill /F /IM node.exe`} {
		for _, mode := range []Mode{ModePOSIX, ModeWindowsBash, ModePowerShell, modeCmdShell} {
			v, _ := checkIn(mode, cmd)
			want := mode == ModePowerShell || mode != ModePOSIX && strings.Contains(cmd, "taskkill")
			if v.Denied != want {
				t.Errorf("%q mode %d: denied=%v (%s)", cmd, mode, v.Denied, v.Reason)
			}
		}
	}
}

func TestModeIsChosenFromHostProviderAndTool(t *testing.T) {
	old := hostOS
	defer func() { hostOS = old }()
	for _, tc := range []struct {
		os, provider, tool string
		want               Mode
	}{
		{"linux", "codex", "PowerShell", ModePOSIX},
		{"darwin", "claude", "Bash", ModePOSIX},
		{"windows", "claude", "Bash", ModeWindowsBash},
		{"windows", "claude", "PowerShell", ModePowerShell},
		{"windows", "codex", "Bash", ModePowerShell},
		{"windows", "agy", "", ModePowerShell},
	} {
		hostOS = tc.os
		if got := modeFor(tc.provider, map[string]any{"tool_name": tc.tool}); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}

func TestLargeInputIsBounded(t *testing.T) {
	const size, slowEnoughToJudge = 100_000, 500 * time.Millisecond
	fastest := func(mode Mode, unit string, bytes int) time.Duration {
		cmd := strings.Repeat(unit, bytes/len(unit))
		best := time.Duration(math.MaxInt64)
		for i := 0; i < 3 && best >= slowEnoughToJudge; i++ {
			began := time.Now()
			checkIn(mode, cmd)
			best = min(best, time.Since(began))
		}
		return best
	}
	for _, unit := range []string{"{a ", "(a ", "a|", "a , ", "`", "\"$(", "$(", "@'\n", "'", "kill 1|", "<#", "start taskkill "} {
		for _, mode := range []Mode{ModePOSIX, ModeWindowsBash, ModePowerShell, modeCmdShell} {
			full := fastest(mode, unit, size)
			if full < slowEnoughToJudge {
				continue
			}
			if half := fastest(mode, unit, size/2); full > 3*half {
				t.Errorf("%q mode %d grows faster than its input: %v for half, %v for all", unit, mode, half, full)
			}
		}
	}
}

func TestPowerShellToolPayloadIsChecked(t *testing.T) {
	old := hostOS
	hostOS = "windows"
	defer func() { hostOS = old }()
	denyPayload := `{"hook_event_name":"PreToolUse","tool_name":"PowerShell","tool_input":{"command":"Stop-Process -Name node -Force"}}`
	v := denyJSON(t, "claude", "", denyPayload)
	if v == nil {
		t.Fatal("PowerShell tool broad kill was not denied")
	}
	hso := v["hookSpecificOutput"].(map[string]any)
	if hso["permissionDecision"] != "deny" {
		t.Errorf("permissionDecision = %v", hso["permissionDecision"])
	}
	if !strings.Contains(hso["permissionDecisionReason"].(string), "Get-NetTCPConnection -LocalPort") {
		t.Errorf("reason lacks Windows guidance: %v", hso["permissionDecisionReason"])
	}

	allowPayload := `{"hook_event_name":"PreToolUse","tool_name":"PowerShell","tool_input":{"command":"Get-Process"}}`
	if g := guardOf("claude", "", allowPayload); g != GuardPass {
		t.Errorf("PowerShell tool Get-Process = %v, want GuardPass", g)
	}
}
