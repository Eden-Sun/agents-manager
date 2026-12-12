package buildid

import (
	"runtime"
	"runtime/debug"
	"strings"
)

const Unknown = "unknown"

const vcsRevision = "vcs.revision"
const vcsModified = "vcs.modified"

var (
	Revision string
	Modified string
)

func Info() (revision, modified string) {
	if rev := strings.TrimSpace(Revision); rev != "" {
		if clean, hadDirty := strings.CutSuffix(rev, "-dirty"); hadDirty {
			return clean, "true"
		}
		mod := strings.TrimSpace(Modified)
		if mod == "" {
			mod = "true"
		}
		return rev, mod
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", ""
	}
	for _, s := range info.Settings {
		switch s.Key {
		case vcsRevision:
			revision = s.Value
		case vcsModified:
			modified = s.Value
		}
	}
	return revision, modified
}

func Clean() bool {
	rev, modified := Info()
	return rev != "" && rev != Unknown && modified == "false"
}

func VersionLine() string {
	rev, _ := Info()
	if rev == "" || rev == Unknown {
		return "agents-managerd-go " + runtime.Version() + " " + Unknown
	}
	if !Clean() {
		rev += "-dirty"
	}
	return "agents-managerd-go " + runtime.Version() + " " + rev
}
