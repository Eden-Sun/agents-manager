package trust

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tomltext"
)

var (
	ErrUnsupportedLayout = errors.New("grok `trusted_folders.toml` uses a layout this merge does not edit")
	bareKey              = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	keyLine              = regexp.MustCompile(`^\s*([A-Za-z0-9_-]+)\s*=`)
)

func GrokStorePath(env map[string]string, home string) string {
	dir := home + "/.grok"
	if v := strings.TrimSpace(env["GROK_HOME"]); v != "" {
		dir = config.ExpandHome(v, home)
	}
	return dir + "/trusted_folders.toml"
}

func tomlKey(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return tomltext.EditString(k)
}

func folders(text string) (map[string]any, error) {
	var doc map[string]any
	if _, err := toml.Decode(text, &doc); err != nil {
		return nil, fmt.Errorf("grok `trusted_folders.toml` is not valid TOML: %w", err)
	}
	raw, ok := doc["folders"]
	if !ok {
		return map[string]any{}, nil
	}
	f, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("`folders` in grok `trusted_folders.toml` is not a table")
	}
	return f, nil
}

func headerPath(line string) []string {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "[") || strings.HasPrefix(t, "[[") {
		return nil
	}
	var doc map[string]any
	if _, err := toml.Decode(t+"\n", &doc); err != nil {
		return nil
	}
	var path []string
	cur := doc
	for len(cur) == 1 {
		for k, v := range cur {
			path = append(path, k)
			next, ok := v.(map[string]any)
			if !ok {
				return path
			}
			cur = next
		}
	}
	return path
}

func setInTable(text, folder string, now int64) (string, error) {
	lines := strings.SplitAfter(text, "\n")
	start := -1
	for i, l := range lines {
		if p := headerPath(l); len(p) == 2 && p[0] == "folders" && p[1] == folder {
			start = i
			break
		}
	}
	if start < 0 {
		return "", ErrUnsupportedLayout
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "[") {
			end = i
			break
		}
	}
	want := map[string]string{"trusted": "trusted = true\n", "decided_at": fmt.Sprintf("decided_at = %d\n", now)}
	last := start
	for i := start + 1; i < end; i++ {
		m := keyLine.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		last = i
		if v, ok := want[m[1]]; ok {
			lines[i] = v
			delete(want, m[1])
		}
	}
	var add []string
	for _, k := range []string{"trusted", "decided_at"} {
		if v, ok := want[k]; ok {
			add = append(add, v)
		}
	}
	if len(add) > 0 {
		if !strings.HasSuffix(lines[last], "\n") {
			lines[last] += "\n"
		}
		rest := append(add, lines[last+1:]...)
		lines = append(lines[:last+1], rest...)
	}
	return strings.Join(lines, ""), nil
}

func GrokMerge(existing string, paths []string, nowSecs int64) (string, bool, error) {
	f, err := folders(existing)
	if err != nil {
		return "", false, err
	}
	out, changed := existing, false
	for _, p := range paths {
		entry, ok := f[p]
		if ok {
			table, isTable := entry.(map[string]any)
			if !isTable {
				return "", false, fmt.Errorf("`folders.%s` in grok `trusted_folders.toml` is not a table", p)
			}
			if t, _ := table["trusted"].(bool); t {
				continue
			}
			if out, err = setInTable(out, p, nowSecs); err != nil {
				return "", false, err
			}
		} else {
			if strings.TrimSpace(out) == "" {
				out = ""
			} else if !strings.HasSuffix(out, "\n") {
				out += "\n"
			}
			out += fmt.Sprintf("[folders.%s]\ntrusted = true\ndecided_at = %d\n", tomlKey(p), nowSecs)
		}
		changed = true
		f[p] = map[string]any{"trusted": true}
	}
	if !changed {
		return "", false, nil
	}
	check, err := folders(out)
	if err != nil {
		return "", false, err
	}
	for _, p := range paths {
		if t, _ := check[p].(map[string]any)["trusted"].(bool); !t {
			return "", false, ErrUnsupportedLayout
		}
	}
	return out, true, nil
}
