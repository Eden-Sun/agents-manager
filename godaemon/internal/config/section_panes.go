package config

import (
	"os"
	"strconv"
	"strings"
)

const MinIdleCloseSecs uint64 = 600

const defaultIdleCloseSecs uint64 = 21600

type PanesCfg struct {
	IdleCloseSecsRaw uint64 `toml:"idle_close_secs"`
	ScratchName      string `toml:"scratch_name"`
	CloseLogLines    uint32 `toml:"close_log_lines"`
}

func DefaultPanesCfg() PanesCfg {
	return PanesCfg{IdleCloseSecsRaw: defaultIdleCloseSecs, ScratchName: "scratch", CloseLogLines: 20}
}

func (p PanesCfg) IdleCloseSecs() uint64 {
	env, ok := os.LookupEnv("AM_PANE_IDLE_CLOSE_SECS")
	if !ok {
		return resolveIdleCloseSecs(nil, p.IdleCloseSecsRaw)
	}
	return resolveIdleCloseSecs(&env, p.IdleCloseSecsRaw)
}

func resolveIdleCloseSecs(env *string, file uint64) uint64 {
	sane := func(n uint64) bool { return n >= MinIdleCloseSecs }
	if env != nil {
		if n, err := strconv.ParseUint(rustUintText(strings.TrimSpace(*env)), 10, 64); err == nil && sane(n) {
			return n
		}
	}
	if sane(file) {
		return file
	}
	return defaultIdleCloseSecs
}

func rustUintText(s string) string {
	if rest, ok := strings.CutPrefix(s, "+"); ok && rest != "" && rest[0] >= '0' && rest[0] <= '9' {
		return rest
	}
	return s
}
