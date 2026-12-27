package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meetingguest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/phoneuse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/turboapply"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	httpShutdownWait       = 20 * time.Second
	backgroundShutdownWait = 30 * time.Second
)

type options struct {
	configDir string
	live      bool
	dataDir   string
	shadowDB  string
	shadowRun bool
	serveAPI  bool
	mode      ports.Mode
	port      uint16
	exe       string
	state     *appstate.State

	existingInstall bool
	beforeWire      func(*core)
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
	closeLive  func()
	opts       options
	rt         ports.RuntimeSet
	outbound   outboundPorts
	state      *appstate.State
	conn       *sql.DB
	store      *db.CoreStore
	bus        *eventbus.Bus
	turns      *eventbus.TurnBus
	holds      *intents.Holds
	calls      *voicecall.Service
	phone      *phoneuse.Tracker
	callHost   *callHost
	guests     *meetingguest.Service
	meetings   *meetings
	claudeLive *claudelive.Baselines
	turbo      *turboapply.Applier
	bgCounts   *lcaux.BackgroundCounts
	deny       *denyPort
	shadowRoot string
	shadowDir  *os.Root
	shadowWork string
	instance   string
	herdrSess  string

	supDomain
	projDomain
	botsDomain
	lifeDomain
	hostDomain
	miscDomain

	loops      []loop
	recover    []step
	onDrain    []drainTask
	onShutdown []func()

	loopsStarted bool
	drained      bool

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
	{"meta_autostop", wireMetaAutostop},
	{"lifecycle_observe", wireLifecycleObserve},
	{"lifecycle_poll", wireLifecyclePoll},
	{"lifecycle_turn", wireLifecycleTurn},
	{"lifecycle_send", wireLifecycleSend},
	{"lifecycle_agyimages", wireLifecycleAgyImages},
	{"lifecycle_codexhistory", wireCodexHistory},
	{"runners", wireRunners},
	{"lifecycle_turnerr", wireLifecycleTurnErr},
	{"lifecycle_observe_bind", wireLifecycleObserveBind},
	{"supervisor", wireSupervisor},
	{"supervisor_boot", wireSupervisorBoot},
	{"host_services", wireHostServices},
	{"host_updates", wireHostUpdates},
	{"herdr_maintenance", wireHerdrMaint},
	{"host_herdr", wireHostHerdr},
	{"host_identities", wireHostIdentities},
	{"deploy", wireDeploy},
	{"apibot", wireAPIBot},
	{"share", wireShare},
	{"preview", wirePreview},
	{"api_pending", wireAPIPending},
	{"lifecycle_prompts", wireLifecyclePrompts},
	{"misc_writes", wireMiscWrites},
	{"misc_state", wireMiscState},
	{"projects", wireProjects},
	{"api", wireAPI},
	{"outbox", wireOutbox},
	{"api_botstart", wireAPIBotStart},
	{"projects_api", wireProjectRoutes},
	{"panes_api", wireAPIPanes},
	{"botops_api", wireAPIBotOps},
	{"releasetriage", wireReleaseTriage},
	{"updates_read", wireUpdatesRead},
	{"lifecycle_finish", wireLifecycleFinish},
	{"codex_reset", wireCodexReset},
	{"events", wireEvents},
	{"runners_watch", wireRunnersWatch},
	{"schedules", wireSchedules},
	{"livesweep", wireLivesweep},
	{"ai_text", wireAIText},
	{"relay_sweep", wireRelaySweep},
	{"lifecycle_relaywatch", wireLifecycleRelayWatch},
}

var allowedNil = mergeTables(supAllowedNil, projAllowedNil, botsAllowedNil, lifeAllowedNil, hostAllowedNil, miscAllowedNil)

var knownLoops = mergeTables(supLoops, projLoops, botsLoops, lifeLoops, hostLoops, miscLoops)

func mergeTables(tables ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, table := range tables {
		for key, value := range table {
			if _, dup := out[key]; dup {
				panic("接線表重複登記 " + key)
			}
			out[key] = value
		}
	}
	return out
}

func buildCore(opts options) (*core, error) {
	open := newShadowCore
	if opts.live && opts.mode == ports.ModeLive && opts.shadowDB == "" && !opts.shadowRun && opts.serveAPI {
		open = newLiveCore
	} else if opts.mode != ports.ModeReplay || opts.live {
		return nil, fmt.Errorf("invalid daemon mode %q; live requires --live", opts.mode)
	}
	wireShareBudget(opts.mode, nil)
	c, err := open(opts)
	if err != nil {
		return nil, err
	}
	c.rt = newRuntimeSet(c)
	c.phone = phoneuse.New(time.Now)
	if opts.beforeWire != nil {
		opts.beforeWire(c)
	}
	if err := c.wireDomains(); err != nil {
		c.closeResources()
		return nil, err
	}
	if err := c.validate(); err != nil {
		c.closeResources()
		return nil, err
	}
	if opts.serveAPI {
		c.publishWS()
	}
	return c, nil
}

func newShadowCore(opts options) (*core, error) {
	if opts.shadowDB == "" || !filepath.IsAbs(opts.shadowDB) {
		return nil, errors.New("--shadow-db 必須是絕對路徑")
	}
	root, err := shadowRootOf(opts.shadowDB, opts.dataDir)
	if err != nil {
		return nil, err
	}
	if err := checkShadowIsolation(root, opts.shadowDB, opts.dataDir); err != nil {
		return nil, err
	}
	if err := checkShadowPort(opts.port, opts.dataDir); err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("開 shadow 根目錄 %s：%w", root, err)
	}
	work, err := copyShadowDB(dir, opts.shadowDB)
	if err != nil {
		dir.Close()
		return nil, err
	}
	conn, err := openShadowPool(filepath.Join(root, work, db.FileName), opts.dataDir)
	if err != nil {
		_ = dir.RemoveAll(work)
		dir.Close()
		return nil, err
	}
	fail := func(err error) (*core, error) {
		conn.Close()
		_ = dir.RemoveAll(work)
		dir.Close()
		return nil, err
	}
	store, err := db.NewCoreStore(conn)
	if err != nil {
		return fail(err)
	}
	instance, _, err := instanceSlug(root)
	if err != nil {
		return fail(fmt.Errorf("算不出實例名：%w", err))
	}
	c := assembleCore(opts, instance, conn, store)
	c.shadowRoot, c.shadowDir, c.shadowWork = root, dir, work
	return c, nil
}

func assembleCore(opts options, instance string, conn *sql.DB, store *db.CoreStore) *core {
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
		claudeLive: claudelive.NewBaselines(),
		turns:      eventbus.NewTurnBus(),
		holds:      intents.NewHolds(),
		deny:       newDenyPort(opts),
		instance:   instance,
		httpWait:   httpShutdownWait,
		bgWait:     backgroundShutdownWait,
		log:        slog.Default(),
	}
	if opts.shadowRun || opts.live {
		state.Startup.SetReady(false)
	}
	return c
}

func (c *core) dataRoot() string {
	if c.opts.live {
		return c.opts.dataDir
	}
	return c.shadowRoot
}

type drainTask struct {
	name string
	fn   func()
}

func (c *core) addDrain(name string, fn func()) {
	c.onDrain = append(c.onDrain, drainTask{name: name, fn: fn})
}

func (c *core) startDrains() {
	if c.drained {
		return
	}
	c.drained = true
	for i := len(c.onDrain) - 1; i >= 0; i-- {
		d := c.onDrain[i]
		c.state.Background.Go(context.Background(), d.name, func(context.Context) {
			d.fn()
		})
	}
}

func (c *core) closeResources() {
	if !c.drained && len(c.onDrain) > 0 {
		c.startDrains()
		c.state.Background.WaitFor(c.bgWait)
	}
	for i := len(c.onShutdown) - 1; i >= 0; i-- {
		c.onShutdown[i]()
	}
	if c.opts.live {
		c.closeLive()
		return
	}

	c.closeShadowResources()
}

func (c *core) closeShadowResources() {
	if c.opts.live || !db.IsShadow(c.conn) {
		return
	}
	if err := c.conn.Close(); err != nil {
		slog.Warn("關機：shadow DB 關閉失敗", "error", err)
	}
	if c.shadowDir == nil {
		return
	}
	if c.shadowRoot != "" && c.shadowDir.Name() == c.shadowRoot && filepath.Base(c.shadowWork) == c.shadowWork && strings.HasPrefix(c.shadowWork, ".agm-core-") {
		_ = c.shadowDir.RemoveAll(c.shadowWork)
	}
	c.shadowDir.Close()
}

func (c *core) wireDomains() error {
	c.bgCounts = lcaux.NewBackgroundCounts(c.rt.Clock)
	if c.opts.live {
		if err := c.openLiveAPI(); err != nil {
			return err
		}
	} else if c.opts.serveAPI {
		if err := c.openShadowAPI(); err != nil {
			return fmt.Errorf("影子 /api：%w", err)
		}
	}
	for _, d := range domains {
		if err := d.wire(c); err != nil {
			return fmt.Errorf("wire %s: %w", d.name, err)
		}
	}
	return nil
}

func shadowRootOf(shadowDB, liveDataDir string) (string, error) {
	root, err := filepath.EvalSymlinks(filepath.Dir(shadowDB))
	if err != nil {
		return "", fmt.Errorf("解析 shadow 根目錄：%w", err)
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", fmt.Errorf("解析暫存目錄：%w", err)
	}
	live, err := filepath.EvalSymlinks(liveDataDir)
	if err != nil {
		return "", fmt.Errorf("解析正式資料目錄：%w", err)
	}
	switch {
	case root == tmp || !within(root, tmp):
		return "", fmt.Errorf("shadow 根目錄必須是暫存目錄 %s 底下的專用子目錄：%s", tmp, root)
	case within(root, live) || within(live, root):
		return "", fmt.Errorf("shadow 根目錄 %s 不得與正式資料目錄 %s 重疊", root, live)
	}
	return root, nil
}

func copyShadowDB(dir *os.Root, shadowDB string) (string, error) {
	base := filepath.Base(shadowDB)
	link, err := dir.Lstat(base)
	if err != nil {
		return "", fmt.Errorf("shadow 資料庫必須經專用根 %s 開得到：%w", dir.Name(), err)
	}
	if link.Mode()&fs.ModeSymlink != 0 {
		return "", fmt.Errorf("shadow 資料庫不得是符號連結，請直接給已 checkpoint 的離線快照：%s", shadowDB)
	}
	src, err := dir.OpenFile(base, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("shadow 資料庫必須經專用根 %s 開得到：%w", dir.Name(), err)
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || !os.SameFile(link, st) || db.NlinkFile(src, st) != 1 {
		return "", fmt.Errorf("shadow 資料庫 %s 不是專用根 %s 內唯一硬連結的一般檔案", shadowDB, dir.Name())
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		fi, err := dir.Lstat(base + suffix)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if fi.Size() > 0 {
			return "", fmt.Errorf("shadow 資料庫有未合併的 %s，先 checkpoint 再開：%s", suffix, shadowDB)
		}
	}
	tmp, err := os.MkdirTemp(dir.Name(), ".agm-core-*")
	if err != nil {
		return "", fmt.Errorf("建 shadow 私有工作目錄：%w", err)
	}
	work := filepath.Base(tmp)
	if err := copyInto(dir, filepath.Join(work, db.FileName), src); err != nil {
		_ = dir.RemoveAll(work)
		return "", fmt.Errorf("複製 shadow 資料庫到私有工作目錄：%w", err)
	}
	return work, nil
}

func copyInto(dir *os.Root, rel string, src io.Reader) error {
	dst, err := dir.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}

func within(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (c *core) validate() error {
	var problems []string
	problems = append(problems, c.validatePorts()...)
	for _, w := range c.wirings() {
		problems = append(problems, nilFields(reflect.ValueOf(w.value), w.name, true)...)
	}
	problems = append(problems, c.events.inputProblems()...)
	problems = append(problems, c.validateSchedule()...)
	problems = append(problems, c.lcTurn.inputProblems()...)
	problems = append(problems, pendingProblems(c.maint.in, "maint.in", "pendingHerdrMaintInputs", pendingHerdrMaintInputs)...)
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
	return slices.Concat(c.supDomain.wirings(), c.projDomain.wirings(), c.botsDomain.wirings(), c.lifeDomain.wirings(), c.hostDomain.wirings(), c.miscDomain.wirings())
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
		if req, ok := requiredInField(v.Field(i), path+"."+f.Name); ok {
			problems = append(problems, req...)
			continue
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
		if req, ok := requiredInField(fv, fp); ok {
			problems = append(problems, req...)
			continue
		}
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

func (c *core) runLabel() string {
	if c.opts.live {
		return "live"
	}
	return "shadow-run"
}

func (c *core) start(ctx context.Context) error {
	if !c.opts.shadowRun && c.rt.Mode != ports.ModeLive {
		return nil
	}
	c.state.Startup.SetReady(false)
	steps := slices.Clone(c.recover)
	sort.SliceStable(steps, func(i, j int) bool { return steps[i].order < steps[j].order })
	var failed []string
	for _, s := range steps {
		if ctx.Err() != nil {
			c.log.Warn(c.runLabel()+" 復原步驟", "order", s.order, "step", s.name, "result", "skipped_shutdown")
			return ctx.Err()
		}
		began := time.Now()
		if err := s.run(ctx); err != nil {
			failed = append(failed, s.name)
			c.log.Warn(c.runLabel()+" 復原步驟", "order", s.order, "step", s.name, "result", "failed", "error", err, "elapsed", time.Since(began))
			continue
		}
		c.log.Info(c.runLabel()+" 復原步驟", "order", s.order, "step", s.name, "result", "ok", "elapsed", time.Since(began))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(failed) > 0 {
		c.log.Warn(c.runLabel()+" 啟動復原有步驟失敗，不啟動背景迴圈、結束程序", "failed", failed)
		return fmt.Errorf("%s 啟動復原失敗：%s", c.runLabel(), strings.Join(failed, ", "))
	}
	for _, l := range c.loops {
		if l.restartable {
			c.state.Background.SpawnRestartableContext(ctx, l.name, l.run)
		} else {
			c.state.Background.Go(ctx, l.name, l.run)
		}
		c.log.Info(c.runLabel()+" 背景迴圈", "loop", l.name, "restartable", l.restartable, "result", "started")
	}
	c.loopsStarted = true
	c.state.Startup.SetReady(true)
	c.log.Info(c.runLabel()+" 就緒", "steps", len(steps), "loops", len(c.loops))
	return nil
}

func (c *core) shutdown(srv *http.Server) []string {
	c.state.Stop()
	if c.preview.service != nil {
		c.state.Background.Go(context.Background(), "preview-operations", func(context.Context) {
			c.preview.service.Wait()
		})
	}
	c.startDrains()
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
	if c.loopsStarted {
		for _, l := range c.loops {
			result := "joined"
			if slices.Contains(left, l.name) {
				result = "not_joined"
			}
			c.log.Info(c.runLabel()+" 背景迴圈", "loop", l.name, "result", result)
		}
	}
	c.closeResources()
	return left
}
