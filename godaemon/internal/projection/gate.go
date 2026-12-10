package projection

import (
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	MaxRemovedBots     = 1
	MaxRemovedProjects = 3
	MaxRemovedRatio    = 0.30
	AllowBulkEnv       = "AM_ALLOW_BULK_DELETE"
	RemovalWindowSecs  = 60
)

type Owned interface {
	Owns(b db.Bot) bool
}

type NothingOwned struct{}

func (NothingOwned) Owns(db.Bot) bool { return false }

type Deleting struct {
	Projects map[string]bool
	Bots     map[string]bool
}

func bulkDeleteAllowed(value string, set bool) bool {
	return set && value == "1"
}

func tooMany(gone, total, maxRemoved int) bool {
	return gone > maxRemoved || (gone > 1 && float64(gone) > float64(total)*MaxRemovedRatio)
}

func someNames(names []string) string {
	head := names
	if len(head) > 5 {
		head = head[:5]
	}
	joined := strings.Join(head, "、")
	if len(names) > len(head) {
		return joined + "…"
	}
	return joined
}

func refusalWithGuidance(refused *ProjectionRefused) *ProjectionRefused {
	var hint string
	switch {
	case len(refused.SupervisorChildren) > 0:
		hint = "補回 supervisor child 的設定列或先由人工確認處理；AM_ALLOW_BULK_DELETE 不會放行 supervisor child."
	case refused.BotLimitExceeded:
		hint = "本次 bot 軟刪數超過隱式投影上限；請把漏掉的 bot 補回 config.toml 後重啟。確定要刪，就先補回 config.toml 再用網頁或 API 的刪除 bot（自帶授權，不經這道閘）；AM_ALLOW_BULK_DELETE 不會放行 bot 刪除."
	default:
		hint = fmt.Sprintf("確認過真的要刪，就帶 %s=1 重啟 daemon（只放行啟動時那一次投影，之後的重投照樣擋）。", AllowBulkEnv)
	}
	out := *refused
	out.Detail = fmt.Sprintf("拒絕投影 config.toml：%s。這通常是 daemon 開錯資料目錄或 config.toml 被外部改寫；先確認 --config 與資料目錄（見 startup.rs）。%s", refused.Detail, hint)
	return &out
}

func liveIDs(cfg config.Config) (map[string]bool, map[string]bool) {
	projects, bots := map[string]bool{}, map[string]bool{}
	for _, p := range cfg.Projects {
		if p.ID != nil {
			projects[*p.ID] = true
		}
		for _, b := range p.Bots {
			if b.ID != nil {
				bots[*b.ID] = true
			}
		}
	}
	return projects, bots
}

func removals(dbBots []db.Bot, dbProjects []db.Project, liveProjects, liveBots map[string]bool, allow *Deleting) ([]string, []string) {
	var bots, projects []string
	for _, b := range dbBots {
		if !liveBots[b.ID] && !(allow != nil && allow.Bots[b.ID]) {
			bots = append(bots, b.Name)
		}
	}
	for _, p := range dbProjects {
		if !liveProjects[p.ID] && !(allow != nil && allow.Projects[p.ID]) {
			projects = append(projects, p.Label)
		}
	}
	return bots, projects
}

func bulkRemovalCheck(dbBots []db.Bot, dbProjects []db.Project, liveProjects, liveBots map[string]bool, owned Owned, recentlyRemoved int) *ProjectionRefused {
	goneBots, goneProjects := removals(dbBots, dbProjects, liveProjects, liveBots, nil)
	var children []string
	for _, b := range dbBots {
		if !liveBots[b.ID] && owned.Owns(b) {
			children = append(children, b.Name)
		}
	}
	if len(goneBots) == 0 && len(goneProjects) == 0 {
		return nil
	}
	emptyConfig := len(liveProjects) == 0
	botsInWindow := 0
	if len(goneBots) > 0 {
		botsInWindow = len(goneBots) + recentlyRemoved
	}
	botLimitExceeded := botsInWindow > MaxRemovedBots
	bulk := tooMany(botsInWindow, len(dbBots)+recentlyRemoved, MaxRemovedBots) || tooMany(len(goneProjects), len(dbProjects), MaxRemovedProjects)
	if !emptyConfig && !bulk && len(children) == 0 {
		return nil
	}
	var why string
	switch {
	case len(children) > 0:
		why = "config.toml 遺漏 AGM 的 bot"
	case emptyConfig:
		why = "config.toml 沒有任何專案"
	case recentlyRemoved > 0 && len(goneBots) <= MaxRemovedBots:
		why = "前 60 秒內已經軟刪過 bot，這次又要再刪"
	default:
		why = "一次少掉太多列"
	}
	return &ProjectionRefused{
		Detail: fmt.Sprintf("%s，但 DB 裡有 %d 顆 bot／%d 個專案：會軟刪 %d 顆 bot（%s）與 %d 個專案（%s）；前 %d 秒內已軟刪 %d 顆；AGM 的 bot：%s",
			why, len(dbBots), len(dbProjects), len(goneBots), someNames(goneBots), len(goneProjects), someNames(goneProjects), RemovalWindowSecs, recentlyRemoved, someNames(children)),
		Bots:               goneBots,
		Projects:           goneProjects,
		SupervisorChildren: children,
		BotLimitExceeded:   botLimitExceeded,
	}
}
