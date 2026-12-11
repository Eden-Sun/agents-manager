package quota

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeGrok struct {
	disabled  bool
	detected  bool
	loggedIn  *bool
	cooling   bool
	result    bool
	err       error
	parked    []string
	loggedOut bool
}

func (f *fakeGrok) GrokDisabled(context.Context, string) bool         { return f.disabled }
func (f *fakeGrok) ToolsDetected(context.Context, string) bool        { return f.detected }
func (f *fakeGrok) DetectTools(context.Context, string) error         { f.detected = true; return nil }
func (f *fakeGrok) GrokLoggedIn(context.Context, string) *bool        { return f.loggedIn }
func (f *fakeGrok) CoolingDown(string) bool                           { return f.cooling }
func (f *fakeGrok) Park(key string, _ time.Duration)                  { f.parked = append(f.parked, key) }
func (f *fakeGrok) RefreshGrok(context.Context, string) (bool, error) { return f.result, f.err }
func (f *fakeGrok) MarkGrokLoggedOut(context.Context, string)         { f.loggedOut = true }

func TestRefreshGrokIfDueNotLoggedInMarksLoggedOutWithoutPark(t *testing.T) {
	yes := true
	f := &fakeGrok{loggedIn: &yes, err: ErrGrokNotLoggedIn}
	v, err := RefreshGrokIfDue(context.Background(), f, "m4p")
	if v != nil || err != nil || !f.loggedOut || len(f.parked) != 0 {
		t.Fatalf("v=%v err=%v f=%+v", v, err, f)
	}
}

func TestRefreshGrokIfDueRealFailureParks(t *testing.T) {
	yes := true
	f := &fakeGrok{loggedIn: &yes, err: errors.New("boom")}
	_, err := RefreshGrokIfDue(context.Background(), f, "m4p")
	if err == nil || len(f.parked) != 1 || f.parked[0] != "m4p/grok" {
		t.Fatalf("err=%v parked=%v", err, f.parked)
	}
}
