package expertcluster

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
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

func (d *Deps) running(ctx context.Context, bot db.Bot, run *db.Run) db.Bot {
	bot.Model = rq.RunningModel(ctx, d.Store, bot)
	if run != nil && run.RuntimeEffort != nil {
		bot.Effort = run.RuntimeEffort
	}
	return bot
}

func (d *Deps) AgyClaudeFallback(ctx context.Context, targetID string) (*ClaudeFallback, error) {
	if err := d.ready(); err != nil {
		return nil, err
	}
	var out *ClaudeFallback
	var target *db.Bot
	var host, family, effort string
	var runs map[string]db.Run
	var bots []db.Bot
	err := d.read(func(q db.CoreConn) error {
		var err error
		if target, err = db.Fetch[db.Bot](ctx, q, targetID); err != nil || target == nil || target.DeletedAt != nil {
			target = nil
			return err
		}
		project, err := db.Fetch[db.Project](ctx, q, target.ProjectID)
		if err != nil || project == nil {
			target = nil
			return err
		}
		host = project.Host
		if runs, err = rq.ActiveRunsByBot(ctx, q); err != nil {
			return err
		}
		bots, err = liveBots(ctx, q)
		return err
	})
	if err != nil || target == nil {
		return nil, err
	}
	runOf := func(id string) *db.Run {
		if r, ok := runs[id]; ok {
			return &r
		}
		return nil
	}
	var ok bool
	if family, effort, ok = AgyClaudeFamily(d.running(ctx, *target, runOf(target.ID))); !ok {
		return nil, nil
	}
	rules, safety := d.rules(ctx), d.Safety.snapshot()
	if v := d.judge(ctx, judgeInput{host: host, bot: *target, run: runOf(target.ID)}, rules, safety); pickrules.ReasonOf(v.drop) != pickrules.BlockQuota {
		return nil, nil
	}
	claude := map[string]verdict{}
	for _, b := range bots {
		if b.ID != target.ID && b.ProjectID == target.ProjectID && b.Kind == "claude" {
			claude[b.ID] = d.judge(ctx, judgeInput{host: host, bot: b, run: runOf(b.ID)}, rules, safety)
		}
	}
	err = d.read(func(q db.CoreConn) error {
		var idle, active []string
		for _, b := range bots {
			run := runOf(b.ID)
			if b.ID == target.ID || b.ProjectID != target.ProjectID || b.Kind != "claude" || b.ParentBotID != nil || b.ManagerUse == 0 || run == nil {
				continue
			}
			now := d.running(ctx, b, run)
			if claudeFamilyOf(now) != family || (effort != "" && strings.ToLower(deref(now.Effort)) != effort) {
				continue
			}
			v := claude[b.ID]
			if v.drop != "" || !strings.HasSuffix("/"+v.key, "/claude") {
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
