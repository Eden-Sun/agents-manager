package main

import (
	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *core) attachmentFiles() apicore.AttachmentFiles {
	if c.rt.Mode == ports.ModeLive {
		files := apicore.LiveAttachments{RootDir: c.opts.dataDir, Exec: c.rt.HostExec}
		if c.hosts.auth != nil {
			files.Fence = c.hosts.auth.CurrentFence
		}
		return files
	}
	return apicore.ShadowAttachments{Root: c.shadowDir, RootDir: c.shadowRoot}
}
