package responder

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const DaemonSender = "daemon"

type BotRecord = store.BotRecord

type BotLookup interface {
	BotByID(ctx context.Context, id string) (BotRecord, bool, error)
}

type RelayClaims struct {
	Claimed     *string
	Target      string
	BotIDHeader *string
	TokenHeader *string
}

func Authenticate(ctx context.Context, bots BotLookup, in RelayClaims) (*string, error) {
	if in.Claimed == nil {
		return nil, nil
	}
	claimed := strings.TrimSpace(*in.Claimed)
	if claimed == "" {
		return nil, nil
	}
	if claimed == DaemonSender {
		return nil, forbidden("relay_from_reserved", "relay_from=daemon 只給 daemon 自己用，不能從 API 帶進來；bot 請帶自己的 bot id 與 X-AM-Bot-Token")
	}
	if claimed == strings.TrimSpace(in.Target) {
		return nil, &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{
			"error":      "bad_request",
			"reason":     "relay_self",
			"message":    "relay_from 不能是收件的那顆 bot 自己：自己送給自己沒有「來源」可標",
			"relay_from": claimed,
		}}
	}
	from, verified, err := proveBot(ctx, bots, in, claimed)
	if err != nil {
		return nil, err
	}
	if !verified {
		return nil, forbidden("relay_from_token_required", "relay_from 是 bot 時要帶那顆 bot 自己的 X-AM-Bot-Id／X-AM-Bot-Token（#410 相容期已結束）")
	}
	return &from, nil
}

func proveBot(ctx context.Context, bots BotLookup, in RelayClaims, claimed string) (string, bool, error) {
	if in.BotIDHeader != nil && strings.TrimSpace(*in.BotIDHeader) != claimed {
		return "", false, mismatch()
	}
	var presented *string
	if in.TokenHeader != nil {
		t := strings.TrimSpace(*in.TokenHeader)
		presented = &t
	}
	rec, found, err := bots.BotByID(ctx, claimed)
	if err != nil {
		return "", false, &ports.LcError{Kind: ports.LcUpstream, Cause: err}
	}
	live := found && !rec.Deleted
	switch {
	case presented != nil && *presented != "" && live && agentrelay.CtEq(*presented, rec.HookToken):
		return rec.ID, true, nil
	case presented != nil:
		return "", false, mismatch()
	case live:
		return "", false, nil
	default:
		return "", false, &ports.LcError{Kind: ports.LcBad, Message: "relay_from must be a live bot id or `daemon`"}
	}
}

func forbidden(reason, message string) error {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{
		"error":   "forbidden",
		"reason":  reason,
		"message": message,
	}}
}

func mismatch() error {
	return forbidden("relay_from_mismatch", "X-AM-Bot-Id／X-AM-Bot-Token 不是 relay_from 那顆 bot 的；只能以自己的身份轉述")
}
