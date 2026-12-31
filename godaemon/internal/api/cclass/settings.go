package cclass

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func init() {
	routeGet("/api/settings/meeting", deps.UserOnly, getMeetingSettings)
	routeWrite(http.MethodPut, "/api/settings/meeting", deps.UserOnly, putMeetingSettings)
	routeGet("/api/settings/time-zone", deps.UserAndBot, getTimeZone)
	routeWrite(http.MethodPut, "/api/settings/time-zone", deps.UserOnly, putTimeZone)
	routeGet("/api/settings/auto-update", deps.UserOnly, getAutoUpdate)
	routeWrite(http.MethodPut, "/api/settings/auto-update", deps.UserOnly, putAutoUpdate)
	routeGet("/api/settings/turbo", deps.UserOnly, getTurbo)
	routeWrite(http.MethodPut, "/api/settings/turbo", deps.UserOnly, putTurbo)
	routeGet("/api/settings/dangerous-rm", deps.UserOnly, getDangerousRm)
	routeWrite(http.MethodPut, "/api/settings/dangerous-rm", deps.UserOnly, putDangerousRm)
	routeGet("/api/settings/external-access", deps.UserOnly, getExternalAccess)
	routeWrite(http.MethodPut, "/api/settings/external-access", deps.UserOnly, putExternalAccess)
}

func utcOffsetLabel(name string, now time.Time) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || name == "Local" {
		return "", false
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return "", false
	}
	_, secs := now.In(loc).Zone()
	sign := "+"
	if secs < 0 {
		sign, secs = "-", -secs
	}
	h, m := secs/3600, (secs%3600)/60
	if m == 0 {
		return sign + strconv.Itoa(h), true
	}
	return fmt.Sprintf("%s%d:%02d", sign, h, m), true
}

func validTimeZone(name string) bool {
	_, ok := utcOffsetLabel(name, time.Unix(0, 0))
	return ok
}

func timeZoneBody(tz string, now time.Time) map[string]any {
	offset, _ := utcOffsetLabel(tz, now)
	return map[string]any{"time_zone": tz, "utc_offset": offset}
}

func readConfig(ctx context.Context, rt *Runtime) (config.Config, error) {
	if rt.Config == nil {
		return config.Config{}, notWired("config")
	}
	cfg, err := rt.Config.Fresh(ctx)
	if err != nil {
		return config.Config{}, up(err)
	}
	return cfg, nil
}

func updateConfig(ctx context.Context, rt *Runtime, edit func(*config.Config) error) error {
	if rt.Config == nil {
		return notWired("config")
	}
	if err := rt.Config.Update(ctx, edit); err != nil {
		return cfgErr(err)
	}
	return nil
}

func getTimeZone(ctx context.Context, q request) (any, error) {
	cfg, err := readConfig(ctx, q.rt)
	if err != nil {
		return nil, err
	}
	return timeZoneBody(cfg.Agents.TimeZone(), q.rt.now()), nil
}

func putTimeZone(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var input any
	if err := axumjson.Body(q.Request, &input); err != nil {
		return nil, err
	}
	tz := ""
	if obj, ok := input.(map[string]any); ok {
		if s, ok := obj["time_zone"].(string); ok {
			tz = strings.TrimSpace(s)
		}
	}
	if !validTimeZone(tz) {
		return nil, badValue(map[string]any{"error": "bad_time_zone"})
	}
	if err := updateConfig(ctx, q.rt, func(cfg *config.Config) error {
		cfg.Agents.UserTimeZone = &tz
		return nil
	}); err != nil {
		return nil, err
	}
	return getTimeZone(ctx, q)
}

func getMeetingSettings(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	cfg, err := readConfig(ctx, q.rt)
	if err != nil {
		return nil, err
	}
	project := cfg.Meeting.Project
	if live, err := liveProject(ctx, q.rt, project); err != nil {
		return nil, err
	} else if !live {
		project = ""
	}
	return map[string]any{"meeting": map[string]any{"name": cfg.Meeting.Name, "project": project, "output_gain_db": cfg.Meeting.OutputGainDB, "roles": cfg.Meeting.Roles, "lead_minutes": cfg.Meeting.LeadMinutes, "auto_join_new": cfg.Meeting.AutoJoinNew}}, nil
}

func liveProject(ctx context.Context, rt *Runtime, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	var p *db.Project
	err := rt.Store.Read(func(c db.CoreConn) error {
		var err error
		p, err = db.ProjectByID(ctx, c, id)
		return err
	})
	if err != nil {
		return false, up(err)
	}
	return p != nil && p.DeletedAt == nil, nil
}

func putMeetingSettings(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var input struct {
		Meeting *struct {
			Name         *string                  `json:"name"`
			Project      *string                  `json:"project"`
			OutputGainDB *int                     `json:"output_gain_db"`
			Roles        *[]config.MeetingRoleCfg `json:"roles"`
			Lead         *int                     `json:"lead_minutes"`
			AutoJoinNew  *bool                    `json:"auto_join_new"`
		} `json:"meeting"`
	}
	if err := axumjson.Body(q.Request, &input); err != nil {
		return nil, err
	}
	var name, project *string
	var gainDB *int
	var roles *[]config.MeetingRoleCfg
	var lead *int
	var autoJoinNew *bool
	if input.Meeting != nil {
		autoJoinNew = input.Meeting.AutoJoinNew
		name, project, gainDB, roles, lead = input.Meeting.Name, input.Meeting.Project, input.Meeting.OutputGainDB, input.Meeting.Roles, input.Meeting.Lead
	}
	if name != nil {
		plain := strings.TrimSpace(*name)
		name = &plain
	}
	if gainDB != nil && !config.ValidMeetingGainDB(*gainDB) {
		return nil, badValue(map[string]any{"error": "bad_meeting_gain", "message": "說話音量只能選原音、+3 dB 或 +6 dB"})
	}
	if lead != nil && !config.ValidMeetingLeadMinutes(*lead) {
		return nil, badValue(map[string]any{"error": "bad_meeting_lead_minutes", "message": "提前加入的分鐘數要在 1 到 15 之間"})
	}
	if (name == nil && project == nil && gainDB == nil && roles == nil && lead == nil && autoJoinNew == nil) || (name != nil && !config.ValidMeetingName(*name)) {
		return nil, badValue(map[string]any{"error": "bad_meeting_name", "message": "名字要 1 到 20 個字，不能有換行、@ 或雙引號"})
	}
	var nextRoles []config.MeetingRoleCfg
	if roles != nil {
		if len(*roles) != 2 {
			return nil, badValue(map[string]any{"error": "bad_meeting_roles", "message": "需要設定兩個角色"})
		}
		var roleA, roleB *config.MeetingRoleCfg
		for _, r := range *roles {
			r.Name = strings.TrimSpace(r.Name)
			r.Style = strings.TrimSpace(r.Style)
			if !config.ValidMeetingName(r.Name) {
				return nil, badValue(map[string]any{"error": "bad_meeting_name", "message": "名字要 1 到 20 個字，不能有換行、@ 或雙引號"})
			}
			if !config.ValidMeetingStyle(r.Style) {
				return nil, badValue(map[string]any{"error": "bad_meeting_style", "message": "聲音與說法最多 60 個字，不能有換行或引號"})
			}
			copyR := r
			switch r.ID {
			case config.MeetingRoleA:
				if roleA != nil {
					return nil, badValue(map[string]any{"error": "bad_meeting_roles", "message": "角色代號重複"})
				}
				roleA = &copyR
			case config.MeetingRoleB:
				if roleB != nil {
					return nil, badValue(map[string]any{"error": "bad_meeting_roles", "message": "角色代號重複"})
				}
				roleB = &copyR
			default:
				return nil, badValue(map[string]any{"error": "bad_meeting_roles", "message": "不認識的角色代號"})
			}
		}
		if roleA == nil || roleB == nil {
			return nil, badValue(map[string]any{"error": "bad_meeting_roles", "message": "需要設定兩個角色"})
		}
		if roleA.Name == roleB.Name {
			return nil, badValue(map[string]any{"error": "bad_meeting_name", "message": "兩個角色的名字不能相同"})
		}
		nextRoles = []config.MeetingRoleCfg{*roleA, *roleB}
	}
	if project != nil {
		id := strings.TrimSpace(*project)
		project = &id
		if live, err := liveProject(ctx, q.rt, id); err != nil {
			return nil, err
		} else if id != "" && !live {
			return nil, badValue(map[string]any{"error": "unknown_meeting_project", "message": "找不到這個專案，可能已經刪除，請重新選擇"})
		}
	}
	var dupErr error
	if err := updateConfig(ctx, q.rt, func(cfg *config.Config) error {
		cur := cfg.Meeting.Roles
		if len(cur) != 2 {
			cur = config.DefaultMeetingRoles()
		}
		if lead != nil {
			cfg.Meeting.LeadMinutes = *lead
		}
		if autoJoinNew != nil {
			cfg.Meeting.AutoJoinNew = *autoJoinNew
		}
		if nextRoles != nil {
			oldA := cur[0].Name
			cfg.Meeting.Roles = nextRoles
			cfg.Meeting.Name = nextRoles[0].Name
			if oldA != nextRoles[0].Name {
				cfg.Meeting.NameSounds = nil
			}
		} else if name != nil {
			if *name == cur[1].Name {
				dupErr = badValue(map[string]any{"error": "bad_meeting_name", "message": "兩個角色的名字不能相同"})
				return nil
			}
			if cur[0].Name != *name {
				cur[0].Name = *name
				cfg.Meeting.Roles = cur
				cfg.Meeting.Name = *name
				cfg.Meeting.NameSounds = nil
			}
		}
		if project != nil {
			cfg.Meeting.Project = *project
		}
		if gainDB != nil {
			cfg.Meeting.OutputGainDB = *gainDB
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if dupErr != nil {
		return nil, dupErr
	}
	if project != nil || lead != nil {
		q.rt.emit("project_changed", map[string]any{"reason": "meeting"})
	}
	return getMeetingSettings(ctx, q)
}

var autoUpdateKinds = []string{"claude", "codex", "agy", "grok"}

type autoUpdateSettings struct {
	Claude bool `json:"claude"`
	Codex  bool `json:"codex"`
	Agy    bool `json:"agy"`
	Grok   bool `json:"grok"`
}

type autoUpdateChange struct {
	_      struct{} `serde:"PutAutoUpdateSettings"`
	Claude *bool    `json:"claude"`
	Codex  *bool    `json:"codex"`
	Agy    *bool    `json:"agy"`
	Grok   *bool    `json:"grok"`
}

func isAuto(cfg config.Config, kind string) bool {
	for _, k := range cfg.Updates.Auto {
		if k == kind {
			return true
		}
	}
	return false
}

func getAutoUpdate(ctx context.Context, q request) (any, error) {
	cfg, err := readConfig(ctx, q.rt)
	if err != nil {
		return nil, err
	}
	return autoUpdateSettings{
		Claude: isAuto(cfg, "claude"),
		Codex:  isAuto(cfg, "codex"),
		Agy:    isAuto(cfg, "agy"),
		Grok:   isAuto(cfg, "grok"),
	}, nil
}

func putAutoUpdate(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var input autoUpdateChange
	if err := axumjson.Body(q.Request, &input); err != nil {
		return nil, err
	}
	if err := updateConfig(ctx, q.rt, func(cfg *config.Config) error {
		cfg.Updates.Auto = applyAutoUpdate(cfg.Updates.Auto, input)
		return nil
	}); err != nil {
		return nil, err
	}
	return getAutoUpdate(ctx, q)
}

func applyAutoUpdate(current []string, in autoUpdateChange) []string {
	set := map[string]bool{}
	for _, k := range current {
		set[k] = true
	}
	for k, opt := range map[string]*bool{"claude": in.Claude, "codex": in.Codex, "agy": in.Agy, "grok": in.Grok} {
		if opt != nil {
			set[k] = *opt
		}
	}
	out := []string{}
	for _, k := range autoUpdateKinds {
		if set[k] {
			out = append(out, k)
		}
	}
	return out
}

type dangerousRmChange struct {
	_           struct{} `serde:"PutDangerousRmSettings"`
	AutoApprove *bool    `json:"auto_approve"`
}

func getDangerousRm(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	cfg, err := readConfig(ctx, q.rt)
	if err != nil {
		return nil, err
	}
	return map[string]any{"auto_approve": cfg.Claude.AutoApproveDangerousRm}, nil
}

func putDangerousRm(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var input dangerousRmChange
	if err := axumjson.Body(q.Request, &input); err != nil {
		return nil, err
	}
	if err := updateConfig(ctx, q.rt, func(cfg *config.Config) error {
		if input.AutoApprove != nil {
			cfg.Claude.AutoApproveDangerousRm = *input.AutoApprove
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return getDangerousRm(ctx, q)
}

func external(rt *Runtime) (ExternalAccess, error) {
	if rt.External == nil {
		return nil, notWired("external_access")
	}
	return rt.External, nil
}

func externalSettings(ctx context.Context, ea ExternalAccess) ExternalSettings {
	s := ea.Settings(ctx)
	if s.URLs == nil {
		s.URLs = []string{}
	}
	return s
}

func getExternalAccess(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	ea, err := external(q.rt)
	if err != nil {
		return nil, err
	}
	unlock, err := ea.Lock(ctx)
	if err != nil {
		return nil, up(err)
	}
	defer unlock()
	return externalSettings(ctx, ea), nil
}

type externalChange struct {
	_       struct{} `serde:"SettingsChange"`
	Enabled bool     `json:"enabled"`
}

func putExternalAccess(ctx context.Context, q request) (any, error) {
	if err := q.userOnly(); err != nil {
		return nil, err
	}
	var change externalChange
	if err := axumjson.Body(q.Request, &change); err != nil {
		return nil, err
	}
	ea, err := external(q.rt)
	if err != nil {
		return nil, err
	}
	unlock, err := ea.Lock(ctx)
	if err != nil {
		return nil, up(err)
	}
	defer unlock()
	var result error
	switch {
	case !change.Enabled:
		result = ea.Disable(ctx)
	case ea.AllowLAN():
	case access.IsExternal(q.Request):
		return response{status: http.StatusForbidden}, nil
	default:
		result = ea.Enable(ctx)
	}
	s := externalSettings(ctx, ea)
	if result != nil {
		return response{status: http.StatusConflict, body: map[string]any{
			"enabled": s.Enabled, "available": s.Available, "urls": s.URLs,
			"error": "external_access_failed", "message": result.Error(),
		}}, nil
	}
	return s, nil
}
