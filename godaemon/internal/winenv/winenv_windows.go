package winenv

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const versionTimeout = 15 * time.Second

func RefreshPath() {
	var added []string
	for _, source := range []struct {
		root windows.Handle
		key  string
	}{
		{windows.HKEY_LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
		{windows.HKEY_CURRENT_USER, "Environment"},
	} {
		if p := registryPath(source.root, source.key); p != "" {
			added = append(added, p)
		}
	}
	if extended, ok := extendedPath(os.Getenv("PATH"), added); ok {
		os.Setenv("PATH", extended)
	}
}

func registryPath(root windows.Handle, key string) string {
	k, err := registry.OpenKey(registry.Key(root), key, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	val, valtype, err := k.GetStringValue("Path")
	if err != nil {
		return ""
	}
	if valtype == registry.EXPAND_SZ {
		if expanded, err := expandEnvironmentStrings(val); err == nil {
			val = expanded
		}
	}
	return val
}

func expandEnvironmentStrings(s string) (string, error) {
	src, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return "", err
	}
	for size := uint32(256); ; size *= 2 {
		dst := make([]uint16, size)
		n, err := windows.ExpandEnvironmentStrings(src, &dst[0], size)
		if err != nil {
			return "", err
		}
		if n <= size {
			return windows.UTF16ToString(dst[:n-1]), nil
		}
	}
}

func StdoutOf(ctx context.Context, program string, args []string, env map[string]string, limit time.Duration) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(cctx, program, args...)
	if len(env) > 0 {
		cmd.Env = os.Environ()
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.Stdin = nil
	cmd.Stderr = nil
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.Output()
	if err != nil {
		if cctx.Err() != nil {
			return "", fmt.Errorf("%s timed out", program)
		}
		return "", err
	}
	return string(out), nil
}

func VersionOf(ctx context.Context, program string) string {
	text, err := StdoutOf(ctx, program, []string{"--version"}, nil, versionTimeout)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

func Check() []Program {
	return check(context.Background())
}

func check(ctx context.Context) []Program {
	RefreshPath()
	programs := make([]Program, len(Programs))
	var wg sync.WaitGroup
	for i, spec := range Programs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer gosafe.Recover("winenv.check")
			p := Program{Name: spec.Name}
			if path := Find(spec.Name); path != "" {
				p.Path = path
				p.Version = VersionOf(ctx, path)
			}
			programs[i] = p
		}()
	}
	wg.Wait()
	return programs
}

func ProbeHerdr(ctx context.Context) string {
	RefreshPath()
	path := Find("herdr")
	if path == "" {
		return ""
	}
	return "AM_HERDR " + VersionOf(ctx, path) + "\n"
}

func Probe() string {
	return ProbeCtx(context.Background())
}

func ProbeCtx(ctx context.Context) string {
	var b strings.Builder
	for _, program := range check(ctx) {
		if program.Name == "herdr" {
			if program.Path != "" {
				b.WriteString("AM_HERDR " + program.Version + "\n")
			}
			continue
		}
		if program.Path != "" {
			b.WriteString("AM_PATH " + program.Name + " " + program.Path + "\n")
			b.WriteString("AM_VER " + program.Name + " " + program.Version + "\n")
		}
	}
	for _, entry := range []struct{ kind, variable, def, file string }{
		{"claude", "CLAUDE_CONFIG_DIR", ".claude", ".credentials.json"},
		{"codex", "CODEX_HOME", ".codex", "auth.json"},
		{"grok", "GROK_HOME", ".grok", "auth.json"},
	} {
		found := false
		if dir, ok := homeOf(entry.variable, entry.def); ok {
			if info, err := os.Stat(filepath.Join(dir, entry.file)); err == nil && !info.IsDir() {
				found = true
			}
		}
		val := "0"
		if found {
			val = "1"
		}
		b.WriteString("AM_LOGIN " + entry.kind + " " + val + "\n")
	}
	b.WriteString("AM_TZ " + time.Now().Format("-0700") + "\n")
	return b.String()
}

func homeOf(variable, def string) (string, bool) {
	if v := os.Getenv(variable); v != "" {
		return v, true
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	return filepath.Join(home, def), true
}
