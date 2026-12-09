package core

import (
	"fmt"
	"log/slog"
)

func (o Options) String() string {
	return fmt.Sprintf("Options { model: %s, effort: %s, fast: %t, max_tokens: %d, compact_at_input_tokens: %d, clear_tool_uses_at_input_tokens: %d, clear_tool_uses_keep: %d, clear_tool_uses_clear_at_least: %d, cache_ttl_1h: %t, web_search: %t, web_fetch: %t }",
		SafeLabel(o.Model), SafeLabel(o.Effort), o.Fast, o.MaxTokens, o.CompactAtInputTokens, o.ClearToolUsesAtInputTokens, o.ClearToolUsesKeep, o.ClearToolUsesClearAtLeast, o.CacheTTL1h, o.WebSearch, o.WebFetch)
}

func (o Options) GoString() string { return "core." + o.String() }

func (o Options) LogValue() slog.Value { return slog.StringValue(o.String()) }

func (o SessionOptions) String() string {
	return fmt.Sprintf("SessionOptions { model: %s, effort: %s, max_output_tokens: %d, extras: %s }",
		SafeLabel(o.Model), SafeLabel(o.Effort), o.MaxOutputTokens, contentShape(o.Extras))
}

func (o SessionOptions) GoString() string { return "core." + o.String() }

func (o SessionOptions) LogValue() slog.Value { return slog.StringValue(o.String()) }

func (id AdapterIdentity) String() string {
	return fmt.Sprintf("AdapterIdentity { session: %s, bot: %s, run: %s, turn: %s, generation: %d }",
		SafeLabel(id.SessionID), SafeLabel(id.BotID), SafeLabel(id.RunID), SafeLabel(id.TurnID), id.Generation)
}

func (id AdapterIdentity) GoString() string { return "core." + id.String() }

func (id AdapterIdentity) LogValue() slog.Value { return slog.StringValue(id.String()) }

func (r ReservationQuote) String() string {
	return fmt.Sprintf("ReservationQuote { reserved_microusd: %d, pricing_version: %s }", r.ReservedMicrousd, SafeLabel(r.PricingVersion))
}

func (r ReservationQuote) GoString() string { return "core." + r.String() }

func (r ReservationQuote) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (u UsageQuote) String() string {
	return fmt.Sprintf("UsageQuote { estimated_microusd: %d, actual_speed: %s }", u.EstimatedMicrousd, optLabel(u.ActualSpeed))
}

func (u UsageQuote) GoString() string { return "core." + u.String() }

func (u UsageQuote) LogValue() slog.Value { return slog.StringValue(u.String()) }

func (r StopReason) String() string {
	return fmt.Sprintf("StopReason { kind: %d, other_len: %d }", r.Kind, len(r.Other))
}

func (r StopReason) GoString() string { return "core." + r.String() }

func (r StopReason) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (p StreamProgress) String() string {
	return fmt.Sprintf("StreamProgress { text_tail_len: %d, generated_chars: %d, other_bytes: %d, input_tokens: %d, output_tokens: %d, cache_read_tokens: %d, cache_creation_tokens: %d, speed: %s }",
		len(p.TextTail), p.GeneratedChars, p.OtherBytes, p.InputTokens, p.OutputTokens, p.CacheReadTokens, p.CacheCreationTokens, optLabel(p.Speed))
}

func (p StreamProgress) GoString() string { return "core." + p.String() }

func (p StreamProgress) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (c ToolCall) String() string {
	return fmt.Sprintf("ToolCall { id: %s, name: %s, input: %s }", SafeLabel(c.ID), SafeLabel(c.Name), contentShape(c.Input))
}

func (c ToolCall) GoString() string { return "core." + c.String() }

func (c ToolCall) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (r ToolResult) String() string {
	return fmt.Sprintf("ToolResult { call_id: %s, output_len: %d, is_error: %t }", SafeLabel(r.CallID), len(r.Output), r.IsError)
}

func (r ToolResult) GoString() string { return "core." + r.String() }

func (r ToolResult) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (t TurnOutput) String() string {
	return fmt.Sprintf("TurnOutput { calls: %d, stop: %s, compacted: %t, resumable_pause: %t }", len(t.Calls), t.Stop.String(), t.Compacted, t.ResumablePause)
}

func (t TurnOutput) GoString() string { return "core." + t.String() }

func (t TurnOutput) LogValue() slog.Value { return slog.StringValue(t.String()) }

func (s Stored) String() string {
	return fmt.Sprintf("Stored { item: %s, state: %s }", s.Item.String(), SafeLabel(string(s.State)))
}

func (s Stored) GoString() string { return "core." + s.String() }

func (s Stored) LogValue() slog.Value { return slog.StringValue(s.String()) }

func (p StartupPage) String() string {
	next := "None"
	if p.Next != nil {
		next = "Some(<opaque>)"
	}
	return fmt.Sprintf("StartupPage { rows: %d, next: %s }", len(p.Rows), next)
}

func (p StartupPage) GoString() string { return "core." + p.String() }

func (p StartupPage) LogValue() slog.Value { return slog.StringValue(p.String()) }
