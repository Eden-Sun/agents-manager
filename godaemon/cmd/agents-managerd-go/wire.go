package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	httpShutdownWait       = 20 * time.Second
	backgroundShutdownWait = 30 * time.Second
)

type options struct {
	dataDir   string
	shadowDB  string
	shadowRun bool
	mode      ports.Mode
	port      uint16
	exe       string
	state     *appstate.State
}

type loop struct {
	name        string
	restartable bool
	run         func(context.Context)
}

type step struct {
	order int
	name  string
	run   func(context.Context) error
}

type core struct {
	opts       options
	rt         ports.RuntimeSet
	state      *appstate.State
	conn       *sql.DB
	store      *db.CoreStore
	bus        *eventbus.Bus
	turns      *eventbus.TurnBus
	holds      *intents.Holds
	deny       *denyPort
	shadowRoot string

	hosts     hostsWiring
	lcRun     lifecycleRunWiring
	lcObs     lifecycleObserveWiring
	lcPoll    lifecyclePollWiring
	lcTurn    lifecycleTurnWiring
	lcSend    lifecycleSendWiring
	run       runnersWiring
	sup       supervisorWiring
	apibot    apibotWiring
	share     shareWiring
	preview   previewWiring
	api       apiWiring
	schedules schedulesWiring
	events    eventsWiring

	loops      []loop
	recover    []step
	onShutdown []func()

	httpWait time.Duration
	bgWait   time.Duration
	log      *slog.Logger
}

type lifetime struct{ done <-chan struct{} }

func (lifetime) Deadline() (time.Time, bool) { return time.Time{}, false }
func (l lifetime) Done() <-chan struct{}     { return l.done }
func (lifetime) Value(any) any               { return nil }
func (l lifetime) Err() error {
	select {
	case <-l.done:
		return context.Canceled
	default:
		return nil
	}
}

func (c *core) lifetime() context.Context {
	return lifetime{done: c.state.Shutdown()}
}

type domain struct {
	name string
	wire func(*core) error
}

var domains = []domain{
	{"eventbus", wireEventBus},
	{"hosts", wireHosts},
	{"lifecycle_run", wireLifecycleRun},
	{"lifecycle_observe", wireLifecycleObserve},
	{"lifecycle_poll", wireLifecyclePoll},
	{"lifecycle_turn", wireLifecycleTurn},
	{"lifecycle_send", wireLifecycleSend},
	{"runners", wireRunners},
	{"supervisor", wireSupervisor},
	{"apibot", wireAPIBot},
	{"share", wireShare},
	{"preview", wirePreview},
	{"api", wireAPI},
	{"schedules", wireSchedules},
	{"events", wireEvents},
}

var allowedNil = map[string]string{
	"events.runtime": "StatusPath、CloseHandler、Worker、GlobalLoop 要等 pendingEventInputs 清空才建得起來；清空後 wireEvents 一定會建，測試 TestEventsRuntimeIsBuiltOnceEveryInputIsWired 守這條",
}

var knownLoops = map[string]string{
	"late-proof-sweep":        "W1E",
	"stuck-turn-sweeper":      "W1D",
	"agy-images-collect":      "W1A",
	"attach-sweep":            "W1A",
	"bot-trash-gc":            "W1A",
	"survey-watcher":          "W1A",
	"hook-spool-scanner":      "W1C",
	"keep-warm":               "W1E",
	"codex-live":              "W1B",
	"relay-watch":             "W1D",
	"quota-codex-poller":      "W2",
	"quota-claude-poller":     "W2",
	"quota-grok-poller":       "W2",
	"quota-agy-poller":        "W2",
	"agy-login-watcher":       "W2",
	"agy-identity-poller":     "W2",
	"agy-kickstart":           "W2",
	"reset-credit-expiry":     "W2",
	"memstat":                 "W2",
	"models-refresh":          "W2",
	"default-session-poller":  "W2",
	"autostart-pane-gone":     "W2",
	"remote-purge":            "W2",
	"background-stuck":        "W2",
	"pane-scanner":            "W2",
	"build-scheduler-sweeper": "W2",
	"build-counts-push":       "W2",
	"webpush-incident":        "W2",
	"webpush-main":            "W2",
	"webpush-extra":           "W2",
	"message-pretranslate":    "W2",
	"supervisor-health":       "W3",
	"supervisor-runtime":      "W3",
	"deploy-wait-ticker":      "W3",
	"herdr-maintenance":       "W3",
	"apibot-retention":        "W4",
	"apibot-sweeper":          "W4",
	"share-portal-listener":   "W5",
	"share-budget-ticker":     "W5",
	"share-outbox-keeper":     "W5",
	"preview-watcher":         "W5",
	"tools-detect":            "W6",
	"tools-alias-poller":      "W6",
	"host-baseline-poller":    "W6",
	"herdr-version-poller":    "W6",
	"remote-perms-poller":     "W6",
	"host-supervisor":         "W6",
	"schedules-poller":        "W9",
	"events-global":           "W8",
	"hook-inbox-worker":       "W8",
	"status-repair":           "W8",
	"title-poller":            "W8",
	"update-watcher":          "W8",
	"upstream-update":         "W8",
	"claude-session-watch":    "W8",
}

func buildCore(opts options) (*core, error) {
	if opts.mode != ports.ModeReplay {
		return nil, fmt.Errorf("go-p3 只接 shadow：runtime mode %q 不開（ModeLive 等 P4 切換單）", opts.mode)
	}
	if opts.shadowDB == "" || !filepath.IsAbs(opts.shadowDB) {
		return nil, errors.New("--shadow-db 必須是絕對路徑")
	}
	conn, err := openShadowPool(opts.shadowDB, opts.dataDir)
	if err != nil {
		return nil, err
	}
	store, err := db.NewCoreStore(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	state := opts.state
	if state == nil {
		state = appstate.Daemon()
	}
	c := &core{
		opts:       opts,
		state:      state,
		conn:       conn,
		store:      store,
		bus:        eventbus.NewBus(),
		turns:      eventbus.NewTurnBus(),
		holds:      intents.NewHolds(),
		deny:       &denyPort{},
		shadowRoot: filepath.Dir(opts.shadowDB),
		httpWait:   httpShutdownWait,
		bgWait:     backgroundShutdownWait,
		log:        slog.Default(),
	}
	if opts.shadowRun {
		state.Startup.SetReady(false)
	}
	c.rt = newRuntimeSet(c)
	for _, d := range domains {
		if err := d.wire(c); err != nil {
			conn.Close()
			return nil, fmt.Errorf("wire %s: %w", d.name, err)
		}
	}
	if err := c.validate(); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *core) validate() error {
	var problems []string
	problems = append(problems, c.validatePorts()...)
	for _, w := range c.wirings() {
		problems = append(problems, nilFields(reflect.ValueOf(w.value), w.name, true)...)
	}
	problems = append(problems, c.events.inputProblems()...)
	problems = append(problems, c.validateSchedule()...)
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return errors.New("接線不完整：\n  " + strings.Join(problems, "\n  "))
}

type wiring struct {
	name  string
	value any
}

func (c *core) wirings() []wiring {
	return []wiring{
		{"hosts", c.hosts},
		{"lcRun", c.lcRun},
		{"lcObs", c.lcObs},
		{"lcPoll", c.lcPoll},
		{"lcTurn", c.lcTurn},
		{"lcSend", c.lcSend},
		{"run", c.run},
		{"sup", c.sup},
		{"apibot", c.apibot},
		{"share", c.share},
		{"preview", c.preview},
		{"api", c.api},
		{"schedules", c.schedules},
		{"events", c.events},
	}
}

func (c *core) validatePorts() []string {
	var problems []string
	v := reflect.ValueOf(c.rt)
	open := 0
	for i := 0; i < v.NumField(); i++ {
		f := v.Type().Field(i)
		if f.Name == "Mode" {
			continue
		}
		owner, pending := pendingPorts[f.Name]
		fv := v.Field(i)
		missing := fv.IsNil() || isTypedNil(fv)
		switch {
		case missing && pending:
			open++
		case missing:
			problems = append(problems, "rt."+f.Name+" 是 nil，也沒登記在 pendingPorts")
		case pending:
			problems = append(problems, "rt."+f.Name+" 已接上，請把它從 pendingPorts 移除（原登記 "+owner+"）")
		default:
			if m, ok := fv.Interface().(ports.ModeMarker); ok && m.PortMode() != c.rt.Mode {
				problems = append(problems, "rt."+f.Name+" 的 PortMode 與 RuntimeSet 不一致")
			}
		}
	}
	for name := range pendingPorts {
		if _, ok := v.Type().FieldByName(name); !ok {
			problems = append(problems, "pendingPorts 登記了不存在的欄位 "+name)
		}
	}
	if open == 0 && len(problems) == 0 {
		if err := c.rt.Validate(); err != nil {
			problems = append(problems, err.Error())
		}
	}
	return problems
}

func (c *core) validateSchedule() []string {
	var problems []string
	seen := map[string]bool{}
	for _, l := range c.loops {
		switch {
		case l.name == "" || l.run == nil:
			problems = append(problems, "背景迴圈缺名稱或函式")
		case seen[l.name]:
			problems = append(problems, "背景迴圈名稱重複："+l.name)
		case knownLoops[l.name] == "":
			problems = append(problems, "背景迴圈 "+l.name+" 沒登記在 knownLoops")
		}
		seen[l.name] = true
	}
	steps := map[string]bool{}
	for _, s := range c.recover {
		if s.name == "" || s.run == nil || steps[s.name] {
			problems = append(problems, "啟動復原步驟缺名稱、函式或名稱重複："+s.name)
		}
		steps[s.name] = true
	}
	return problems
}

func isTypedNil(v reflect.Value) bool {
	if v.Kind() != reflect.Interface || v.IsNil() {
		return false
	}
	e := v.Elem()
	return (nilable(e.Kind()) || e.Kind() == reflect.Slice) && e.IsNil()
}

func nilable(k reflect.Kind) bool {
	return k == reflect.Interface || k == reflect.Func || k == reflect.Ptr || k == reflect.Map || k == reflect.Chan
}

func nilFields(v reflect.Value, path string, descend bool) []string {
	var problems []string
	report := func() {
		if _, ok := allowedNil[path]; !ok {
			problems = append(problems, path+" 是 nil")
		}
	}
	k := v.Kind()
	if nilable(k) && (v.IsNil() || isTypedNil(v)) {
		report()
		return problems
	}
	if k == reflect.Ptr && v.Elem().Kind() == reflect.Struct {
		return structFields(v.Elem(), path, descend)
	}
	if k == reflect.Struct {
		return structFields(v, path, descend)
	}
	return problems
}

func structFields(v reflect.Value, path string, all bool) []string {
	var problems []string
	for i := 0; i < v.NumField(); i++ {
		f := v.Type().Field(i)
		ft := f.Type
		for ft.Kind() == reflect.Ptr {
			ft = ft.Elem()
		}
		isDeps := ft.Kind() == reflect.Struct && strings.HasSuffix(ft.Name(), "Deps") || strings.EqualFold(f.Name, "deps")
		switch {
		case isDeps:
			problems = append(problems, depsFields(v.Field(i), path+"."+f.Name)...)
		case all:
			problems = append(problems, nilFields(v.Field(i), path+"."+f.Name, false)...)
		}
	}
	return problems
}

func depsFields(v reflect.Value, path string) []string {
	for v.Kind() == reflect.Ptr {
		if v.IsNil() {
			if _, ok := allowedNil[path]; ok {
				return nil
			}
			return []string{path + " 是 nil"}
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nilFields(v, path, false)
	}
	var problems []string
	for i := 0; i < v.NumField(); i++ {
		f := v.Type().Field(i)
		fp := path + "." + f.Name
		fv := v.Field(i)
		if nilable(fv.Kind()) {
			if _, ok := allowedNil[fp]; !ok && (fv.IsNil() || isTypedNil(fv)) {
				problems = append(problems, fp+" 是 nil")
			}
			continue
		}
		if fv.Kind() == reflect.Struct && strings.HasSuffix(f.Type.Name(), "Deps") {
			problems = append(problems, depsFields(fv, fp)...)
		}
	}
	return problems
}

func (c *core) start(ctx context.Context) {
	if !c.opts.shadowRun {
		return
	}
	c.state.Startup.SetReady(false)
	steps := slices.Clone(c.recover)
	sort.SliceStable(steps, func(i, j int) bool { return steps[i].order < steps[j].order })
	failed := false
	for _, s := range steps {
		if ctx.Err() != nil {
			c.log.Warn("shadow-run 復原步驟", "order", s.order, "step", s.name, "result", "skipped_shutdown")
			return
		}
		began := time.Now()
		if err := s.run(ctx); err != nil {
			failed = true
			c.log.Warn("shadow-run 復原步驟", "order", s.order, "step", s.name, "result", "failed", "error", err, "elapsed", time.Since(began))
			continue
		}
		c.log.Info("shadow-run 復原步驟", "order", s.order, "step", s.name, "result", "ok", "elapsed", time.Since(began))
	}
	for _, l := range c.loops {
		if l.restartable {
			c.state.Background.SpawnRestartable(l.name, l.run)
		} else {
			c.state.Background.Go(ctx, l.name, l.run)
		}
		c.log.Info("shadow-run 背景迴圈", "loop", l.name, "restartable", l.restartable, "result", "started")
	}
	if failed || ctx.Err() != nil {
		c.log.Warn("shadow-run 啟動復原有步驟失敗，維持未就緒（寫入路由回 503）")
		return
	}
	c.state.Startup.SetReady(true)
	c.log.Info("shadow-run 就緒", "steps", len(steps), "loops", len(c.loops))
}

func (c *core) shutdown(srv *http.Server) []string {
	c.state.Stop()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), c.httpWait)
		if err := srv.Shutdown(ctx); err != nil {
			slog.Warn("關機：進行中的 HTTP 請求沒在期限內結束，直接關閉", "wait", c.httpWait, "error", err)
			srv.Close()
		}
		cancel()
	}
	left := c.state.Background.WaitFor(c.bgWait)
	if len(left) > 0 {
		c.log.Warn("關機：背景工作超過期限仍在跑，放棄等待", "wait", c.bgWait, "tasks", left)
	}
	if c.opts.shadowRun {
		for _, l := range c.loops {
			result := "joined"
			if slices.Contains(left, l.name) {
				result = "not_joined"
			}
			c.log.Info("shadow-run 背景迴圈", "loop", l.name, "result", result)
		}
	}
	for i := len(c.onShutdown) - 1; i >= 0; i-- {
		c.onShutdown[i]()
	}
	if err := c.conn.Close(); err != nil {
		slog.Warn("關機：shadow DB 關閉失敗", "error", err)
	}
	return left
}
