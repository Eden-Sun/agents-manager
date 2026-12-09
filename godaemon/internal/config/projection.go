package config

import (
	"os"
	"path/filepath"
	"strings"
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
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		expanded = home + p[1:]
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
