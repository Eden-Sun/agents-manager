package aiapi

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func museSettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	return rt.museSettings(r.Context())
}

func (rt *Runtime) museSettings(ctx context.Context) (map[string]any, error) {
	cfg, err := rt.fresh(ctx)
	if err != nil {
		return nil, err
	}
	m := cfg.MuseAPI
	problem := rt.keyProblem(ctx, m.KeyFile)
	due, _, atText := muse.AutoStopDue(m.ToPort(), rt.Now())
	since, _ := muse.ParseStopAt(m.CountSince)
	spentMicrousd, usage := rt.museSpent(ctx, since)
	var countSince any
	if m.CountSince != "" {
		countSince = m.CountSince
	}
	return map[string]any{
		"enabled":         m.Enabled,
		"key_file":        m.KeyFile,
		"key_present":     problem == nil,
		"key_error":       problem,
		"auto_stop":       m.AutoStop,
		"stop_at":         atText,
		"auto_stop_due":   due,
		"default_stop_at": ports.MuseAPIStopAtDefault,
		"count_since":     countSince,
		"hide_quota_chip": m.HideQuotaChip,
		"spent_microusd":  spentMicrousd,
		"usage_tokens": map[string]any{
			"input":        usage.Input,
			"cache_read":   usage.CacheRead,
			"cache_create": usage.CacheCreation,
			"output":       usage.Output,
		},
	}, nil
}

type museBody struct {
	_             struct{} `serde:"PutMuseSettings"`
	Enabled       *bool    `json:"enabled" serde:"default"`
	KeyFile       *string  `json:"key_file" serde:"default"`
	AutoStop      *bool    `json:"auto_stop" serde:"default"`
	StopAt        *string  `json:"stop_at" serde:"default"`
	ResetCount    *bool    `json:"reset_count" serde:"default"`
	HideQuotaChip *bool    `json:"hide_quota_chip" serde:"default"`
}

func (b museBody) problem() string {
	if b.KeyFile != nil {
		p := strings.TrimSpace(*b.KeyFile)
		if p == "" || len(p) > 512 || strings.ContainsFunc(p, unicode.IsControl) || !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
			return "invalid_key_file"
		}
	}
	if b.StopAt != nil {
		s := strings.TrimSpace(*b.StopAt)
		if s != "" {
			if _, ok := muse.ParseStopAt(s); !ok {
				return "invalid_stop_at"
			}
		}
	}
	return ""
}

func (b museBody) apply(m *config.MuseAPICfg, now time.Time) {
	if b.Enabled != nil {
		m.Enabled = *b.Enabled
	}
	if b.KeyFile != nil {
		m.KeyFile = strings.TrimSpace(*b.KeyFile)
	}
	if b.AutoStop != nil {
		m.AutoStop = *b.AutoStop
	}
	if b.StopAt != nil {
		s := strings.TrimSpace(*b.StopAt)
		if s == "" {
			m.StopAt = ports.MuseAPIStopAtDefault
		} else if parsed, ok := muse.ParseStopAt(s); ok {
			m.StopAt = parsed.Format(time.RFC3339)
		}
	}
	if b.ResetCount != nil && *b.ResetCount {
		m.CountSince = now.UTC().Format(time.RFC3339Nano)
	}
	if b.HideQuotaChip != nil {
		m.HideQuotaChip = *b.HideQuotaChip
	}
}

func putMuseSettings(rt *Runtime, r *http.Request) (map[string]any, error) {
	var in museBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if reason := in.problem(); reason != "" {
		return nil, badReason(reason)
	}
	ctx := context.WithoutCancel(r.Context())
	if err := rt.update(ctx, func(c *config.Config) { in.apply(&c.MuseAPI, rt.Now()) }); err != nil {
		return nil, err
	}
	return rt.museSettings(ctx)
}
