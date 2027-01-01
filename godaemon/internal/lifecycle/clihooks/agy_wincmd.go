package clihooks

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
)

var agyOnWindows = runtime.GOOS == "windows"

const (
	agyProbeBot     = "agy-readiness"
	agyProbeLimit   = 5 * time.Second
	agyProbeQuiet   = `{"toolCall":{"name":"run_command","args":{"CommandLine":"echo ready"}}}`
	agyProbeBlocked = `{"toolCall":{"name":"run_command","args":{"CommandLine":"kill -9 -1"}}}`
)

func psLiteral(s string) string {
	for _, quote := range []string{"'", "‘", "’", "‚", "‛"} {
		s = strings.ReplaceAll(s, quote, quote+quote)
	}
	return "'" + s + "'"
}

func agyWindowsScript(exe, dataDir, instance, event string) string {
	otherInstance := "$env:AM_INSTANCE"
	if instance != "" {
		otherInstance = "$env:AM_INSTANCE -cne " + psLiteral(instance)
	}
	return "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue';$e=" + psLiteral(event) + "\n" +
		"$out=[Console]::OpenStandardOutput()\n" +
		"function say($b){$out.Write($b,0,$b.Length);$out.Flush()}\n" +
		"function line($s){say ([Text.Encoding]::UTF8.GetBytes($s+\"`n\"))}\n" +
		"function reply{if($e -cne 'state' -and $e -cne 'PreToolUse'){line '{}'}}\n" +
		"if(!$env:AM_BOT_ID -or !$env:AM_HOOK_TOKEN -or (" + otherInstance + ")){reply;exit 0}\n" +
		"try{\n" +
		"$port=$env:AM_PORT;if(!$port){$port='7788'}\n" +
		"$i=New-Object Diagnostics.ProcessStartInfo\n" +
		"$i.FileName=" + psLiteral(exe) + "\n" +
		"$i.Arguments='hook agy --bot \"'+$env:AM_BOT_ID+'\" --port \"'+$port+'\" --data-dir \"'+" + psLiteral(dataDir) + "+'\" --event '+$e\n" +
		"$i.UseShellExecute=$false;$i.RedirectStandardInput=$true;$i.RedirectStandardOutput=$true\n" +
		"$in=New-Object IO.MemoryStream;[Console]::OpenStandardInput().CopyTo($in);$b=$in.ToArray()\n" +
		"$clock=[Diagnostics.Stopwatch]::StartNew()\n" +
		"$p=[Diagnostics.Process]::Start($i)\n" +
		"$o=New-Object IO.MemoryStream;$copy=$p.StandardOutput.BaseStream.CopyToAsync($o)\n" +
		"$w=$p.StandardInput.BaseStream.WriteAsync($b,0,$b.Length)\n" +
		"$limit=" + agy.GuardBoundSecs + "000\n" +
		"if($e -cne 'PreToolUse'){$limit=4000}\n" +
		"if(!$w.Wait($limit)){$p.Kill();throw 'input'}\n" +
		"$p.StandardInput.Close()\n" +
		"if(!$p.WaitForExit([Math]::Max(0,$limit-$clock.ElapsedMilliseconds))){$p.Kill();throw 'time'}\n" +
		"if($p.ExitCode -ne 0 -or !$copy.Wait(500)){throw 'failed'}\n" +
		"$r=$o.ToArray()\n" +
		"}catch{if($e -ceq 'PreToolUse'){line " + psLiteral(agy.UnavailableDecision()) + "}else{reply};exit 0}\n" +
		"if($e -cne 'Stop' -and $e -cne 'state' -and $r.Length -gt 0 -and $r[0] -eq 123){say $r}else{reply}\n" +
		"exit 0\n"
}

func WindowsAgyCommand(exe, dataDir, instance, event string) string {
	return "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand " + encodeUTF16LEBase64(agyWindowsScript(exe, dataDir, instance, event))
}

func (a Agy) windowsReady(ctx context.Context, command string) error {
	st, err := a.FS.Stat(ctx, a.Exe)
	if err != nil || !st.Mode().IsRegular() {
		return errors.New("agy hook program " + a.Exe + " is missing")
	}
	probe := a.Probe
	if probe == nil {
		probe = runHookCommand
	}
	env := map[string]string{"AM_BOT_ID": agyProbeBot, "AM_HOOK_TOKEN": "readiness", "AM_INSTANCE": a.Instance, "AM_PORT": "1", "AM_CHILD_OF": ""}
	ask := func(payload string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, agyProbeLimit)
		defer cancel()
		out, err := probe(ctx, command, env, payload)
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("no answer within %s", agyProbeLimit)
		}
		if err != nil {
			return "", errors.New("agy kill guard did not answer: " + err.Error())
		}
		return strings.TrimSpace(out), nil
	}
	out, err := ask(agyProbeQuiet)
	if err != nil {
		return err
	}
	if out != "" {
		return errors.New("agy kill guard does not pass a harmless command: " + out)
	}
	out, err = ask(agyProbeBlocked)
	if err != nil {
		return err
	}
	if !strings.Contains(out, `"deny"`) {
		return errors.New("agy kill guard does not deny a broad kill")
	}
	return nil
}

func (a Agy) installWindows(ctx context.Context, home string) (bool, error) {
	command := func(event string) string { return WindowsAgyCommand(a.Exe, a.DataDir, a.Instance, event) }
	if err := a.windowsReady(ctx, command("PreToolUse")); err != nil {
		return false, err
	}
	changed := false
	settings := filepath.Join(a.DataDir, agy.WindowsSettingsFile)
	want := agy.SessionSettingsJSON(command("state"))
	if cur, err := readText(ctx, a.FS, settings); err != nil || cur != want {
		if err := WriteAtomic(ctx, a.FS, settings, want, 0o600); err != nil {
			return false, err
		}
		changed = true
	}
	name := agy.HookName(a.Instance)
	c, err := UpdateFile(ctx, a.FS, agy.HooksPath(home), func(existing string) (string, bool, error) {
		return agy.HooksMergeCommands(existing, name, command, command("PreToolUse"))
	})
	if err != nil {
		return false, err
	}
	changed = changed || c
	c, err = UpdateFile(ctx, a.FS, agy.SettingsPath(home), agy.StatuslineUnmerge)
	if err != nil {
		return false, err
	}
	changed = changed || c
	_ = a.FS.Remove(ctx, a.dispatcher())
	logChanged(changed, "agy hooks installed", "home", home)
	return changed, nil
}
