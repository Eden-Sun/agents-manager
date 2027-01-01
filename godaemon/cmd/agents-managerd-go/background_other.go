//go:build !windows

package main

import (
	"context"
	"io"

	winbgapi "github.com/Eden-Sun/agents-manager/godaemon/internal/api/winbg"
)

var windowsCommand func(args []string, stdout, stderr io.Writer) (int, bool)

func controlInstance(ctx context.Context, _ string) (context.Context, func()) {
	winbgapi.Configure(&winbgapi.Host{})
	return ctx, func() {}
}
