package config

import "fmt"

func AttachCommand(host *HostCfg, localSession string) string {
	switch {
	case host == nil:
		return "herdr --session " + localSession
	case host.SSHPort == 22:
		return fmt.Sprintf("herdr --remote %s --session %s", host.SSH, host.HerdrSession)
	default:
		return fmt.Sprintf("herdr --remote ssh://%s:%d --session %s", host.SSH, host.SSHPort, host.HerdrSession)
	}
}
