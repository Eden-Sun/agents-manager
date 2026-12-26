package herdrshim

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const shimMode fs.FileMode = 0o755

const shimSpecialBits = fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky

type LocalFailure struct {
	Who   string
	Error string
}

type LocalRefresh struct {
	Changed []string
	Failed  []LocalFailure
}

func InstallLocal(ctx context.Context, lf ports.LocalFS, botDir string, names []string) (string, error) {
	table := Shims()
	for _, n := range names {
		if !hasShim(table, n) {
			return "", fmt.Errorf("unknown shim %q: the Go shim table does not carry it", n)
		}
	}
	dir := filepath.Join(botDir, "bin")
	if shimsSkipped {
		return dir, nil
	}
	if err := lf.MkdirAll(ctx, dir, 0o777); err != nil {
		return "", err
	}
	for _, sh := range table {
		if !contains(names, sh.Name) {
			continue
		}
		if _, err := writeAtomic(ctx, lf, filepath.Join(dir, sh.Name), sh.Content); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func RefreshAll(ctx context.Context, lf ports.LocalFS, dataDir string) LocalRefresh {
	var out LocalRefresh
	if shimsSkipped {
		return out
	}
	botsDir := filepath.Join(dataDir, "bots")
	entries, err := lf.ReadDir(ctx, botsDir)
	if err != nil {
		return out
	}
	table := Shims()
	for _, e := range entries {
		botDir := filepath.Join(botsDir, e.Name())
		if !isDir(ctx, lf, botDir) {
			continue
		}
		bin := filepath.Join(botDir, "bin")
		started := exists(ctx, lf, filepath.Join(bin, NameHerdr))
		for _, sh := range table {
			path := filepath.Join(bin, sh.Name)
			if !exists(ctx, lf, path) && !(started && isLateShim(sh.Name)) {
				continue
			}
			who := e.Name() + "/" + sh.Name
			changed, err := writeAtomic(ctx, lf, path, sh.Content)
			switch {
			case err != nil:
				out.Failed = append(out.Failed, LocalFailure{Who: who, Error: err.Error()})
			case changed:
				out.Changed = append(out.Changed, who)
			}
		}
	}
	return out
}

func isLateShim(name string) bool {
	return name == NamePkill || name == NameKillall || name == NameAgm || name == NameBun || name == NameBunx
}

func writeAtomic(ctx context.Context, lf ports.LocalFS, path, content string) (bool, error) {
	if data, err := lf.ReadFile(ctx, path, 0); err == nil && string(data) == content {
		return repairMode(ctx, lf, path)
	}
	if err := lf.WriteFileAtomic(ctx, path, []byte(content), shimMode); err != nil {
		return false, err
	}
	return true, nil
}

func repairMode(ctx context.Context, lf ports.LocalFS, path string) (bool, error) {
	if runtime.GOOS == "windows" {
		return false, nil
	}
	st, err := lf.Stat(ctx, path)
	if err != nil {
		return false, err
	}
	if st.Mode()&shimSpecialBits == shimMode {
		return false, nil
	}
	if err := lf.Chmod(ctx, path, shimMode); err != nil {
		return false, err
	}
	return true, nil
}

func exists(ctx context.Context, lf ports.LocalFS, path string) bool {
	_, err := lf.Stat(ctx, path)
	return err == nil
}

func isDir(ctx context.Context, lf ports.LocalFS, path string) bool {
	st, err := lf.Stat(ctx, path)
	return err == nil && st.IsDir()
}
