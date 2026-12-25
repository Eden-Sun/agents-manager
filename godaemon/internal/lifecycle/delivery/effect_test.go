package delivery

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type refusingTypist struct {
	*fakeTypist
	sendErr, keyErr error
}

func (r refusingTypist) SendText(ctx context.Context, pane, text string) error {
	if r.sendErr != nil {
		return r.sendErr
	}
	return r.fakeTypist.SendText(ctx, pane, text)
}

func (r refusingTypist) SendKeys(ctx context.Context, pane string, keys []string) error {
	if r.keyErr != nil {
		return r.keyErr
	}
	return r.fakeTypist.SendKeys(ctx, pane, keys)
}

func TestOnlyWhatHappenedBeforeTheFirstByteCountsAsNothingTyped(t *testing.T) {
	refused, lost := error(&herdr.HerdrError{Code: "refused"}), errors.New("no answer")
	for _, c := range []struct {
		name      string
		send, key error
		want      Effect
	}{
		{"text refused", refused, nil, NothingTyped},
		{"text unanswered", lost, nil, MaybeSent},
		{"submit key refused", nil, refused, TypedNotSent},
		{"submit key unanswered", nil, lost, MaybeSent},
		{"sent", nil, nil, MaybeSent},
	} {
		d, err := sendServices(&fakeLate{}).TypePrepared(context.Background(), refusingTypist{&fakeTypist{}, c.send, c.key}, db.Run{ID: "r"}, db.Bot{ID: "b", Kind: "claude"}, "hello there", Ready{Kind: PlanType, Pane: "p", Proof: Proof{Kind: ProofEchoRow}})
		if got := EffectOf(d, err); got != c.want {
			t.Error(c.name, got, c.want, d, err)
		}
	}
	for _, c := range []struct {
		d    Delivered
		err  error
		want Effect
	}{
		{Delivered{Kind: NotAttempted}, nil, NothingTyped},
		{Delivered{Kind: NotAttempted, InBox: true}, nil, TypedNotSent},
		{Delivered{Kind: Unproven}, nil, MaybeSent},
		{Delivered{}, &TypedError{Err: refused, Pressed: true}, MaybeSent},
	} {
		if got := EffectOf(c.d, c.err); got != c.want {
			t.Error(c, got)
		}
	}
}
