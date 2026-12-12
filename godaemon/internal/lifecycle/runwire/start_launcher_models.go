package runwire

import (
	"context"
	"encoding/json"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type ModelSources struct {
	Cache func() *runaux.ModelsCache
	Prefs func() runaux.KindPrefs
	Tools runaux.ToolLookup
	Hosts runaux.HostTable
	Spawn ports.StdioSpawner
	Pane  func() runaux.AgyPanePort
}

type unwiredSpawner struct{ mode ports.Mode }

func (s unwiredSpawner) PortMode() ports.Mode { return s.mode }

func (unwiredSpawner) Spawn(context.Context, ports.StdioSpec) (ports.StdioProcess, error) {
	return nil, notWired("StdioSpawner")
}

func (b *Base) ModelsFrom(src ModelSources) func(context.Context, string, string, *string, bool) (map[string]any, error) {
	return func(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
		d := runaux.ModelsDeps{
			Cache: src.Cache(), Prefs: src.Prefs(), Files: b.RT.LocalFS, Exec: b.RT.HostExec,
			Hosts: src.Hosts, Tools: src.Tools, Spawn: src.Spawn, DataDir: b.DataDir,
		}
		if d.Cache == nil || d.Prefs == nil {
			return nil, notWired("模型清單")
		}
		if d.Spawn == nil {
			d.Spawn = unwiredSpawner{b.RT.Mode}
		}
		if src.Pane != nil {
			d.Pane = src.Pane()
		}
		return runaux.NewModels(d).List(ctx, host, kind, identity, refresh)
	}
}

func (x launcherExtras) ModelsList(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	list, err := x.modelsSource(ctx, host, kind, identity, refresh)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return nil, err
	}
	out, _ := v.(map[string]any)
	return out, nil
}

func (x launcherExtras) modelsSource(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	if f := x.src.Models; f != nil {
		return f(ctx, host, kind, identity, refresh)
	}
	if (identity == nil || *identity == "") && !refresh {
		return SetupModels{B: x.r.Base}.ModelsList(ctx, host, kind)
	}
	return nil, ErrNotWired
}
