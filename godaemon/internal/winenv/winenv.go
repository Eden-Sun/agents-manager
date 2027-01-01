package winenv

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const HerdrURL = "https://herdr.dev/docs/windows-beta/"

var HerdrMin = [3]uint64{0, 9, 5}

type ProgramSpec struct {
	Name   string
	Winget string
	URL    string
}

var Programs = []ProgramSpec{
	{"herdr", "Herdr.Herdr", HerdrURL},
	{"claude", "Anthropic.ClaudeCode", "https://code.claude.com/docs/en/setup"},
	{"codex", "OpenAI.Codex", "https://github.com/openai/codex"},
	{"agy", "Google.AntigravityCLI", "https://antigravity.google/"},
	{"grok", "xAI.GrokBuild", "https://x.ai/cli"},
}

type Program struct {
	Name    string
	Path    string
	Version string
}

func findIn(pathValue, pathext, name string) string {
	exts := allowedExts(pathext)
	for _, dir := range filepath.SplitList(pathValue) {
		if !filepath.IsAbs(dir) {
			continue
		}
		for _, ext := range exts {
			file := filepath.Join(dir, name+"."+ext)
			if info, err := os.Stat(file); err == nil && !info.IsDir() {
				return file
			}
		}
	}
	return ""
}

func allowedExts(pathext string) []string {
	want := map[string]bool{}
	for _, p := range strings.Split(pathext, ";") {
		p = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), ".")))
		if p == "exe" || p == "cmd" || p == "bat" {
			want[p] = true
		}
	}
	var exts []string
	for _, ext := range []string{"exe", "cmd", "bat"} {
		if pathext == "" || want[ext] {
			exts = append(exts, ext)
		}
	}
	return exts
}

func Find(name string) string {
	RefreshPath()
	pathValue := os.Getenv("PATH")
	if pathValue == "" {
		return ""
	}
	return findIn(pathValue, os.Getenv("PATHEXT"), name)
}

func extendedPath(current string, added []string) (string, bool) {
	key := func(dir string) string {
		return strings.ToLower(strings.TrimRight(dir, "\\/"))
	}
	dirs := []string{}
	if current != "" {
		dirs = append(dirs, filepath.SplitList(current)...)
	}
	before := len(dirs)
	for _, item := range added {
		for _, dir := range filepath.SplitList(item) {
			if !filepath.IsAbs(dir) {
				continue
			}
			k := key(dir)
			known := false
			for _, d := range dirs {
				if key(d) == k {
					known = true
					break
				}
			}
			if !known {
				dirs = append(dirs, dir)
			}
		}
	}
	if len(dirs) == before {
		return "", false
	}
	return joinList(dirs), true
}

func joinList(dirs []string) string {
	return strings.Join(dirs, string(filepath.ListSeparator))
}

func parseVersion(s string) ([]uint64, bool) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return nil, false
	}
	tok := fields[0]
	tok = strings.TrimPrefix(tok, "[")
	tok = strings.TrimSuffix(tok, "]")
	tok = strings.TrimPrefix(tok, "v")
	parts := strings.Split(tok, ".")
	out := make([]uint64, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func cliVersionString(line string) string {
	for _, tok := range strings.Fields(line) {
		if !strings.Contains(tok, ".") {
			continue
		}
		if v, ok := parseVersion(tok); ok {
			parts := make([]string, len(v))
			for i, n := range v {
				parts[i] = strconv.FormatUint(n, 10)
			}
			return strings.Join(parts, ".")
		}
	}
	return ""
}

func versionNumbers(line string) ([3]uint64, bool) {
	var out [3]uint64
	text := cliVersionString(line)
	if text == "" {
		return out, false
	}
	parts := strings.FieldsFunc(text, func(r rune) bool {
		return r == '.' || r == '-' || r == '+'
	})
	if len(parts) < 3 {
		return out, false
	}
	for i := 0; i < 3; i++ {
		n, err := strconv.ParseUint(parts[i], 10, 64)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

var (
	claudeExecHookMin = [3]uint64{2, 1, 139}
	claudeGuardMin    = [3]uint64{2, 1, 295}
)

func claudeGuardSafe(version string) bool {
	_, known := versionNumbers(version)
	return known && !olderThan(version, claudeGuardMin)
}

func ClaudeHooksCannotRun(version string) bool {
	return olderThan(version, claudeExecHookMin)
}

func olderThan(version string, minimum [3]uint64) bool {
	v, ok := versionNumbers(version)
	return ok && slices.Compare(v[:], minimum[:]) < 0
}

func HerdrIsOld(version string) (bool, bool) {
	_, known := versionNumbers(version)
	return olderThan(version, HerdrMin), known
}

func Report(programs []Program, herdrErr string) string {
	var b strings.Builder
	b.WriteString("\nWindows 啟動檢查\n")
	for _, program := range programs {
		var spec *ProgramSpec
		for i := range Programs {
			if Programs[i].Name == program.Name {
				spec = &Programs[i]
				break
			}
		}
		if spec == nil {
			continue
		}
		version := cliVersionString(program.Version)
		if version == "" {
			version = "版本讀不到"
		}
		install := "winget install --id " + spec.Winget + " -e（官網：" + spec.URL + "）"
		var line string
		switch {
		case program.Name == "herdr" && program.Path == "":
			line = "[缺少] herdr：主要功能（啟動 bot、對話、終端）都不能用。\n         安裝：" + install + "\n         裝好後在網頁的「環境準備」按「重新檢查」，不必重新啟動。"
		case program.Name == "herdr" && program.Path != "" && isOld(program.Version):
			line = "[太舊] herdr " + version + "：需要 " + strconv.FormatUint(HerdrMin[0], 10) + "." + strconv.FormatUint(HerdrMin[1], 10) + "." + strconv.FormatUint(HerdrMin[2], 10) + " 以上，主要功能可能不能用。\n         更新：" + install
		case program.Name == "herdr" && program.Path != "":
			if herdrErr != "" {
				line = "[連不上] herdr " + version + " 已安裝，但 named pipe 連不上，主要功能不能用：" + herdrErr
			} else {
				line = "[正常] herdr " + version + "，named pipe 已連線"
			}
		case program.Path == "":
			line = "[警告] 找不到 " + program.Name + "：" + program.Name + " 的 bot 不能啟動。\n         安裝：" + install
		case program.Name == "claude" && !claudeGuardSafe(program.Version):
			line = "[警告] claude " + version + "：低於 2.1.139 時 AG Man 不啟動 claude bot；低於 2.1.295 時守門 hook 起不來會放行。\n         更新：" + install
		default:
			line = "[正常] " + program.Name + " " + version
		}
		b.WriteString("  ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func isOld(version string) bool {
	old, known := HerdrIsOld(version)
	return known && old
}
