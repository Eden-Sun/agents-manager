package releasetriagecheck

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cli"
)

const Name = "release-triage-check"

var errLedgerNotWired = errors.New("帳本寫入後端尚未接上：P3 前不支援寫入（Go 端目前只開唯讀，寫入留在 Rust daemon）")

type Deps struct {
	DBPath     func() (string, error)
	OpenLedger func(path string) (Ledger, error)
	HTTP       HTTPClient
	Source     FeedSource
	Shell      Runner
	Delays     []time.Duration
	Now        func() time.Time
}

func DefaultDeps() Deps {
	return Deps{
		DBPath: func() (string, error) {
			dir := os.Getenv("AM_DATA_DIR")
			if dir == "" {
				return "", errors.New("AM_DATA_DIR 沒設，找不到帳本（可用 --db 指定）")
			}
			return filepath.Join(dir, "agents-manager.sqlite3"), nil
		},
		OpenLedger: func(string) (Ledger, error) { return nil, errLedgerNotWired },
		HTTP:       newNetHTTP(),
		Source:     officialFeedSource(),
		Shell:      osRunner{},
		Delays:     defaultDelays,
		Now:        time.Now,
	}
}

func Run(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	return runWith(DefaultDeps(), args, stdout, stderr)
}

type checkArgs struct {
	kind      string
	since     *string
	target    *string
	installed *string
	db        *string
	feedFile  string
}

func runWith(d Deps, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(Name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var kind, since, to, installed, db, feedFile string
	var jsonOut bool
	fs.StringVar(&kind, "kind", "", "claude | codex | agy | grok")
	fs.StringVar(&since, "since", "", "補歷史：從這一版（不含）起算")
	fs.StringVar(&to, "to", "", "已偵測目標版")
	fs.BoolVar(&jsonOut, "json", false, "輸出 JSON（目前唯一格式）")
	fs.StringVar(&installed, "installed", "", "指定磁碟上的版本")
	fs.StringVar(&db, "db", "", "帳本 SQLite 路徑")
	fs.StringVar(&feedFile, "feed-file", "", "不抓網路，直接讀這個 feed 檔")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "error: unexpected argument '%s'\n", fs.Arg(0))
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if !set["kind"] {
		fmt.Fprintln(stderr, "error: the following required arguments were not provided:\n  --kind <KIND>")
		return 2
	}
	opt := func(name, v string) *string {
		if !set[name] {
			return nil
		}
		return &v
	}
	a := checkArgs{
		kind:      kind,
		since:     opt("since", since),
		target:    opt("to", to),
		installed: opt("installed", installed),
		db:        opt("db", db),
		feedFile:  feedFile,
	}
	warn := func(msg string) { fmt.Fprintf(stderr, "%s: warning: %s\n", Name, msg) }
	report, err := execute(d, a, warn)
	if err != nil {
		writeJSON(stdout, map[string]string{"error": err.Error()})
		fmt.Fprintf(stderr, "%s: %v\n", Name, err)
		return 1
	}
	writeJSON(stdout, report)
	return 0
}

func execute(d Deps, a checkArgs, warn func(string)) (CheckReport, error) {
	if a.target == nil && a.feedFile == "" {
		latest, err := fetchLatest(d.HTTP, a.kind, d.Delays)
		if err != nil {
			return CheckReport{}, err
		}
		a.target = &latest
	}
	return runCheck(d, a, warn)
}

func runCheck(d Deps, a checkArgs, warn func(string)) (CheckReport, error) {
	if a.target == nil && a.feedFile == "" {
		return CheckReport{}, errors.New("線上分診必須先提供上游已偵測的目標版本")
	}
	var primary string
	var primaryErr error
	if a.feedFile != "" {
		raw, err := os.ReadFile(a.feedFile)
		if err != nil {
			primaryErr = fmt.Errorf("讀不了 %s：%v", a.feedFile, err)
		}
		primary = string(raw)
	} else {
		primary, primaryErr = fetchFeed(d.HTTP, a.kind, d.Source, d.Delays)
	}
	var all []Section
	var target string
	if a.target != nil {
		t, ok := versionString(*a.target)
		if !ok {
			return CheckReport{}, fmt.Errorf("目標版本 `%s` 看不出版本", *a.target)
		}
		target = t
		if a.feedFile != "" {
			if primaryErr != nil {
				return CheckReport{}, primaryErr
			}
			all = sourceSections(a.kind, primary)
			if len(pickSections(all, nil, target)) == 0 {
				return CheckReport{}, fmt.Errorf("離線 feed 缺少目標版本 %s", target)
			}
		} else {
			sections, err := targetSections(d.HTTP, a.kind, primary, primaryErr, d.Source, target, d.Delays)
			if err != nil {
				return CheckReport{}, err
			}
			all = sections
		}
	} else {
		if primaryErr != nil {
			return CheckReport{}, primaryErr
		}
		all = sourceSections(a.kind, primary)
		latest, ok := latestVersion(all)
		if !ok {
			return CheckReport{}, fmt.Errorf("%s 的 feed 裡沒有任何版本段落", a.kind)
		}
		target = latest
	}
	path := ""
	if a.db != nil {
		path = *a.db
	} else {
		p, err := d.DBPath()
		if err != nil {
			return CheckReport{}, err
		}
		path = p
	}
	l, err := d.OpenLedger(path)
	if err != nil {
		return CheckReport{}, fmt.Errorf("開不了 %s：%w", path, err)
	}
	defer func() { _ = l.Close() }()
	_, hasMax, err := l.MaxVersion(a.kind)
	if err != nil {
		return CheckReport{}, err
	}
	var inst *string
	switch {
	case a.installed != nil:
		v := *a.installed
		inst = &v
	case !hasMax && a.since == nil:
		v, err := installedVersion(d.Shell, a.kind)
		if err != nil {
			return CheckReport{}, err
		}
		inst = &v
	}
	return check(l, a.kind, all, inst, a.since, target, d.Now(), warn)
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func init() {
	cli.Register(Name, Run)
}
