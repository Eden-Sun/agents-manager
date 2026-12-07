package remotecargo

import (
	"fmt"
	"io"
	"os"
)

type Offload struct {
	Hosts  []remoteCfg
	Local  bool
	Reason string
}

func decide(configPath string, args []string, env []string, engine Engine, stderr io.Writer) Offload {
	if !EligibleWithEngine(args, engine) {
		return Offload{Local: true}
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		if isNotExist(err) {
			return Offload{Local: true}
		}
		return Offload{Local: true, Reason: fmt.Sprintf("讀不到設定檔 %s（%v）", configPath, err)}
	}
	remote, err := parseRemote(raw)
	if err != nil {
		return Offload{Local: true, Reason: fmt.Sprintf("設定檔 %s 解析失敗（%v）", configPath, err)}
	}
	if !remote.Enabled {
		return Offload{Local: true}
	}
	hosts := remote.targets()
	if len(hosts) == 0 {
		return Offload{Local: true, Reason: "外部編譯啟用了但 host／user 是空的"}
	}
	usable, skipped := usableTargets(hosts)
	for _, why := range skipped {
		fmt.Fprintf(stderr, "agents-manager: ⚠️ %s，這台略過、用其他建置主機\n", why)
	}
	if len(usable) == 0 {
		return Offload{Local: true, Reason: firstOr(skipped)}
	}
	if k := EnvBlockingOffload(env); k != "" {
		return Offload{Local: true, Reason: fmt.Sprintf("本機設了 %s，遠端看不到它，結果會跟本機不一致", k)}
	}
	return Offload{Hosts: usable}
}

func firstOr(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return xs[0]
}

func usableTargets(hosts []remoteCfg) ([]remoteCfg, []string) {
	var ok []remoteCfg
	var skipped []string
	for _, h := range hosts {
		if err := checkTarget(h); err != nil {
			skipped = append(skipped, fmt.Sprintf("設定檔 [build.remote] 的 %s 不合法（%v）", h.Host, err))
			continue
		}
		ok = append(ok, h)
	}
	return ok, skipped
}

func onlyHost(hosts []remoteCfg, only string, set bool) ([]remoteCfg, bool) {
	if !set {
		return hosts, true
	}
	for _, h := range hosts {
		if h.targetLabel() == only {
			return []remoteCfg{h}, true
		}
	}
	return nil, false
}

func listHosts(configPath string, stdout, stderr io.Writer) int {
	d := decide(configPath, []string{"check"}, nil, EngineCargo, stderr)
	if !d.Local {
		for _, h := range d.Hosts {
			fmt.Fprintln(stdout, h.targetLabel())
		}
		return 0
	}
	if d.Reason == "" {
		return 0
	}
	fmt.Fprintf(stderr, "agents-manager: %s\n", d.Reason)
	return 2
}
