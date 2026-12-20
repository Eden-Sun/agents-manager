//go:build windows

package appdir

import (
	"errors"
	"os"
	"path/filepath"
)

func Dir() (string, error) {
	if d := os.Getenv("APPDATA"); d != "" {
		return filepath.Join(d, "agents-manager"), nil
	}
	d, err := os.UserConfigDir()
	if err == nil && d != "" {
		return filepath.Join(d, "agents-manager"), nil
	}
	if err != nil {
		return "", err
	}
	return "", errors.New("no config directory")
}

func DefaultDir() string {
	dir, err := Dir()
	if err != nil {
		return "."
	}
	return dir
}
