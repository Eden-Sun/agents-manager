//go:build !linux

package hostexec

import "context"

func (p *Port) SandboxInstalled() bool { return false }

func (p *Port) SandboxUserNamespace(context.Context) bool { return false }
