//go:build !windows

package appdir

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
)

func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		return filepath.Join(home, ".config", "agents-manager"), nil
	}
	if account, cerr := user.Current(); cerr == nil && account.HomeDir != "" {
		return filepath.Join(account.HomeDir, ".config", "agents-manager"), nil
	}
	if err != nil {
		return "", err
	}
	return "", errors.New("no home directory")
}

func DefaultDir() string {
	dir, err := Dir()
	if err != nil {
		return "."
	}
	return dir
}
