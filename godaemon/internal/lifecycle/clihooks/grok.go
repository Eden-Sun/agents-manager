package clihooks

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const hookFileLimit = 262_144

var (
	grokEvents      = []string{"SessionStart", "Stop"}
	grokLocalEvents = []string{"SessionStart", "Stop", "PreToolUse"}
)

type Grok struct {
	FS       ports.LocalFS
	DataDir  string
	Exe      string
	Instance string
}

func ourGrokHook(dispatcher string) map[string]any {
	return map[string]any{"type": "command", "command": dispatcher, "timeout": 5}
}

func GrokHooksMerged(existing *string, dispatcher string) string {
	return grokMerged(existing, dispatcher, nil, grokEvents)
}

func GrokHooksMergedLocal(existing *string, dispatcher string) string {
	return grokMerged(existing, dispatcher, nil, grokLocalEvents)
}

func GrokHooksMergedRemote(existing *string, dispatcher, guard string) string {
	events := GrokHooksMerged(existing, dispatcher)
	return grokMerged(&events, guard, nil, []string{"PreToolUse"})
}

func decodeObject(text *string) map[string]any {
	if text == nil {
		return nil
	}
	v, err := serdejson.DecodeAny(*text)
	if err != nil {
		return nil
	}
	m, _ := v.(map[string]any)
	return m
}

func grokMerged(existing *string, dispatcher string, legacy map[string]bool, events []string) string {
	root := decodeObject(existing)
	if root == nil {
		root = map[string]any{}
	}
	hooks, ok := root["hooks"].(map[string]any)
	if !ok {
		hooks = map[string]any{}
		root["hooks"] = hooks
	}
	for _, event := range events {
		groups, _ := hooks[event].([]any)
		haveExact := false
		for _, g := range groups {
			gm, ok := g.(map[string]any)
			if !ok {
				continue
			}
			list, ok := gm["hooks"].([]any)
			if !ok {
				continue
			}
			kept := make([]any, 0, len(list))
			for _, h := range list {
				command, ok := commandOf(h)
				if !ok {
					kept = append(kept, h)
					continue
				}
				c := strings.TrimSpace(command)
				if c != dispatcher && !legacy[c] {
					kept = append(kept, h)
					continue
				}
				if !haveExact {
					kept = append(kept, ourGrokHook(dispatcher))
					haveExact = true
				}
			}
			gm["hooks"] = kept
		}
		out := make([]any, 0, len(groups)+1)
		for _, g := range groups {
			if gm, ok := g.(map[string]any); ok {
				if list, ok := gm["hooks"].([]any); ok && len(list) == 0 {
					continue
				}
			}
			out = append(out, g)
		}
		if !haveExact {
			out = append(out, map[string]any{"hooks": []any{ourGrokHook(dispatcher)}})
		}
		hooks[event] = out
	}
	s, err := serdejson.MarshalPrettySortedString(root)
	if err != nil {
		return ""
	}
	return s
}

func commandOf(h any) (string, bool) {
	m, ok := h.(map[string]any)
	if !ok {
		return "", false
	}
	c, ok := m["command"].(string)
	return c, ok
}

func IsLocalDaemonDispatcher(text string) bool {
	lines := strings.Split(text, "\n")
	if strings.HasSuffix(text, "\n") {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return len(lines) == 5 &&
		lines[0] == "#!/bin/sh" &&
		lines[1] == "# agents-manager grok dispatcher (SPEC §12). Rewritten by the daemon on every grok bot start; no-op outside daemon panes." &&
		lines[2] == "[ -n \"$AM_BOT_ID\" ] && [ -n \"$AM_HOOK_TOKEN\" ] || exit 0" &&
		(lines[3] == "[ -z \"${AM_INSTANCE:-}\" ] || exit 0" ||
			(strings.HasPrefix(lines[3], "[ \"${AM_INSTANCE:-}\" = ") && strings.HasSuffix(lines[3], " ] || exit 0"))) &&
		strings.HasPrefix(lines[4], "exec ") &&
		strings.Contains(lines[4], " hook grok --bot \"$AM_BOT_ID\" --port \"${AM_PORT:-7788}\" --data-dir ")
}

func (g Grok) readHookFile(ctx context.Context, path string) (*string, error) {
	h, err := g.FS.OpenRegular(ctx, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New(path + " is not a private regular hook file: " + err.Error())
	}
	defer h.Close()
	b, err := h.ReadAt(ctx, 0, hookFileLimit+1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(b) > hookFileLimit {
		return nil, errors.New(path + " exceeds the hook file size limit")
	}
	if !utf8.Valid(b) {
		return nil, errors.New(path + ": invalid utf-8")
	}
	s := string(b)
	return &s, nil
}

func (g Grok) provenLegacy(ctx context.Context, existing *string, dispatcher string) map[string]bool {
	owned := map[string]bool{}
	root := decodeObject(existing)
	events, ok := root["hooks"].(map[string]any)
	if !ok {
		return owned
	}
	for _, groups := range events {
		list, ok := groups.([]any)
		if !ok {
			continue
		}
		for _, group := range list {
			gm, ok := group.(map[string]any)
			if !ok {
				continue
			}
			hooks, _ := gm["hooks"].([]any)
			for _, h := range hooks {
				c, ok := commandOf(h)
				if !ok {
					continue
				}
				c = strings.TrimSpace(c)
				if c == dispatcher || filepath.Base(c) != setup.GrokDispatchSH {
					continue
				}
				text, err := g.readHookFile(ctx, c)
				if err == nil && text != nil && IsLocalDaemonDispatcher(*text) {
					owned[c] = true
				}
			}
		}
	}
	return owned
}

func grokModeFor(ctx context.Context, f ports.LocalFS, path string) fs.FileMode {
	st, err := f.Stat(ctx, path)
	if err != nil {
		return 0o600
	}
	m := st.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	if m&0o022 == 0 {
		return m.Perm()
	}
	return 0o600
}

func (g Grok) dispatcher() string { return filepath.Join(g.DataDir, setup.GrokDispatchSH) }

func (g Grok) ensure(ctx context.Context, hooksPath string) (bool, error) {
	dispatcher := g.dispatcher()
	want := setup.LocalGrokDispatchSH(g.Exe, g.DataDir, g.Instance)
	scriptOK := false
	if st, err := g.FS.Lstat(ctx, dispatcher); err == nil && st.Mode().IsRegular() && st.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) == 0o700 {
		if text, err := g.readHookFile(ctx, dispatcher); err == nil && text != nil && *text == want {
			scriptOK = true
		}
	}
	if !scriptOK {
		if err := WriteAtomic(ctx, g.FS, dispatcher, want, 0o700); err != nil {
			return false, err
		}
	}
	existing, err := g.readHookFile(ctx, hooksPath)
	if err != nil {
		return false, err
	}
	merged := grokMerged(existing, dispatcher, g.provenLegacy(ctx, existing, dispatcher), grokLocalEvents)
	cur := decodeObject(existing)
	same := cur != nil && sameValue(cur, decodeObject(&merged))
	changed := !scriptOK
	switch {
	case !same:
		if err := WriteAtomic(ctx, g.FS, hooksPath, merged, grokModeFor(ctx, g.FS, hooksPath)); err != nil {
			return false, err
		}
		changed = true
	default:
		if st, err := g.FS.Stat(ctx, hooksPath); err == nil {
			wantMode := grokModeFor(ctx, g.FS, hooksPath)
			if st.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != wantMode {
				if err := g.FS.Chmod(ctx, hooksPath, wantMode); err != nil {
					return false, err
				}
				changed = true
			}
		}
	}
	return changed, nil
}

func sameValue(a, b any) bool {
	x, err1 := serdejson.MarshalSortedString(a)
	y, err2 := serdejson.MarshalSortedString(b)
	return err1 == nil && err2 == nil && x == y
}

func (g Grok) HooksPath(grokHome string) string {
	return filepath.Join(grokHome, "hooks", setup.GrokHooksFileFor(g.Instance))
}

func SelectedGrokHome(env map[string]string, home string) (string, bool) {
	if strings.TrimSpace(env["GROK_HOME"]) != "" {
		return setup.GrokHome(env, ""), true
	}
	if home == "" {
		return "", false
	}
	return setup.GrokHome(nil, home), true
}

func (g Grok) InstallLocal(ctx context.Context, env map[string]string, home string) (bool, error) {
	root, ok := SelectedGrokHome(env, home)
	if !ok {
		return false, errors.New("no home dir or GROK_HOME")
	}
	path := g.HooksPath(root)
	if grokOnWindows {
		return g.retire(ctx, path)
	}
	changed, err := g.ensure(ctx, path)
	if err != nil {
		return false, err
	}
	logChanged(changed, "grok hook installed", "dispatcher", g.dispatcher(), "hooks", path)
	return changed, nil
}

func (g Grok) HealAtStartup(ctx context.Context, grokHome, home string) (bool, error) {
	env := map[string]string{}
	if grokHome != "" {
		env["GROK_HOME"] = grokHome
	}
	root, ok := SelectedGrokHome(env, home)
	if !ok {
		return false, nil
	}
	path := g.HooksPath(root)
	if !isFile(ctx, g.FS, path) {
		return false, nil
	}
	if grokOnWindows {
		return g.retire(ctx, path)
	}
	return g.ensure(ctx, path)
}

var grokOnWindows = runtime.GOOS == "windows"

func (g Grok) retire(ctx context.Context, hooksPath string) (bool, error) {
	dispatcher := g.dispatcher()
	existing, err := g.readHookFile(ctx, hooksPath)
	if err != nil || existing == nil {
		return false, err
	}
	events, _ := decodeObject(existing)["hooks"].(map[string]any)
	ours := len(events) > 0
	for _, groups := range events {
		list, _ := groups.([]any)
		for _, group := range list {
			gm, _ := group.(map[string]any)
			hooks, _ := gm["hooks"].([]any)
			for _, h := range hooks {
				c, ok := commandOf(h)
				ours = ours && ok && strings.TrimSpace(c) == dispatcher
			}
		}
	}
	if !ours {
		return false, nil
	}
	if err := g.FS.Remove(ctx, hooksPath); err != nil {
		return false, err
	}
	_ = g.FS.Remove(ctx, dispatcher)
	return true, nil
}
