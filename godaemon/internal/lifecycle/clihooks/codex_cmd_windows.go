//go:build windows

package clihooks

import "context"

func LocalStopCommand(dataDir string) string {
	return WindowsHookCommand(dataDir, false)
}

func localGuardCommand(dataDir string) string {
	return WindowsHookCommand(dataDir, true)
}

func (c Codex) writeLocalDispatcher(ctx context.Context) error {
	return nil
}
