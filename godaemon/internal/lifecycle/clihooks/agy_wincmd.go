package clihooks

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

var agyOnWindows = runtime.GOOS == "windows"

const (
	agyProbeLimit   = 5 * time.Second
	agyProbeQuiet   = `{"toolCall":{"name":"run_command","args":{"CommandLine":"echo ready"}}}`
	agyProbeBlocked = `{"toolCall":{"name":"run_command","args":{"CommandLine":"kill -9 -1"}}}`
)

var agyQuotedSince = [3]uint64{1, 5, 8}

func needsQuotes(path string) bool {
	return strings.ContainsFunc(path, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(`\/:._-~`, r)
	})
}

func WindowsAgyProgram(short func(string) string, exe string) (program string, quoted bool) {
	if s := short(exe); s != "" && !needsQuotes(s) {
		return s, false
	}
	return `"` + exe + `"`, true
}

func WindowsAgyCommand(program, dataDir, instance, event string) string {
	c := program + " hook agy-dispatch " + event + " " + base64.RawURLEncoding.EncodeToString([]byte(dataDir))
	if instance != "" {
		c += " " + base64.RawURLEncoding.EncodeToString([]byte(instance))
	}
	return c
}

func (a Agy) program(ctx context.Context) (string, error) {
	st, err := a.FS.Stat(ctx, a.Exe)
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("agy hook program " + a.Exe + " is missing")
	}
	short := a.Short
	if short == nil {
		short = shortPath
	}
	program, quoted := WindowsAgyProgram(short, a.Exe)
	if !quoted {
		return program, nil
	}
	version := a.Version
	if version == nil {
		version = installedAgyVersion
	}
	text := version(ctx)
	have, ok := rstime.ParseVersion(text)
	newEnough := ok
	for i := 0; ok && i < len(agyQuotedSince); i++ {
		var part uint64
		if i < len(have) {
			part = have[i]
		}
		if part != agyQuotedSince[i] {
			newEnough = part > agyQuotedSince[i]
			break
		}
	}
	if !newEnough {
		if !ok {
			text = "unknown"
		}
		return "", fmt.Errorf("update agy: %s has no short file name, so the hook command needs quotes, which agy older than 1.5.8 skips (found %s)", a.Exe, text)
	}
	return program, nil
}

func (a Agy) windowsReady(ctx context.Context, command string) error {
	probe := a.Probe
	if probe == nil {
		probe = runHookCommand
	}
	env := map[string]string{"AM_BOT_ID": agy.ProbeBot, "AM_HOOK_TOKEN": "readiness", "AM_INSTANCE": a.Instance, "AM_PORT": "1", "AM_CHILD_OF": ""}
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
	check := func() error {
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
	if check() == nil {
		return nil
	}
	if err := check(); err != nil {
		return fmt.Errorf("checked twice: %w", err)
	}
	return nil
}

func (a Agy) installWindows(ctx context.Context, home string) (bool, error) {
	program, err := a.program(ctx)
	if err != nil {
		return false, err
	}
	command := func(event string) string { return WindowsAgyCommand(program, a.DataDir, a.Instance, event) }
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
