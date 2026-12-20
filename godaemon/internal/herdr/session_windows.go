//go:build windows

package herdr

import (
	"os"
	"path/filepath"
)

func SessionSocket(_ string, session string) string {
	if session == "default" {
		if value, ok := os.LookupEnv("HERDR_SOCKET_PATH"); ok && value != "" {
			return value
		}
	}
	base := herdrConfigBase()
	if session == "default" {
		return filepath.Join(base, "herdr.sock")
	}
	return filepath.Join(base, "sessions", session, "herdr.sock")
}

func herdrConfigBase() string {
	if value, ok := os.LookupEnv("XDG_CONFIG_HOME"); ok {
		return filepath.Join(value, "herdr")
	}
	if value, ok := os.LookupEnv("APPDATA"); ok {
		return filepath.Join(value, "herdr")
	}
	if value, ok := os.LookupEnv("USERPROFILE"); ok {
		return filepath.Join(value, "AppData", "Roaming", "herdr")
	}
	if value, ok := os.LookupEnv("HOME"); ok {
		return filepath.Join(value, ".config", "herdr")
	}
	return filepath.Join(os.TempDir(), "herdr")
}
