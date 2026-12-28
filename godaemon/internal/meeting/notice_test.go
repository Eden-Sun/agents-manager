package meeting

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type outbox struct {
	mu   sync.Mutex
	sent []string
	err  error
}

func (o *outbox) tell(_ context.Context, bot, text, crid string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	kind, _, _ := strings.Cut(crid, ":")
	o.sent = append(o.sent, bot+" "+kind+" "+text)
	return o.err
}

func (o *outbox) list() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.sent)
}

func noticed(t *testing.T) (*Service, *fake, *outbox) {
	t.Helper()
	s, f := setup(t)
	o := &outbox{}
	s.cfg.Tell = o.tell
	return s, f, o
}

func wantStart(name string) string {
	return "bot meeting-rules-start " + fmt.Sprintf(startNotice, name)
}

const wantEnd = "bot meeting-rules-end " + endNotice

func TestStartNoticeGoesOnceBeforeTheDialWithTheRoleName(t *testing.T) {
	for _, role := range []struct{ id, name string }{{"a", defaultName}, {"b", defaultNameB}} {
		synctest.Test(t, func(t *testing.T) {
			s, f, o := noticed(t)
			told := false
			s.cfg.Tell = func(ctx context.Context, bot, text, crid string) error {
				if !told {
					told = true
					if f.dialled != "" {
						t.Error("the call was dialled before the notice")
					}
				}
				return o.tell(ctx, bot, text, crid)
			}
			if _, err := s.start(t.Context(), "bot", testLink, marker, "", role.id); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if got := o.list(); !slices.Equal(got, []string{wantStart(role.name)}) || f.dialled != "bot "+role.name {
				t.Fatal(got, f.dialled)
			}
			s.Leave()
			synctest.Wait()
		})
	}
}

func TestTheDialWaitsForTheNoticeTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, o := noticed(t)
		var mu sync.Mutex
		answering := false
		s.cfg.Working = func(context.Context, string) bool { mu.Lock(); defer mu.Unlock(); return answering }
		s.cfg.Tell = func(ctx context.Context, bot, text, crid string) error {
			mu.Lock()
			answering = true
			mu.Unlock()
			return o.tell(ctx, bot, text, crid)
		}
		if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
			t.Fatal(err)
		}
		advance(3 * time.Second)
		if f.dialled != "" {
			t.Fatal("dialled during the notice turn")
		}
		mu.Lock()
		answering = false
		mu.Unlock()
		advance(time.Second)
		if f.dialled == "" {
			t.Fatal("not dialled")
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestAnUndeliveredNoticeDoesNotBlockTheJoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, o := noticed(t)
		o.err = errors.New("no pane")
		start(t, s)
		s.Leave()
		synctest.Wait()
		if s.Current().State != Ended {
			t.Fatal(s.Current())
		}
	})
}

func TestEveryEndingSendsTheEndNoticeOnce(t *testing.T) {
	for name, end := range map[string]func(*Service, *fake){
		"left by user": func(s *Service, _ *fake) { s.Leave(); s.Leave() },
		"page ended":   func(_ *Service, f *fake) { f.done <- coded{"alone"}; f.call.done <- errors.New("too") },
		"call lost":    func(_ *Service, f *fake) { f.call.done <- errors.New("lost") },
		"time over":    func(*Service, *fake) { advance(longest) },
		"shutdown":     func(s *Service, _ *fake) { _ = s.Shutdown(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f, o := noticed(t)
				start(t, s)
				end(s, f)
				synctest.Wait()
				if got := o.list(); !slices.Equal(got, []string{wantStart(defaultName), wantEnd}) {
					t.Fatal(got)
				}
				if _, err := os.Stat(s.noticePath()); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("still owed", err)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		s, f, o := noticed(t)
		f.joinErr = errors.New("refused")
		f.joining = time.Second
		if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
			t.Fatal(err)
		}
		advance(2 * time.Second)
		if got := o.list(); !slices.Equal(got, []string{wantStart(defaultName), wantEnd}) {
			t.Fatal(got)
		}
	})
}

func TestARedialAndAnotherBotGetNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, o := noticed(t)
		if _, err := s.Start(t.Context(), "other", testLink, marker); err == nil {
			t.Fatal("started")
		}
		synctest.Wait()
		if got := o.list(); len(got) != 0 {
			t.Fatal(got)
		}
		start(t, s)
		f.redials <- true
		f.redials <- false
		synctest.Wait()
		if got := o.list(); len(got) != 1 {
			t.Fatal(got)
		}
		s.Leave()
		synctest.Wait()
	})
}

func TestARestartSendsTheOwedEndNoticeOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before, _, _ := noticed(t)
		o := &outbox{err: errors.New("no run yet")}
		cfg := before.cfg
		cfg.Tell = o.tell
		if err := os.WriteFile(before.noticePath(), []byte("01ARZ3NDEKTSV4RRFFQ69G5FAV\nbot"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		o.mu.Lock()
		o.err = nil
		o.mu.Unlock()
		advance(time.Hour)
		if got := o.list(); !slices.Equal(got, []string{wantEnd, wantEnd}) {
			t.Fatal(got)
		}
		if _, err := New(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		advance(time.Hour)
		if got := o.list(); len(got) != 2 {
			t.Fatal(got)
		}
	})
}
