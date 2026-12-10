//go:build unix

package portal

import "github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"

func boundFileExists(folder, name string) bool {
	f, err := fsbound.OpenBoundFile(folder, []string{"inbox", name}, nil)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
