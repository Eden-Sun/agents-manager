package winbg

import (
	"errors"
	"path/filepath"
	"strings"
)

const (
	ValueName = "AgentsManager"
	LogName   = "agents-managerd.log"
	EnvMarker = "AM_BACKGROUND"

	AutostartOff   = "off"
	AutostartOn    = "on"
	AutostartStale = "stale"
)

var ErrCommandTooLong = errors.New("the program path is too long to start with Windows; move agents-managerd.exe to a shorter folder")

type Autostart struct {
	State      string
	Path       string
	PathExists bool
}

func Command(exe, dataDir, defaultDir string) string {
	c := `"` + exe + `" start --at-sign-in`
	if !strings.EqualFold(filepath.Clean(dataDir), filepath.Clean(defaultDir)) {
		c += ` --data-dir "` + strings.TrimRight(dataDir, `\`) + `"`
	}
	return c
}

func commandExe(command string) string {
	if rest, ok := strings.CutPrefix(command, `"`); ok {
		path, _, _ := strings.Cut(rest, `"`)
		return path
	}
	path, _, _ := strings.Cut(command, " ")
	return path
}

func judge(value string, present bool, want string, exists func(string) bool) Autostart {
	if !present {
		return Autostart{State: AutostartOff}
	}
	path := commandExe(value)
	state := AutostartStale
	if strings.EqualFold(value, want) {
		state = AutostartOn
	}
	return Autostart{State: state, Path: path, PathExists: exists(path)}
}
