package remotecargo

import (
	"strconv"
	"strings"
)

func shQuote(s string) string {
	if s != "" && strings.IndexFunc(s, notShellSafe) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func notShellSafe(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return false
	}
	return !strings.ContainsRune("-_./:=@+", r)
}

func loginShellArg(script string) string {
	return "sh -c " + shQuote(script)
}

func cargoRunScript(dir, sub, token string, jobs, testThreads int, argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = shQuote(a)
	}
	threads := ""
	if testThreads > 0 {
		threads = " RUST_TEST_THREADS=" + strconv.Itoa(testThreads)
	}
	cacheDir := dir + "/target"
	return strings.NewReplacer(
		"@DIR@", shQuote(dir),
		"@TOK@", token,
		"@SUB@", shQuote(sub),
		"@JOBS@", strconv.Itoa(max(jobs, 1)),
		"@THREADS@", threads,
		"@TARGET_CFG@", shQuote("build.target-dir="+strconv.Quote(cacheDir)),
		"@BUILD_CFG@", shQuote("build.build-dir="+strconv.Quote(cacheDir)),
		"@ARGV@", strings.Join(quoted, " "),
	).Replace(cargoRunTemplate)
}

const cargoRunTemplate = `d=@DIR@; g=$(ps -o pgid= -p $$ | tr -d ' ') && printf '%s\n' "$g" > "$d.pgid-@TOK@" && [ "$(cat "$d.owner" 2>/dev/null)" = @TOK@ ] || { echo 'agents-manager: 遠端工作目錄已經還回去了（helper 中途被砍？），不跑 cargo' >&2; exit 126; }; cd "$d"/@SUB@ && PATH="$HOME/.cargo/bin:$PATH" CARGO_BUILD_JOBS=@JOBS@@THREADS@ env -u CARGO_TARGET_DIR -u CARGO_BUILD_TARGET_DIR -u CARGO_BUILD_BUILD_DIR cargo --config @TARGET_CFG@ --config @BUILD_CFG@ @ARGV@`
