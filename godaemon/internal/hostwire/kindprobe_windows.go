package hostwire

import "github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"

func init() {
	localKindFind = winenv.Find
}
