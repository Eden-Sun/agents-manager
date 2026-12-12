package main

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func newDenyPort(opts options) *denyPort {
	if opts.mode == ports.ModeLive {
		return nil
	}
	return &denyPort{}
}
