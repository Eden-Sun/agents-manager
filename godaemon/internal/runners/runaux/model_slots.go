package runaux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	modelSlotsAnnouncedFile = "models-announced.json"
	modelSlotBudget         = 30 * time.Minute
	modelSlotPoll           = 500 * time.Millisecond
	modelSlotDefaultLabel   = "預設"
)

var ModelSlotHours = []int{0, 6, 12, 18}

var modelSlotSilentKinds = map[string]bool{"codex": true, "claude": true}

var errKeptLastList = errors.New("no fresh model list; kept the last list")

func NextModelSlot(now time.Time, loc *time.Location) time.Time {
	y, m, d := now.In(loc).Date()
	for _, h := range ModelSlotHours {
		if t := time.Date(y, m, d, h, 0, 0, 0, loc); t.After(now) {
			return t
		}
	}
	return time.Date(y, m, d+1, 0, 0, 0, 0, loc)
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
	Poll   time.Duration
}

func NewModelSlots(d ModelSlotDeps) *ModelSlots {
	return &ModelSlots{
		ModelSlotDeps: d,
		Kinds:         config.CLIKinds,
		Now:           time.Now,
		Budget:        modelSlotBudget,
		Poll:          modelSlotPoll,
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
		next := NextModelSlot(s.Now(), s.location(ctx))
		timer := time.NewTimer(next.Sub(s.Now()))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		s.RunSlot(ctx, next)
	}
}

type slotAcc struct {
	mu       sync.Mutex
	fresh    map[string]map[string]map[string]struct{}
	baseline map[string]IDSet
}

func newSlotAcc() *slotAcc {
	return &slotAcc{fresh: map[string]map[string]map[string]struct{}{}, baseline: map[string]IDSet{}}
}

func (a *slotAcc) addBaseline(kind string, ids IDSet) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.baseline[kind] == nil {
		a.baseline[kind] = IDSet{}
	}
	for id := range ids {
		a.baseline[kind][id] = struct{}{}
	}
}

func (a *slotAcc) addFresh(kind, site string, ids IDSet) {
	a.mu.Lock()
	defer a.mu.Unlock()
	byID := a.fresh[kind]
	if byID == nil {
		byID = map[string]map[string]struct{}{}
		a.fresh[kind] = byID
	}
	for id := range ids {
		if byID[id] == nil {
			byID[id] = map[string]struct{}{}
		}
		byID[id][site] = struct{}{}
	}
}

func slotSite(host string, identity *string) string {
	if identity == nil {
		return host + " " + modelSlotDefaultLabel
	}
	return host + " " + *identity
}

func (s *ModelSlots) RunSlot(ctx context.Context, slot time.Time) {
	acc := newSlotAcc()
	keys := s.schedule(ctx, acc)
	s.await(ctx, keys)
	s.announce(ctx, slot, acc)
}

func (s *ModelSlots) schedule(ctx context.Context, acc *slotAcc) []string {
	var keys []string
	for _, host := range s.Hosts.Names(ctx) {
		idents, err := s.Idents.Identities(ctx, host)
		if err != nil {
			slog.Warn("model slot: identity list unavailable; refreshing the default account only", "host", host, "error", err.Error())
		}
		for _, kind := range s.Kinds {
			if s.Prefs.KindDisabled(ctx, host, kind) {
				continue
			}
			targets := []*string{nil}
			for _, id := range idents {
				if id.Kind != kind || tools.IsBuiltinDefaultIdentity(kind, id.Name) || s.Prefs.IdentityDisabled(ctx, host, kind, id.Name) {
					continue
				}
				name := id.Name
				targets = append(targets, &name)
			}
			for _, identity := range targets {
				if key, ok := s.schedule1(acc, host, kind, identity); ok {
					keys = append(keys, key)
				}
			}
		}
	}
	return keys
}

func (s *ModelSlots) schedule1(acc *slotAcc, host, kind string, identity *string) (string, bool) {
	key := CacheKey(host, kind, identity)
	site := slotSite(host, identity)
	status := s.Ledger.Schedule(key, func(fctx context.Context) error {
		if prev, ok := s.Models.lastKnownIDs(fctx, host, kind, identity); ok {
			acc.addBaseline(kind, prev)
		}
		v, err := s.Models.List(fctx, host, kind, identity, true)
		if err != nil {
			return err
		}
		if stale, _ := v["stale"].(bool); stale || v["source"] == "static" {
			return errKeptLastList
		}
		acc.addFresh(kind, site, modelIDs(v))
		return nil
	})
	return key, status.State == RefreshQueued
}

func (s *ModelSlots) await(ctx context.Context, keys []string) {
	deadline := s.Now().Add(s.Budget)
	ticker := time.NewTicker(s.Poll)
	defer ticker.Stop()
	for {
		pending := false
		for _, k := range keys {
			if st := s.Ledger.Status(k).State; st == RefreshQueued || st == RefreshRunning {
				pending = true
				break
			}
		}
		if !pending {
			return
		}
		if s.Now().After(deadline) {
			slog.Warn("model slot: budget exhausted; announcing the lists that finished", "budget_s", int64(s.Budget.Seconds()))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *ModelSlots) announce(ctx context.Context, slot time.Time, acc *slotAcc) {
	known := loadAnnounced(ctx, s.Files, s.DataDir)
	changed := false
	var lines []string
	for _, kind := range slotKinds(acc) {
		if modelSlotSilentKinds[kind] {
			continue
		}
		fresh := acc.fresh[kind]
		if _, ok := known[kind]; !ok {
			if len(fresh) == 0 {
				continue
			}
			seed := IDSet{}
			for id := range fresh {
				seed[id] = struct{}{}
			}
			for id := range acc.baseline[kind] {
				seed[id] = struct{}{}
			}
			known[kind] = seed
			changed = true
			continue
		}
		var items []string
		for id := range fresh {
			if _, ok := known[kind][id]; ok {
				continue
			}
			known[kind][id] = struct{}{}
			changed = true
			items = append(items, id+"（"+strings.Join(sortedSites(fresh[id]), "、")+"）")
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

func slotKinds(acc *slotAcc) []string {
	seen := map[string]struct{}{}
	for k := range acc.fresh {
		seen[k] = struct{}{}
	}
	for k := range acc.baseline {
		seen[k] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedSites(sites map[string]struct{}) []string {
	out := make([]string, 0, len(sites))
	for s := range sites {
		out = append(out, s)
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

func loadAnnounced(ctx context.Context, files ports.LocalFS, dir string) map[string]IDSet {
	out := map[string]IDSet{}
	data, err := files.ReadFile(ctx, filepath.Join(dir, modelSlotsAnnouncedFile), maxLastKnownBytes)
	if err != nil {
		return out
	}
	var raw map[string][]string
	if err := serdejson.UnmarshalString(string(data), &raw); err != nil {
		return out
	}
	for kind, ids := range raw {
		out[kind] = idSetOf(ids...)
	}
	return out
}

func saveAnnounced(ctx context.Context, files ports.LocalFS, dir string, known map[string]IDSet) {
	raw := make(map[string][]string, len(known))
	for kind, ids := range known {
		raw[kind] = sortedIDs(ids)
	}
	text, err := encodeJSON(raw)
	if err != nil {
		return
	}
	_ = files.WriteFileAtomic(ctx, filepath.Join(dir, modelSlotsAnnouncedFile), []byte(text), 0o600)
}

func (m *Models) lastKnownIDs(ctx context.Context, host, kind string, identity *string) (IDSet, bool) {
	v, ok := m.readLastKnownFile(ctx, lastKnownPath(m.DataDir, host, kind, identity))
	if !ok || !hasModels(v) {
		return nil, false
	}
	return modelIDs(v), true
}
