package herdrport

import (
	"encoding/json"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type subscription struct {
	sub  *herdr.Subscription
	out  chan ports.HerdrEvent
	done chan struct{}
	once sync.Once
}

func newSubscription(sub *herdr.Subscription) *subscription {
	s := &subscription{sub: sub, out: make(chan ports.HerdrEvent), done: make(chan struct{})}
	go func() {
		defer gosafe.Recover("herdrport.newSubscription")
		s.pump()
	}()
	return s
}

func (s *subscription) pump() {
	defer close(s.out)
	for {
		select {
		case <-s.done:
			return
		case ev, ok := <-s.sub.C:
			if !ok {
				return
			}
			select {
			case s.out <- event(ev):
			case <-s.done:
				return
			}
		}
	}
}

func (s *subscription) Events() <-chan ports.HerdrEvent { return s.out }

func (s *subscription) Close() error {
	s.once.Do(func() {
		close(s.done)
		s.sub.Close()
	})
	return nil
}

func event(ev herdr.Event) ports.HerdrEvent {
	out := ports.HerdrEvent{Event: ev.Event, Raw: ev.Data}
	var fields struct {
		PaneID      string `json:"pane_id"`
		WorkspaceID string `json:"workspace_id"`
		TabID       string `json:"tab_id"`
		Agent       string `json:"agent"`
		Status      string `json:"status"`
	}
	if len(ev.Data) > 0 && json.Unmarshal(ev.Data, &fields) == nil {
		out.PaneID, out.WorkspaceID, out.TabID, out.Agent, out.Status = fields.PaneID, fields.WorkspaceID, fields.TabID, fields.Agent, fields.Status
	}
	return out
}
