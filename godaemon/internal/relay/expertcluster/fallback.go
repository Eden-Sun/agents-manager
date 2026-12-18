package expertcluster

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type ClaudeFallback struct {
	To     string
	Reason string
}

var (
	agyClaudeRe    = regexp.MustCompile(`^claude-(sonnet|opus)-\d+(?:-\d+)*(?:-(low|medium|high|xhigh))?$`)
	claudeFamilyRe = regexp.MustCompile(`^(?:claude-)?(sonnet|opus)(?:$|[-\[])`)
)

func AgyClaudeFamily(bot db.Bot) (family, effort string, ok bool) {
	if bot.Kind != "agy" || bot.Model == nil {
		return "", "", false
	}
	m := agyClaudeRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(*bot.Model)))
	if m == nil {
		return "", "", false
	}
	effort = m[2]
	if effort == "" {
		effort = strings.ToLower(deref(bot.Effort))
	}
	return m[1], effort, true
}

func claudeFamilyOf(bot db.Bot) string {
	if bot.Model == nil {
		return ""
	}
	m := claudeFamilyRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(*bot.Model)))
	if m == nil {
		return ""
	}
	return m[1]
}

func (d *Deps) blocked(host string, b db.Bot, run *db.Run) (key string, blocked bool) {
	key = qm.QuotaKey(host, qm.QuotaBaseForHost(d.Identities, host, b.Kind, rq.IdentityForRun(b, run)))
	quota, ok := d.Quotas.Get(key)
	if !ok {
		return key, false
	}
	now := d.now()
	view := qm.PoolView(b.Kind, b.Model, &quota)
	return key, (!d.FiveHour.NoFiveHour(key) && view.Exhausted(qm.FiveHour, now)) || view.Exhausted(qm.SevenDay, now)
}

func (d *Deps) AgyClaudeFallback(ctx context.Context, targetID string) (*ClaudeFallback, error) {
	if err := d.ready(); err != nil {
		return nil, err
	}
	var out *ClaudeFallback
	err := d.read(func(q db.CoreConn) error {
		target, err := db.Fetch[db.Bot](ctx, q, targetID)
		if err != nil || target == nil || target.DeletedAt != nil {
			return err
		}
		family, effort, ok := AgyClaudeFamily(*target)
		if !ok {
			return nil
		}
		project, err := db.Fetch[db.Project](ctx, q, target.ProjectID)
		if err != nil || project == nil {
			return err
		}
		runs, err := rq.ActiveRunsByBot(ctx, q)
		if err != nil {
			return err
		}
		runOf := func(id string) *db.Run {
			if r, ok := runs[id]; ok {
				return &r
			}
			return nil
		}
		if _, exhausted := d.blocked(project.Host, *target, runOf(target.ID)); !exhausted {
			return nil
		}
		bots, err := liveBots(ctx, q)
		if err != nil {
			return err
		}
		var idle, active []string
		for _, b := range bots {
			run := runOf(b.ID)
			if b.ID == target.ID || b.ProjectID != target.ProjectID || b.Kind != "claude" || b.ParentBotID != nil || b.ManagerUse == 0 || run == nil {
				continue
			}
			if claudeFamilyOf(b) != family || (effort != "" && strings.ToLower(deref(b.Effort)) != effort) {
				continue
			}
			key, blocked := d.blocked(project.Host, b, run)
			if blocked || !strings.HasSuffix("/"+key, "/claude") {
				continue
			}
			if run.State == "running" && run.AgentStatus == "idle" {
				var busy int64
				if _, err := scanRow(ctx, q, sqlMemberBusy, []any{b.ID}, &busy); err != nil {
					return err
				}
				if busy == 0 {
					idle = append(idle, b.ID)
					continue
				}
			}
			active = append(active, b.ID)
		}
		slices.Sort(idle)
		slices.Sort(active)
		want := family
		if effort != "" {
			want += "/" + effort
		}
		switch {
		case len(idle) > 0:
			out = &ClaudeFallback{To: idle[0], Reason: fmt.Sprintf("agy Claude quota exhausted for %s; redirected to idle cc0 claude %s bot", target.Name, want)}
		case len(active) > 0:
			out = &ClaudeFallback{To: active[0], Reason: fmt.Sprintf("agy Claude quota exhausted for %s; no idle cc0 claude %s bot, queued for a running one", target.Name, want)}
		default:
			out = &ClaudeFallback{Reason: fmt.Sprintf("agy Claude quota exhausted for %s, but this project has no running cc0 claude %s bot to fall back to; left on %s", target.Name, want, target.Name)}
		}
		return nil
	})
	return out, err
}
