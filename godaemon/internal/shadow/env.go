package shadow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type CapturedWSEvent struct {
	Seq       ports.EventSeq  `json:"ws_seq"`
	EventKind string          `json:"event_kind"`
	Data      json.RawMessage `json:"data"`
}

type ShadowDBContext struct {
	conn *sql.DB
}

var _ ports.DBContext = (*ShadowDBContext)(nil)

func (c *ShadowDBContext) PortMode() ports.Mode { return ports.ModeReplay }
func (c *ShadowDBContext) DB() *sql.DB          { return c.conn }
func (c *ShadowDBContext) IsShadow() bool       { return db.IsShadow(c.conn) }

type ReplayEventSink struct {
	mu       sync.Mutex
	bus      *eventbus.Bus
	captured []CapturedWSEvent
}

var _ ports.EventSink = (*ReplayEventSink)(nil)

func NewReplayEventSink(bus *eventbus.Bus) *ReplayEventSink {
	if bus == nil {
		bus = eventbus.NewBus()
	}
	return &ReplayEventSink{bus: bus}
}

func (s *ReplayEventSink) PortMode() ports.Mode { return ports.ModeReplay }

func (s *ReplayEventSink) Emit(ctx context.Context, event ports.EventEnvelope) (ports.EventSeq, error) {
	if err := ctx.Err(); err != nil {
		return 0, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	var payload any
	if err := json.Unmarshal([]byte(event.PayloadJSON), &payload); err != nil {
		return 0, ports.NewPortErrorCause(ports.PortInvalidInput, "event payload is not JSON: "+err.Error(), err)
	}
	if _, ok := payload.(map[string]any); !ok {
		return 0, ports.NewPortError(ports.PortInvalidInput, "event payload must be a JSON object")
	}
	return s.EmitPayload(ctx, event.Kind, payload)
}

func (s *ReplayEventSink) EmitPayload(ctx context.Context, kind string, payload any) (ports.EventSeq, error) {
	if err := s.bus.Emit(ctx, kind, payload); err != nil {
		return 0, ports.NewPortErrorCause(ports.PortInvalidInput, err.Error(), err)
	}
	seq := s.bus.CurrentSeq()
	raw, err := json.Marshal(payload)
	if err != nil {
		return seq, ports.NewPortErrorCause(ports.PortInvalidInput, err.Error(), err)
	}
	s.mu.Lock()
	s.captured = append(s.captured, CapturedWSEvent{
		Seq:       seq,
		EventKind: kind,
		Data:      raw,
	})
	s.mu.Unlock()
	return seq, nil
}

func (s *ReplayEventSink) BotStatusChanged(_ context.Context, _ ports.BotID) error {
	return nil
}

func (s *ReplayEventSink) CurrentSeq() ports.EventSeq {
	return s.bus.CurrentSeq()
}

func (s *ReplayEventSink) Captured() []CapturedWSEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CapturedWSEvent, len(s.captured))
	copy(out, s.captured)
	return out
}

type Env struct {
	Bundle      *Bundle
	WorkDir     string
	DBPath      string
	DB          *sql.DB
	Core        *db.CoreStore
	State       *appstate.State
	Bus         *eventbus.Bus
	Events      *ReplayEventSink
	Clock       *ReplayClock
	Herdr       *ReplayHerdr
	LLM         *ReplayLLM
	Runtime     ports.RuntimeSet
	httpMu      sync.Mutex
	httpRecords []CapturedHTTP
	sideMu      sync.Mutex
	sideEffects []CapturedSideEffect
	winMu       sync.Mutex
	curWindow   TimeWindow
	IDs         IDMap
	initialTS   map[string]bool
	cleanup     func()
}

func (e *Env) SetCurrentWindow(w TimeWindow) {
	e.winMu.Lock()
	e.curWindow = w
	e.winMu.Unlock()
}

func (e *Env) CurrentWindow() TimeWindow {
	e.winMu.Lock()
	defer e.winMu.Unlock()
	return e.curWindow
}

func (e *Env) RecordHTTP(rec CapturedHTTP) {
	e.httpMu.Lock()
	e.httpRecords = append(e.httpRecords, rec)
	e.httpMu.Unlock()
}

func (e *Env) CapturedHTTPs() []CapturedHTTP {
	e.httpMu.Lock()
	defer e.httpMu.Unlock()
	out := make([]CapturedHTTP, len(e.httpRecords))
	copy(out, e.httpRecords)
	return out
}

func (e *Env) RecordSideEffect(kind string, payload any) {
	raw, _ := json.Marshal(payload)
	e.sideMu.Lock()
	e.sideEffects = append(e.sideEffects, CapturedSideEffect{Kind: kind, Payload: raw})
	e.sideMu.Unlock()
}

func (e *Env) CapturedSideEffects() []CapturedSideEffect {
	e.sideMu.Lock()
	defer e.sideMu.Unlock()
	out := make([]CapturedSideEffect, len(e.sideEffects))
	copy(out, e.sideEffects)
	return out
}

func (e *Env) Close() {
	if e.State != nil {
		e.State.Stop()
		e.State.Wait()
	}
	if e.WorkDir != "" {
		db.CloseSharedRW(e.WorkDir)
	}
	if e.DB != nil {
		_ = e.DB.Close()
	}
	if e.cleanup != nil {
		e.cleanup()
	}
}

type Driver interface {
	Handle(ctx context.Context, env *Env, entry TraceEntry) (bool, error)
}

type UnattributedWSFilter interface {
	FilterUnattributedWS() bool
}

type DriverFunc func(ctx context.Context, env *Env, entry TraceEntry) (bool, error)

func (f DriverFunc) Handle(ctx context.Context, env *Env, entry TraceEntry) (bool, error) {
	return f(ctx, env, entry)
}

type RunOptions struct {
	BundleDir               string
	LiveDataDir             string
	Driver                  Driver
	LLMEntries              []ReplayLLMEntry
	IgnoreDBColumns         []string
	IgnoreDBTables          []string
	IgnoreWSFields          []string
	BackgroundWSEvents      []string
	RedactContent           bool
	MaskActualDB            *bool
	WriteTimestampWhitelist []string
	DisableTimestampWindows bool
	NormalizeNewULIDs       *bool
	RemapULIDRefs           bool
	TimestampSlackMS        int64
	DerivedTimestamps       []DerivedTimestamp
	Gate1Threshold          float64
	StartTime               time.Time
}

func OpenEnv(bundle *Bundle, liveDataDir string, startTime time.Time, llmEntries []ReplayLLMEntry) (*Env, error) {
	reads, err := bundle.HerdrReads()
	if err != nil {
		return nil, fmt.Errorf("extract herdr reads: %w", err)
	}
	writes, err := bundle.HerdrWriteIntents()
	if err != nil {
		return nil, fmt.Errorf("extract herdr writes: %w", err)
	}

	workDir, err := os.MkdirTemp("", "am-shadow-replay-*")
	if err != nil {
		return nil, fmt.Errorf("create shadow workdir: %w", err)
	}
	var sentinelDir string
	cleanAll := func() {
		_ = os.RemoveAll(workDir)
		if sentinelDir != "" {
			_ = os.RemoveAll(sentinelDir)
		}
	}

	if liveDataDir == "" {
		sentinelDir, err = os.MkdirTemp("", "am-shadow-sentinel-*")
		if err != nil {
			cleanAll()
			return nil, fmt.Errorf("create shadow sentinel dir: %w", err)
		}
		if err := os.WriteFile(db.Path(sentinelDir), nil, 0o600); err != nil {
			cleanAll()
			return nil, fmt.Errorf("create shadow sentinel db: %w", err)
		}
		liveDataDir = sentinelDir
	}

	workDBPath := filepath.Join(workDir, db.FileName)
	if err := copyFile(bundle.InitDBPath, workDBPath); err != nil {
		cleanAll()
		return nil, fmt.Errorf("copy init.sqlite3: %w", err)
	}

	shadowDB, err := db.OpenShadowRW(workDBPath, liveDataDir)
	if err != nil {
		cleanAll()
		return nil, fmt.Errorf("open shadow db: %w", err)
	}
	ids, stamps, err := initialValues(context.Background(), shadowDB)
	if err != nil {
		_ = shadowDB.Close()
		cleanAll()
		return nil, fmt.Errorf("read initial ids: %w", err)
	}
	core, err := db.NewCoreStore(shadowDB)
	if err != nil {
		_ = shadowDB.Close()
		cleanAll()
		return nil, fmt.Errorf("create core store: %w", err)
	}

	if startTime.IsZero() && len(bundle.Trace) > 0 && bundle.Trace[0].TSMs > 0 {
		startTime = time.UnixMilli(bundle.Trace[0].TSMs).UTC()
	}

	bus := eventbus.NewBus()
	events := NewReplayEventSink(bus)
	clock := NewReplayClock(startTime)
	herdr := NewReplayHerdr(reads, writes)
	llm := NewReplayLLM(llmEntries...)
	state := appstate.New("shadow-" + bundle.BootName)
	dbCtx := &ShadowDBContext{conn: shadowDB}

	rt := ports.RuntimeSet{
		Mode:      ports.ModeReplay,
		DBContext: dbCtx,
		Clock:     clock,
		EventSink: events,
		HerdrPort: herdr,
		JudgeLLM:  llm,
	}

	env := &Env{
		Bundle:  bundle,
		WorkDir: workDir,
		DBPath:  workDBPath,
		DB:      shadowDB,
		Core:    core,
		State:   state,
		Bus:     bus,
		Events:  events,
		Clock:   clock,
		Herdr:   herdr,
		LLM:     llm,
		Runtime: rt,
		cleanup: cleanAll,

		initialTS: stamps,
	}
	env.IDs.Fix(ids)
	return env, nil
}

func computeEntryWindow(entry TraceEntry, prevAnchorMS int64) TimeWindow {
	if entry.StartedMS > 0 && entry.TSMs >= entry.StartedMS {
		return TimeWindow{Seq: entry.Seq, StartMS: entry.StartedMS, EndMS: entry.TSMs, Source: "started_ms"}
	}
	if prevAnchorMS > 0 && entry.TSMs >= prevAnchorMS {
		return TimeWindow{Seq: entry.Seq, StartMS: prevAnchorMS, EndMS: entry.TSMs, Source: "prev_trace"}
	}
	return TimeWindow{Seq: entry.Seq, StartMS: entry.TSMs, EndMS: entry.TSMs, Source: "point"}
}

func (opts RunOptions) ComparisonOptions() DiffOptions {
	var whitelist []string
	if !opts.DisableTimestampWindows {
		if len(opts.WriteTimestampWhitelist) > 0 {
			whitelist = normalizeList(opts.WriteTimestampWhitelist)
		} else {
			whitelist = normalizeList(DefaultWriteTimestampFields)
		}
	}
	return DiffOptions{
		IgnoreDBColumns:         opts.IgnoreDBColumns,
		IgnoreDBTables:          opts.IgnoreDBTables,
		IgnoreWSFields:          opts.IgnoreWSFields,
		BackgroundWSEvents:      opts.BackgroundWSEvents,
		RedactContent:           opts.RedactContent,
		WriteTimestampWhitelist: whitelist,
		DisableTimestampWindows: opts.DisableTimestampWindows,
		RemapULIDRefs:           opts.RemapULIDRefs,
		TimestampSlackMS:        opts.TimestampSlackMS,
		DerivedTimestamps:       opts.DerivedTimestamps,
	}
}

func Run(ctx context.Context, opts RunOptions) (Report, error) {
	bundle, err := LoadBundle(opts.BundleDir)
	if err != nil {
		return Report{}, err
	}
	env, err := OpenEnv(bundle, opts.LiveDataDir, opts.StartTime, opts.LLMEntries)
	if err != nil {
		return Report{}, err
	}
	defer env.Close()

	var closer io.Closer
	if c, ok := opts.Driver.(io.Closer); ok {
		closer = c
	}
	if closer != nil {
		defer closer.Close()
	}

	rep := Report{
		BundleDir:  bundle.Dir,
		BootName:   bundle.BootName,
		TraceTotal: len(bundle.Trace),
	}

	var prevAnchorMS int64
	var handledWindows []TimeWindow

	for _, entry := range bundle.Trace {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		win := computeEntryWindow(entry, prevAnchorMS)
		env.SetCurrentWindow(win)
		if entry.TSMs > 0 {
			env.Clock.AdvanceToTSMs(entry.TSMs)
		}
		if entry.Kind == "herdr_event" {
			ev, err := entry.AsHerdrEvent()
			if err != nil {
				return rep, err
			}
			env.Herdr.PushRecordedEvent(ev)
		}
		if opts.Driver == nil {
			rep.TraceSkipped++
		} else {
			handled, err := opts.Driver.Handle(ctx, env, entry)
			if err != nil {
				return rep, fmt.Errorf("handle trace seq %d kind=%s: %w", entry.Seq, entry.Kind, err)
			}
			if handled {
				rep.TraceHandled++
				if win.EndMS > 0 {
					handledWindows = append(handledWindows, win)
				}
			} else {
				rep.TraceSkipped++
			}
		}
		if entry.Kind != "ws_out" && entry.TSMs > 0 {
			prevAnchorMS = entry.TSMs
		}
	}

	initDB, err := sql.Open("sqlite", "file:"+bundle.InitDBPath+"?mode=ro")
	if err != nil {
		return rep, fmt.Errorf("open init.sqlite3: %w", err)
	}
	defer initDB.Close()

	expectedDB, err := sql.Open("sqlite", "file:"+bundle.ExpectedFinalDB+"?mode=ro")
	if err != nil {
		return rep, fmt.Errorf("open expected_final.sqlite3: %w", err)
	}
	defer expectedDB.Close()

	maskActual := true
	if opts.MaskActualDB != nil {
		maskActual = *opts.MaskActualDB
	}
	normULIDs := true
	if opts.NormalizeNewULIDs != nil {
		normULIDs = *opts.NormalizeNewULIDs
	}

	tracker := NewMaskTracker()
	var appliedTS []AppliedTimestampWindow
	normULIDCounts := make(map[string]int)

	filterUnattributed := false
	if p, ok := opts.Driver.(UnattributedWSFilter); ok {
		filterUnattributed = p.FilterUnattributedWS()
	}

	httpRecords := env.CapturedHTTPs()
	diffOpts := opts.ComparisonOptions()
	activeWhitelist := diffOpts.WriteTimestampWhitelist
	diffOpts.FilterUnattributedWS = filterUnattributed
	diffOpts.HTTPRecords = httpRecords
	diffOpts.HandledWindows = handledWindows
	diffOpts.MaskActualDB = maskActual
	diffOpts.NormalizeNewULIDs = normULIDs
	diffOpts.Tracker = tracker
	diffOpts.AppliedTSWindows = &appliedTS
	diffOpts.NormalizedULIDs = normULIDCounts
	diffOpts.ActualIDs = env.IDs.Reverse()
	diffOpts.InitialTimestamps = env.initialTS

	rep.HTTP = DiffHTTP(httpRecords, diffOpts)

	if opts.RemapULIDRefs && normULIDs {
		if diffOpts.refs, err = prepareULIDRefs(ctx, initDB, expectedDB, env.DB, diffOpts); err != nil {
			return rep, fmt.Errorf("pair new ulids: %w", err)
		}
	}
	dbRep, err := DiffDB(ctx, initDB, expectedDB, env.DB, diffOpts)
	if err != nil {
		return rep, fmt.Errorf("diff db: %w", err)
	}
	expWS, err := bundle.WSOuts()
	if err != nil {
		return rep, fmt.Errorf("extract expected ws_out: %w", err)
	}
	expWrites, err := bundle.HerdrWriteIntents()
	if err != nil {
		return rep, fmt.Errorf("extract expected herdr_write_intent: %w", err)
	}

	rep.DB = dbRep
	rep.WS = DiffWSEvents(expWS, env.Events.Captured(), diffOpts)
	rep.Herdr = DiffHerdrWrites(expWrites, env.Herdr.Intents(), opts.RedactContent, tracker)

	if ses := env.CapturedSideEffects(); len(ses) > 0 {
		rep.SideEffects = make(map[string]int)
		for _, se := range ses {
			rep.SideEffects[se.Kind]++
		}
	}

	rep.Transparency = TransparencyReport{
		RedactContent:           opts.RedactContent,
		WriteTimestampWhitelist: activeWhitelist,
		AppliedTimestampWindows: appliedTS,
		NormalizeNewULIDs:       normULIDs,
		MaskedDBColumns:         tracker.sortedDBCols(),
		MaskedJSONKeys:          tracker.sortedJSONKeys(),
	}
	if len(normULIDCounts) > 0 {
		rep.Transparency.NormalizedNewULIDs = normULIDCounts
	}
	if opts.RedactContent {
		rep.Transparency.Notes = append(rep.Transparency.Notes, "redact-content enabled: recorded request content fields are already digests, so content columns match by construction")
	}
	if len(rep.Transparency.MaskedJSONKeys) > 0 {
		rep.Transparency.Notes = append(rep.Transparency.Notes, "sensitive/content JSON keys (including key/*_key) are masked before comparison and cannot reveal raw value diffs")
	}

	FinalizeReport(&rep, opts.Gate1Threshold)
	return rep, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
