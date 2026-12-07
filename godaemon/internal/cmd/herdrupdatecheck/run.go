package herdrupdatecheck

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"unicode/utf8"
)

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("herdr-update-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	installed := fs.String("installed", "", "herdr --version 讀到的本機版本")
	latest := fs.String("latest", "", "GitHub release／Homebrew 查到的最新穩定版")
	changelogFile := fs.String("changelog-file", "", "herdr 的 CHANGELOG 全文所在檔案")
	lastNotified := fs.String("last-notified", "", "上次真的派過工的版本，沒有就省略")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "多出的參數：%v\n", fs.Args())
		return exitUsage
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	for _, name := range []string{"installed", "latest", "changelog-file"} {
		if !set[name] {
			fmt.Fprintf(stderr, "缺少必要參數 --%s\n", name)
			return exitUsage
		}
	}

	raw, err := os.ReadFile(*changelogFile)
	if err == nil && !utf8.Valid(raw) {
		err = errors.New("stream did not contain valid UTF-8")
	}
	if err != nil {
		fmt.Fprintf(stderr, "讀不了 %s: %v\n", *changelogFile, err)
		return exitUsage
	}

	rep, ok := buildReport(*installed, *latest, string(raw))
	if !ok {
		fmt.Fprintf(stderr, "看不懂版本號：installed=`%s` latest=`%s`\n", *installed, *latest)
		return exitUsage
	}

	var last *string
	if set["last-notified"] {
		last = lastNotified
	}
	notify := shouldNotify(rep, last)
	var brief any
	if notify {
		brief = renderAgmBrief(rep)
	}

	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	err = enc.Encode(map[string]any{
		"installed_version": rep.installedVersion,
		"latest_version":    rep.latestVersion,
		"has_update":        rep.hasUpdate,
		"should_notify":     notify,
		"brief":             brief,
	})
	if err != nil {
		fmt.Fprintf(stderr, "寫入 stdout 失敗: %v\n", err)
		return exitError
	}
	return exitOK
}
