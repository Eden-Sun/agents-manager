//go:build unix

package core

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

func MeasureLocal(dataDir, workspace, botID string) (Measured, error) {
	var m Measured
	ws, err := fsbound.OpenBoundDir(workspace, nil, nil)
	switch {
	case err == nil:
		u, err := outbox.TreeUsage(ws)
		ws.Close()
		if err != nil {
			return Measured{}, err
		}
		m.WorkspaceBytes = u.Bytes
		m.Files += u.Files
		m.Truncated = m.Truncated || u.Truncated
	case fsbound.IsNotExist(err):
	default:
		return Measured{}, err
	}
	if _, ok := outbox.DirFor(dataDir, botID); ok {
		dir, err := outbox.OpenTrustedDir(dataDir, botID)
		switch {
		case err == nil:
			u, err := outbox.TreeUsage(dir)
			dir.Close()
			if err != nil {
				return Measured{}, err
			}
			m.OutboxBytes = u.Bytes
			m.Files += u.Files
			m.Truncated = m.Truncated || u.Truncated
		case fsbound.IsNotExist(err):
		default:
			return Measured{}, err
		}
	}
	return m, nil
}
