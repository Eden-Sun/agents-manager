package releasetriagecheck

import (
	"fmt"
	"sort"
	"time"
)

type Status string

const (
	StatusPending    Status = "pending"
	StatusDispatched Status = "dispatched"
	StatusJudged     Status = "judged"
	StatusPublished  Status = "published"
	StatusEmpty      Status = "empty"
	StatusFailed     Status = "failed"
)

const dispatchStaleHours = 6

type Row struct {
	Kind         string
	Version      string
	Status       Status
	Entries      []Entry
	DispatchedAt *string
	DispatchGen  int64
	Attempts     int64
}

type Ledger interface {
	MaxVersion(kind string) (version string, ok bool, err error)
	InsertBaseline(kind, version string) error
	InsertVersion(kind, version string, entries []Entry) error
	RowsWithStatus(kind string, status Status) ([]Row, error)
	RequeueSnapshot(row Row) (next Status, moved bool, err error)
	Close() error
}

type KeptOut struct {
	ID         string   `json:"id"`
	Text       string   `json:"text"`
	Categories []string `json:"categories"`
}

type UnmatchedOut struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type PendingVersion struct {
	Version      string         `json:"version"`
	Kept         []KeptOut      `json:"kept"`
	Unmatched    []UnmatchedOut `json:"unmatched"`
	DroppedCount int            `json:"dropped_count"`
}

type CheckReport struct {
	Kind    string           `json:"kind"`
	From    string           `json:"from"`
	To      string           `json:"to"`
	Pending []PendingVersion `json:"pending"`
}

func pendingOut(version string, entries []Entry) PendingVersion {
	p := PendingVersion{Version: version, Kept: []KeptOut{}, Unmatched: []UnmatchedOut{}}
	for _, e := range entries {
		switch e.Bucket {
		case BucketKept:
			p.Kept = append(p.Kept, KeptOut{ID: e.ID, Text: e.Text, Categories: e.Categories})
		case BucketUnmatched:
			p.Unmatched = append(p.Unmatched, UnmatchedOut{ID: e.ID, Text: e.Text})
		case BucketDropped:
			p.DroppedCount++
		}
	}
	return p
}

func requeueStale(l Ledger, kind string, now time.Time) error {
	cutoff := now.Add(-dispatchStaleHours * time.Hour)
	rows, err := l.RowsWithStatus(kind, StatusDispatched)
	if err != nil {
		return err
	}
	for _, row := range rows {
		stale := true
		if row.DispatchedAt != nil {
			if t, perr := time.Parse(time.RFC3339, *row.DispatchedAt); perr == nil {
				stale = t.Before(cutoff)
			}
		}
		if !stale {
			continue
		}
		if _, _, err := l.RequeueSnapshot(row); err != nil {
			return err
		}
	}
	return nil
}

func warnGrokGap(from string, picked []Section, warn func(string)) {
	f := parseVer(from)
	var oldest ver
	found := false
	for _, s := range picked {
		v := parseVer(s.Version)
		if !v.ok {
			continue
		}
		if !found || cmpVer(v, oldest) < 0 {
			oldest, found = v, true
		}
	}
	if !f.ok || !found || len(f.parts) != 3 || len(oldest.parts) != 3 {
		return
	}
	if f.parts[0] == oldest.parts[0] && f.parts[1] == oldest.parts[1] && oldest.parts[2] > f.parts[2]+1 {
		warn(fmt.Sprintf("grok stable changelog 最舊的段落跟帳本最大版本之間有缺版，中間的版本沒有分診（不補抓）：from=%s oldest=%d.%d.%d", from, oldest.parts[0], oldest.parts[1], oldest.parts[2]))
	}
}

func check(l Ledger, kind string, all []Section, installed, since *string, target string, now time.Time, warn func(string)) (CheckReport, error) {
	if !supported(kind) {
		return CheckReport{}, fmt.Errorf("`%s` 沒有分診規則（目前只有 claude、codex、agy、grok）", kind)
	}
	to, ok := versionString(target)
	if !ok {
		return CheckReport{}, fmt.Errorf("目標版本 `%s` 看不出版本", target)
	}
	if len(pickSections(all, nil, to)) == 0 {
		return CheckReport{}, fmt.Errorf("%s 的來源缺少目標版本 %s，不以其他版本替代", kind, to)
	}
	var sinceV *string
	if since != nil {
		v, ok := versionString(*since)
		if !ok {
			return CheckReport{}, fmt.Errorf("--since `%s` 看不出版本", *since)
		}
		sinceV = &v
	}
	ledgerMax, hasMax, err := l.MaxVersion(kind)
	if err != nil {
		return CheckReport{}, err
	}
	var from string
	switch {
	case sinceV != nil:
		from = *sinceV
	case hasMax:
		from = ledgerMax
	default:
		if installed == nil {
			return CheckReport{}, fmt.Errorf("帳本是空的，需要磁碟上的 %s 版本當基準，但讀不到（可用 --installed 指定）", kind)
		}
		inst, ok := versionString(*installed)
		if !ok {
			return CheckReport{}, fmt.Errorf("帳本是空的，需要磁碟上的 %s 版本當基準，但讀不到（可用 --installed 指定）", kind)
		}
		if err := l.InsertBaseline(kind, inst); err != nil {
			return CheckReport{}, err
		}
		return CheckReport{Kind: kind, From: inst, To: to, Pending: []PendingVersion{}}, nil
	}
	if err := requeueStale(l, kind, now); err != nil {
		return CheckReport{}, err
	}
	picked := pickSections(all, &from, to)
	if kind == "grok" {
		warnGrokGap(from, picked, warn)
	}
	for _, sec := range picked {
		entries, err := buildEntries(kind, sec)
		if err != nil {
			return CheckReport{}, err
		}
		if err := l.InsertVersion(kind, sec.Version, entries); err != nil {
			return CheckReport{}, err
		}
	}
	rows, err := l.RowsWithStatus(kind, StatusPending)
	if err != nil {
		return CheckReport{}, err
	}
	toV := parseVer(to)
	type keyed struct {
		v ver
		p PendingVersion
	}
	var found []keyed
	for _, row := range rows {
		v := parseVer(row.Version)
		if cmpVer(v, toV) <= 0 {
			found = append(found, keyed{v: v, p: pendingOut(row.Version, row.Entries)})
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return cmpVer(found[i].v, found[j].v) < 0 })
	pending := make([]PendingVersion, 0, len(found))
	for _, k := range found {
		pending = append(pending, k.p)
	}
	return CheckReport{Kind: kind, From: from, To: to, Pending: pending}, nil
}
