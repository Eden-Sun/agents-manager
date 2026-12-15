package setup

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const claudeHomeImport = "@~/.claude/CLAUDE.md\n"

func isDefaultClaudeConfigDir(configDir, home string) bool {
	if home == "" || configDir == "" {
		return true
	}
	return filepath.Clean(configDir) == filepath.Clean(filepath.Join(home, ".claude"))
}

func (d Deps) preserveDefaultClaudeConfig(ctx context.Context, h Host, configDir, home string) {
	if isDefaultClaudeConfigDir(configDir, home) {
		return
	}
	if h.Name == localHost {
		d.preserveDefaultClaudeConfigLocal(ctx, h, configDir, home)
		return
	}
	d.preserveDefaultClaudeConfigRemote(ctx, h, configDir, home)
}

func (d Deps) preserveDefaultClaudeConfigLocal(ctx context.Context, h Host, configDir, home string) {
	if isDefaultClaudeConfigDir(configDir, home) {
		return
	}
	defaultDir := filepath.Join(home, ".claude")
	if err := d.FS.MkdirAll(ctx, configDir, 0o755); err != nil {
		logger.Warn("claude config dir could not be created to preserve ~/.claude rules", "error", err)
		return
	}
	if _, err := d.FS.Lstat(ctx, defaultDir+"/rules"); err == nil {
		if _, err := d.FS.Lstat(ctx, configDir+"/rules"); errors.Is(err, fs.ErrNotExist) {
			src := hosts.SHQuote(defaultDir + "/rules")
			dst := hosts.SHQuote(configDir + "/rules")
			script := "[ -e " + src + " ] && [ ! -e " + dst + " ] && [ ! -L " + dst + " ] && ln -s " + src + " " + dst + "\n"
			run, cancel := context.WithTimeout(ctx, 20*time.Second)
			_, err := d.Exec.Exec(run, h.Fence, script, nil)
			cancel()
			if err != nil {
				logger.Warn("~/.claude/rules link could not be created in the claude config dir", "error", err)
			}
		}
	}
	if _, err := d.FS.Lstat(ctx, defaultDir+"/CLAUDE.md"); err == nil {
		dst := configDir + "/CLAUDE.md"
		if _, err := d.FS.Lstat(ctx, dst); errors.Is(err, fs.ErrNotExist) {
			err := d.FS.WriteFileAtomicChecked(ctx, dst, []byte(claudeHomeImport), 0o644, func() error {
				if _, err := d.FS.Lstat(ctx, dst); err == nil {
					return errors.New("claude config CLAUDE.md appeared while preserving ~/.claude/CLAUDE.md")
				}
				return nil
			})
			if err != nil {
				logger.Warn("~/.claude/CLAUDE.md import could not be written into the claude config dir", "error", err)
			}
		}
	}
}

func (d Deps) preserveDefaultClaudeConfigRemote(ctx context.Context, h Host, configDir, home string) {
	if isDefaultClaudeConfigDir(configDir, home) {
		return
	}
	defaultDir := home + "/.claude"
	srcRules := hosts.SHQuote(defaultDir + "/rules")
	dstRules := hosts.SHQuote(configDir + "/rules")
	srcMD := hosts.SHQuote(defaultDir + "/CLAUDE.md")
	dstMD := hosts.SHQuote(configDir + "/CLAUDE.md")
	script := "mkdir -p " + hosts.SHQuote(configDir) + "\n" +
		"if [ -e " + srcRules + " ] && [ ! -e " + dstRules + " ] && [ ! -L " + dstRules + " ]; then ln -s " + srcRules + " " + dstRules + "; fi\n" +
		"if [ -e " + srcMD + " ] && [ ! -e " + dstMD + " ] && [ ! -L " + dstMD + " ]; then (set -C; printf '%s' " + hosts.SHQuote(claudeHomeImport) + " > " + dstMD + ") 2>/dev/null || true; fi\n"
	if _, err := d.remoteRun(ctx, h, script); err != nil {
		logger.Warn("~/.claude rules/CLAUDE.md could not be preserved in the remote claude config dir", "error", err)
	}
}
