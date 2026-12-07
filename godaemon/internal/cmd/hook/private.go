package hook

import (
	"fmt"
	"os"
	"path/filepath"
)

func createPrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st, err := os.Stat(dir)
	if err == nil && st.Mode().Perm()&0o077 != 0 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

func createPrivateTruncate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|oNoFollow, 0o600)
}

func appendPrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|oNoFollow, 0o600)
}

func logLineIn(dataDir, botID, msg string) {
	dir := filepath.Join(dataDir, "bots", botID)
	if createPrivateDir(dir) != nil {
		return
	}
	f, err := appendPrivate(filepath.Join(dir, "hook.log"))
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s %s\n", nowRFC3339(), msg)
}
