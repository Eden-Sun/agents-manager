package baseline

import (
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	Applied = "applied"
	Present = "present"
	Skipped = "skipped"
)

var ErrInvalidBackupID = errors.New("invalid_backup_id")

func NewBackupID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%x-%x-%x-%x-%x", time.Now().UTC().Format("20060102T150405Z"), b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type Outcome struct {
	ID     string `json:"id"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

type writeKind int

const (
	writeToml writeKind = iota
	writeJSON
	writeAgyRTK
	writeFile
	writeInstall
)

type KeyWrite struct {
	ID      string
	Token   string
	kind    writeKind
	table   string
	key     string
	literal string
	content string
	mode    string
	tool    string
	command string
}

type Prepared struct {
	Writes []KeyWrite
	Manual []Outcome
}

func claudeDirToken(ident string) (string, bool) {
	if ident == "default" {
		return "claude-default", true
	}
	n, ok := strings.CutPrefix(ident, "cc")
	if !ok || n == "" || len(n) > 4 {
		return "", false
	}
	for i := 0; i < len(n); i++ {
		if n[i] < '0' || n[i] > '9' {
			return "", false
		}
	}
	return "claude-cc" + n, true
}

func safeTool(t string) bool {
	return t != "" && len(t) <= 32 && onlyChars(t, "_-")
}

func safeCommand(c string) bool {
	return strings.TrimSpace(c) != "" && len(c) <= 300 && !strings.ContainsFunc(c, unicode.IsControl)
}

func safeSeg(s string) bool {
	return s != "" && len(s) <= 64 && onlyChars(s, "_-")
}

func unsafeSeg(s string) bool { return !safeSeg(s) }

func tomlLiteral(v any) (string, bool) {
	switch x := v.(type) {
	case bool:
		return strconv.FormatBool(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case string:
		s, err := serdejson.MarshalString(x)
		return s, err == nil
	}
	return "", false
}

func Prepare(plan Plan, ids []string, only bool) (Prepared, string, bool) {
	var fixable []FixAction
	for _, a := range plan.Actions {
		if a.fixable() {
			fixable = append(fixable, a)
		}
	}
	chosen := fixable
	if only {
		chosen = nil
		for _, id := range ids {
			i := slices.IndexFunc(fixable, func(a FixAction) bool { return a.ID == id })
			if i < 0 {
				return Prepared{}, id, false
			}
			if !slices.ContainsFunc(chosen, func(a FixAction) bool { return a.ID == id }) {
				chosen = append(chosen, fixable[i])
			}
		}
	}
	var p Prepared
	for _, a := range chosen {
		w, reason, ok := prepareOne(a)
		switch {
		case ok:
			p.Writes = append(p.Writes, w)
		case reason != "":
			p.Manual = append(p.Manual, Outcome{ID: a.ID, Result: Manual, Reason: reason})
		}
	}
	return p, "", true
}

func prepareOne(a FixAction) (KeyWrite, string, bool) {
	if strings.HasPrefix(a.ID, "gitconfig") || strings.HasPrefix(a.Target, "git/") {
		return KeyWrite{}, Secret, false
	}
	if a.Action == WriteFile && a.Target == "agy/rtk-rewrite" {
		return KeyWrite{ID: a.ID, Token: "agy/rtk-rewrite", kind: writeAgyRTK}, "", true
	}
	if a.Action == InstallTool {
		tool, ok := strings.CutPrefix(a.Target, "tool/")
		if !ok || !safeTool(tool) || a.Command == nil || !safeCommand(*a.Command) {
			return KeyWrite{}, NoInstaller, false
		}
		return KeyWrite{ID: a.ID, Token: a.Target, kind: writeInstall, tool: tool, command: *a.Command}, "", true
	}
	if a.Action == WriteFile {
		token, t, ok := templateFor(a.Target)
		if !ok {
			return KeyWrite{}, NoTemplate, false
		}
		return KeyWrite{ID: a.ID, Token: token, kind: writeFile, content: t.Content, mode: t.Mode}, "", true
	}
	if a.Key == nil || a.Value == nil {
		return KeyWrite{}, NoValue, false
	}
	segs := strings.Split(*a.Key, ".")
	if a.Target == "codex/config.toml" {
		if slices.ContainsFunc(segs, codexForbidden) {
			return KeyWrite{}, "", false
		}
		if len(segs) > 2 || slices.ContainsFunc(segs, unsafeSeg) {
			return KeyWrite{}, "unsupported_key", false
		}
		literal, ok := tomlLiteral(a.Value)
		if !ok {
			return KeyWrite{}, "unsupported_value", false
		}
		w := KeyWrite{ID: a.ID, Token: "codex/config.toml", kind: writeToml, key: segs[len(segs)-1], literal: literal}
		if len(segs) == 2 {
			w.table = segs[0]
		}
		return w, "", true
	}
	if rest, ok := strings.CutPrefix(a.Target, "claude:"); ok {
		if ident, ok := strings.CutSuffix(rest, "/settings.json"); ok {
			dir, ok := claudeDirToken(ident)
			if !ok {
				return KeyWrite{}, "unsupported_identity", false
			}
			if slices.ContainsFunc(segs, unsafeSeg) {
				return KeyWrite{}, "unsupported_key", false
			}
			literal, err := serdejson.MarshalString(a.Value)
			if err != nil {
				literal = ""
			}
			return KeyWrite{ID: a.ID, Token: dir + "/settings.json", kind: writeJSON, key: *a.Key, literal: literal}, "", true
		}
	}
	return KeyWrite{}, "unsupported_target", false
}

func templateFor(target string) (string, Template, bool) {
	rest, ok := strings.CutPrefix(target, "claude:")
	if !ok {
		return "", Template{}, false
	}
	ident, file, ok := strings.Cut(rest, "/")
	if !ok {
		return "", Template{}, false
	}
	dir, ok := claudeDirToken(ident)
	if !ok {
		return "", Template{}, false
	}
	values, err := ShippedValues()
	if err != nil {
		return "", Template{}, false
	}
	t, ok := values.Templates[file]
	return dir + "/" + file, t, ok
}

func anyKind(writes []KeyWrite, k writeKind) bool {
	return slices.ContainsFunc(writes, func(w KeyWrite) bool { return w.kind == k })
}

func RenderApplySh(backupID, planRev string, writes []KeyWrite) (string, error) {
	if !ValidBackupID(backupID) {
		return "", ErrInvalidBackupID
	}
	q := hosts.SHQuote
	var s strings.Builder
	s.WriteString(commonSh)
	fmt.Fprintf(&s, "ba_id=%s\nba_rev=%s\n", q(backupID), q(planRev))
	s.WriteString(strings.ReplaceAll(applySh, "__AM_TOML_AWK__", tomlAwk))
	if anyKind(writes, writeAgyRTK) {
		s.WriteString(agyRTKSh)
	}
	if anyKind(writes, writeFile) {
		s.WriteString(fileSh)
	}
	if anyKind(writes, writeInstall) {
		s.WriteString(installSh)
	}
	for i, w := range writes {
		switch w.kind {
		case writeFile:
			fmt.Fprintf(&s, "ba_file %d %s %s <<'%s'\n%s", i, q(w.Token), q(w.mode), TemplateEndMark, w.content)
			if !strings.HasSuffix(w.content, "\n") {
				s.WriteByte('\n')
			}
			s.WriteString(TemplateEndMark + "\n")
		case writeInstall:
			fmt.Fprintf(&s, "ba_install %d %s %s\n", i, q(w.tool), q(w.command))
		case writeAgyRTK:
			fmt.Fprintf(&s, "ba_agy_rtk %d\n", i)
		case writeToml:
			fmt.Fprintf(&s, "ba_one %d %s toml %s %s %s\n", i, q(w.Token), q(w.table), q(w.key), q(w.literal))
		case writeJSON:
			fmt.Fprintf(&s, "ba_one %d %s json %s %s\n", i, q(w.Token), q(w.key), q(w.literal))
		}
	}
	s.WriteString(strings.ReplaceAll(applyTailSh, "__AM_KEEP__", strconv.Itoa(KeepBackups)))
	return s.String(), nil
}

func ScriptTimeout(writes []KeyWrite) time.Duration {
	if anyKind(writes, writeInstall) {
		return 900 * time.Second
	}
	return 60 * time.Second
}

type ApplyRun struct {
	Outcomes      []Outcome
	BackupWritten bool
	Error         string
}

func reasonCode(s string) string {
	switch s {
	case "aborted", "bad_target", "symlink", "file_missing", "no_jq", "write_failed", "invalid_json", "conflict", "backup_failed",
		"rtk_missing", "dir_missing", "no_brew", "install_failed", "version_check_failed":
		return s
	}
	return Unknown
}

func hasLine(lines []string, want string) bool {
	return slices.ContainsFunc(lines, func(l string) bool { return trimEnd(l) == want })
}

func ParseApply(out string, writes []KeyWrite) (ApplyRun, bool) {
	lines := rustLines(out)
	if !hasLine(lines, "AM_BA end") {
		return ApplyRun{}, false
	}
	run := ApplyRun{Outcomes: make([]Outcome, len(writes))}
	for i, w := range writes {
		run.Outcomes[i] = Outcome{ID: w.ID, Result: Skipped, Reason: Unknown}
	}
	for _, line := range lines {
		f := strings.Split(trimEnd(line), " ")
		if f[0] != "AM_BA" {
			continue
		}
		switch {
		case len(f) >= 4 && f[1] == "key":
			i, err := strconv.ParseUint(f[2], 10, 64)
			if err != nil || i >= uint64(len(run.Outcomes)) {
				continue
			}
			code := ""
			if len(f) > 4 {
				code = f[4]
			}
			o := &run.Outcomes[i]
			switch f[3] {
			case Applied, Present:
				o.Result, o.Reason = f[3], ""
			case Manual:
				o.Result, o.Reason = Manual, reasonCode(code)
			default:
				o.Result, o.Reason = Skipped, reasonCode(code)
			}
		case len(f) == 2 && f[1] == "backup":
			run.BackupWritten = true
		case len(f) == 3 && f[1] == "error":
			run.Error = reasonCode(f[2])
		}
	}
	return run, true
}

func RenderRestoreSh(backupID string) (string, error) {
	if !ValidBackupID(backupID) {
		return "", ErrInvalidBackupID
	}
	return commonSh + "br_id=" + hosts.SHQuote(backupID) + "\n" + restoreSh, nil
}

type RestoredFile struct {
	File   string `json:"file"`
	Result string `json:"result"`
}

type RestoreRun struct {
	Files []RestoredFile
	Error string
}

func ParseRestore(out string) (RestoreRun, bool) {
	lines := rustLines(out)
	if !hasLine(lines, "AM_BR end") {
		return RestoreRun{}, false
	}
	run := RestoreRun{Files: []RestoredFile{}}
	for _, line := range lines {
		f := strings.Split(trimEnd(line), " ")
		if f[0] != "AM_BR" {
			continue
		}
		switch {
		case len(f) == 4 && f[1] == "file" && TokenOK(f[2]):
			result := "failed"
			switch f[3] {
			case "restored", "deleted", "absent":
				result = f[3]
			}
			run.Files = append(run.Files, RestoredFile{File: f[2], Result: result})
		case len(f) == 3 && f[1] == "error":
			run.Error = "manifest_invalid"
			switch f[2] {
			case "not_found", "symlink", "target_dir_missing", "not_a_file", "no_home":
				run.Error = f[2]
			}
		}
	}
	return run, true
}
