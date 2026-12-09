package config

import (
	"os"
	"path/filepath"
)

const projectionLocalHost = "local"

func ProjectedPath(host, path string) string {
	if host != projectionLocalHost {
		return path
	}
	if c, err := canonicalPath(path); err == nil {
		return c
	}
	return path
}

func canonicalPath(p string) (string, error) {
	expanded := p
	if home, err := os.UserHomeDir(); err == nil {
		expanded = ExpandHome(p, home)
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
