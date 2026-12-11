package hosts

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

const DirListLimit = 2000

const forbiddenDirs = `for S in "$H"/.ssh "$H"/.gnupg "$H"/.aws "$H"/.kube "$H"/.config/agents-manager "$H"/.claude "$H"/.claude-* "$H"/.codex "$H"/.grok "$H"/.gemini; do
  [ -d "$S" ] || continue
  R=$(cd -- "$S" 2>/dev/null && pwd -P) || continue
  case "$P" in "$R"|"$R"/*) printf 'AM_ERR=forbidden directory\n'; exit 0;; esac
done
`

func remoteTarget(p string) string {
	switch {
	case p == "" || p == "~":
		return `"$HOME"`
	case strings.HasPrefix(p, "~/"):
		return `"$HOME"/` + SHQuote(p[2:])
	default:
		return SHQuote(p)
	}
}

func DirListScript(path string, hasPath bool, hidden bool) string {
	trimmed := ""
	if hasPath {
		trimmed = strings.TrimSpace(path)
	}
	globs := "*/"
	if hidden {
		globs = "*/ .*/"
	}
	script := `cd -- __TARGET__ 2>/dev/null || { printf 'AM_ERR=no such directory\n'; exit 0; }
P=$(pwd -P)
case "$P" in *[[:cntrl:]]*) printf 'AM_ERR=directory name has control characters\n'; exit 0;; esac
H=$(cd -- "$HOME" 2>/dev/null && pwd -P || printf '%s' "$HOME")
__FORBIDDEN__printf 'AM_HOME=%s\n' "$HOME"
printf 'AM_PATH=%s\n' "$P"
printf 'AM_PARENT=%s\n' "$(dirname -- "$P")"
count=0
for d in __GLOBS__ ; do
  [ -d "$d" ] || continue
  n=${d%/}
  case "$n" in '*'|'.*'|.|..) continue;; esac
  case "$n" in *[[:cntrl:]]*) continue;; esac
  count=$((count+1))
  if [ "$count" -gt __LIMIT__ ]; then printf 'AM_TRUNC=1\n'; break; fi
  if [ -e "$n/.git" ]; then g=1; else g=0; fi
  printf 'AM_D\t%s\t%s\n' "$n" "$g"
done
`
	return strings.NewReplacer(
		"__TARGET__", remoteTarget(trimmed),
		"__FORBIDDEN__", forbiddenDirs,
		"__GLOBS__", globs,
		"__LIMIT__", fmt.Sprint(DirListLimit),
	).Replace(script)
}

type DirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Git  bool   `json:"git"`
}

type DirListing struct {
	Path      string     `json:"path"`
	Parent    *string    `json:"parent"`
	Home      string     `json:"home"`
	Entries   []DirEntry `json:"entries"`
	Truncated bool       `json:"truncated"`
}

func rustLines(s string) []string {
	var lines []string
	for rest := s; rest != ""; {
		i := strings.IndexByte(rest, '\n')
		if i < 0 {
			lines = append(lines, rest)
			break
		}
		lines = append(lines, strings.TrimSuffix(rest[:i], "\r"))
		rest = rest[i+1:]
	}
	return lines
}

func ParseDirListing(out string, hidden bool) (DirListing, error) {
	var home, cwd string
	var parent *string
	var entries []DirEntry
	truncated := false
	for _, line := range rustLines(out) {
		switch {
		case line == "AM_TRUNC=1":
			truncated = true
		case strings.HasPrefix(line, "AM_ERR="):
			return DirListing{}, errors.New(strings.TrimSpace(strings.TrimPrefix(line, "AM_ERR=")))
		case strings.HasPrefix(line, "AM_HOME="):
			home = strings.TrimPrefix(line, "AM_HOME=")
		case strings.HasPrefix(line, "AM_PATH="):
			cwd = strings.TrimPrefix(line, "AM_PATH=")
		case strings.HasPrefix(line, "AM_PARENT="):
			v := strings.TrimPrefix(line, "AM_PARENT=")
			parent = &v
		case strings.HasPrefix(line, "AM_D\t"):
			name, git, _ := strings.Cut(strings.TrimPrefix(line, "AM_D\t"), "\t")
			if name == "" || strings.ContainsFunc(name, unicode.IsControl) || (strings.HasPrefix(name, ".") && !hidden) {
				continue
			}
			full := cwd + "/" + name
			if cwd == "/" {
				full = "/" + name
			}
			entries = append(entries, DirEntry{Name: name, Path: full, Git: git == "1"})
		}
	}
	if cwd == "" {
		return DirListing{}, fmt.Errorf("remote directory listing produced no path:\n%s", strings.TrimSpace(out))
	}
	if entries == nil {
		entries = []DirEntry{}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	if parent != nil && *parent == cwd {
		parent = nil
	}
	return DirListing{Path: cwd, Parent: parent, Home: home, Entries: entries, Truncated: truncated}, nil
}

const makeDirScript = `cd -- __TARGET__ 2>/dev/null || { printf 'AM_ERR=no such directory\n'; exit 0; }
P=$(pwd -P)
case "$P" in *[[:cntrl:]]*) printf 'AM_ERR=directory name has control characters\n'; exit 0;; esac
H=$(cd -- "$HOME" 2>/dev/null && pwd -P || printf '%s' "$HOME")
__FORBIDDEN__if [ "$P" = / ]; then N=/__NAME__; else N="$P"/__NAME__; fi
case "$N" in "$H"/.ssh|"$H"/.gnupg|"$H"/.aws|"$H"/.kube|"$H"/.config/agents-manager|"$H"/.claude|"$H"/.claude-*|"$H"/.codex|"$H"/.grok|"$H"/.gemini) printf 'AM_ERR=forbidden directory\n'; exit 0;; esac
if [ -e __NAME__ ] || [ -L __NAME__ ]; then printf 'AM_EXISTS=1\n'; exit 0; fi
if ! mkdir -- __NAME__ 2>/dev/null; then
  if [ -e __NAME__ ] || [ -L __NAME__ ]; then printf 'AM_EXISTS=1\n'; else printf 'AM_ERR=cannot create directory (permission denied or read-only)\n'; fi
  exit 0
fi
printf 'AM_PATH=%s\n' "$(cd -- __NAME__ && pwd -P)"
`

func MakeDirScript(parent, name string) string {
	return strings.NewReplacer(
		"__TARGET__", remoteTarget(strings.TrimSpace(parent)),
		"__FORBIDDEN__", forbiddenDirs,
		"__NAME__", SHQuote(name),
	).Replace(makeDirScript)
}

type MakeDirOutcome struct {
	Exists bool
	Path   string
}

func ParseMakeDir(out string) (MakeDirOutcome, error) {
	var path string
	for _, line := range rustLines(out) {
		switch {
		case line == "AM_EXISTS=1":
			return MakeDirOutcome{Exists: true}, nil
		case strings.HasPrefix(line, "AM_ERR="):
			return MakeDirOutcome{}, errors.New(strings.TrimSpace(strings.TrimPrefix(line, "AM_ERR=")))
		case strings.HasPrefix(line, "AM_PATH="):
			path = strings.TrimRightFunc(strings.TrimPrefix(line, "AM_PATH="), unicode.IsSpace)
		}
	}
	if path == "" {
		return MakeDirOutcome{}, fmt.Errorf("remote mkdir produced no path:\n%s", strings.TrimSpace(out))
	}
	return MakeDirOutcome{Path: path}, nil
}

func RemoteListDirs(run func(script string) (string, error), path string, hasPath, hidden bool) (DirListing, error) {
	out, err := run(DirListScript(path, hasPath, hidden))
	if err != nil {
		return DirListing{}, err
	}
	return ParseDirListing(out, hidden)
}

func RemoteMakeDir(run func(script string) (string, error), parent, name string) (MakeDirOutcome, error) {
	out, err := run(MakeDirScript(parent, name))
	if err != nil {
		return MakeDirOutcome{}, err
	}
	return ParseMakeDir(out)
}
