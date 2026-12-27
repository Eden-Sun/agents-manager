package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/aiapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/aitext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/pretranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/balance"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/changelogtext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/consolebalance"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/review"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/speech"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/voice"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const (
	pretranslateLoopName = "message-pretranslate"
	voiceTaskName        = "voice-transcription"
	changelogTaskName    = "changelog-translate"
	reviewTaskName       = "changelog-review"
	triageTaskName       = "release-triage"
)

type aiWiring struct {
	api     *claudeapi.API
	config  *aiConfig
	http    ports.APIHTTPPort
	console *consolebalance.Service
}

type aiConfig struct {
	store *config.Store
	files ports.LocalFS
}

func (a *aiConfig) base() (config.Config, bool) {
	cfg, err := a.store.Get()
	if err != nil {
		slog.Warn("ai-text 讀不到設定", "error", err)
		return config.Config{}, false
	}
	return cfg, true
}

func (a *aiConfig) fresh(ctx context.Context) (config.Config, bool) {
	cfg, err := a.store.Fresh(ctx)
	if err != nil {
		slog.Warn("ai-text 讀不到設定", "error", err)
		return config.Config{}, false
	}
	return cfg, true
}

func (a *aiConfig) Use(ctx context.Context, useCase string) (claudeapi.Plan, bool) {
	cfg, ok := a.fresh(ctx)
	if !ok {
		return claudeapi.Plan{}, false
	}
	state, ok := cfg.ClaudeUseState(useCase)
	if !ok {
		return claudeapi.Plan{}, false
	}
	plan := claudeapi.Plan{
		Enabled: state.Enabled, MasterEnabled: cfg.ClaudeAPI.Enabled, Model: state.Model, Effort: state.Effort, MaxPerHour: state.MaxPerHour,
		KeyFile: cfg.ClaudeAPI.KeyFile, Endpoint: cfg.ClaudeAPI.Endpoint, TimeoutMS: cfg.ClaudeAPI.TimeoutMS,
		OpenAIEnabled: cfg.OpenAIAPI.Enabled, OpenAIKeyFile: cfg.OpenAIAPI.KeyFile,
		GeminiEnabled: cfg.GeminiAPI.Enabled, GeminiKeyFile: cfg.GeminiAPI.KeyFile,
	}
	if useCase == "changelog_translate" {
		plan.KeyFile = cfg.ChangelogTranslateKeyFile()
	}
	for _, def := range config.ClaudeAPIUses {
		if def.ID != useCase {
			continue
		}
		plan.Group, plan.Legacy = def.Group, def.LegacySection != ""
		if g, ok := cfg.ClaudeAPI.Groups[def.Group]; ok {
			plan.GroupProblem, _ = config.ClaudeAPIGroupProblem(def.Group, g)
		}
	}
	return plan, true
}

func (a *aiConfig) translateAuto(ctx context.Context) bool {
	cfg, ok := a.fresh(ctx)
	if !ok || !cfg.ClaudeAPI.Enabled {
		return false
	}
	state, ok := cfg.ClaudeUseState(msgtranslate.UseCase)
	return ok && state.Enabled && state.Auto != nil && *state.Auto
}

func (a *aiConfig) translateUse(ctx context.Context) msgtranslate.UseInfo {
	cfg, _ := a.fresh(ctx)
	state, ok := cfg.ClaudeUseState(msgtranslate.UseCase)
	if !ok {
		return msgtranslate.UseInfo{Provider: config.APIProviderAnthropic}
	}
	return msgtranslate.UseInfo{Effort: state.Effort, Provider: state.Provider, RetryModel: state.RetryModel}
}

func (a *aiConfig) judge() judge.Config {
	cfg, _ := a.base()
	return judge.Config{Enabled: cfg.Judge.Enabled, Projects: cfg.Judge.Projects, MaxPerHour: int64(cfg.Judge.MaxPerHour), Model: cfg.Judge.Model}
}

func (a *aiConfig) translateMinProb(context.Context) float64 {
	cfg, ok := a.base()
	if !ok {
		return ports.DefaultJudgeTranslateMinProb
	}
	return cfg.Judge.TranslateMinProbability
}

func (a *aiConfig) voice(ctx context.Context) voice.Settings {
	cfg, ok := a.fresh(ctx)
	if !ok {
		return voice.Settings{}
	}
	v := cfg.OpenAIAPI.VoiceInput
	return voice.Settings{
		Enabled:  v.Enabled && (cfg.OpenAIAPI.Enabled || cfg.GeminiAPI.Enabled),
		KeyFile:  cfg.OpenAIAPI.KeyFile,
		Provider: voice.Provider(v.EffectiveProvider()),
		Backup:   v.EffectiveBackup(),
		Language: voice.Language(v.EffectiveLanguage()),
	}
}

func (a *aiConfig) voiceOpenAI(ctx context.Context) voice.Settings {
	cfg, ok := a.fresh(ctx)
	if !ok {
		return voice.Settings{}
	}
	return voice.Settings{
		Enabled: cfg.OpenAIAPI.Enabled && cfg.OpenAIAPI.VoiceInput.Enabled,
		KeyFile: cfg.OpenAIAPI.KeyFile,
	}
}

func (a *aiConfig) voiceGemini(ctx context.Context) voice.Settings {
	cfg, ok := a.fresh(ctx)
	if !ok {
		return voice.Settings{}
	}
	return voice.Settings{
		Enabled: cfg.GeminiAPI.Enabled && cfg.OpenAIAPI.VoiceInput.Enabled,
		KeyFile: cfg.GeminiAPI.KeyFile,
	}
}

func (a *aiConfig) speech(ctx context.Context) speech.Settings {
	cfg, ok := a.fresh(ctx)
	v := cfg.OpenAIAPI.VoiceOutput.Normalized()
	return speech.Settings{Enabled: ok && cfg.OpenAIAPI.Enabled && v.Enabled, KeyFile: cfg.OpenAIAPI.KeyFile, Model: v.Model, Voice: v.Voice, Speed: v.Speed}
}

func wireAIText(c *core) error {
	if c.hosts.cfg == nil {
		return errors.New("ai_text needs the config store from the hosts domain")
	}
	if c.triage.svc == nil {
		return errors.New("ai_text needs the release-triage service wired first")
	}
	keys := c.keyStore()
	cfg, api := c.claudeAPI(keys)
	dataDir := c.rt.RuntimeMeta.DataDir()
	jev := c.lcPoll.judge
	translate := &msgtranslate.Service{
		API: api, Auto: cfg.translateAuto, Use: cfg.translateUse, MinProb: cfg.translateMinProb,
		Jev: func(ctx context.Context, messageID, source, translation string) *float64 {
			return jev.EvaluateTranslateFidelity(ctx, cfg.judge(), messageID, source, translation)
		},
		ZH: msgtranslate.LocalZH{},
		Inbox: func(ctx context.Context, eventKey, managerID string, payload map[string]any) error {
			_, _, err := supervisorinbox.PushInbox(ctx, c.store, eventKey, "bot_request", nil, &managerID, nil, payload)
			return err
		},
		Store: c.store, Files: c.rt.LocalFS, Clock: c.rt.Clock, DataDir: dataDir,
	}
	c.run.translate = translate
	transcriber := &voice.Service{
		Runtime: voice.NewRuntime(), Store: voice.SQLStore{DB: c.store}, HTTP: c.ai.http, Validate: voice.ValidateFormat,
		Endpoint:       voice.KeyedEndpoint(cfg.voiceOpenAI, keys),
		GeminiEndpoint: voice.GeminiKeyedEndpoint(cfg.voiceGemini, keys, claudeapi.GeminiOfficialBase+"/"+voice.GeminiVoiceModel+":generateContent"),
		LiveEndpoint:   voice.GeminiLiveKeyedEndpoint(cfg.voiceGemini, keys),
		Settings:       cfg.voice,
		Spend:          api.Spend,
		Spawn: func(ctx context.Context, run func(context.Context)) {
			c.state.Background.Go(ctx, voiceTaskName, run)
		},
		Shutdown: c.state.Shutdown(),
		Hosts:    c.hostNames,
	}
	speaker := &speech.Service{
		Settings: cfg.speech, Keys: keys, HTTP: c.ai.http, Files: c.rt.LocalFS, Message: c.speechMessage, Spend: api.Spend, DataDir: dataDir, Now: c.rt.Clock.Now,
	}
	calls := c.wireVoiceCalls(dataDir)
	if err := aitext.Configure(aitext.Runtime{Translate: translate, Voice: transcriber, Speech: speaker, Calls: calls, OriginOK: c.socketOriginOK}); err != nil {
		return err
	}
	if err := c.wireAIAPI(cfg, api, keys); err != nil {
		return err
	}
	auto := pretranslate.New(pretranslate.Deps{Clock: c.rt.Clock, Store: c.store, Events: c.bus, Translator: translate})
	c.loops = append(c.loops, loop{name: pretranslateLoopName, run: auto.Run})
	return nil
}

func (a *aiConfig) review(context.Context) review.Config {
	cfg, _ := a.base()
	state, known := cfg.ClaudeUseState(review.UseCase)
	return review.Config{
		Enabled: cfg.ClaudeAPI.Enabled && state.Enabled, UseKnown: known, Model: state.Model, Effort: state.Effort,
		Endpoint: cfg.ClaudeAPI.Endpoint, TimeoutMS: cfg.ClaudeAPI.TimeoutMS, KeyFile: cfg.ClaudeAPI.KeyFile,
	}
}

func (c *core) background(name string) func(run func(context.Context)) {
	return func(run func(context.Context)) { c.paidTask(name, run) }
}

func (c *core) wireAIAPI(cfg *aiConfig, api *claudeapi.API, keys keyfile.Store) error {
	dataDir := c.rt.RuntimeMeta.DataDir()
	c.triage.svc.Model = releasetriage.APIModel{API: api, Config: cfg.store.Get}
	c.ai.console = &consolebalance.Service{
		Config: cfg.store.Get, Files: c.rt.LocalFS, Exec: c.rt.HostExec, Fence: c.localFence, HTTP: c.ai.http, Clock: c.rt.Clock,
	}
	if c.rt.Mode == ports.ModeLive {
		c.loops = append(c.loops,
			loop{name: consolebalance.ClaudeLoopName, restartable: true, run: c.ai.console.RunClaude},
			loop{name: consolebalance.OpenAILoopName, restartable: true, run: c.ai.console.RunOpenAI},
		)
	}
	changelogSvc := &changelogtext.Service{
		API: api, Client: claudeapi.StreamingClient{HTTP: c.paidHTTPPort()}, Keys: keys, Files: c.rt.LocalFS, Clock: c.rt.Clock, DataDir: dataDir,
		Config: cfg.base, Lookup: c.updates.changelog.Lookup, Spawn: c.background(changelogTaskName),
	}
	if c.deploy.whatsNew != nil {
		c.deploy.whatsNew.SetSummarizer(changelogSvc)
	}
	err := aiapi.Configure(aiapi.Runtime{
		Config: cfg.store, Fresh: cfg.fresh, Keys: keys, Files: c.rt.LocalFS, Now: c.rt.Clock.Now, DataDir: dataDir, Ledger: api.Ledger,
		Official:  &balance.Official{HTTP: c.ai.http, Clock: c.rt.Clock},
		Console:   c.ai.console,
		Changelog: changelogSvc,
		Review: &aiapi.Review{
			Service: &review.Service{
				API: api, Config: cfg.review, Keys: keys, Files: c.rt.LocalFS, Clock: c.rt.Clock, DataDir: dataDir, Spawn: c.background(reviewTaskName),
				Triage: func(ctx context.Context, kind, version string) *triageledger.Row {
					row, err := triageledger.Get(ctx, c.store, kind, version)
					if err != nil {
						return nil
					}
					return row
				},
				Notify: func(_ context.Context, version string) {
					c.apiEmit("supervisor_changed", map[string]any{"changelog_review": version})
				},
			},
			Store: c.store, Lookup: c.updates.changelog.Lookup, Behind: c.hostUp.watch.BehindTargetForHost, Assign: c.sup.w.Patrol.Assign,
			Triage: &aiapi.Triage{Service: c.triage.svc, Exec: c.rt.HostExec, Fence: c.localFence, Spawn: c.background(triageTaskName)},
		},
	})
	if err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, aiapi.Reset)
	return nil
}
