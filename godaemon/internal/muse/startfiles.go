package muse

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func RemoveStartFiles(ctx context.Context, fsys ports.LocalFS, botDir string, runIDs []string) []error {
	if len(runIDs) == 0 {
		return nil
	}
	info, err := fsys.Lstat(ctx, botDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []error{err}
	}
	if !info.IsDir() {
		return []error{errors.New("muse bot directory is not a plain directory; start files left in place")}
	}
	envDirOK := true
	if info, err := fsys.Lstat(ctx, botDir+"/"+RunEnvDir); err == nil {
		envDirOK = info.IsDir()
	} else if !errors.Is(err, fs.ErrNotExist) {
		envDirOK = false
	}
	var errs []error
	for _, id := range runIDs {
		hooks, err := RunHooksPath(botDir, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := removePlainFile(ctx, fsys, hooks); err != nil {
			errs = append(errs, err)
		}
		if !envDirOK {
			continue
		}
		env, err := RunEnvPath(botDir, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := removePlainFile(ctx, fsys, env); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func removePlainFile(ctx context.Context, fsys ports.LocalFS, path string) error {
	info, err := fsys.Lstat(ctx, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	return fsys.Remove(ctx, path)
}

func RemoveStartFilesScript(botDir string, runIDs []string) (string, error) {
	var b strings.Builder
	b.WriteString("D=" + hosts.SHQuote(botDir) + "\n")
	b.WriteString("[ -d \"$D\" ] && [ ! -L \"$D\" ] || exit 0\n")
	b.WriteString("[ ! -L \"$D/" + RunEnvDir + "\" ] || exit 0\n")
	for _, id := range runIDs {
		hooks, err := RunHooksPath(botDir, id)
		if err != nil {
			return "", err
		}
		env, err := RunEnvPath(botDir, id)
		if err != nil {
			return "", err
		}
		b.WriteString("for f in " + hosts.SHQuote(hooks) + " " + hosts.SHQuote(env) + "; do [ -L \"$f\" ] || rm -f -- \"$f\"; done\n")
	}
	b.WriteString("true\n")
	return b.String(), nil
}
