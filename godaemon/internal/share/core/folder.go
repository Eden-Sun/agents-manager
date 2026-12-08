package core

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	ShareFolderNew      = "new"
	ShareFolderExisting = "existing"
)

type ShareFolderIn struct {
	Kind string
	Name string
	Path string
}

func FolderRoot(cfgRoot *string, home string) string {
	if cfgRoot != nil {
		if r := strings.TrimSpace(*cfgRoot); r != "" {
			return expandHome(r, home)
		}
	}
	return joinPath(home, "shared-bots")
}

func RemoteFolderRoot(cfgRoot *string, remoteHome string) string {
	home := strings.TrimRight(remoteHome, "/")
	if cfgRoot != nil {
		if r := strings.TrimSpace(*cfgRoot); r != "" {
			switch {
			case r == "~":
				return home
			case strings.HasPrefix(r, "~/"):
				return home + "/" + r[2:]
			}
		}
	}
	return home + "/shared-bots"
}

func folderBad(message string) error {
	return &ports.LcError{Kind: ports.LcBadValue, Message: message, Body: map[string]any{
		"error":   "bad_request",
		"reason":  "bad_share_folder",
		"message": message,
	}}
}

func CheckNewFolderName(name string) error {
	ok := name != "" && len(name) <= 64 && isASCIIAlnum(name[0])
	for i := 0; ok && i < len(name); i++ {
		c := name[i]
		ok = isASCIIAlnum(c) || c == '.' || c == '_' || c == '-'
	}
	if !ok {
		return folderBad("資料夾名稱只能用英數與 . _ -，英數開頭，最多 64 字")
	}
	return nil
}

func isASCIIAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

var systemFolders = []string{"/etc", "/proc", "/sys", "/dev", "/boot", "/root", "/run", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/snap", "/System", "/Library", "/private/etc"}

var accountFolders = []string{".ssh", ".gnupg", ".aws", ".config", ".codex", ".grok", ".docker", ".kube", ".local", ".cargo", ".npm", ".gemini", "Library", ".azure", ".password-store", ".mozilla"}

func foldsCase(goos string) bool {
	return goos == "darwin"
}

func UnsafeFolderReason(folder, home, dataDir string) (string, bool) {
	return unsafeFolderReason(folder, home, dataDir, runtime.GOOS)
}

func unsafeFolderReason(folder, home, dataDir, goos string) (string, bool) {
	fold := foldsCase(goos)
	if _, ok := parentOf(folder); !ok {
		return "不能分享整個根目錄", true
	}
	if pathHasPrefix(home, folder, fold) {
		return "不能分享家目錄本身或它的上層", true
	}
	if pathHasPrefix(dataDir, folder, fold) || pathHasPrefix(folder, dataDir, fold) {
		return "不能分享 AG Man 的資料目錄（ui-token、config、DB 都在那裡）", true
	}
	if rest, ok := stripPathPrefix(folder, home, fold); ok && len(rest) > 0 && rest[0] != ".." {
		first := rest[0]
		if hasPrefixComponent(first, ".claude", fold) || containsComponent(accountFolders, first, fold) {
			return "不能分享帳號、金鑰或設定目錄（~/.ssh、~/.claude*、~/.config…）", true
		}
	}
	for _, s := range systemFolders {
		if pathHasPrefix(folder, s, fold) {
			return "不能分享系統目錄", true
		}
	}
	return "", false
}

func canonicalFolder(p string) string {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return p
	}
	abs, err := filepath.Abs(real)
	if err != nil {
		return real
	}
	return abs
}

func CheckExistingFolder(path, home, dataDir string) (string, error) {
	p := strings.TrimSpace(path)
	if !filepath.IsAbs(p) {
		return "", folderBad("既有資料夾要給絕對路徑")
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", folderBad("找不到這個資料夾")
	}
	real, err = filepath.Abs(real)
	if err != nil {
		return "", folderBad("找不到這個資料夾")
	}
	st, err := os.Stat(real)
	if err != nil {
		return "", folderBad("找不到這個資料夾")
	}
	if !st.IsDir() {
		return "", folderBad("這個路徑不是資料夾")
	}
	if reason, bad := UnsafeFolderReason(real, canonicalFolder(home), canonicalFolder(dataDir)); bad {
		return "", folderBad(reason)
	}
	return real, nil
}

func ValidateWorkspacePath(dataDir, workspace, home string) (string, bool) {
	p := strings.TrimSpace(workspace)
	if !filepath.IsAbs(p) {
		return "", false
	}
	parent, ok := parentOf(p)
	if !ok {
		return "", false
	}
	if _, ok := parentOf(parent); !ok {
		return "", false
	}
	if _, bad := UnsafeFolderReason(p, home, dataDir); bad {
		return "", false
	}
	if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	return p, true
}

func DaemonOwnedWorkspace(dataDir string, foldersRoot *string, home, workspace string) (string, bool) {
	p := strings.TrimSpace(workspace)
	if legacy, ok := legacyDataDirWorkspace(dataDir, p); ok {
		return legacy, true
	}
	checked, ok := ValidateWorkspacePath(dataDir, workspace, home)
	if !ok {
		return "", false
	}
	real := canonicalFolder(checked)
	root := canonicalFolder(FolderRoot(foldersRoot, home))
	if real == root {
		return "", false
	}
	if parent, ok := parentOf(real); ok && pathEqual(parent, root) {
		return checked, true
	}
	return "", false
}

func legacyDataDirWorkspace(dataDir, p string) (string, bool) {
	if !filepath.IsAbs(p) {
		return "", false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return "", false
		}
	}
	botDir, ok := parentOf(p)
	if !ok {
		return "", false
	}
	holder, ok := parentOf(botDir)
	if !ok {
		return "", false
	}
	if name, ok := fileNameOf(p); !ok || name != "workspace" {
		return "", false
	}
	if _, ok := fileNameOf(botDir); !ok {
		return "", false
	}
	if !pathEqual(holder, joinPath(dataDir, "shared-bots")) {
		return "", false
	}
	if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	return p, true
}

func joinPath(base, name string) string {
	switch {
	case base == "":
		return name
	case strings.HasSuffix(base, "/"):
		return base + name
	default:
		return base + "/" + name
	}
}

func pathComponents(p string) (abs bool, comps []string) {
	abs = strings.HasPrefix(p, "/")
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." {
			continue
		}
		comps = append(comps, part)
	}
	return abs, comps
}

func pathEqual(a, b string) bool {
	aa, ac := pathComponents(a)
	ba, bc := pathComponents(b)
	return aa == ba && slices.Equal(ac, bc)
}

func componentEqual(a, b string, fold bool) bool {
	if fold {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func hasPrefixComponent(s, prefix string, fold bool) bool {
	return len(s) >= len(prefix) && componentEqual(s[:len(prefix)], prefix, fold)
}

func containsComponent(list []string, s string, fold bool) bool {
	for _, v := range list {
		if componentEqual(v, s, fold) {
			return true
		}
	}
	return false
}

func pathHasPrefix(p, prefix string, fold bool) bool {
	_, ok := stripPathPrefix(p, prefix, fold)
	return ok
}

func stripPathPrefix(p, prefix string, fold bool) ([]string, bool) {
	pa, pc := pathComponents(p)
	xa, xc := pathComponents(prefix)
	if pa != xa || len(xc) > len(pc) {
		return nil, false
	}
	for i := range xc {
		if !componentEqual(pc[i], xc[i], fold) {
			return nil, false
		}
	}
	return pc[len(xc):], true
}

func parentOf(p string) (string, bool) {
	abs, comps := pathComponents(p)
	if len(comps) == 0 {
		return "", false
	}
	parent := strings.Join(comps[:len(comps)-1], "/")
	if abs {
		return "/" + parent, true
	}
	return parent, true
}

func fileNameOf(p string) (string, bool) {
	_, comps := pathComponents(p)
	if len(comps) == 0 {
		return "", false
	}
	last := comps[len(comps)-1]
	if last == ".." {
		return "", false
	}
	return last, true
}

func expandHome(value, home string) string {
	var out string
	switch {
	case value == "~":
		out = home
	case strings.HasPrefix(value, "~/"):
		out = home + "/" + value[2:]
	default:
		out = value
	}
	out = strings.ReplaceAll(out, "${HOME}", home)
	var b strings.Builder
	for i := 0; i < len(out); {
		if out[i] == '$' && strings.HasPrefix(out[i+1:], "HOME") {
			end := i + 5
			if end >= len(out) || !isIdentByte(out[end]) {
				b.WriteString(home)
				i = end
				continue
			}
		}
		b.WriteByte(out[i])
		i++
	}
	return b.String()
}

func isIdentByte(c byte) bool {
	return isASCIIAlnum(c) || c == '_'
}
