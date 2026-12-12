package killguard

import (
	_ "embed"
	"strings"
)

const (
	RemoteSH       = "kill-guard.sh"
	UnavailableMsg = "擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。"
)

//go:embed kill_guard.sh
var remoteTemplate string

func RemoteScript() string {
	s := strings.ReplaceAll(remoteTemplate, "__PKILL_DENY__", PKILLDeny)
	s = strings.ReplaceAll(s, "__KILLALL_DENY__", KILLALLDeny)
	s = strings.ReplaceAll(s, "__HOW_TO__", HowTo)
	return strings.ReplaceAll(s, "__UNAVAILABLE__", UnavailableMsg)
}
