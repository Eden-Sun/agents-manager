package remotecargo

import (
	_ "embed"
	"fmt"
	"strings"
)

//go:embed touchsetup.sh
var touchSetup string

const workspaceTouchTail = `if prepare_touch_stamp && find -P . \( -path './target' -o -path './.git' -o -path './.claude' \) -prune -o \( -type f -o -type l \) -exec touch -h -m -d "@$touch_stamp" -- '{}' + && verify_touch_mtimes && wait_for_touch_stamp; then
  :
else
  invalidate_target_fingerprints
  find -P . \( -path './target' -o -path './.git' -o -path './.claude' \) -prune -o -type f -exec touch -m -- '{}' +
  find -P . \( -path './target' -o -path './.git' -o -path './.claude' \) -prune -o -type l -exec touch -h -m -- '{}' +
fi
`

func leaseScriptHeader(dir string) string {
	return "set -eu\nlease_dir=" + shQuote(dir) + "\n[ -d \"$lease_dir\" ] && [ ! -L \"$lease_dir\" ] || exit 2\nroot=$(cd -P -- \"$lease_dir\" && pwd) || exit 2\n[ \"$root\" = \"$lease_dir\" ] || exit 2\ncd -- \"$root\"\n"
}

func touchRemoteWorkspace(e execEnv, r remoteCfg, dir string) error {
	script := leaseScriptHeader(dir) + touchSetup + workspaceTouchTail
	code, err := hostScriptStatus(e, r, script, "invalidate remote Cargo workspace sources")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("remote workspace source invalidation failed with exit %d", code)
	}
	return nil
}

func touchRemoteFiles(e execEnv, r remoteCfg, dir string, paths []string) error {
	var kept []string
	for _, p := range paths {
		if !isImplicitSourceExclusion(p) {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString(leaseScriptHeader(dir))
	b.WriteString(touchSetup)
	b.WriteString("touch_fallback=0\nif ! prepare_touch_stamp; then\n  invalidate_target_fingerprints\n  touch_fallback=1\nfi\n")
	for _, p := range kept {
		q := shQuote(p)
		fmt.Fprintf(&b, "if [ \"$touch_fallback\" = 1 ]; then\n  touch -m -- %s\nelse\n  if ! touch_one_at_safe_mtime %s; then\n    invalidate_target_fingerprints\n    touch_fallback=1\n    touch -m -- %s\n  fi\nfi\n", q, q, q)
	}
	b.WriteString("if [ \"$touch_fallback\" = 0 ] && ! wait_for_touch_stamp; then\n  invalidate_target_fingerprints\n  touch_fallback=1\nfi\nif [ \"$touch_fallback\" = 1 ]; then\n")
	for _, p := range kept {
		fmt.Fprintf(&b, "  touch -m -- %s\n", shQuote(p))
	}
	b.WriteString("fi\n")
	code, err := hostScriptStatus(e, r, b.String(), "invalidate changed remote Cargo source files")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("changed remote Cargo source invalidation failed with exit %d", code)
	}
	return nil
}
