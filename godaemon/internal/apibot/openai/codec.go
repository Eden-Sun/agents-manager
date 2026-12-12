package openai

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	ResponsesPath = "/v1/responses"
	DefaultEffort = "medium"
)

func EffortsForModel(model string) ([]string, bool) {
	return config.OpenAIAPIEffortsForModel(model)
}

func ResolveEffort(model string, requested *string) (string, error) {
	list, ok := EffortsForModel(model)
	if !ok {
		return "", &CodecError{Kind: ErrUnsupportedModel, Model: model}
	}
	want := DefaultEffort
	if requested != nil {
		want = *requested
	}
	for _, e := range list {
		if e == want {
			return e, nil
		}
	}
	return "", &CodecError{Kind: ErrUnsupportedEffort, Model: model, Effort: want}
}

type CodecErrorKind int

const (
	ErrUnsupportedModel CodecErrorKind = iota + 1
	ErrUnsupportedEffort
	ErrUnpairedToolCall
	ErrBadReplayItem
	ErrDuplicateCallID
	ErrBadToolArguments
	ErrMissingUsage
	ErrProtocol
	ErrSse
)

type CodecError struct {
	Kind   CodecErrorKind
	Model  string
	Effort string
	Detail string
	SseErr *SseError
}

func (e *CodecError) Error() string {
	switch e.Kind {
	case ErrUnsupportedModel:
		return "unsupported model: " + core.SafeLabel(e.Model)
	case ErrUnsupportedEffort:
		return fmt.Sprintf("unsupported effort %s for model %s", core.SafeLabel(e.Effort), core.SafeLabel(e.Model))
	case ErrUnpairedToolCall:
		return "unpaired tool call: " + core.SafeLabel(e.Detail)
	case ErrBadReplayItem:
		return "bad replay item: " + core.SafeLabel(e.Detail)
	case ErrDuplicateCallID:
		return "duplicate call_id: " + core.SafeLabel(e.Detail)
	case ErrBadToolArguments:
		return "bad tool arguments: " + core.SafeLabel(e.Detail)
	case ErrMissingUsage:
		return "missing usage"
	case ErrProtocol:
		return "protocol error: " + core.SafeLabel(e.Detail)
	case ErrSse:
		if e.SseErr != nil {
			return e.SseErr.Error()
		}
		return "sse error"
	default:
		return "codec error"
	}
}

func (e CodecError) String() string {
	sse := "None"
	if e.SseErr != nil {
		sse = "Some(<kind>)"
	}
	return fmt.Sprintf("CodecError { kind: %d, model: %s, effort: %s, detail: %s, sse_err: %s }",
		e.Kind, core.SafeLabel(e.Model), core.SafeLabel(e.Effort), core.SafeLabel(e.Detail), sse)
}

func (e CodecError) GoString() string { return "openai." + e.String() }

func (e CodecError) LogValue() slog.Value { return slog.StringValue(e.String()) }

func (e *CodecError) Is(target error) bool {
	o, ok := target.(*CodecError)
	if !ok || e.Kind != o.Kind {
		return false
	}
	if o.Model != "" && e.Model != o.Model {
		return false
	}
	if o.Effort != "" && e.Effort != o.Effort {
		return false
	}
	if o.Detail != "" && e.Detail != o.Detail {
		return false
	}
	if o.SseErr != nil && (e.SseErr == nil || e.SseErr.Kind != o.SseErr.Kind) {
		return false
	}
	return true
}

func (e *CodecError) Unwrap() error {
	if e.SseErr != nil {
		return e.SseErr
	}
	return nil
}

type ReplayItem struct {
	raw map[string]any
}

func NewReplayItem(item any) (ReplayItem, error) {
	obj, ok := item.(map[string]any)
	if ok {
		kind, hasKind := obj["type"].(string)
		if hasKind && (kind == "message" || kind == "reasoning" || kind == "function_call") {
			return ReplayItem{raw: obj}, nil
		}
		return ReplayItem{}, &CodecError{Kind: ErrBadReplayItem, Detail: fmt.Sprintf("unsupported item type %q", kind)}
	}
	return ReplayItem{}, &CodecError{Kind: ErrBadReplayItem, Detail: "unsupported item type"}
}

func (r ReplayItem) Kind() string {
	if r.raw == nil {
		return ""
	}
	k, _ := r.raw["type"].(string)
	return k
}

func (r ReplayItem) CallID() (string, bool) {
	if r.raw == nil {
		return "", false
	}
	id, ok := r.raw["call_id"].(string)
	return id, ok
}

func (r ReplayItem) ToCheckpointValue() map[string]any {
	return r.raw
}

func (r ReplayItem) String() string {
	return fmt.Sprintf("ReplayItem(%s, <redacted>)", core.TypeLabel(r.Kind()))
}

func (r ReplayItem) GoString() string {
	return r.String()
}

func (r ReplayItem) LogValue() slog.Value {
	return slog.StringValue(r.String())
}

type InputItemKind int

const (
	InputUser InputItemKind = iota + 1
	InputReplay
	InputToolOutput
)

type InputItem struct {
	Kind   InputItemKind
	Text   string
	Replay ReplayItem
	CallID string
	Output string
}

func UserInput(text string) InputItem {
	return InputItem{Kind: InputUser, Text: text}
}

func ReplayInput(item ReplayItem) InputItem {
	return InputItem{Kind: InputReplay, Replay: item}
}

func ToolOutputInput(callID, output string) InputItem {
	return InputItem{Kind: InputToolOutput, CallID: callID, Output: output}
}

func (i InputItem) String() string {
	switch i.Kind {
	case InputUser:
		return fmt.Sprintf("InputItem { kind: \"user\", text: <str len=%d> }", len(i.Text))
	case InputReplay:
		return fmt.Sprintf("InputItem { kind: \"replay\", item: %s }", i.Replay.String())
	case InputToolOutput:
		return fmt.Sprintf("InputItem { kind: \"tool_output\", output: <str len=%d> }", len(i.Output))
	default:
		return "InputItem { kind: \"?\" }"
	}
}

func (i InputItem) GoString() string {
	return i.String()
}

func (i InputItem) LogValue() slog.Value {
	return slog.StringValue(i.String())
}

type ToolSpec struct {
	Name        string
	Description string
	Parameters  map[string]any
}

type Request struct {
	Model           string
	Instructions    string
	Input           []InputItem
	Tools           []ToolSpec
	Effort          *string
	MaxOutputTokens uint64
}

func (r Request) String() string {
	return fmt.Sprintf("Request { model: %s, instructions: <str len=%d>, input: <len=%d>, tools: <len=%d>, max_output_tokens: %d }",
		core.SafeLabel(r.Model), len(r.Instructions), len(r.Input), len(r.Tools), r.MaxOutputTokens)
}

func (r Request) GoString() string {
	return r.String()
}

func (r Request) LogValue() slog.Value {
	return slog.StringValue(r.String())
}

func (r *Request) Body() ([]byte, error) {
	effort, err := ResolveEffort(r.Model, r.Effort)
	if err != nil {
		return nil, err
	}
	if err := r.checkPairing(); err != nil {
		return nil, err
	}
	input := make([]any, 0, len(r.Input))
	for _, item := range r.Input {
		switch item.Kind {
		case InputUser:
			input = append(input, map[string]any{
				"type": "message",
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_text", "text": item.Text},
				},
			})
		case InputReplay:
			input = append(input, item.Replay.raw)
		case InputToolOutput:
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": item.CallID,
				"output":  item.Output,
			})
		default:
			return nil, &CodecError{Kind: ErrProtocol, Detail: "invalid input item"}
		}
	}
	tools := make([]any, 0, len(r.Tools))
	for _, t := range r.Tools {
		tools = append(tools, map[string]any{
			"type":        "function",
			"name":        t.Name,
			"description": t.Description,
			"parameters":  t.Parameters,
			"strict":      false,
		})
	}
	body := map[string]any{
		"model":             r.Model,
		"instructions":      r.Instructions,
		"input":             input,
		"reasoning":         map[string]any{"effort": effort},
		"max_output_tokens": r.MaxOutputTokens,
		"stream":            true,
		"store":             false,
		"include":           []any{"reasoning.encrypted_content"},
	}
	if len(tools) > 0 {
		body["tools"] = tools
		body["parallel_tool_calls"] = true
	}
	wire, err := serdejson.Marshal(body)
	if err != nil {
		return nil, &CodecError{Kind: ErrProtocol, Detail: err.Error()}
	}
	return wire, nil
}

func (r *Request) checkPairing() error {
	calls := make(map[string]struct{})
	var callOrder []string
	outputs := make(map[string]struct{})
	for _, item := range r.Input {
		switch item.Kind {
		case InputReplay:
			if item.Replay.Kind() == "function_call" {
				id, ok := item.Replay.CallID()
				if !ok {
					return &CodecError{Kind: ErrBadReplayItem, Detail: "function_call without call_id"}
				}
				if _, exists := calls[id]; exists {
					return &CodecError{Kind: ErrDuplicateCallID, Detail: id}
				}
				calls[id] = struct{}{}
				callOrder = append(callOrder, id)
			}
		case InputToolOutput:
			if _, ok := calls[item.CallID]; !ok {
				return &CodecError{Kind: ErrUnpairedToolCall, Detail: item.CallID}
			}
			if _, dup := outputs[item.CallID]; dup {
				return &CodecError{Kind: ErrUnpairedToolCall, Detail: item.CallID}
			}
			outputs[item.CallID] = struct{}{}
		case InputUser:
		}
	}
	for _, id := range callOrder {
		if _, ok := outputs[id]; !ok {
			return &CodecError{Kind: ErrUnpairedToolCall, Detail: id}
		}
	}
	return nil
}

type ToolCall struct {
	CallID    string
	Name      string
	Arguments map[string]any
}

func (c ToolCall) String() string {
	return fmt.Sprintf("ToolCall { name_len: %d, arguments: <object keys=%d> }",
		len(c.Name), len(c.Arguments))
}

func (c ToolCall) GoString() string {
	return c.String()
}

func (c ToolCall) LogValue() slog.Value {
	return slog.StringValue(c.String())
}

type StopKind int

const (
	StopEndTurn StopKind = iota + 1
	StopToolUse
	StopRefusal
)

type ModelOutput struct {
	ResponseID  *string
	Text        string
	Refusal     *string
	ToolCalls   []ToolCall
	Replay      []ReplayItem
	Usage       Usage
	UsageErr    error
	ServiceTier *string
	Model       *string
	Stop        StopKind
}

func (m ModelOutput) String() string {
	respID := "None"
	if m.ResponseID != nil {
		respID = "Some(" + core.SafeLabel(*m.ResponseID) + ")"
	}
	return fmt.Sprintf("ModelOutput{response_id=%s, text_len=%d, refusal=%v, tool_calls=%d, replay=%d, stop=%d}",
		respID, len(m.Text), m.Refusal != nil, len(m.ToolCalls), len(m.Replay), m.Stop)
}

func (m ModelOutput) GoString() string {
	return m.String()
}

func (m ModelOutput) LogValue() slog.Value {
	return slog.StringValue(m.String())
}

type IncompleteReasonKind int

const (
	IncompleteMaxOutputTokens IncompleteReasonKind = iota + 1
	IncompleteContentFilter
	IncompleteOther
)

type IncompleteReason struct {
	Kind  IncompleteReasonKind
	Other string
}

type OutcomeKind int

const (
	OutcomeCompleted OutcomeKind = iota + 1
	OutcomeIncomplete
	OutcomeFailed
	OutcomeTruncated
)

type Outcome struct {
	Kind            OutcomeKind
	Output          *ModelOutput
	Reason          IncompleteReason
	PartialToolCall bool
	Code            string
	Message         string
	Class           ErrorClass
}

func (o Outcome) String() string {
	switch o.Kind {
	case OutcomeCompleted:
		if o.Output != nil {
			return fmt.Sprintf("OutcomeCompleted(%s)", o.Output.String())
		}
		return "OutcomeCompleted(<nil>)"
	case OutcomeIncomplete:
		outStr := "<nil>"
		if o.Output != nil {
			outStr = o.Output.String()
		}
		return fmt.Sprintf("OutcomeIncomplete(reason_kind=%d, partial=%v, %s)", o.Reason.Kind, o.PartialToolCall, outStr)
	case OutcomeFailed:
		return fmt.Sprintf("OutcomeFailed(code=%s, class_kind=%d)", core.SafeLabel(o.Code), o.Class.Kind)
	case OutcomeTruncated:
		return "OutcomeTruncated"
	default:
		return "Outcome(?)"
	}
}

func (o Outcome) GoString() string {
	return o.String()
}

func (o Outcome) LogValue() slog.Value {
	return slog.StringValue(o.String())
}

type UpdateKind int

const (
	UpdateTextDelta UpdateKind = iota + 1
	UpdateActivity
)

type Update struct {
	Kind  UpdateKind
	Delta string
	Bytes int
}

func (u Update) String() string {
	switch u.Kind {
	case UpdateTextDelta:
		return fmt.Sprintf("Update { kind: \"text_delta\", delta: <str len=%d> }", len(u.Delta))
	case UpdateActivity:
		return fmt.Sprintf("Update { kind: \"activity\", bytes: %d }", u.Bytes)
	default:
		return "Update { kind: \"?\" }"
	}
}

func (u Update) GoString() string {
	return u.String()
}

func (u Update) LogValue() slog.Value {
	return slog.StringValue(u.String())
}

type itemState struct {
	item     any
	text     strings.Builder
	args     strings.Builder
	argsDone *string
}

func (a ResponseAssembler) String() string {
	id := "None"
	if a.responseID != nil {
		id = "Some(" + core.SafeLabel(*a.responseID) + ")"
	}
	terminal := "None"
	if a.terminal != nil {
		terminal = fmt.Sprintf("Some(kind=%d)", a.terminal.Kind)
	}
	return fmt.Sprintf("ResponseAssembler { items: %d, response_id: %s, saw_created: %t, terminal: %s }",
		len(a.items), id, a.sawCreated, terminal)
}

func (a ResponseAssembler) GoString() string { return "openai." + a.String() }

func (a ResponseAssembler) LogValue() slog.Value { return slog.StringValue(a.String()) }

type ResponseAssembler struct {
	parser     *SseParser
	items      map[uint64]*itemState
	responseID *string
	sawCreated bool
	terminal   *Outcome
}

func NewResponseAssembler() *ResponseAssembler {
	return &ResponseAssembler{
		parser: NewSseParser(),
		items:  make(map[uint64]*itemState),
	}
}

func (a *ResponseAssembler) Feed(chunk []byte) ([]Update, error) {
	events, err := a.parser.Feed(chunk)
	if err != nil {
		se, _ := err.(*SseError)
		return nil, &CodecError{Kind: ErrSse, SseErr: se}
	}
	var updates []Update
	for _, ev := range events {
		if strings.TrimSpace(ev.Data) == "[DONE]" {
			continue
		}
		if a.terminal != nil {
			continue
		}
		data, err := serdejson.DecodeAny(ev.Data)
		if err != nil {
			return nil, &CodecError{Kind: ErrProtocol, Detail: "event is not JSON: " + err.Error()}
		}
		kind := ""
		if t, ok := memberString(data, "type"); ok {
			kind = t
		} else if ev.Event != nil {
			kind = *ev.Event
		}
		if err := a.onEvent(kind, data, &updates); err != nil {
			return nil, err
		}
	}
	return updates, nil
}

func (a *ResponseAssembler) Finish() (Outcome, error) {
	if a.terminal != nil {
		return *a.terminal, nil
	}
	return Outcome{Kind: OutcomeTruncated}, nil
}

func (a *ResponseAssembler) ensureItem(idx uint64) *itemState {
	st, ok := a.items[idx]
	if !ok {
		st = &itemState{}
		a.items[idx] = st
	}
	return st
}

func (a *ResponseAssembler) sortedKeys() []uint64 {
	keys := make([]uint64, 0, len(a.items))
	for k := range a.items {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func eventOutputIndex(data any) (uint64, error) {
	v := memberValue(data, "output_index")
	idx, ok := asUint64(v)
	if !ok {
		return 0, &CodecError{Kind: ErrProtocol, Detail: "event without output_index"}
	}
	return idx, nil
}

func (a *ResponseAssembler) onEvent(kind string, data any, updates *[]Update) error {
	switch kind {
	case "response.created":
		a.sawCreated = true
		if id, ok := pointerString(data, "response", "id"); ok {
			cp := id
			a.responseID = &cp
		} else {
			a.responseID = nil
		}
	case "response.output_item.added":
		idx, err := eventOutputIndex(data)
		if err != nil {
			return err
		}
		item, exists := memberExists(data, "item")
		if !exists {
			return &CodecError{Kind: ErrProtocol, Detail: "output_item.added without item"}
		}
		a.items[idx] = &itemState{item: item}
		*updates = append(*updates, Update{Kind: UpdateActivity, Bytes: 0})
	case "response.output_text.delta":
		idx, err := eventOutputIndex(data)
		if err != nil {
			return err
		}
		delta, ok := memberString(data, "delta")
		if !ok {
			return &CodecError{Kind: ErrProtocol, Detail: "text delta without delta"}
		}
		a.ensureItem(idx).text.WriteString(delta)
		*updates = append(*updates, Update{Kind: UpdateTextDelta, Delta: delta})
	case "response.function_call_arguments.delta":
		idx, err := eventOutputIndex(data)
		if err != nil {
			return err
		}
		delta, ok := memberString(data, "delta")
		if !ok {
			return &CodecError{Kind: ErrProtocol, Detail: "arguments delta without delta"}
		}
		a.ensureItem(idx).args.WriteString(delta)
		*updates = append(*updates, Update{Kind: UpdateActivity, Bytes: len(delta)})
	case "response.function_call_arguments.done":
		idx, err := eventOutputIndex(data)
		if err != nil {
			return err
		}
		args, ok := memberString(data, "arguments")
		if !ok {
			return &CodecError{Kind: ErrProtocol, Detail: "arguments.done without arguments"}
		}
		st := a.ensureItem(idx)
		if st.args.Len() > 0 && st.args.String() != args {
			return &CodecError{Kind: ErrProtocol, Detail: "arguments.done disagrees with the streamed fragments"}
		}
		cp := args
		st.argsDone = &cp
	case "response.output_item.done":
		idx, err := eventOutputIndex(data)
		if err != nil {
			return err
		}
		item, exists := memberExists(data, "item")
		if !exists {
			return &CodecError{Kind: ErrProtocol, Detail: "output_item.done without item"}
		}
		a.ensureItem(idx).item = item
	case "response.completed":
		resp, exists := memberExists(data, "response")
		if !exists {
			return &CodecError{Kind: ErrProtocol, Detail: "completed without response"}
		}
		if status, ok := memberString(resp, "status"); ok && status != "completed" {
			return &CodecError{Kind: ErrProtocol, Detail: "completed event carries a non-completed status"}
		}
		output, err := a.buildOutput(resp, true)
		if err != nil {
			return err
		}
		if output.UsageErr != nil {
			return &CodecError{Kind: ErrMissingUsage}
		}
		a.terminal = &Outcome{Kind: OutcomeCompleted, Output: &output}
	case "response.incomplete":
		resp, exists := memberExists(data, "response")
		if !exists {
			return &CodecError{Kind: ErrProtocol, Detail: "incomplete without response"}
		}
		var reason IncompleteReason
		if r, ok := pointerString(resp, "incomplete_details", "reason"); ok {
			switch r {
			case "max_output_tokens":
				reason = IncompleteReason{Kind: IncompleteMaxOutputTokens}
			case "content_filter":
				reason = IncompleteReason{Kind: IncompleteContentFilter}
			default:
				reason = IncompleteReason{Kind: IncompleteOther, Other: r}
			}
		} else {
			reason = IncompleteReason{Kind: IncompleteOther, Other: "unknown"}
		}
		streamedPartial := false
		for _, k := range a.sortedKeys() {
			s := a.items[k]
			if kind, _ := memberString(s.item, "type"); kind == "function_call" && s.argsDone == nil && !itemIsDone(s.item) {
				streamedPartial = true
				break
			}
		}
		output, finalHasCall, err := a.buildIncompleteOutput(resp)
		if err != nil {
			return err
		}
		partialToolCall := streamedPartial || finalHasCall
		output.ToolCalls = nil
		output.Stop = StopEndTurn
		a.terminal = &Outcome{
			Kind:            OutcomeIncomplete,
			Reason:          reason,
			PartialToolCall: partialToolCall,
			Output:          &output,
		}
	case "response.failed":
		errVal := pointerValue(data, "response", "error")
		failed := failedOutcome(errVal)
		a.terminal = &failed
	case "error":
		errVal := pointerValue(data, "error")
		if errVal == nil {
			errVal = data
		}
		failed := failedOutcome(errVal)
		a.terminal = &failed
	}
	return nil
}

func itemIsDone(item any) bool {
	status, ok := memberString(item, "status")
	return ok && status == "completed"
}

func failedOutcome(errVal any) Outcome {
	code := "unknown"
	if c, ok := memberString(errVal, "code"); ok {
		code = c
	}
	message := ""
	if m, ok := memberString(errVal, "message"); ok {
		message = m
	}
	kind := ""
	if k, ok := memberString(errVal, "type"); ok {
		kind = k
	}
	return Outcome{
		Kind:    OutcomeFailed,
		Code:    code,
		Message: message,
		Class:   ClassifyError(code, kind),
	}
}

func (a *ResponseAssembler) buildIncompleteOutput(resp any) (ModelOutput, bool, error) {
	var items []any
	if arr, ok := memberValue(resp, "output").([]any); ok {
		items = arr
	} else {
		for _, k := range a.sortedKeys() {
			items = append(items, a.items[k].item)
		}
	}
	var text strings.Builder
	var refusal *string
	var replay []ReplayItem
	hasCall := false
	for _, item := range items {
		t, _ := memberString(item, "type")
		switch t {
		case "message":
			if parts, ok := memberValue(item, "content").([]any); ok {
				for _, part := range parts {
					pt, _ := memberString(part, "type")
					switch pt {
					case "output_text":
						if s, ok := memberString(part, "text"); ok {
							text.WriteString(s)
						}
					case "refusal":
						s, _ := memberString(part, "refusal")
						if refusal == nil {
							v := s
							refusal = &v
						} else {
							v := *refusal + s
							refusal = &v
						}
					}
				}
			}
			ri, err := NewReplayItem(item)
			if err != nil {
				return ModelOutput{}, false, err
			}
			replay = append(replay, ri)
		case "reasoning":
			ri, err := NewReplayItem(item)
			if err != nil {
				return ModelOutput{}, false, err
			}
			replay = append(replay, ri)
		case "function_call":
			hasCall = true
		}
	}
	out := a.finishModelOutput(resp, text.String(), refusal, nil, replay, StopEndTurn)
	return out, hasCall, nil
}

func (a *ResponseAssembler) buildOutput(resp any, crossCheck bool) (ModelOutput, error) {
	output, ok := memberValue(resp, "output").([]any)
	if !ok || len(output) == 0 {
		return ModelOutput{}, &CodecError{Kind: ErrProtocol, Detail: "completed response has no output"}
	}
	var text strings.Builder
	var refusal *string
	var toolCalls []ToolCall
	var replay []ReplayItem
	seenCalls := make(map[string]struct{})
	for _, item := range output {
		t, hasT := memberString(item, "type")
		if !hasT {
			return ModelOutput{}, &CodecError{Kind: ErrProtocol, Detail: "unsupported output item type None"}
		}
		switch t {
		case "message":
			if parts, ok := memberValue(item, "content").([]any); ok {
				for _, part := range parts {
					pt, _ := memberString(part, "type")
					switch pt {
					case "output_text":
						if s, ok := memberString(part, "text"); ok {
							text.WriteString(s)
						}
					case "refusal":
						s, _ := memberString(part, "refusal")
						if refusal == nil {
							v := s
							refusal = &v
						} else {
							v := *refusal + s
							refusal = &v
						}
					}
				}
			}
		case "reasoning":
		case "function_call":
			callID, ok := memberString(item, "call_id")
			if !ok || callID == "" {
				return ModelOutput{}, &CodecError{Kind: ErrProtocol, Detail: "function_call without call_id"}
			}
			name, ok := memberString(item, "name")
			if !ok || name == "" {
				return ModelOutput{}, &CodecError{Kind: ErrProtocol, Detail: "function_call without name"}
			}
			if _, dup := seenCalls[callID]; dup {
				return ModelOutput{}, &CodecError{Kind: ErrDuplicateCallID, Detail: callID}
			}
			seenCalls[callID] = struct{}{}
			if status, ok := memberString(item, "status"); ok && status != "completed" {
				return ModelOutput{}, &CodecError{Kind: ErrBadToolArguments, Detail: callID}
			}
			raw, _ := memberString(item, "arguments")
			decoded, err := serdejson.DecodeAny(raw)
			if err != nil {
				return ModelOutput{}, &CodecError{Kind: ErrBadToolArguments, Detail: callID}
			}
			args, ok := decoded.(map[string]any)
			if !ok {
				return ModelOutput{}, &CodecError{Kind: ErrBadToolArguments, Detail: callID}
			}
			toolCalls = append(toolCalls, ToolCall{
				CallID:    callID,
				Name:      name,
				Arguments: args,
			})
		default:
			return ModelOutput{}, &CodecError{Kind: ErrProtocol, Detail: fmt.Sprintf("unsupported output item type Some(%q)", t)}
		}
		ri, err := NewReplayItem(item)
		if err != nil {
			return ModelOutput{}, err
		}
		replay = append(replay, ri)
	}
	if crossCheck {
		if err := a.crossCheck(output, toolCalls, text.String()); err != nil {
			return ModelOutput{}, err
		}
	}
	stop := StopEndTurn
	if len(toolCalls) > 0 {
		stop = StopToolUse
	} else if refusal != nil {
		stop = StopRefusal
	}
	return a.finishModelOutput(resp, text.String(), refusal, toolCalls, replay, stop), nil
}

func (a *ResponseAssembler) finishModelOutput(resp any, text string, refusal *string, toolCalls []ToolCall, replay []ReplayItem, stop StopKind) ModelOutput {
	var respID *string
	if id, ok := memberString(resp, "id"); ok {
		cp := id
		respID = &cp
	} else if a.responseID != nil {
		cp := *a.responseID
		respID = &cp
	}
	var tier *string
	if t, ok := memberString(resp, "service_tier"); ok {
		cp := t
		tier = &cp
	}
	var model *string
	if m, ok := memberString(resp, "model"); ok && m != "" {
		cp := m
		model = &cp
	}
	usage, usageErr := ParseUsage(memberValue(resp, "usage"))
	return ModelOutput{
		ResponseID:  respID,
		Text:        text,
		Refusal:     refusal,
		ToolCalls:   toolCalls,
		Replay:      replay,
		Usage:       usage,
		UsageErr:    usageErr,
		ServiceTier: tier,
		Model:       model,
		Stop:        stop,
	}
}

func (a *ResponseAssembler) crossCheck(output []any, calls []ToolCall, text string) error {
	keys := a.sortedKeys()
	var streamedText strings.Builder
	for _, k := range keys {
		streamedText.WriteString(a.items[k].text.String())
	}
	if streamedText.Len() > 0 && streamedText.String() != text {
		return &CodecError{Kind: ErrProtocol, Detail: "completed text disagrees with the streamed text"}
	}
	for _, k := range keys {
		st := a.items[k]
		if t, _ := memberString(st.item, "type"); t != "function_call" {
			continue
		}
		var streamed string
		hasStreamed := false
		if st.argsDone != nil {
			streamed = *st.argsDone
			hasStreamed = true
		} else if st.args.Len() > 0 {
			streamed = st.args.String()
			hasStreamed = true
		}
		if !hasStreamed {
			continue
		}
		callID, _ := memberString(st.item, "call_id")
		var finalArgs *string
		for _, item := range output {
			if cid, ok := memberString(item, "call_id"); ok && cid == callID {
				if aStr, ok := memberString(item, "arguments"); ok {
					cp := aStr
					finalArgs = &cp
				}
				break
			}
		}
		hasCall := false
		for _, c := range calls {
			if c.CallID == callID {
				hasCall = true
				break
			}
		}
		if finalArgs == nil || *finalArgs != streamed || !hasCall {
			return &CodecError{Kind: ErrProtocol, Detail: "completed tool call disagrees with the streamed arguments"}
		}
	}
	return nil
}

type ErrorClassKind int

const (
	ErrClassAuth ErrorClassKind = iota + 1
	ErrClassPermission
	ErrClassModelRejected
	ErrClassRateLimited
	ErrClassInsufficientQuota
	ErrClassInvalidRequest
	ErrClassUnknown
)

type ErrorClass struct {
	Kind           ErrorClassKind
	Code           string
	RetryAfterSecs *uint64
}

func (c ErrorClass) OutcomeUnknown() bool {
	return c.Kind == ErrClassUnknown
}

func ClassifyError(code, kind string) ErrorClass {
	if code == "insufficient_quota" || kind == "insufficient_quota" || code == "credit_balance_exhausted" {
		return ErrorClass{Kind: ErrClassInsufficientQuota}
	}
	if code == "rate_limit_exceeded" || kind == "rate_limit_exceeded" || code == "rate_limit" {
		return ErrorClass{Kind: ErrClassRateLimited}
	}
	if code == "invalid_api_key" || code == "incorrect_api_key" || kind == "authentication_error" {
		return ErrorClass{Kind: ErrClassAuth}
	}
	if code == "permission_denied" || kind == "permission_error" {
		return ErrorClass{Kind: ErrClassPermission}
	}
	switch code {
	case "model_not_found", "model_not_available", "invalid_model", "invalid_prompt", "content_filter", "refusal":
		return ErrorClass{Kind: ErrClassModelRejected, Code: code}
	case "server_error", "overloaded":
		return ErrorClass{Kind: ErrClassUnknown}
	}
	if code == "" && kind == "server_error" {
		return ErrorClass{Kind: ErrClassUnknown}
	}
	if code != "" {
		return ErrorClass{Kind: ErrClassInvalidRequest, Code: code}
	}
	return ErrorClass{Kind: ErrClassUnknown}
}

func ClassifyHTTP(status int, body string, retryAfter *string) ErrorClass {
	var parsed any
	if v, err := serdejson.DecodeAny(body); err == nil {
		parsed = v
	}
	errObj := memberValue(parsed, "error")
	code, _ := memberString(errObj, "code")
	kind, _ := memberString(errObj, "type")
	switch {
	case status == 401:
		return ErrorClass{Kind: ErrClassAuth}
	case status == 403:
		return ErrorClass{Kind: ErrClassPermission}
	case status == 429:
		c := ClassifyError(code, kind)
		if c.Kind == ErrClassInsufficientQuota {
			return c
		}
		var secs *uint64
		if retryAfter != nil {
			if n, err := strconv.ParseUint(strings.TrimSpace(*retryAfter), 10, 64); err == nil {
				secs = &n
			}
		}
		return ErrorClass{Kind: ErrClassRateLimited, RetryAfterSecs: secs}
	case status == 404 || status == 400 || status == 422:
		c := ClassifyError(code, kind)
		if c.Kind == ErrClassUnknown {
			return ErrorClass{Kind: ErrClassInvalidRequest, Code: code}
		}
		return c
	case status >= 500 && status < 600:
		return ErrorClass{Kind: ErrClassUnknown}
	case status == 408 || status == 409 || status == 425:
		return ErrorClass{Kind: ErrClassUnknown}
	default:
		c := ClassifyError(code, kind)
		if c.Kind == ErrClassUnknown {
			return ErrorClass{Kind: ErrClassInvalidRequest, Code: code}
		}
		return c
	}
}

type TransportFailure int

const (
	TransportTimeout TransportFailure = iota + 1
	TransportDisconnected
)

func ClassifyTransport(_ TransportFailure) ErrorClass {
	return ErrorClass{Kind: ErrClassUnknown}
}

func memberExists(v any, key string) (any, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	val, exists := m[key]
	return val, exists
}

func memberValue(v any, key string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return m[key]
}

func memberString(v any, key string) (string, bool) {
	s, ok := memberValue(v, key).(string)
	return s, ok
}

func pointerValue(v any, keys ...string) any {
	cur := v
	for _, k := range keys {
		cur = memberValue(cur, k)
	}
	return cur
}

func pointerString(v any, keys ...string) (string, bool) {
	s, ok := pointerValue(v, keys...).(string)
	return s, ok
}

func (t ToolSpec) String() string {
	return fmt.Sprintf("ToolSpec { name_len: %d, description_len: %d, parameters_keys: %d }",
		len(t.Name), len(t.Description), len(t.Parameters))
}

func (t ToolSpec) GoString() string { return t.String() }

func (t ToolSpec) LogValue() slog.Value { return slog.StringValue(t.String()) }

func (r IncompleteReason) String() string {
	return fmt.Sprintf("IncompleteReason { kind: %d, other_len: %d }", r.Kind, len(r.Other))
}

func (r IncompleteReason) GoString() string { return r.String() }

func (r IncompleteReason) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (c ErrorClass) String() string {
	return fmt.Sprintf("ErrorClass { kind: %d, code: %s }", c.Kind, core.SafeLabel(c.Code))
}

func (c ErrorClass) GoString() string { return c.String() }

func (c ErrorClass) LogValue() slog.Value { return slog.StringValue(c.String()) }
