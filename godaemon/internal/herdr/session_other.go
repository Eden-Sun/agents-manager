//go:build !unix && !windows

package herdr

import "path/filepath"

func SessionSocket(home, session string) string {
	if session == "default" {
		return filepath.Join(home, ".config", "herdr", "herdr.sock")
	}
	return filepath.Join(home, ".config", "herdr", "sessions", session, "herdr.sock")
}
