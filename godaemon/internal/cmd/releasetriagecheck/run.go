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

var errLedgerNotWired = errors.New("帳本寫入後端尚未接上（Go 端 P1 只開唯讀，寫入留在 Rust daemon）")

type Deps struct {
	DBPath         func() (string, error)
	OpenLedger     func(path string) (Ledger, error)
	LocalInstalled func(kind string) (string, error)
	Now            func() time.Time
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
		LocalInstalled: func(kind string) (string, error) {
			return "", fmt.Errorf("帳本是空的，需要磁碟上的 %s 版本當基準，但讀不到（可用 --installed 指定）", kind)
		},
		Now: time.Now,
	}
}

func Run(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	return runWith(DefaultDeps(), args, stdout, stderr)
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
	report, err := execute(d, kind, opt("since", since), opt("to", to), opt("installed", installed), opt("db", db), feedFile, func(msg string) {
		fmt.Fprintf(stderr, "%s: warning: %s\n", Name, msg)
	})
	if err != nil {
		writeJSON(stdout, map[string]string{"error": err.Error()})
		fmt.Fprintf(stderr, "%s: %v\n", Name, err)
		return 1
	}
	writeJSON(stdout, report)
	return 0
}

func execute(d Deps, kind string, since, to, installed, db *string, feedFile string, warn func(string)) (CheckReport, error) {
	if to == nil && feedFile == "" {
		return CheckReport{}, errors.New("線上分診必須先提供上游已偵測的目標版本")
	}
	if feedFile == "" {
		return CheckReport{}, errors.New("線上抓取尚未接上（Go 端 P1 只支援 --feed-file）")
	}
	var all []Section
	var target string
	if to != nil {
		t, ok := versionString(*to)
		if !ok {
			return CheckReport{}, fmt.Errorf("目標版本 `%s` 看不出版本", *to)
		}
		target = t
		raw, err := os.ReadFile(feedFile)
		if err != nil {
			return CheckReport{}, fmt.Errorf("讀不了 %s：%v", feedFile, err)
		}
		all = sourceSections(kind, string(raw))
		if len(pickSections(all, nil, target)) == 0 {
			return CheckReport{}, fmt.Errorf("離線 feed 缺少目標版本 %s", target)
		}
	} else {
		raw, err := os.ReadFile(feedFile)
		if err != nil {
			return CheckReport{}, fmt.Errorf("讀不了 %s：%v", feedFile, err)
		}
		all = sourceSections(kind, string(raw))
		latest, ok := latestVersion(all)
		if !ok {
			return CheckReport{}, fmt.Errorf("%s 的 feed 裡沒有任何版本段落", kind)
		}
		target = latest
	}
	path := ""
	if db != nil {
		path = *db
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
	_, hasMax, err := l.MaxVersion(kind)
	if err != nil {
		return CheckReport{}, err
	}
	var inst *string
	switch {
	case installed != nil:
		v := *installed
		inst = &v
	case !hasMax && since == nil:
		v, err := d.LocalInstalled(kind)
		if err != nil {
			return CheckReport{}, err
		}
		inst = &v
	}
	return check(l, kind, all, inst, since, target, d.Now(), warn)
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func init() {
	cli.Register(Name, Run)
}
