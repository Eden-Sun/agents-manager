package queue

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type (
	Plan      any
	Ready     any
	Typed     any
	SentProof = stop.SentProof
)

type Typing struct {
	Typed Typed
	Done  Delivered
}

type LandedKind int

const (
	LandedUnknown LandedKind = iota
	LandedYes
	LandedNo
)

type Landed struct {
	Kind      LandedKind
	Delivered Delivered
}

type SendNowServices interface {
	PrepareDelivery(ctx context.Context, client RunClient, run db.Run, bot db.Bot, text string, plan Plan, submitSendNow bool) (Ready, *Delivered)
	TypeDeliveryText(ctx context.Context, client RunClient, run db.Run, bot db.Bot, text string, ready Ready) (Typing, error)
	PressSubmit(ctx context.Context, client RunClient, typed Typed) error
	RetrySubmitReady(ctx context.Context, client RunClient, kind, text string, typed Typed) (bool, error)
	SendNowLanded(ctx context.Context, client RunClient, run db.Run, bot db.Bot, text string, typed Typed) Landed
	ConfirmSendNow(ctx context.Context, client RunClient, run db.Run, bot db.Bot, text string, typed Typed) (Delivered, error)
	SentProofOf(typed Typed, text string) SentProof
}

type Interruption interface {
	UnconfirmedSendNow(bot ports.BotID, run ports.RunID, interrupted ports.TurnID, proof SentProof)
	SendNowInterrupted(ctx context.Context, bot ports.BotID, run ports.RunID, interrupted, newTurn ports.TurnID) error
	OweDelivery(bot ports.BotID, turn ports.TurnID, record *DeliveryRecord, deliveredAt string)
	SettleLocked(ctx context.Context, bot ports.BotID, evidence stop.Evidence) error
	Owes(bot ports.BotID, turn ports.TurnID) bool
}

var _ Interruption = (*stop.Service)(nil)

type SendNowKind int

const (
	SendNowInterrupted SendNowKind = iota
	SendNowNotAttempted
	SendNowNotSent
	SendNowUnknown
	SendNowUncommitted
)

type SendNowOutcome struct {
	Kind         SendNowKind
	Delivered    Delivered
	DeliveryErr  error
	Reason       string
	CommitFailed error
}

type pressedKind int

const (
	pressedApplied pressedKind = iota
	pressedNotApplied
	pressedUnknown
)

type pressed struct {
	kind   pressedKind
	proven *Delivered
	reason string
	proof  SentProof
}

type SendNow struct {
	Services     SendNowServices
	Interruption Interruption
}

func (s SendNow) pressUntilSettled(ctx context.Context, client RunClient, run db.Run, bot db.Bot, text string, typed Typed) pressed {
	press := func() error { return s.Services.PressSubmit(ctx, client, typed) }
	err := press()
	for presses := 1; ; {
		if err == nil {
			return pressed{kind: pressedApplied}
		}
		if herdr.NeverApplied(err) {
			return pressed{kind: pressedNotApplied, reason: "herdr_refused_key"}
		}
		landed := s.Services.SendNowLanded(ctx, client, run, bot, text, typed)
		switch {
		case landed.Kind == LandedYes:
			return pressed{kind: pressedApplied, proven: &landed.Delivered}
		case landed.Kind == LandedNo && presses < 2:
			if ready, rerr := s.Services.RetrySubmitReady(ctx, client, bot.Kind, text, typed); rerr != nil || !ready {
				return pressed{kind: pressedUnknown, reason: "retry_composer_unconfirmed", proof: s.Services.SentProofOf(typed, text)}
			}
			slog.Warn("插隊送出：送出鍵沒有回、字還在框裡——鍵沒生效，再按一次", "bot", bot.Name)
			err = press()
			presses++
		case landed.Kind == LandedNo:
			return pressed{kind: pressedNotApplied, reason: "key_did_not_land"}
		default:
			return pressed{kind: pressedUnknown, reason: "key_unanswered", proof: s.Services.SentProofOf(typed, text)}
		}
	}
}

func (s SendNow) Deliver(ctx context.Context, guard ports.BotLockGuard, client RunClient, run db.Run, bot db.Bot, text string, plan Plan, interrupted db.Turn, newTurn ports.TurnID) (SendNowOutcome, error) {
	if held, err := lockedBot(guard); err != nil || held != bot.ID {
		return SendNowOutcome{}, errors.Join(ErrBotLockNotHeld, err)
	}
	ready, refused := s.Services.PrepareDelivery(ctx, client, run, bot, text, plan, false)
	if refused != nil {
		return SendNowOutcome{Kind: SendNowNotAttempted, Delivered: *refused}, nil
	}
	ctx = context.WithoutCancel(ctx)
	unknown := func(proof SentProof, why string) (SendNowOutcome, error) {
		s.Interruption.UnconfirmedSendNow(bot.ID, run.ID, interrupted.ID, proof)
		return SendNowOutcome{Kind: SendNowUnknown, Reason: why}, nil
	}
	notSent := func(why string) (SendNowOutcome, error) {
		return SendNowOutcome{Kind: SendNowNotSent, Reason: why}, nil
	}
	typing, err := s.Services.TypeDeliveryText(ctx, client, run, bot, text, ready)
	switch {
	case err != nil && delivery.EffectOf(typing.Done, err) == delivery.NothingTyped:
		slog.Warn("插隊送出：herdr 拒收打字，一個字都沒進去", "bot", bot.Name, "error", err)
		return SendNowOutcome{Kind: SendNowNotAttempted, Delivered: Delivered{Kind: NotAttempted, Reason: "pane_send_refused", Retry: true}}, nil
	case err != nil:
		slog.Warn("插隊送出：打字沒有回應，不按送出鍵", "bot", bot.Name, "error", err)
		return notSent("typing_unanswered")
	case typing.Typed != nil:
	case typing.Done.Kind == NotAttempted:
		return SendNowOutcome{Kind: SendNowNotAttempted, Delivered: typing.Done}, nil
	case typing.Done.Kind == Submitted:
		return unknown(nil, "submitted_before_key")
	default:
		return notSent("typed_but_not_in_box")
	}
	key := s.pressUntilSettled(ctx, client, run, bot, text, typing.Typed)
	switch key.kind {
	case pressedNotApplied:
		return notSent(key.reason)
	case pressedUnknown:
		return unknown(key.proof, key.reason)
	case pressedApplied:
	}
	committed := s.Interruption.SendNowInterrupted(ctx, bot.ID, run.ID, interrupted.ID, newTurn)
	out := SendNowOutcome{Kind: SendNowInterrupted}
	if key.proven != nil {
		out.Delivered = *key.proven
	} else {
		out.Delivered, out.DeliveryErr = s.Services.ConfirmSendNow(ctx, client, run, bot, text, typing.Typed)
	}
	if committed == nil {
		return out, nil
	}
	seen := out.Delivered
	if out.DeliveryErr != nil {
		seen = Delivered{Kind: Unproven, Reason: "send_now_unconfirmed"}
	}
	var record *DeliveryRecord
	if r, ok := seen.Record(); ok {
		record = &r
	}
	s.Interruption.OweDelivery(bot.ID, newTurn, record, db.Now())
	settled := s.Interruption.SettleLocked(ctx, bot.ID, stop.EvidenceNothing)
	if settled == nil && !s.Interruption.Owes(bot.ID, interrupted.ID) {
		return out, nil
	}
	return SendNowOutcome{Kind: SendNowUncommitted, CommitFailed: committed}, nil
}

func (s SendNow) SteerDelivery(ctx context.Context, guard ports.BotLockGuard, client RunClient, run db.Run, bot db.Bot, text string, plan Plan) (Delivered, error) {
	if held, err := lockedBot(guard); err != nil || held != bot.ID {
		return Delivered{}, errors.Join(ErrBotLockNotHeld, err)
	}
	refuse := func(why string) (Delivered, error) {
		return Delivered{Kind: NotAttempted, Reason: why, Retry: true}, nil
	}
	leftInBox := func(why string) (Delivered, error) {
		return Delivered{Kind: NotAttempted, Reason: why, Retry: true, InBox: true}, nil
	}
	unproven := func(why string) (Delivered, error) { return Delivered{Kind: Unproven, Reason: why}, nil }
	ready, refused := s.Services.PrepareDelivery(ctx, client, run, bot, text, plan, true)
	if refused != nil {
		return *refused, nil
	}
	ctx = context.WithoutCancel(ctx)
	typing, err := s.Services.TypeDeliveryText(ctx, client, run, bot, text, ready)
	switch {
	case err != nil && delivery.EffectOf(typing.Done, err) == delivery.NothingTyped:
		return refuse("pane_send_refused")
	case err != nil && delivery.EffectOf(typing.Done, err) == delivery.TypedNotSent:
		return leftInBox("typing_unanswered")
	case err != nil:
		slog.Warn("claude steer：打字沒有回應，不按送出鍵", "bot", bot.Name, "error", err)
		return unproven("typing_unanswered")
	case typing.Typed == nil && typing.Done.Kind == Submitted:
		return unproven("submitted_before_key")
	case typing.Typed == nil:
		return typing.Done, nil
	}
	key := s.pressUntilSettled(ctx, client, run, bot, text, typing.Typed)
	switch {
	case key.kind == pressedNotApplied:
		return leftInBox(key.reason)
	case key.kind == pressedUnknown:
		return unproven(key.reason)
	case key.proven != nil:
		return *key.proven, nil
	}
	confirmed, err := s.Services.ConfirmSendNow(ctx, client, run, bot, text, typing.Typed)
	if err != nil {
		return unproven("send_now_unconfirmed")
	}
	if confirmed.Kind == Unproven && confirmed.Reason == "not_proven_submitted" {
		return Delivered{Kind: Unverified}, nil
	}
	return confirmed, nil
}
