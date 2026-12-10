package clihooks

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Agy struct {
	FS       ports.LocalFS
	DataDir  string
	Exe      string
	Instance string
}

func (a Agy) dispatcher() string { return filepath.Join(a.DataDir, agy.DispatchSH) }

func (a Agy) InstallAt(ctx context.Context, home string) (bool, error) {
	dispatcher := a.dispatcher()
	text := agy.DispatchScript(a.Exe, a.DataDir, a.Instance)
	changed := false
	if cur, err := a.FS.ReadFile(ctx, dispatcher, maxConfigBytes); err != nil || string(cur) != text {
		if err := WriteAtomic(ctx, a.FS, dispatcher, text, 0o700); err != nil {
			return false, err
		}
		changed = true
	}
	name := agy.HookName(a.Instance)
	c, err := UpdateFile(ctx, a.FS, agy.HooksPath(home), func(existing string) (string, bool, error) {
		return agy.HooksMergeGuarded(existing, name, dispatcher)
	})
	if err != nil {
		return false, err
	}
	changed = changed || c
	statusline := hosts.SHQuote(dispatcher) + " state"
	c, err = UpdateFile(ctx, a.FS, agy.SettingsPath(home), func(existing string) (string, bool, error) {
		return agy.StatuslineMerge(existing, statusline)
	})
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
	if b, err := a.FS.ReadFile(ctx, agy.HooksPath(home), maxConfigBytes); err == nil && strings.TrimSpace(string(b)) != "" {
		v, err := serdejson.DecodeAny(string(b))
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
