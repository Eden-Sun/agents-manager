package upstreamupdate

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type HostDisk struct {
	Host             string  `json:"host"`
	InstalledVersion *string `json:"installed_version"`
	Error            *string `json:"error"`
	Behind           bool    `json:"behind"`
	InUse            bool    `json:"in_use"`
}

type Status struct {
	Kind            string     `json:"kind"`
	LatestVersion   *string    `json:"latest_version"`
	TargetVersion   *string    `json:"target_version"`
	SourceURL       string     `json:"source_url"`
	CheckedAt       *string    `json:"checked_at"`
	Error           *string    `json:"error"`
	Hosts           []HostDisk `json:"hosts"`
	HasUpdate       bool       `json:"has_update"`
	NotifiedVersion *string    `json:"notified_version"`
	AutoUpdate      bool       `json:"auto_update"`
}

type Result struct {
	Value string
	Err   string
	Bad   bool
}

func Ok(v string) Result { return Result{Value: v} }

func Failed(why string) Result { return Result{Err: why, Bad: true} }

type Disk struct {
	Host string
	Line Result
}

func (s Status) clone() Status {
	s.Hosts = append([]HostDisk{}, s.Hosts...)
	return s
}

func (s Status) equal(other Status) bool {
	return reflect.DeepEqual(s, other)
}

func parsedVersion(s *string) ([]uint64, bool) {
	if s == nil {
		return nil, false
	}
	return rstime.ParseVersion(*s)
}

func (s *Status) fleetTarget() *string {
	if s.Kind != "claude" {
		return s.LatestVersion
	}
	var candidates []string
	for _, h := range s.Hosts {
		if h.InstalledVersion != nil {
			candidates = append(candidates, *h.InstalledVersion)
		}
	}
	if s.LatestVersion != nil {
		candidates = append(candidates, *s.LatestVersion)
	}
	if best, ok := maxVersion(candidates); ok {
		return &best
	}
	return nil
}

func (s *Status) markBehind() {
	_, haveTarget := parsedVersion(s.TargetVersion)
	for i := range s.Hosts {
		h := &s.Hosts[i]
		_, haveInstalled := parsedVersion(h.InstalledVersion)
		if !haveTarget {
			h.Behind = false
		} else if haveInstalled {
			h.Behind = compareVersions(*h.InstalledVersion, *s.TargetVersion) < 0
		} else {
			h.Behind = s.Kind == "claude"
		}
	}
}

func (s *Status) versionsDiffer(onlyInUse bool) bool {
	if s.Kind != "claude" {
		return false
	}
	if _, ok := parsedVersion(s.TargetVersion); !ok {
		return false
	}
	for _, h := range s.Hosts {
		if onlyInUse && !h.InUse {
			continue
		}
		if _, ok := parsedVersion(h.InstalledVersion); ok && compareVersions(*h.InstalledVersion, *s.TargetVersion) != 0 {
			return true
		}
	}
	return false
}

func (s *Status) recomputeHasUpdate() {
	behind := false
	for _, h := range s.Hosts {
		behind = behind || (h.Behind && h.InUse)
	}
	s.HasUpdate = behind || s.versionsDiffer(true)
}

func BuildStatus(kind string, upstream Result, disks []Disk, checkedAt *string) Status {
	s := Status{Kind: kind, SourceURL: SourceURL(kind), CheckedAt: checkedAt, Hosts: []HostDisk{}}
	if upstream.Bad {
		why := upstream.Err
		s.Error = &why
	} else if v, ok := versionString(upstream.Value); ok {
		s.LatestVersion = &v
	}
	for _, d := range disks {
		h := HostDisk{Host: d.Host, InUse: true}
		if d.Line.Bad {
			why := d.Line.Err
			h.Error = &why
		} else if v, ok := cliVersionString(d.Line.Value); ok {
			h.InstalledVersion = &v
		} else if v, ok := versionString(d.Line.Value); ok {
			h.InstalledVersion = &v
		} else {
			why := fmt.Sprintf("`%s --version` 回了「%s」，看不出版本", kind, d.Line.Value)
			h.Error = &why
		}
		s.Hosts = append(s.Hosts, h)
	}
	s.TargetVersion = s.fleetTarget()
	s.markBehind()
	s.recomputeHasUpdate()
	return s
}

func MarkInUse(s *Status, inUse func(host string) bool) {
	for i := range s.Hosts {
		s.Hosts[i].InUse = inUse(s.Hosts[i].Host)
	}
	s.recomputeHasUpdate()
}

func AllIdle(s Status) bool {
	if len(s.Hosts) == 0 {
		return false
	}
	for _, h := range s.Hosts {
		if h.InUse {
			return false
		}
	}
	return true
}

func ShouldNotify(s Status, lastNotified *string) bool {
	if _, ok := parsedVersion(s.LatestVersion); !ok || !s.HasUpdate {
		return false
	}
	if _, ok := parsedVersion(lastNotified); !ok {
		return true
	}
	return compareVersions(*s.LatestVersion, *lastNotified) > 0
}

func orUnknown(s *string) string {
	if s == nil {
		return "?"
	}
	return *s
}

func (s Status) behindInUse(format string) string {
	var out []string
	for _, h := range s.Hosts {
		if h.Behind && h.InUse {
			out = append(out, fmt.Sprintf(format, h.Host, orUnknown(h.InstalledVersion)))
		}
	}
	return strings.Join(out, "、")
}

func NoticeText(s Status) string {
	latest := orUnknown(s.LatestVersion)
	if s.Kind == "herdr" {
		return fmt.Sprintf("herdr 上游有新版 %s（%s）：更新會重啟 herdr server，所有 bot 中斷約 1 分鐘後自動接回", latest, s.behindInUse("%s 是 %s"))
	}
	if s.Kind == "grok" {
		return fmt.Sprintf("grok 上游有新版 %s（%s）：到那台主機執行 `%s`（官方升級指令，這裡不代裝）；跑著的 grok bot 要重啟才會換版", latest, s.behindInUse("%s 磁碟上是 %s"), GrokUpdateCommand)
	}
	if s.Kind == "agy" {
		return fmt.Sprintf("agy 上游有新版 %s（%s）：到設定頁「更新檢查」按更新（官方 manifest＋sha512 驗證，不跑 install.sh）；跑著的 agy bot 不會被打斷，重啟才會換版", latest, s.behindInUse("%s 磁碟上是 %s"))
	}
	if s.Kind == muse.Kind {
		return fmt.Sprintf("muse 上游有新版 %s（%s）：由 AG Man 安裝（`%s`，下載約 450 MB）；跑著的 muse bot 不會自己換版，裝好後重啟才換", latest, s.behindInUse("%s 磁碟上是 %s"), muse.InstallCommand)
	}
	if s.Kind != "claude" {
		return fmt.Sprintf("%s 上游有新版 %s（%s）：需先安裝，裝好才會出現「重啟套用」", s.Kind, latest, s.behindInUse("%s 磁碟上是 %s"))
	}
	target := latest
	if s.TargetVersion != nil {
		target = *s.TargetVersion
	}
	var hosts []string
	for _, h := range s.Hosts {
		if !h.InUse {
			continue
		}
		installed := "讀取失敗"
		if h.InstalledVersion != nil {
			installed = *h.InstalledVersion
		} else if h.Error != nil {
			installed = *h.Error
		}
		hosts = append(hosts, fmt.Sprintf("%s：%s → %s", h.Host, installed, target))
	}
	return fmt.Sprintf("claude 需安裝 %s（%s）：需安裝到共同版本，裝到每台都相同後才會出現「重啟套用」。指令：`claude install %s`", target, strings.Join(hosts, "；"), target)
}

func ErrorText(s Status) string {
	from := "GitHub releases"
	if s.Kind == "claude" {
		from = "npm registry"
	} else if s.Kind == "grok" {
		from = "x.ai 的 grok 發佈位置"
	} else if s.Kind == "agy" {
		from = "agy 官方 manifest"
	} else if s.Kind == muse.Kind {
		from = "muse-stable channel"
	}
	why := "未知原因"
	if s.Error != nil {
		why = *s.Error
	}
	return fmt.Sprintf("查 %s 上游最新版失敗（%s）：%s", s.Kind, from, why)
}

func ItemJSON(s Status) map[string]any {
	out := map[string]any{}
	if raw, err := json.Marshal(s); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	out["text"] = nil
	if s.HasUpdate {
		out["text"] = NoticeText(s)
	} else if s.Error != nil {
		out["text"] = ErrorText(s)
	}
	return out
}
