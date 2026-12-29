package runaux

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	modelSlotsAnnouncedFile = "models-announced.json"
	modelSlotBudget         = 60 * time.Minute
	modelSlotConcurrency    = 2
	modelSlotDefaultLabel   = "預設"
)

var ModelSlotHours = []int{0, 6, 12, 18}

var modelSlotSilentKinds = map[string]bool{"codex": true, "claude": true}

func NextModelSlot(now time.Time, loc *time.Location) time.Time {
	local := now.In(loc)
	var best time.Time
	for offset := -1; offset <= 2; offset++ {
		y, m, d := local.AddDate(0, 0, offset).Date()
		for _, h := range ModelSlotHours {
			t := time.Date(y, m, d, h, 0, 0, 0, loc)
			if t.After(now) && (best.IsZero() || t.Before(best)) {
				best = t
			}
		}
	}
	return best
}

type NamedIdentity struct {
	Name string
	Kind string
}

type IdentityLister interface {
	Identities(ctx context.Context, host string) ([]NamedIdentity, error)
}

type SlotModelList interface {
	List(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error)
	lastKnownIDs(ctx context.Context, host, kind string, identity *string) (IDSet, bool)
}

type ModelSlotDeps struct {
	Ledger  *Ledger
	Models  SlotModelList
	Hosts   HostNamer
	Idents  IdentityLister
	Prefs   KindPrefs
	Files   ports.LocalFS
	DataDir string
	Push    PushSink
	Zone    func(ctx context.Context) string
}

type ModelSlots struct {
	ModelSlotDeps
	Kinds  []string
	Now    func() time.Time
	Budget time.Duration
}

func NewModelSlots(d ModelSlotDeps) *ModelSlots {
	return &ModelSlots{
		ModelSlotDeps: d,
		Kinds:         config.CLIKinds,
		Now:           time.Now,
		Budget:        modelSlotBudget,
	}
}

func (s *ModelSlots) location(ctx context.Context) *time.Location {
	name := ports.DefaultUserTimeZone
	if s.Zone != nil {
		if z := s.Zone(ctx); z != "" {
			name = z
		}
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	loc, err := time.LoadLocation(ports.DefaultUserTimeZone)
	if err != nil {
		return time.UTC
	}
	return loc
}

func (s *ModelSlots) Run(ctx context.Context) {
	for {
		now := s.Now()
		next := NextModelSlot(now, s.location(ctx))
		timer := time.NewTimer(next.Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		s.RunSlot(ctx, next)
	}
}

type slotTarget struct {
	key      string
	host     string
	kind     string
	identity *string
	site     string
	prev     IDSet
	hasPrev  bool
}

type slotOutcome struct {
	target slotTarget
	ok     bool
	fresh  IDSet
}

func (s *ModelSlots) RunSlot(ctx context.Context, slot time.Time) {
	targets := s.targets(ctx)
	known, memErr := loadAnnounced(ctx, s.Files, s.DataDir)
	outcomes := s.fetch(ctx, targets)
	if ctx.Err() != nil {
		return
	}
	s.announce(ctx, slot, targets, outcomes, known, memErr)
}

func (s *ModelSlots) targets(ctx context.Context) []slotTarget {
	var out []slotTarget
	for _, host := range s.Hosts.Names(ctx) {
		idents, err := s.Idents.Identities(ctx, host)
		if err != nil {
			slog.Warn("model slot: identity list unavailable; refreshing the default account only", "host", host, "error", err.Error())
		}
		for _, kind := range s.Kinds {
			if s.Prefs.KindDisabled(ctx, host, kind) {
				continue
			}
			var identities []*string
			if !s.Prefs.IdentityDisabled(ctx, host, kind, defaultAccount) {
				identities = append(identities, nil)
			}
			for _, id := range idents {
				if id.Kind != kind || tools.IsBuiltinDefaultIdentity(kind, id.Name) || s.Prefs.IdentityDisabled(ctx, host, kind, id.Name) {
					continue
				}
				name := id.Name
				identities = append(identities, &name)
			}
			for _, identity := range identities {
				out = append(out, s.target(ctx, host, kind, identity))
			}
		}
	}
	return out
}

func (s *ModelSlots) target(ctx context.Context, host, kind string, identity *string) slotTarget {
	t := slotTarget{
		key:      CacheKey(host, kind, identity),
		host:     host,
		kind:     kind,
		identity: identity,
		site:     slotSite(host, identity),
	}
	t.prev, t.hasPrev = s.Models.lastKnownIDs(ctx, host, kind, identity)
	return t
}

func slotSite(host string, identity *string) string {
	if identity == nil {
		return host + " " + modelSlotDefaultLabel
	}
	return host + " " + *identity
}

func (s *ModelSlots) fetch(ctx context.Context, targets []slotTarget) []slotOutcome {
	results := make(chan slotOutcome, len(targets))
	expired := make(chan string, len(targets))
	deadline := time.NewTimer(s.Budget)
	defer deadline.Stop()
	pending := map[string]*time.Timer{}
	defer func() {
		for _, t := range pending {
			t.Stop()
		}
	}()
	var out []slotOutcome
	next := 0
	for next < len(targets) || len(pending) > 0 {
		for len(pending) < modelSlotConcurrency && next < len(targets) {
			t := targets[next]
			next++
			if _, queued := s.Ledger.schedule(t.key, s.fetchFn(t, results)); queued {
				key := t.key
				pending[key] = time.AfterFunc(s.Ledger.fetchTimeout, func() { expired <- key })
			}
		}
		if len(pending) == 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return out
		case <-deadline.C:
			slog.Warn("model slot: budget exhausted; announcing the lists that finished", "budget_m", int64(s.Budget.Minutes()))
			return out
		case o := <-results:
			if releasePending(pending, o.target.key) {
				out = append(out, o)
			}
		case key := <-expired:
			if releasePending(pending, key) {
				slog.Warn("model slot: fetch exceeded the ledger timeout; moving on", "key", key)
			}
		}
	}
	return out
}

func releasePending(pending map[string]*time.Timer, key string) bool {
	t, ok := pending[key]
	if !ok {
		return false
	}
	t.Stop()
	delete(pending, key)
	return true
}

func (s *ModelSlots) fetchFn(t slotTarget, results chan<- slotOutcome) func(context.Context) error {
	return func(fctx context.Context) (err error) {
		o := slotOutcome{target: t}
		defer func() { results <- o }()
		v, err := s.Models.List(fctx, t.host, t.kind, t.identity, true)
		if err != nil {
			return err
		}
		if stale, _ := v["stale"].(bool); stale || v["source"] == "static" {
			return nil
		}
		o.ok = true
		o.fresh = modelIDs(v)
		return nil
	}
}

func (s *ModelSlots) announce(ctx context.Context, slot time.Time, targets []slotTarget, outcomes []slotOutcome, known map[string]IDSet, memErr error) {
	if memErr != nil {
		slog.Warn("model slot: announced memory unreadable; no notices or saves this slot", "error", memErr.Error())
		return
	}
	byKind := map[string][]slotOutcome{}
	for _, o := range outcomes {
		if o.ok && !modelSlotSilentKinds[o.target.kind] {
			byKind[o.target.kind] = append(byKind[o.target.kind], o)
		}
	}
	kinds := map[string]bool{}
	for _, t := range targets {
		if !modelSlotSilentKinds[t.kind] {
			kinds[t.kind] = true
		}
	}
	changed := false
	var lines []string
	for _, kind := range sortedKeys(kinds) {
		seen := byKind[kind]
		if _, ok := known[kind]; !ok {
			seed := IDSet{}
			hasSource := false
			for _, t := range targets {
				if t.kind == kind && t.hasPrev {
					hasSource = true
					for id := range t.prev {
						seed[id] = struct{}{}
					}
				}
			}
			for _, o := range seen {
				hasSource = true
				for id := range o.fresh {
					seed[id] = struct{}{}
				}
			}
			if hasSource {
				known[kind] = seed
				changed = true
			}
			continue
		}
		sites := map[string]map[string]struct{}{}
		decided := IDSet{}
		for _, o := range seen {
			for id := range o.fresh {
				if _, ok := known[kind][id]; ok {
					continue
				}
				if sites[id] == nil {
					sites[id] = map[string]struct{}{}
				}
				sites[id][o.target.site] = struct{}{}
				if o.target.hasPrev {
					decided[id] = struct{}{}
				}
			}
		}
		var items []string
		for id := range sites {
			known[kind][id] = struct{}{}
			changed = true
			if _, ok := decided[id]; ok {
				items = append(items, id+"（"+strings.Join(sortedKeys(sites[id]), "、")+"）")
			}
		}
		if len(items) > 0 {
			sort.Strings(items)
			lines = append(lines, kind+" 有新模型："+strings.Join(items, "；"))
		}
	}
	if changed {
		saveAnnounced(ctx, s.Files, s.DataDir, known)
	}
	if len(lines) == 0 || !s.Push.SettingEnabled(ctx, newModelsSwitchKey) {
		return
	}
	s.Push.SendPlain(ctx, modelSlotNotice(slot, lines))
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func modelSlotNotice(slot time.Time, lines []string) map[string]any {
	return map[string]any{
		"title": "新模型上線",
		"body":  strings.Join(lines, "\n"),
		"tag":   fmt.Sprintf("new-models:%s", slot.UTC().Format("2006-01-02T15:04Z")),
		"url":   "/",
	}
}

func loadAnnounced(ctx context.Context, files ports.LocalFS, dir string) (map[string]IDSet, error) {
	out := map[string]IDSet{}
	data, err := files.ReadFile(ctx, filepath.Join(dir, modelSlotsAnnouncedFile), maxLastKnownBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var raw map[string][]string
	if err := serdejson.UnmarshalString(string(data), &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", modelSlotsAnnouncedFile, err)
	}
	for kind, ids := range raw {
		out[kind] = idSetOf(ids...)
	}
	return out, nil
}

func saveAnnounced(ctx context.Context, files ports.LocalFS, dir string, known map[string]IDSet) {
	raw := make(map[string][]string, len(known))
	for kind, ids := range known {
		raw[kind] = sortedIDs(ids)
	}
	text, err := encodeJSON(raw)
	if err != nil {
		slog.Warn("model slot: encode announced memory failed", "error", err.Error())
		return
	}
	if err := files.WriteFileAtomic(ctx, filepath.Join(dir, modelSlotsAnnouncedFile), []byte(text), 0o600); err != nil {
		slog.Warn("model slot: save announced memory failed", "error", err.Error())
	}
}

func (m *Models) lastKnownIDs(ctx context.Context, host, kind string, identity *string) (IDSet, bool) {
	v, ok := m.readLastKnownFile(ctx, lastKnownPath(m.DataDir, host, kind, identity))
	if !ok || !hasModels(v) {
		return nil, false
	}
	return modelIDs(v), true
}
