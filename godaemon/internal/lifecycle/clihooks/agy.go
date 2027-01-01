package clihooks

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Agy struct {
	FS       ports.LocalFS
	DataDir  string
	Exe      string
	Instance string
	Probe    func(ctx context.Context, command string, env map[string]string, stdin string) (string, error)
	Short    func(path string) string
	Version  func(ctx context.Context) string
}

func (a Agy) dispatcher() string { return filepath.Join(a.DataDir, agy.DispatchSH) }

func (a Agy) dispatcherReady(ctx context.Context, dispatcher string) error {
	executable := func() bool {
		st, err := a.FS.Stat(ctx, dispatcher)
		return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o100 != 0
	}
	if executable() {
		return nil
	}
	_ = a.FS.Chmod(ctx, dispatcher, 0o700)
	if executable() {
		return nil
	}
	return errors.New("agy hook dispatcher " + dispatcher + " is missing or not executable")
}

func (a Agy) InstallAt(ctx context.Context, home string) (bool, error) {
	if agyOnWindows {
		return a.installWindows(ctx, home)
	}
	dispatcher := a.dispatcher()
	text := agy.DispatchScript(a.Exe, a.DataDir, a.Instance)
	changed := false
	if cur, err := readText(ctx, a.FS, dispatcher); err != nil || cur != text {
		if err := WriteAtomic(ctx, a.FS, dispatcher, text, 0o700); err != nil {
			return false, err
		}
		changed = true
	}
	if err := a.dispatcherReady(ctx, dispatcher); err != nil {
		return false, err
	}
	name := agy.HookName(a.Instance)
	c, err := UpdateFile(ctx, a.FS, agy.HooksPath(home), func(existing string) (string, bool, error) {
		return agy.HooksMergeGuarded(existing, name, dispatcher)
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
	logChanged(changed, "agy hooks installed", "dispatcher", dispatcher, "home", home)
	return changed, nil
}

func (a Agy) HealAt(ctx context.Context, home string) (bool, error) {
	name := agy.HookName(a.Instance)
	ours := false
	if text, err := readText(ctx, a.FS, agy.HooksPath(home)); err == nil && strings.TrimSpace(text) != "" {
		v, err := serdejson.DecodeAny(text)
		if err != nil {
			return false, errors.New("agy `hooks.json` is not valid JSON: " + err.Error())
		}
		if m, ok := v.(map[string]any); ok {
			_, ours = m[name]
		}
	}
	if !ours && !isFile(ctx, a.FS, a.dispatcher()) {
		return false, nil
	}
	return a.InstallAt(ctx, home)
}
