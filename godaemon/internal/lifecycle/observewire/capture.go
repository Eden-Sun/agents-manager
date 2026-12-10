package observewire

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type captureParser struct {
	mode ports.Mode
	claude.Parser
}

func NewCaptureParser(mode ports.Mode) ports.CaptureParser {
	return captureParser{mode: mode}
}

func (p captureParser) PortMode() ports.Mode { return p.mode }
