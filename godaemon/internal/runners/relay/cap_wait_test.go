package relay

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (f *reqFx) capWaitSince(id string, age time.Duration) {
	f.t.Helper()
	got := f.str("SELECT error FROM relay_requests WHERE id=?", id)
	if got == nil {
		f.t.Fatal("no cap wait marker")
	}
	_, rest, ok := splitCapMarker(*got)
	if !ok {
		f.t.Fatalf("no cap wait marker in %q", *got)
	}
	f.exec("UPDATE relay_requests SET error=? WHERE id=?", capUnreadableMarker(iso(-age))+rest, id)
}

func TestAnUnreadableCapFailsTheRequestAfterTenMinutesAndAReadRestartsTheClock(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	api := &fakeAPIBots{unreadable: true}
	f.deps.APIBots = api
	a, b := f.bot("mgr", "claude"), f.bot("adv", "claude-api")
	request := f.request(a, b, "", "pending")
	f.exec("UPDATE relay_requests SET error='earlier attempt' WHERE id=?", request)
	f.deps.Sweep(f.ctx)
	got := f.str("SELECT error FROM relay_requests WHERE id=?", request)
	since, rest, ok := splitCapMarker(*got)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", request); *st != "pending" || !ok || since == "" || rest != "earlier attempt" {
		t.Fatalf("%s %q", *st, *got)
	}
	f.capWaitSince(request, 9*time.Minute)
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", request); *st != "pending" {
		t.Fatal("nine minutes is still waiting")
	}
	api.unreadable = false
	f.capWaitSince(request, 11*time.Minute)
	if err := CapReadable(f.ctx, f.store, request); err != nil {
		t.Fatal(err)
	}
	if e := f.str("SELECT error FROM relay_requests WHERE id=?", request); e == nil || *e != "earlier attempt" {
		t.Fatalf("a readable cap clears the marker: %v", e)
	}
	api.unreadable = true
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", request); *st != "pending" {
		t.Fatal("the clock starts again after a successful read")
	}
	f.capWaitSince(request, 11*time.Minute)
	f.deps.Sweep(f.ctx)
	st, e := f.str("SELECT state FROM relay_requests WHERE id=?", request), f.str("SELECT error FROM relay_requests WHERE id=?", request)
	if *st != "failed" || e == nil || *e != CapUnreadableFailReason || api.starts != 0 {
		t.Fatalf("%s %v starts=%d", *st, e, api.starts)
	}
}

func TestALegacyCapWaitMarkerStartsTheClockInsteadOfFailing(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	a, b := f.bot("mgr", "claude"), f.bot("adv", "claude-api")
	request := f.request(a, b, "", "pending")
	f.exec("UPDATE relay_requests SET error=? WHERE id=?", capUnreadableLegacy+"prior", request)
	if err := CapUnreadable(f.ctx, f.store, request); err != nil {
		t.Fatal(err)
	}
	got := f.str("SELECT error FROM relay_requests WHERE id=?", request)
	if since, rest, ok := splitCapMarker(*got); !ok || since == "" || rest != "prior" {
		t.Fatalf("%q", *got)
	}
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", request); *st != "pending" {
		t.Fatal(*st)
	}
}

func TestTheCapWaitTimeoutNeverFailsARequestWhoseTurnAlreadyExists(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	a, b := f.bot("mgr", "claude"), f.bot("adv", "claude-api")
	request := f.request(a, b, "", "pending")
	f.exec("UPDATE relay_requests SET error=? WHERE id=?", capUnreadableMarker(iso(-11*time.Minute)), request)
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,created_at) VALUES(?,?,'web','in_flight','pending',?,?)", db.NewULID(), f.conv(b), "relay-request:"+request, db.Now())
	if err := CapUnreadable(f.ctx, f.store, request); err != nil {
		t.Fatal(err)
	}
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", request); *st != "pending" {
		t.Fatal("a turn that already went out keeps the request pending")
	}
}
