package supwire

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
)

type Feed struct{ Bus *eventbus.TurnBus }

var _ controller.TurnFeed = Feed{}

func (f Feed) Subscribe() (<-chan controller.FeedItem, func()) {
	out := make(chan controller.FeedItem)
	if f.Bus == nil {
		close(out)
		return out, func() {}
	}
	rx := f.Bus.Subscribe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer gosafe.Recover("supwire.Feed.Subscribe")
		defer close(done)
		defer close(out)
		defer rx.Close()
		for {
			ev, err := rx.Recv(ctx)
			var item controller.FeedItem
			var lagged *eventbus.LaggedError
			switch {
			case err == nil:
				item.Event = &controller.TurnEvent{BotID: ev.BotID, TurnID: ev.TurnID, Status: ev.Status, Done: ev.IsDone()}
			case errors.As(err, &lagged):
				item.Lagged = lagged.Missed
			default:
				return
			}
			select {
			case out <- item:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, func() {
		cancel()
		<-done
	}
}
