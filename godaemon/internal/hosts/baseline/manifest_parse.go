package baseline

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	TemplateEndMark  = "AM_TPL_EOF"
	templateMaxBytes = 64 * 1024
	valueMaxBytes    = 1024
	valueMaxStr      = 256
)

type Install struct {
	Darwin    *string
	Linux     *string
	LinuxSudo bool
	Version   *string
}

type Values struct {
	Claude    map[string]any
	Codex     map[string]any
	Templates map[string]Template
	Installs  map[string]Install
}

type rawInstall struct {
	darwin, linux *string
	linuxSudo     bool
}

type rawTool struct {
	name, severity string
	note, version  *string
	install        *rawInstall
}

type rawFile struct {
	path, severity   string
	note, onlyIfTool *string
	template         bool
}

type rawClaudeKey struct {
	name, key, severity string
	note                *string
	value               any
}

type rawPlugin struct{ name, os string }

type rawCodexKey struct {
	key, check, severity string
	value                any
}

type rawManifest struct {
	version       int64
	tools         []rawTool
	claudeFiles   []rawFile
	claudeKeys    []rawClaudeKey
	claudePlugins []rawPlugin
	codexFiles    []rawFile
	codexKeys     []rawCodexKey
	herdrFiles    []rawFile
	agyRTK        *string
}

type table struct {
	m    map[string]any
	at   string
	err  *error
	used map[string]bool
}

func (t table) fail(format string, args ...any) {
	if *t.err == nil {
		*t.err = fmt.Errorf("%s: "+format, append([]any{t.at}, args...)...)
	}
}

func (t table) take(key string) (any, bool) {
	t.used[key] = true
	v, ok := t.m[key]
	return v, ok
}

func (t table) optStr(key string) *string {
	v, ok := t.take(key)
	if !ok {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		t.fail("`%s` must be a string", key)
		return nil
	}
	return &s
}

func (t table) str(key string) string {
	if s := t.optStr(key); s != nil {
		return *s
	}
	t.fail("missing field `%s`", key)
	return ""
}

func (t table) boolean(key string) bool {
	v, ok := t.take(key)
	if !ok {
		return false
	}
	b, ok := v.(bool)
	if !ok {
		t.fail("`%s` must be a boolean", key)
	}
	return b
}

func (t table) sub(key string) (table, bool) {
	v, present := t.take(key)
	m, ok := v.(map[string]any)
	if present && !ok {
		t.fail("`%s` must be a table", key)
	}
	return table{m: m, at: key, err: t.err, used: map[string]bool{}}, present
}

func (t table) list(key string) []table {
	v, ok := t.take(key)
	if !ok {
		return nil
	}
	var rows []map[string]any
	switch l := v.(type) {
	case []map[string]any:
		rows = l
	case []any:
		for _, e := range l {
			m, ok := e.(map[string]any)
			if !ok {
				t.fail("`%s` must be an array of tables", key)
				return nil
			}
			rows = append(rows, m)
		}
	default:
		t.fail("`%s` must be an array of tables", key)
		return nil
	}
	out := make([]table, len(rows))
	for i, m := range rows {
		out[i] = table{m: m, at: key, err: t.err, used: map[string]bool{}}
	}
	return out
}

func (t table) done() {
	for _, k := range slices.Sorted(maps.Keys(t.m)) {
		if !t.used[k] {
			t.fail("unknown field `%s`", k)
			return
		}
	}
}

func (t table) files(key string) []rawFile {
	var out []rawFile
	for _, f := range t.list(key) {
		out = append(out, rawFile{path: f.str("path"), severity: f.str("severity"), note: f.optStr("note"), onlyIfTool: f.optStr("only_if_tool"), template: f.boolean("template")})
		f.done()
	}
	return out
}

func decodeRaw(src string) (rawManifest, error) {
	var doc map[string]any
	if _, err := toml.Decode(src, &doc); err != nil {
		return rawManifest{}, err
	}
	var err error
	top := table{m: doc, at: "manifest", err: &err, used: map[string]bool{}}
	var raw rawManifest
	if v, ok := top.take("version"); !ok {
		top.fail("missing field `version`")
	} else if n, ok := v.(int64); !ok || n < 0 || n > math.MaxUint32 {
		top.fail("`version` must be a u32")
	} else {
		raw.version = n
	}
	for _, t := range top.list("tools") {
		r := rawTool{name: t.str("name"), severity: t.str("severity"), note: t.optStr("note"), version: t.optStr("version")}
		if i, ok := t.sub("install"); ok {
			r.install = &rawInstall{darwin: i.optStr("darwin"), linux: i.optStr("linux"), linuxSudo: i.boolean("linux_sudo")}
			i.done()
		}
		t.done()
		raw.tools = append(raw.tools, r)
	}
	claude, _ := top.sub("claude")
	raw.claudeFiles = claude.files("files")
	for _, k := range claude.list("keys") {
		r := rawClaudeKey{name: k.str("name"), key: k.str("key"), severity: k.str("severity"), note: k.optStr("note")}
		r.value, _ = k.take("value")
		k.done()
		raw.claudeKeys = append(raw.claudeKeys, r)
	}
	for _, p := range claude.list("plugins") {
		raw.claudePlugins = append(raw.claudePlugins, rawPlugin{name: p.str("name"), os: p.str("os")})
		p.done()
	}
	claude.done()
	codex, _ := top.sub("codex")
	raw.codexFiles = codex.files("files")
	for _, k := range codex.list("keys") {
		r := rawCodexKey{key: k.str("key"), check: k.str("check"), severity: k.str("severity")}
		r.value, _ = k.take("value")
		k.done()
		raw.codexKeys = append(raw.codexKeys, r)
	}
	codex.done()
	herdr, _ := top.sub("herdr")
	raw.herdrFiles = herdr.files("files")
	herdr.done()
	agy, _ := top.sub("agy")
	raw.agyRTK = agy.optStr("rtk_rewrite")
	agy.done()
	top.done()
	return raw, err
}

func parseSeverity(s, at string) (string, error) {
	switch s {
	case Critical, Warn:
		return s, nil
	}
	return "", fmt.Errorf("%s: severity must be `critical` or `warn`, got `%s`", at, s)
}

func parseNote(n *string, at string) (*string, error) {
	if n == nil {
		return nil, nil
	}
	t := strings.TrimSpace(*n)
	if t == "" || utf8.RuneCountInString(*n) > 200 || strings.Contains(*n, "\n") {
		return nil, fmt.Errorf("%s: note must be one non-empty line of at most 200 chars", at)
	}
	return &t, nil
}

func asciiAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func onlyChars(s, extra string) bool {
	for i := 0; i < len(s); i++ {
		if !asciiAlnum(s[i]) && strings.IndexByte(extra, s[i]) < 0 {
			return false
		}
	}
	return true
}

func parseName(s, at string) (string, error) {
	if s == "" || !onlyChars(s, "_-.") || s[0] == '-' || s[0] == '.' {
		return "", fmt.Errorf("%s: `%s` must be [A-Za-z0-9_.-] and not start with `-`/`.`", at, s)
	}
	return s, nil
}

func relPath(s, at string) (string, error) {
	for _, seg := range strings.Split(s, "/") {
		if seg == "" || seg == "." || seg == ".." || seg[0] == '-' || !onlyChars(seg, "_-.") {
			return "", fmt.Errorf("%s: `%s` must be a relative path ([A-Za-z0-9_.-] segments, no `..`, no leading `/`, no `$`/`~`)", at, s)
		}
	}
	return s, nil
}

func dotted(s, at string) ([]string, error) {
	segs := strings.Split(s, ".")
	for _, seg := range segs {
		if seg == "" || !onlyChars(seg, "_") {
			return nil, fmt.Errorf("%s: `%s` must be dot-separated [A-Za-z0-9_] segments", at, s)
		}
	}
	return segs, nil
}

func codexForbidden(seg string) bool {
	return strings.HasPrefix(seg, "model") || strings.Contains(seg, "effort") || seg == "service_tier"
}

func parseFiles(raw []rawFile, at string) ([]Item, error) {
	var out []Item
	for _, f := range raw {
		p, err := relPath(f.path, at)
		if err != nil {
			return nil, err
		}
		if findItem(out, p) != nil {
			return nil, fmt.Errorf("%s: `%s` is listed twice", at, p)
		}
		if f.onlyIfTool != nil {
			if _, err := parseName(*f.onlyIfTool, at); err != nil {
				return nil, err
			}
		}
		sev, err := parseSeverity(f.severity, at)
		if err != nil {
			return nil, err
		}
		n, err := parseNote(f.note, at)
		if err != nil {
			return nil, err
		}
		out = append(out, Item{Name: p, Severity: sev, Note: n, OnlyIfTool: f.onlyIfTool})
	}
	return out, nil
}

func toolVersion(v *string, at string) (*string, error) {
	if v == nil {
		return nil, nil
	}
	if *v == "" || len(*v) > 64 || !onlyChars(*v, ".-_") {
		return nil, fmt.Errorf("%s: a version must be 1..=64 chars of [A-Za-z0-9._-]", at)
	}
	switch strings.ToLower(*v) {
	case "latest", "master", "main", "head", "stable":
		return nil, fmt.Errorf("%s: `%s` is a floating ref; pin an exact release tag", at, *v)
	}
	return v, nil
}

func installCommand(c, version *string, at string) (*string, error) {
	if c == nil {
		return nil, nil
	}
	s := *c
	if version != nil {
		s = strings.ReplaceAll(s, "{version}", *version)
	}
	if strings.Contains(s, "{version}") {
		return nil, fmt.Errorf("%s: `{version}` in an install command needs `version` on the tool", at)
	}
	t := strings.TrimSpace(s)
	if t == "" || utf8.RuneCountInString(s) > 300 || strings.ContainsFunc(s, unicode.IsControl) {
		return nil, fmt.Errorf("%s: an install command must be one non-empty line of at most 300 chars", at)
	}
	return &t, nil
}

func tomlType(v any) string {
	switch v.(type) {
	case float64:
		return "float"
	case time.Time:
		return "datetime"
	case map[string]any:
		return "table"
	}
	return "array"
}

func scalarValue(v any, at string) (any, error) {
	switch x := v.(type) {
	case bool, int64:
		return x, nil
	case string:
		if utf8.RuneCountInString(x) > valueMaxStr {
			return nil, fmt.Errorf("%s: string value longer than %d chars", at, valueMaxStr)
		}
		return x, nil
	}
	return nil, fmt.Errorf("%s: value must be a bool, integer, string or one-level table of those, got %s", at, tomlType(v))
}

func parseValue(v any, at string) (any, error) {
	var out any
	if t, ok := v.(map[string]any); ok {
		m := make(map[string]any, len(t))
		for _, k := range slices.Sorted(maps.Keys(t)) {
			if _, nested := t[k].(map[string]any); nested {
				return nil, fmt.Errorf("%s: nested tables are not allowed in a value", at)
			}
			s, err := scalarValue(t[k], at)
			if err != nil {
				return nil, err
			}
			m[k] = s
		}
		out = m
	} else {
		s, err := scalarValue(v, at)
		if err != nil {
			return nil, err
		}
		out = s
	}
	if raw, err := serdejson.Marshal(out); err != nil || len(raw) > valueMaxBytes {
		return nil, fmt.Errorf("%s: value larger than %d bytes", at, valueMaxBytes)
	}
	return out, nil
}

func Parse(src string) (*Manifest, error) {
	m, _, err := ParseWithValues(src)
	return m, err
}

func ParseWithValues(src string) (*Manifest, *Values, error) {
	raw, err := decodeRaw(src)
	if err != nil {
		return nil, nil, fmt.Errorf("baseline.toml: %w", err)
	}
	if raw.version != 1 {
		return nil, nil, fmt.Errorf("baseline.toml: unsupported version %d", raw.version)
	}
	m := &Manifest{}
	v := &Values{Claude: map[string]any{}, Codex: map[string]any{}, Templates: map[string]Template{}, Installs: map[string]Install{}}
	for _, step := range []func(rawManifest, *Manifest, *Values) error{parseTools, parseTemplates, parseClaude, parseCodex, parseRest} {
		if err := step(raw, m, v); err != nil {
			return nil, nil, err
		}
	}
	return m, v, nil
}

func parseTools(raw rawManifest, m *Manifest, v *Values) error {
	for _, t := range raw.tools {
		n, err := parseName(t.name, "tools")
		if err != nil {
			return err
		}
		if findItem(m.Tools, n) != nil {
			return fmt.Errorf("tools: `%s` is listed twice", n)
		}
		version, err := toolVersion(t.version, "tools.version")
		if err != nil {
			return err
		}
		if i := t.install; i != nil {
			darwin, err := installCommand(i.darwin, version, "tools.install")
			if err != nil {
				return err
			}
			linux, err := installCommand(i.linux, version, "tools.install")
			if err != nil {
				return err
			}
			if darwin == nil && linux == nil {
				return fmt.Errorf("tools.install: `%s` has no command", n)
			}
			v.Installs[n] = Install{Darwin: darwin, Linux: linux, LinuxSudo: i.linuxSudo, Version: version}
		}
		sev, err := parseSeverity(t.severity, "tools")
		if err != nil {
			return err
		}
		note, err := parseNote(t.note, "tools")
		if err != nil {
			return err
		}
		m.Tools = append(m.Tools, Item{Name: n, Severity: sev, Note: note})
	}
	return nil
}

func parseTemplates(raw rawManifest, _ *Manifest, v *Values) error {
	for _, f := range raw.claudeFiles {
		if !f.template {
			continue
		}
		i := slices.IndexFunc(Templates, func(t Template) bool { return t.Name == f.path })
		if i < 0 {
			return fmt.Errorf("claude.files: `%s` asks for a template that is not shipped", f.path)
		}
		t := Templates[i]
		if len(t.Content) > templateMaxBytes || slices.Contains(rustLines(t.Content), TemplateEndMark) || strings.Contains(t.Content, "\x00") {
			return fmt.Errorf("claude.files: template `%s` is not safe to embed", f.path)
		}
		v.Templates[f.path] = t
	}
	for _, l := range []struct {
		at   string
		list []rawFile
	}{{"codex.files", raw.codexFiles}, {"herdr.files", raw.herdrFiles}} {
		if slices.ContainsFunc(l.list, func(f rawFile) bool { return f.template }) {
			return fmt.Errorf("%s: `template` is only supported in claude.files", l.at)
		}
	}
	return nil
}

func parseClaude(raw rawManifest, m *Manifest, v *Values) (err error) {
	if m.ClaudeFiles, err = parseFiles(raw.claudeFiles, "claude.files"); err != nil {
		return err
	}
	for _, k := range raw.claudeKeys {
		n, err := parseName(k.name, "claude.keys")
		if err != nil {
			return err
		}
		if _, err := dotted(k.key, "claude.keys"); err != nil {
			return err
		}
		if findClaudeKey(m.ClaudeKeys, n) != nil {
			return fmt.Errorf("claude.keys: `%s` is listed twice", n)
		}
		if k.value != nil {
			if v.Claude[n], err = parseValue(k.value, "claude.keys"); err != nil {
				return err
			}
		}
		sev, err := parseSeverity(k.severity, "claude.keys")
		if err != nil {
			return err
		}
		note, err := parseNote(k.note, "claude.keys")
		if err != nil {
			return err
		}
		m.ClaudeKeys = append(m.ClaudeKeys, ClaudeKey{Name: n, Key: k.key, Severity: sev, Note: note})
	}
	for _, p := range raw.claudePlugins {
		if p.os != "darwin" {
			return fmt.Errorf("claude.plugins: os must be `darwin`, got `%s`", p.os)
		}
		n, err := parseName(p.name, "claude.plugins")
		if err != nil {
			return err
		}
		if slices.Contains(m.MacOnlyPlugins, n) {
			return fmt.Errorf("claude.plugins: `%s` is listed twice", n)
		}
		m.MacOnlyPlugins = append(m.MacOnlyPlugins, n)
	}
	return nil
}

func parseCodex(raw rawManifest, m *Manifest, v *Values) (err error) {
	if m.CodexFiles, err = parseFiles(raw.codexFiles, "codex.files"); err != nil {
		return err
	}
	for _, k := range raw.codexKeys {
		segs, err := dotted(k.key, "codex.keys")
		if err != nil {
			return err
		}
		if slices.ContainsFunc(segs, codexForbidden) {
			return fmt.Errorf("codex.keys: `%s` is a model/effort/service_tier setting — the baseline never touches those", k.key)
		}
		var check CodexCheck
		switch {
		case k.check == "present" && len(segs) == 1:
			check = CodexPresent
		case k.check == "true" && len(segs) == 2:
			check = CodexTrue
		default:
			return fmt.Errorf("codex.keys: `%s` with check `%s` (present needs a plain key, true needs `table.key`)", k.key, k.check)
		}
		if findCodexKey(m.CodexKeys, k.key) != nil {
			return fmt.Errorf("codex.keys: `%s` is listed twice", k.key)
		}
		if k.value != nil {
			val, err := parseValue(k.value, "codex.keys")
			if err != nil {
				return err
			}
			if b, ok := val.(bool); check == CodexTrue && (!ok || !b) {
				return fmt.Errorf("codex.keys: `%s` is checked for `true`, so its value must be true", k.key)
			}
			v.Codex[k.key] = val
		}
		sev, err := parseSeverity(k.severity, "codex.keys")
		if err != nil {
			return err
		}
		m.CodexKeys = append(m.CodexKeys, CodexKey{Key: k.key, Check: check, Severity: sev})
	}
	return nil
}

func parseRest(raw rawManifest, m *Manifest, _ *Values) (err error) {
	for _, f := range m.ClaudeFiles {
		if f.OnlyIfTool != nil && findItem(m.Tools, *f.OnlyIfTool) == nil {
			return fmt.Errorf("claude.files: `%s` only_if_tool names a tool that is not in tools", f.Name)
		}
	}
	if m.HerdrFiles, err = parseFiles(raw.herdrFiles, "herdr.files"); err != nil {
		return err
	}
	if len(m.ClaudeKeys) > 0 {
		if findItem(m.Tools, "jq") == nil {
			return errors.New("claude.keys needs `jq` in tools (the probe reads settings.json with it)")
		}
		if findItem(m.ClaudeFiles, "settings.json") == nil {
			return errors.New("claude.keys needs `settings.json` in claude.files")
		}
	}
	if len(m.CodexKeys) > 0 && findItem(m.CodexFiles, "config.toml") == nil {
		return errors.New("codex.keys needs `config.toml` in codex.files")
	}
	if raw.agyRTK != nil {
		if m.AgyRTK, err = parseSeverity(*raw.agyRTK, "agy.rtk_rewrite"); err != nil {
			return err
		}
		if findItem(m.Tools, "rtk") == nil {
			return errors.New("agy.rtk_rewrite needs `rtk` in tools (the probe finds rtk's path with it)")
		}
	}
	return nil
}
