package cclass

import "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/shellidentity"

var _ ShellIdentityDeleter = (*shellidentity.Service)(nil)
