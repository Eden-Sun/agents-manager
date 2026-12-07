package remotecargo

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
)

//go:embed blazerun.sh
var blazeTemplate string

func blazeRunScript(dir, sub, token string, jobs, testThreads int, argv []string) string {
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
	).Replace(blazeTemplate)
}

func engineRunScript(engine Engine, dir, sub, token string, jobs, testThreads int, argv []string) (string, error) {
	switch engine {
	case EngineCargo:
		return cargoRunScript(dir, sub, token, jobs, testThreads, argv), nil
	case EngineBlaze:
		if !EligibleWithEngine(argv, EngineBlaze) {
			return "", fmt.Errorf("%s", blazeArgsUnsupportedMessage)
		}
		return blazeRunScript(dir, sub, token, jobs, testThreads, argv), nil
	}
	return "", fmt.Errorf("%s", blazeArgsUnsupportedMessage)
}
