package peers

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kidscache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type candidate struct {
	denials         []string
	bot             db.Bot
	eligible        bool
	reasons         []string
	score           int64
	rankTier        uint32
	specialistMatch bool
	direct          *bool
	forkHint        bool
	quotaKey        string
	runModel        *string
	status          string
}

const quotaDenial = "額度用盡"

func (c *candidate) deny(reason string) {
	c.eligible = false
	c.reasons = append(c.reasons, reason)
	c.denials = append(c.denials, reason)
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func modelCostRank(model *string) uint32 {
	if model == nil {
		return 99
	}
	m := asciiLower(*model)
	switch {
	case strings.Contains(m, "haiku"):
		return 1
	case strings.Contains(m, "sonnet"):
		return 2
	case strings.Contains(m, "terra") || strings.Contains(m, "opus"):
		return 3
	}
	return 99
}

func (d *Deps) candidates(ctx context.Context, v view, forTrack string) (any, *apierr.Error) {
	var coordinator any
	if v.isSpecialist {
		coordinator = v.caller.ID
	}
	holder, err := queryOne[string](ctx, d.Store, sqlActiveTrackHolder, forTrack, v.project.ID, coordinator, coordinator, coordinator)
	if err != nil {
		return nil, apierr.Upstream(err)
	}
	lastTurns, err := read(d.Store, func(q db.CoreConn) (map[string]cacheclock.LastTurn, error) { return cacheclock.LastTurnsByBot(ctx, q) })
	if err != nil {
		lastTurns = nil
	}
	now := d.Clock.Now().UTC()
	var bots []db.Bot
	var runs []*db.Run
	for _, bot := range v.bots {
		isSpecialist := roleIs(bot, "specialist")
		if bot.ProjectID != v.project.ID || (!isSpecialist && !roleIs(bot, "executor")) {
			continue
		}
		if isSpecialist && (bot.Track == nil || *bot.Track != forTrack) {
			continue
		}
		if v.caller != nil && v.caller.ID == bot.ID && roleIs(*v.caller, "specialist") {
			continue
		}
		run, err := d.activeRun(ctx, bot.ID)
		if err != nil {
			return nil, apierr.Upstream(err)
		}
		bots, runs = append(bots, bot), append(runs, run)
	}
	seen := d.liveStatuses(ctx, v.project.Host, runs)
	var found []*candidate
	for i, bot := range bots {
		found = append(found, d.candidate(ctx, v, bot, runs[i], seen[i], forTrack, holder, lastTurns, now))
	}
	sort.SliceStable(found, func(i, j int) bool {
		a, b := found[i], found[j]
		switch {
		case a.eligible != b.eligible:
			return a.eligible
		case a.specialistMatch != b.specialistMatch:
			return a.specialistMatch
		case a.score != b.score:
			return a.score > b.score
		case a.rankTier != b.rankTier:
			return a.rankTier < b.rankTier
		}
		return a.bot.ID < b.bot.ID
	})
	d.recordPick(ctx, v, forTrack, found)
	var fork any
	for _, c := range found {
		if !c.forkHint {
			continue
		}
		if sid, err := queryOne[string](ctx, d.Store, sqlLatestNativeSessionID, c.bot.ID); err == nil && sid != nil {
			fork = map[string]any{"source_bot_id": c.bot.ID, "name": c.bot.Name, "kind": c.bot.Kind}
			break
		}
	}
	list := make([]any, len(found))
	for i, c := range found {
		list[i] = c.json()
	}
	out := map[string]any{"project_id": v.project.ID, "candidates": list, "fork_suggestion": fork}
	if v.acting {
		out["acting_deputy"] = true
	}
	return out, nil
}

func (d *Deps) candidate(ctx context.Context, v view, bot db.Bot, run *db.Run, seen liveSeen, forTrack string, holder *string, lastTurns map[string]cacheclock.LastTurn, now time.Time) *candidate {
	status := "unknown"
	if run != nil {
		status = run.AgentStatus
	}
	if seen.ok {
		status = seen.status
	}
	c := &candidate{bot: bot, eligible: true, reasons: []string{}, rankTier: modelCostRank(bot.Model), specialistMatch: roleIs(bot, "specialist")}
	if kinds.IsAPI(bot.Kind) {
		c.deny(apiNotDispatchable)
	}
	if bot.ManagerUse == 0 {
		c.deny("使用者已停用")
	}
	host, err := read(d.Store, func(q db.CoreConn) (string, error) { return db.BotHost(ctx, q, bot.ID) })
	if err != nil {
		host = v.project.Host
	}
	if host != v.project.Host {
		c.deny("跨主機")
	}
	if run == nil || run.State != "running" {
		c.deny("未執行")
	}
	if status == "blocked" {
		c.deny("已阻塞")
	}

	base := quota.QuotaBaseForHost(d.Identities, v.project.Host, bot.Kind, rq.IdentityForRun(bot, run))
	key := quota.QuotaKey(v.project.Host, base)
	c.quotaKey, c.status, c.runModel = key, status, rq.ModelOfRun(bot, run)
	if q, ok := d.Quotas.Get(key); !ok {
		c.reasons = append(c.reasons, "額度未知")
	} else if !d.Quotas.NoFiveHour(key) {
		if q.FiveHour == nil {
			c.reasons = append(c.reasons, "額度未知")
		} else if q.FiveHour.UsedPct >= 85.0 {
			c.deny(quotaDenial)
		}
	}

	if holder != nil && *holder != bot.ID {
		name, err := queryOne[string](ctx, d.Store, sqlBotName, *holder)
		if err != nil || name == nil {
			name = holder
		}
		c.deny("track 已由 " + *name + " 進行中")
	}

	if v.isSpecialist {
		if !c.specialistMatch {
			_, ok := v.direct[bot.ID]
			c.direct = &ok
		}
		if c.direct == nil || !*c.direct {
			c.deny("需經管理者")
		}
	}

	if c.specialistMatch {
		c.reasons = append(c.reasons, "專家（同 track）")
	}

	last, err := queryOne[sql.NullString](ctx, d.Store, sqlLastRequestTrack, bot.ID)
	sameTrack := err == nil && last != nil && last.Valid && last.String == forTrack
	if sameTrack {
		c.score += 1000
		c.reasons = append(c.reasons, "同 track")
	}
	if status == "idle" || status == "done" {
		c.score += 100
		c.reasons = append(c.reasons, "閒著")
	}
	if d.cacheWarm(bot, run, status, lastTurns, now) {
		c.score += 10
		c.reasons = append(c.reasons, "cache 熱")
	}
	busy := status != "idle" && status != "done" && status != "unknown"
	c.forkHint = bot.Kind == "codex" && sameTrack && busy
	return c
}

func (d *Deps) cacheWarm(bot db.Bot, run *db.Run, status string, lastTurns map[string]cacheclock.LastTurn, now time.Time) bool {
	switch bot.Kind {
	case "claude", "codex":
		if d.CacheClock == nil || run == nil {
			return false
		}
		last, ok := lastTurns[bot.ID]
		var lp *cacheclock.LastTurn
		if ok {
			lp = &last
		}
		return kidscache.Warm(d.CacheClock, run, bot.Kind, status, lp, now)
	}
	return false
}

func (c *candidate) json() map[string]any {
	out := map[string]any{
		"id": c.bot.ID, "name": c.bot.Name, "role": c.bot.Role, "model": c.bot.Model,
		"eligible": c.eligible, "score": c.score, "reasons": c.reasons,
	}
	if roleIs(c.bot, "executor") {
		out["tier"] = expertcluster.TierOf(c.bot.Kind, c.bot.Model)
	}
	if c.direct != nil {
		out["dispatch"] = dispatchLabel(*c.direct)
	}
	return out
}
