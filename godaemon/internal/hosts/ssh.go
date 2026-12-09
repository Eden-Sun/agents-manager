package hosts

import "strconv"

const (
	SSHDefaultPort        = 22
	SSHConnectTimeoutSecs = 15
)

func SSHArgs(cfg HostCfg) []string {
	argv := []string{"-o", "BatchMode=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"}
	if cfg.SSHPort != 0 && cfg.SSHPort != SSHDefaultPort {
		argv = append(argv, "-p", strconv.Itoa(int(cfg.SSHPort)))
	}
	argv = append(argv, cfg.SSHOpts...)
	return append(argv, "-o", "ConnectTimeout="+strconv.Itoa(SSHConnectTimeoutSecs))
}
