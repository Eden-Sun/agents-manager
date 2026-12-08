package codexrollout

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	localHost          = "local"
	historyPageLimit   = uint32(50)
	historyMaxPages    = 4
	historyCallTimeout = 8 * time.Second
)

type Binding struct {
	Host      string
	CodexHome *string
	ThreadID  string
}

func (b Binding) Equal(other Binding) bool {
	if b.Host != other.Host || b.ThreadID != other.ThreadID {
		return false
	}
	if b.CodexHome == nil || other.CodexHome == nil {
		return b.CodexHome == other.CodexHome
	}
	return *b.CodexHome == *other.CodexHome
}

type bindingKey struct {
	host      string
	hasHome   bool
	codexHome string
	threadID  string
}

func (b Binding) key() bindingKey {
	k := bindingKey{host: b.Host, threadID: b.ThreadID}
	if b.CodexHome != nil {
		k.hasHome = true
		k.codexHome = *b.CodexHome
	}
	return k
}

type ItemKindType string

const (
	ItemKindUser      ItemKindType = "user"
	ItemKindAssistant ItemKindType = "assistant"
	ItemKindOther     ItemKindType = "other"
)

type ItemKind struct {
	Type           ItemKindType
	UserParts      []string
	AssistantText  string
	AssistantPhase *string
}

func (k ItemKind) Equal(other ItemKind) bool {
	if k.Type != other.Type {
		return false
	}
	switch k.Type {
	case ItemKindUser:
		return slices.Equal(k.UserParts, other.UserParts)
	case ItemKindAssistant:
		if k.AssistantText != other.AssistantText {
			return false
		}
		if k.AssistantPhase == nil || other.AssistantPhase == nil {
			return k.AssistantPhase == other.AssistantPhase
		}
		return *k.AssistantPhase == *other.AssistantPhase
	case ItemKindOther:
		return true
	default:
		return false
	}
}

type Item struct {
	TurnID string
	ItemID string
	Kind   ItemKind
}

type TurnInfo struct {
	ID     string
	Status string
}

type Page[T any] struct {
	Data       []T
	NextCursor *string
}

type HistoryErrorKind string

const (
	HistoryErrUnavailable HistoryErrorKind = "unavailable"
	HistoryErrRPC         HistoryErrorKind = "rpc"
	HistoryErrMalformed   HistoryErrorKind = "malformed"
)

type HistoryError struct {
	Kind    HistoryErrorKind
	Message string
}

func (e *HistoryError) Error() string {
	switch e.Kind {
	case HistoryErrUnavailable:
		return "unavailable: " + e.Message
	case HistoryErrRPC:
		return "rpc: " + e.Message
	case HistoryErrMalformed:
		return "malformed: " + e.Message
	default:
		return e.Message
	}
}

func newHistoryErr(kind HistoryErrorKind, msg string) *HistoryError {
	return &HistoryError{Kind: kind, Message: msg}
}

type HistoryConn interface {
	ItemsDesc(ctx context.Context, cursor *string, limit uint32) (Page[Item], error)
	TurnsDesc(ctx context.Context, cursor *string, limit uint32) (Page[TurnInfo], error)
	Close() error
}

type HistorySource interface {
	Supports(host string) bool
	Open(ctx context.Context, binding Binding, program string) (HistoryConn, error)
}

type CodexHistoryHost interface {
	Enabled(ctx context.Context) bool
	Source() HistorySource
	BotHost(ctx context.Context, botID string) (string, bool)
	CodexHome(ctx context.Context, bot db.Bot) (string, bool)
	CodexProgram(ctx context.Context) string
}

type CodexHistoryState interface {
	CodexHistory() *HistoryHook
}

type HistoryHook struct {
	mu     sync.RWMutex
	source HistorySource
}

func NewHistoryHook(source HistorySource) *HistoryHook {
	return &HistoryHook{source: source}
}

func (h *HistoryHook) Set(source HistorySource) {
	h.mu.Lock()
	h.source = source
	h.mu.Unlock()
}

func (h *HistoryHook) Get() HistorySource {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.source
}

type Evidence string

const (
	EvidenceStructured Evidence = "structured"
	EvidenceRollout    Evidence = "rollout"
	EvidenceScreen     Evidence = "screen"
)

var (
	structuredHit   atomic.Uint64
	rolloutFallback atomic.Uint64
	screenFallback  atomic.Uint64
	structuredMiss  atomic.Uint64
)

type Counts struct {
	StructuredHit   uint64
	RolloutFallback uint64
	ScreenFallback  uint64
	StructuredMiss  uint64
}

func CurrentCounts() Counts {
	return Counts{
		StructuredHit:   structuredHit.Load(),
		RolloutFallback: rolloutFallback.Load(),
		ScreenFallback:  screenFallback.Load(),
		StructuredMiss:  structuredMiss.Load(),
	}
}

func Note(what string, source Evidence) {
	switch source {
	case EvidenceStructured:
		structuredHit.Add(1)
	case EvidenceRollout:
		rolloutFallback.Add(1)
	case EvidenceScreen:
		screenFallback.Add(1)
	}
	c := CurrentCounts()
	slog.Info(
		"codex evidence source",
		"what", what,
		"source", string(source),
		"structured_hit", c.StructuredHit,
		"rollout_fallback", c.RolloutFallback,
		"screen_fallback", c.ScreenFallback,
		"structured_miss", c.StructuredMiss,
	)
}

func noteMiss(what, why string) {
	structuredMiss.Add(1)
	slog.Debug("codex structured history gave no evidence; falling back", "what", what, "why", why)
}

func parseItemEntry(v any) (Item, bool) {
	turnID, ok := jsonString(v, "turnId")
	if !ok {
		return Item{}, false
	}
	itemObj, ok := jsonAt(v, "item")
	if !ok {
		return Item{}, false
	}
	itemID, ok := jsonString(itemObj, "id")
	if !ok {
		return Item{}, false
	}
	itemType, ok := jsonString(itemObj, "type")
	if !ok {
		return Item{}, false
	}
	var kind ItemKind
	switch itemType {
	case "userMessage":
		var parts []string
		if rawParts, ok := jsonArray(itemObj, "content"); ok {
			parts = make([]string, 0, len(rawParts))
			for _, p := range rawParts {
				if pt, ok := jsonString(p, "type"); ok && pt == "text" {
					if text, ok := jsonString(p, "text"); ok {
						parts = append(parts, text)
					}
				}
			}
		} else {
			parts = []string{}
		}
		kind = ItemKind{Type: ItemKindUser, UserParts: parts}
	case "agentMessage":
		text, _ := jsonString(itemObj, "text")
		var phasePtr *string
		if phase, ok := jsonString(itemObj, "phase"); ok {
			phasePtr = &phase
		}
		kind = ItemKind{Type: ItemKindAssistant, AssistantText: text, AssistantPhase: phasePtr}
	default:
		kind = ItemKind{Type: ItemKindOther}
	}
	return Item{TurnID: turnID, ItemID: itemID, Kind: kind}, true
}

func ParseItemsPage(result any) (Page[Item], error) {
	rawData, ok := jsonArray(result, "data")
	if !ok {
		return Page[Item]{}, newHistoryErr(HistoryErrMalformed, "no data array")
	}
	items := make([]Item, 0, len(rawData))
	for _, entry := range rawData {
		item, ok := parseItemEntry(entry)
		if !ok {
			return Page[Item]{}, newHistoryErr(HistoryErrMalformed, "bad item entry")
		}
		items = append(items, item)
	}
	var nextCursor *string
	if nc, ok := jsonString(result, "nextCursor"); ok {
		nextCursor = &nc
	}
	return Page[Item]{Data: items, NextCursor: nextCursor}, nil
}

func ParseTurnsPage(result any) (Page[TurnInfo], error) {
	rawData, ok := jsonArray(result, "data")
	if !ok {
		return Page[TurnInfo]{}, newHistoryErr(HistoryErrMalformed, "no data array")
	}
	turns := make([]TurnInfo, 0, len(rawData))
	for _, entry := range rawData {
		id, idOK := jsonString(entry, "id")
		status, stOK := jsonString(entry, "status")
		if !idOK || !stOK {
			return Page[TurnInfo]{}, newHistoryErr(HistoryErrMalformed, "bad turn entry")
		}
		turns = append(turns, TurnInfo{ID: id, Status: status})
	}
	var nextCursor *string
	if nc, ok := jsonString(result, "nextCursor"); ok {
		nextCursor = &nc
	}
	return Page[TurnInfo]{Data: turns, NextCursor: nextCursor}, nil
}

func IsUserText(item Item, text string) bool {
	if item.Kind.Type != ItemKindUser {
		return false
	}
	if slices.Contains(item.Kind.UserParts, text) {
		return true
	}
	return len(item.Kind.UserParts) > 1 && strings.Join(item.Kind.UserParts, "") == text
}

type Mark struct {
	Binding Binding
	After   *string
}

func newestItem(ctx context.Context, conn HistoryConn) (*string, error) {
	page, err := conn.ItemsDesc(ctx, nil, 1)
	if err != nil {
		return nil, err
	}
	if len(page.Data) == 0 {
		return nil, nil
	}
	id := page.Data[0].ItemID
	return &id, nil
}

func itemsSince(ctx context.Context, conn HistoryConn, after *string) ([]Item, error) {
	var newer []Item
	var cursor *string
	for range historyMaxPages {
		page, err := conn.ItemsDesc(ctx, cursor, historyPageLimit)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Data {
			if after != nil && item.ItemID == *after {
				slices.Reverse(newer)
				return newer, nil
			}
			newer = append(newer, item)
		}
		if page.NextCursor == nil {
			if after == nil {
				slices.Reverse(newer)
				return newer, nil
			}
			return nil, newHistoryErr(HistoryErrMalformed, "baseline item not in history")
		}
		c := *page.NextCursor
		cursor = &c
	}
	return nil, newHistoryErr(HistoryErrMalformed, "baseline item not within the page budget")
}

func isValidThreadID(id string) bool {
	if id == "" {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func Eligible(ctx context.Context, hostEnv CodexHistoryHost, bot db.Bot, run db.Run) (HistorySource, Binding, bool) {
	if hostEnv == nil || bot.Kind != "codex" || !hostEnv.Enabled(ctx) {
		return nil, Binding{}, false
	}
	source := hostEnv.Source()
	if source == nil {
		return nil, Binding{}, false
	}
	if run.NativeSessionID == nil {
		return nil, Binding{}, false
	}
	threadID := strings.TrimSpace(*run.NativeSessionID)
	if !isValidThreadID(threadID) {
		return nil, Binding{}, false
	}
	host, ok := hostEnv.BotHost(ctx, bot.ID)
	if !ok || !source.Supports(host) {
		return nil, Binding{}, false
	}
	var codexHome *string
	if host == localHost {
		if home, ok := hostEnv.CodexHome(ctx, bot); ok {
			codexHome = &home
		}
	}
	return source, Binding{Host: host, CodexHome: codexHome, ThreadID: threadID}, true
}

func MarkBaseline(ctx context.Context, hostEnv CodexHistoryHost, bot db.Bot, run db.Run) (*Mark, bool) {
	source, binding, ok := Eligible(ctx, hostEnv, bot, run)
	if !ok {
		return nil, false
	}
	program := hostEnv.CodexProgram(ctx)
	conn, err := source.Open(ctx, binding, program)
	if err != nil {
		noteMiss("mark", err.Error())
		return nil, false
	}
	defer conn.Close()
	after, err := newestItem(ctx, conn)
	if err != nil {
		noteMiss("mark", err.Error())
		return nil, false
	}
	if after == nil {
		noteMiss("mark", "empty history gives no baseline")
		return nil, false
	}
	return &Mark{Binding: binding, After: after}, true
}

func PromptLanded(ctx context.Context, hostEnv CodexHistoryHost, mark Mark, conn *HistoryConn, text string) bool {
	if hostEnv == nil {
		return false
	}
	source := hostEnv.Source()
	if source == nil {
		return false
	}
	if *conn == nil {
		program := hostEnv.CodexProgram(ctx)
		opened, err := source.Open(ctx, mark.Binding, program)
		if err != nil {
			noteMiss("delivery", err.Error())
			return false
		}
		*conn = opened
	}
	items, err := itemsSince(ctx, *conn, mark.After)
	if err != nil {
		_ = (*conn).Close()
		*conn = nil
		noteMiss("delivery", err.Error())
		return false
	}
	for _, item := range items {
		if IsUserText(item, text) {
			return true
		}
	}
	noteMiss("delivery", "prompt not in history yet")
	return false
}

func ReplyAfter(newestFirst []Item, sent []string) (string, bool) {
	start := -1
	for i, item := range newestFirst {
		for _, s := range sent {
			if IsUserText(item, s) {
				start = i
				break
			}
		}
		if start >= 0 {
			break
		}
	}
	if start < 0 {
		return "", false
	}
	ours := newestFirst[start]
	for i := start - 1; i >= 0; i-- {
		item := newestFirst[i]
		switch item.Kind.Type {
		case ItemKindUser:
			return "", false
		case ItemKindAssistant:
			if item.TurnID == ours.TurnID &&
				item.Kind.AssistantPhase != nil &&
				*item.Kind.AssistantPhase == "final_answer" &&
				strings.TrimSpace(item.Kind.AssistantText) != "" {
				return item.Kind.AssistantText, true
			}
		case ItemKindOther:
		}
	}
	return "", false
}

func readBackTo(ctx context.Context, conn HistoryConn, sent []string) ([]Item, error) {
	var all []Item
	var cursor *string
	for range historyMaxPages {
		page, err := conn.ItemsDesc(ctx, cursor, historyPageLimit)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		for _, item := range all {
			for _, s := range sent {
				if IsUserText(item, s) {
					return all, nil
				}
			}
		}
		if page.NextCursor == nil {
			return all, nil
		}
		c := *page.NextCursor
		cursor = &c
	}
	return all, nil
}

func ExactReply(ctx context.Context, hostEnv CodexHistoryHost, bot db.Bot, run db.Run, sent []string) (string, bool) {
	source, binding, ok := Eligible(ctx, hostEnv, bot, run)
	if !ok {
		return "", false
	}
	program := hostEnv.CodexProgram(ctx)
	conn, err := source.Open(ctx, binding, program)
	if err != nil {
		noteMiss("reply", err.Error())
		return "", false
	}
	defer conn.Close()
	items, err := readBackTo(ctx, conn, sent)
	if err != nil {
		noteMiss("reply", err.Error())
		return "", false
	}
	reply, ok := ReplyAfter(items, sent)
	if !ok {
		noteMiss("reply", "no final answer after our prompt")
		return "", false
	}
	Note("reply", EvidenceStructured)
	return reply, true
}

func InterruptedAfter(ctx context.Context, hostEnv CodexHistoryHost, bot db.Bot, run db.Run, sent []string) bool {
	source, binding, ok := Eligible(ctx, hostEnv, bot, run)
	if !ok {
		return false
	}
	program := hostEnv.CodexProgram(ctx)
	conn, err := source.Open(ctx, binding, program)
	if err != nil {
		noteMiss("interrupt", err.Error())
		return false
	}
	defer conn.Close()
	items, err := readBackTo(ctx, conn, sent)
	if err != nil {
		noteMiss("interrupt", err.Error())
		return false
	}
	var ours *Item
	for i := range items {
		for _, s := range sent {
			if IsUserText(items[i], s) {
				ours = &items[i]
				break
			}
		}
		if ours != nil {
			break
		}
	}
	if ours == nil {
		noteMiss("interrupt", "turn not interrupted or not found")
		return false
	}
	var cursor *string
	for range historyMaxPages {
		page, err := conn.TurnsDesc(ctx, cursor, historyPageLimit)
		if err != nil {
			noteMiss("interrupt", err.Error())
			return false
		}
		for _, t := range page.Data {
			if t.ID == ours.TurnID {
				if t.Status == "interrupted" {
					Note("interrupt", EvidenceStructured)
					return true
				}
				noteMiss("interrupt", "turn not interrupted or not found")
				return false
			}
		}
		if page.NextCursor == nil {
			break
		}
		c := *page.NextCursor
		cursor = &c
	}
	noteMiss("interrupt", "turn not interrupted or not found")
	return false
}

type StdioProcess interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Kill() error
}

type StdioLauncher interface {
	Start(ctx context.Context, program string, args []string, env map[string]string) (StdioProcess, error)
}

type AppServerSource struct {
	Launcher      StdioLauncher
	ClientVersion string
	CallTimeout   time.Duration
}

func (s *AppServerSource) Supports(host string) bool {
	return host == localHost
}

func (s *AppServerSource) timeout() time.Duration {
	if s != nil && s.CallTimeout > 0 {
		return s.CallTimeout
	}
	return historyCallTimeout
}

func (s *AppServerSource) Open(ctx context.Context, binding Binding, program string) (HistoryConn, error) {
	if s == nil || s.Launcher == nil {
		return nil, newHistoryErr(HistoryErrUnavailable, "no stdio launcher")
	}
	tctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	return startAppServerConn(tctx, s.Launcher, program, binding, s.ClientVersion, s.timeout())
}

type appServerConn struct {
	proc        StdioProcess
	stdin       io.WriteCloser
	reader      *bufio.Reader
	threadID    string
	nextID      uint64
	callTimeout time.Duration
	mu          sync.Mutex
	closed      bool
}

func startAppServerConn(
	ctx context.Context,
	launcher StdioLauncher,
	program string,
	binding Binding,
	clientVersion string,
	callTimeout time.Duration,
) (*appServerConn, error) {
	var env map[string]string
	if binding.CodexHome != nil {
		env = map[string]string{"CODEX_HOME": *binding.CodexHome}
	}
	proc, err := launcher.Start(ctx, program, []string{"app-server"}, env)
	if err != nil {
		var he *HistoryError
		if errors.As(err, &he) {
			return nil, he
		}
		return nil, newHistoryErr(HistoryErrUnavailable, fmt.Sprintf("spawn %s: %s", program, err))
	}
	stdin := proc.Stdin()
	stdout := proc.Stdout()
	if stdin == nil {
		_ = proc.Kill()
		return nil, newHistoryErr(HistoryErrUnavailable, "no stdin")
	}
	if stdout == nil {
		_ = proc.Kill()
		return nil, newHistoryErr(HistoryErrUnavailable, "no stdout")
	}
	conn := &appServerConn{
		proc:        proc,
		stdin:       stdin,
		reader:      bufio.NewReader(stdout),
		threadID:    binding.ThreadID,
		nextID:      1,
		callTimeout: callTimeout,
	}
	initParams := map[string]any{
		"clientInfo": map[string]any{
			"name":    "agents-manager",
			"title":   nil,
			"version": clientVersion,
		},
	}
	if _, err := conn.request(ctx, "initialize", initParams); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := conn.notify("initialized"); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (c *appServerConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.proc != nil {
		return c.proc.Kill()
	}
	return nil
}

func (c *appServerConn) send(v any) error {
	raw, err := serdejson.MarshalString(v)
	if err != nil {
		return newHistoryErr(HistoryErrRPC, "encode: "+err.Error())
	}
	if _, err := io.WriteString(c.stdin, raw+"\n"); err != nil {
		return newHistoryErr(HistoryErrRPC, "write: "+err.Error())
	}
	return nil
}

func (c *appServerConn) notify(method string) error {
	return c.send(map[string]any{"method": method})
}

func (c *appServerConn) request(ctx context.Context, method string, params any) (any, error) {
	id := c.nextID
	c.nextID++
	if err := c.send(map[string]any{
		"id":     id,
		"method": method,
		"params": params,
	}); err != nil {
		return nil, err
	}
	tctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-tctx.Done():
			_ = c.Close()
		case <-done:
		}
	}()

	for {
		line, err := c.reader.ReadString('\n')
		if tctx.Err() != nil {
			return nil, newHistoryErr(HistoryErrRPC, method+" timed out")
		}
		if err != nil && !(err == io.EOF && len(line) > 0) {
			if err == io.EOF {
				return nil, newHistoryErr(HistoryErrRPC, "app-server closed")
			}
			return nil, newHistoryErr(HistoryErrRPC, "read: "+err.Error())
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if err == io.EOF {
				return nil, newHistoryErr(HistoryErrRPC, "app-server closed")
			}
			continue
		}
		v, ok := decodeJSON(trimmed)
		if !ok {
			if err == io.EOF {
				return nil, newHistoryErr(HistoryErrRPC, "app-server closed")
			}
			continue
		}
		if _, hasMethod := jsonAt(v, "method"); hasMethod {
			continue
		}
		gotID, hasID := jsonUint64(v, "id")
		if !hasID || gotID != id {
			continue
		}
		if errObj, hasErr := jsonAt(v, "error"); hasErr && errObj != nil {
			msg, ok := jsonString(errObj, "message")
			if !ok {
				msg = "error"
			}
			return nil, newHistoryErr(HistoryErrRPC, msg)
		}
		res, hasRes := jsonAt(v, "result")
		if !hasRes {
			return nil, newHistoryErr(HistoryErrMalformed, "response without result")
		}
		return res, nil
	}
}

func (c *appServerConn) ItemsDesc(ctx context.Context, cursor *string, limit uint32) (Page[Item], error) {
	params := map[string]any{
		"threadId":      c.threadID,
		"limit":         limit,
		"sortDirection": "desc",
		"cursor":        cursor,
	}
	res, err := c.request(ctx, "thread/items/list", params)
	if err != nil {
		return Page[Item]{}, err
	}
	return ParseItemsPage(res)
}

func (c *appServerConn) TurnsDesc(ctx context.Context, cursor *string, limit uint32) (Page[TurnInfo], error) {
	params := map[string]any{
		"threadId":      c.threadID,
		"limit":         limit,
		"sortDirection": "desc",
		"cursor":        cursor,
	}
	res, err := c.request(ctx, "thread/turns/list", params)
	if err != nil {
		return Page[TurnInfo]{}, err
	}
	return ParseTurnsPage(res)
}

type stubArrival struct {
	openCount uint64
	binding   Binding
	turn      string
	id        string
	text      string
}

type StubSource struct {
	mu       sync.Mutex
	Opens    atomic.Uint64
	items    map[bindingKey][]Item
	turns    map[bindingKey][]TurnInfo
	fail     bool
	remoteOK bool
	stalled  bool
	arrivals []stubArrival
}

func NewStubSource() *StubSource {
	return &StubSource{
		items:    make(map[bindingKey][]Item),
		turns:    make(map[bindingKey][]TurnInfo),
		remoteOK: true,
	}
}

func NewLocalOnlyStubSource() *StubSource {
	s := NewStubSource()
	s.remoteOK = false
	return s
}

func (s *StubSource) Push(b Binding, turn, id string, kind ItemKind) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := b.key()
	cur := s.items[k]
	next := make([]Item, 0, len(cur)+1)
	next = append(next, Item{TurnID: turn, ItemID: id, Kind: kind})
	next = append(next, cur...)
	s.items[k] = next
}

func (s *StubSource) PushUser(b Binding, turn, id, text string) {
	s.Push(b, turn, id, ItemKind{Type: ItemKindUser, UserParts: []string{text}})
}

func (s *StubSource) PushFinal(b Binding, turn, id, text string) {
	phase := "final_answer"
	s.Push(b, turn, id, ItemKind{Type: ItemKindAssistant, AssistantText: text, AssistantPhase: &phase})
}

func (s *StubSource) SetTurn(b Binding, id, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := b.key()
	cur := s.turns[k]
	next := make([]TurnInfo, 0, len(cur)+1)
	next = append(next, TurnInfo{ID: id, Status: status})
	next = append(next, cur...)
	s.turns[k] = next
}

func (s *StubSource) ArriveOnOpen(n uint64, b Binding, turn, id, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.arrivals = append(s.arrivals, stubArrival{openCount: n, binding: b, turn: turn, id: id, text: text})
}

func (s *StubSource) Fail(on bool) {
	s.mu.Lock()
	s.fail = on
	s.mu.Unlock()
}

func (s *StubSource) Stall(on bool) {
	s.mu.Lock()
	s.stalled = on
	s.mu.Unlock()
}

func (s *StubSource) Supports(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return host == localHost || s.remoteOK
}

func (s *StubSource) Open(_ context.Context, binding Binding, _ string) (HistoryConn, error) {
	n := s.Opens.Add(1)
	s.mu.Lock()
	if s.fail {
		s.mu.Unlock()
		return nil, newHistoryErr(HistoryErrRPC, "stub open failed")
	}
	var due []stubArrival
	var rest []stubArrival
	for _, a := range s.arrivals {
		if a.openCount <= n {
			due = append(due, a)
		} else {
			rest = append(rest, a)
		}
	}
	s.arrivals = rest
	s.mu.Unlock()
	for _, a := range due {
		s.PushUser(a.binding, a.turn, a.id, a.text)
	}
	return &stubConn{src: s, binding: binding}, nil
}

type stubConn struct {
	src     *StubSource
	binding Binding
}

func stubPage[T any](all []T, cursor *string, limit uint32) Page[T] {
	start := 0
	if cursor != nil {
		if parsed, err := strconv.Atoi(*cursor); err == nil && parsed >= 0 {
			start = parsed
		}
	}
	if start > len(all) {
		start = len(all)
	}
	end := min(start+int(limit), len(all))
	out := make([]T, end-start)
	copy(out, all[start:end])
	var nextCursor *string
	if end < len(all) {
		nc := strconv.Itoa(end)
		nextCursor = &nc
	}
	return Page[T]{Data: out, NextCursor: nextCursor}
}

func (c *stubConn) ItemsDesc(_ context.Context, cursor *string, limit uint32) (Page[Item], error) {
	c.src.mu.Lock()
	defer c.src.mu.Unlock()
	if c.src.fail {
		return Page[Item]{}, newHistoryErr(HistoryErrRPC, "stub rpc error")
	}
	if c.src.stalled {
		return Page[Item]{Data: []Item{}}, nil
	}
	all := c.src.items[c.binding.key()]
	return stubPage(all, cursor, limit), nil
}

func (c *stubConn) TurnsDesc(_ context.Context, cursor *string, limit uint32) (Page[TurnInfo], error) {
	c.src.mu.Lock()
	defer c.src.mu.Unlock()
	if c.src.fail {
		return Page[TurnInfo]{}, newHistoryErr(HistoryErrRPC, "stub rpc error")
	}
	all := c.src.turns[c.binding.key()]
	return stubPage(all, cursor, limit), nil
}

func (c *stubConn) Close() error {
	return nil
}
