package main

import (
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c1"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c2"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c4"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c6"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c7"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostcrud"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/projects"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/herdrupdatecheck"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/hook"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/releasetriagecheck"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/statusline"
)
