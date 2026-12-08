package runaux

import (
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const optionalReadMaxBytes = 1 << 20

func HomeEnvPrefix(name, dir string) string {
	return fmt.Sprintf("%s=%s; export %s; ", name, hosts.SHQuote(dir), name)
}

func HomeFileExpr(homeDir *string, defaultDir, file string) string {
	if homeDir != nil {
		return hosts.SHQuote(*homeDir) + "/" + file
	}
	return `"$HOME/` + defaultDir + `/` + file + `"`
}

func OptionalCatScript(pathExpr string) string {
	return fmt.Sprintf("[ -f %s ] && head -c %d %s 2>/dev/null || true", pathExpr, optionalReadMaxBytes, pathExpr)
}
