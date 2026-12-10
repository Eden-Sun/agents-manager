package cclass

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestTimeZoneRoundTripsAndRejectsUnknownNames(t *testing.T) {
	e := newEnv(t)
	before := e.call(getTimeZone, auth.User, http.MethodGet, "/api/settings/time-zone", "")
	if before.body["time_zone"] != "Asia/Taipei" || before.body["utc_offset"] != "+8" {
		t.Fatalf("default = %v", before.body)
	}
	for _, body := range []string{`{"time_zone":"Mars/Olympus"}`, `{}`, `{"time_zone":""}`, `{"time_zone":"Local"}`, `"Asia/Taipei"`} {
		got := e.call(putTimeZone, auth.User, http.MethodPut, "/api/settings/time-zone", body)
		if got.status != http.StatusBadRequest || got.body["error"] != "bad_time_zone" {
			t.Fatalf("%s = %d %v", body, got.status, got.body)
		}
	}
	if got := e.call(putTimeZone, auth.Bot, http.MethodPut, "/api/settings/time-zone", `{"time_zone":"America/New_York"}`); got.status != http.StatusForbidden || got.body["reason"] != "user_only" {
		t.Fatalf("bot = %d %v", got.status, got.body)
	}
	after := e.call(putTimeZone, auth.User, http.MethodPut, "/api/settings/time-zone", `{"time_zone":" America/New_York "}`)
	if after.status != http.StatusOK || after.body["time_zone"] != "America/New_York" || after.body["utc_offset"] != "-5" {
		t.Fatalf("put = %d %v", after.status, after.body)
	}
	read := e.call(getTimeZone, auth.Bot, http.MethodGet, "/api/settings/time-zone", "")
	if read.body["time_zone"] != "America/New_York" {
		t.Fatalf("read back = %v", read.body)
	}
}

func TestTimeZoneOffsetLabelsFollowTheZone(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for tz, want := range map[string]string{"Asia/Taipei": "+8", "Asia/Kolkata": "+5:30", "America/New_York": "-4", "Europe/London": "+1", "Etc/UTC": "+0"} {
		if got, ok := utcOffsetLabel(tz, now); !ok || got != want {
			t.Errorf("%s = %q %v, want %q", tz, got, ok, want)
		}
	}
	if _, ok := utcOffsetLabel("Mars/Olympus", now); ok || validTimeZone("Mars/Olympus") || !validTimeZone("Asia/Taipei") {
		t.Fatal("unknown zone must have no label")
	}
}

func TestAutoUpdateSettingsGetAndPutRoundTrip(t *testing.T) {
	e := newEnv(t)
	want := func(r result, claude, codex, agy, grok bool) {
		t.Helper()
		exp := map[string]any{"claude": claude, "codex": codex, "agy": agy, "grok": grok}
		if r.status != http.StatusOK || !reflect.DeepEqual(r.body, exp) {
			t.Fatalf("= %d %v, want %v", r.status, r.body, exp)
		}
	}
	want(e.call(getAutoUpdate, auth.User, http.MethodGet, "/api/settings/auto-update", ""), false, false, false, false)
	want(e.call(putAutoUpdate, auth.User, http.MethodPut, "/api/settings/auto-update", `{"codex":true}`), false, true, false, false)
	want(e.call(putAutoUpdate, auth.User, http.MethodPut, "/api/settings/auto-update", `{"codex":false,"agy":true,"claude":null}`), false, false, true, false)
	if got := e.call(putAutoUpdate, auth.Bot, http.MethodPut, "/api/settings/auto-update", `{"claude":true}`); got.status != http.StatusForbidden {
		t.Fatalf("bot = %d", got.status)
	}
	if !reflect.DeepEqual(e.cfg.cfg.Updates.Auto, []string{"agy"}) {
		t.Fatalf("stored = %v", e.cfg.cfg.Updates.Auto)
	}
	if got := e.call(getAutoUpdate, auth.User, http.MethodGet, "/api/settings/auto-update", ""); got.raw != `{"claude":false,"codex":false,"agy":true,"grok":false}` {
		t.Fatalf("field order = %s", got.raw)
	}
}

func TestAutoUpdateKeepsCanonicalOrderAndDropsUnknownKinds(t *testing.T) {
	got := applyAutoUpdate([]string{"grok", "herdr", "claude"}, autoUpdateChange{Codex: ptr(true)})
	if !reflect.DeepEqual(got, []string{"claude", "codex", "grok"}) {
		t.Fatalf("= %v", got)
	}
	if got := applyAutoUpdate(nil, autoUpdateChange{}); got == nil || len(got) != 0 {
		t.Fatalf("empty = %#v", got)
	}
}

func TestAutoUpdateRejectsAWrongTypeAsUnprocessable(t *testing.T) {
	e := newEnv(t)
	if got := e.call(putAutoUpdate, auth.User, http.MethodPut, "/api/settings/auto-update", `{"codex":"yes"}`); got.status != http.StatusUnprocessableEntity {
		t.Fatalf("= %d %v", got.status, got.body)
	}
	if got := e.call(putAutoUpdate, auth.User, http.MethodPut, "/api/settings/auto-update", `{"codex":`); got.status != http.StatusBadRequest {
		t.Fatalf("syntax = %d %v", got.status, got.body)
	}
}

func TestAConfigChangedOnDiskIsARetryableConflictNotAnUpstreamFailure(t *testing.T) {
	e := newEnv(t)
	e.cfg.err = fmt.Errorf("wrapped: %w", config.ErrConfigChangedOnDisk)
	got := e.call(putTimeZone, auth.User, http.MethodPut, "/api/settings/time-zone", `{"time_zone":"Asia/Tokyo"}`)
	if got.status != http.StatusConflict || got.body["reason"] != "config_changed_on_disk" || got.body["config_written"] != false || got.body["retryable"] != true || got.body["error"] != "conflict" {
		t.Fatalf("= %d %v", got.status, got.body)
	}
	e.cfg.err = errors.New("disk on fire")
	if got := e.call(putAutoUpdate, auth.User, http.MethodPut, "/api/settings/auto-update", `{"codex":true}`); got.status != http.StatusBadGateway || got.body["error"] != "upstream" {
		t.Fatalf("other = %d %v", got.status, got.body)
	}
}

func TestUnportedConfigSectionsFailWithoutWriting(t *testing.T) {
	e := newEnv(t)
	e.cfg.err = config.ErrUnportedRewrite
	got := e.call(putTimeZone, auth.User, http.MethodPut, "/api/settings/time-zone", `{"time_zone":"Asia/Tokyo"}`)
	if got.status != http.StatusServiceUnavailable && got.status != http.StatusBadGateway {
		t.Fatalf("= %d %v", got.status, got.body)
	}
	if e.cfg.cfg.Agents.UserTimeZone != nil {
		t.Fatal("nothing must be written")
	}
}

type fakeExternal struct {
	mu        sync.Mutex
	locked    bool
	enabled   bool
	allowLAN  bool
	enableErr error
	calls     []string
}

func (f *fakeExternal) Lock(context.Context) (func(), error) {
	f.mu.Lock()
	f.locked = true
	return func() { f.locked = false; f.mu.Unlock() }, nil
}

func (f *fakeExternal) Settings(context.Context) ExternalSettings {
	if !f.locked {
		panic("settings read outside the listener lock")
	}
	var urls []string
	if f.enabled {
		urls = []string{"http://192.0.2.10:7788"}
	}
	return ExternalSettings{Enabled: f.enabled, Available: f.allowLAN, URLs: urls}
}

func (f *fakeExternal) AllowLAN() bool { return f.allowLAN }

func (f *fakeExternal) Enable(context.Context) error {
	f.calls = append(f.calls, "enable")
	if f.enableErr != nil {
		return f.enableErr
	}
	f.enabled = true
	return nil
}

func (f *fakeExternal) Disable(context.Context) error {
	f.calls = append(f.calls, "disable")
	f.enabled = false
	return nil
}

func externalPut(e *env, body, remote, host string) result {
	r := httptest.NewRequest(http.MethodPut, "/api/settings/external-access", strings.NewReader(body))
	r.RemoteAddr = remote
	r.Host = host
	return e.callReq(putExternalAccess, auth.User, r, true)
}

func TestExternalAccessSwitchesOnlyFromALocalClient(t *testing.T) {
	e := newEnv(t)
	fe := &fakeExternal{}
	e.rt.External = fe
	if got := e.call(getExternalAccess, auth.User, http.MethodGet, "/api/settings/external-access", ""); got.raw != `{"enabled":false,"available":false,"urls":[]}` {
		t.Fatalf("initial = %s", got.raw)
	}
	if got := externalPut(e, `{"enabled":true}`, "192.0.2.5:5000", "192.0.2.10:7788"); got.status != http.StatusForbidden || got.raw != "" || len(fe.calls) != 0 {
		t.Fatalf("external enable = %d %q %v", got.status, got.raw, fe.calls)
	}
	if got := externalPut(e, `{"enabled":true}`, "127.0.0.1:5000", "example.com"); got.status != http.StatusForbidden {
		t.Fatalf("non-loopback host = %d", got.status)
	}
	got := externalPut(e, `{"enabled":true}`, "127.0.0.1:5000", "127.0.0.1:7788")
	if got.status != http.StatusOK || got.body["enabled"] != true || len(strs(got.body["urls"])) != 1 {
		t.Fatalf("local enable = %d %v", got.status, got.body)
	}
	fe.allowLAN = true
	if got := externalPut(e, `{"enabled":true}`, "192.0.2.5:5000", "192.0.2.10:7788"); got.status != http.StatusOK || !reflect.DeepEqual(fe.calls, []string{"enable"}) {
		t.Fatalf("already-on lan enable = %d %v", got.status, fe.calls)
	}
	if got := externalPut(e, `{"enabled":false}`, "192.0.2.5:5000", "192.0.2.10:7788"); got.status != http.StatusOK || got.body["enabled"] != false {
		t.Fatalf("disable = %d %v", got.status, got.body)
	}
}

func TestExternalAccessFailureIsAConflictCarryingTheCurrentSettings(t *testing.T) {
	e := newEnv(t)
	e.rt.External = &fakeExternal{enableErr: errors.New("bind 192.0.2.10:7788: address in use")}
	got := externalPut(e, `{"enabled":true}`, "[::1]:5000", "localhost:7788")
	if got.status != http.StatusConflict || got.body["error"] != "external_access_failed" || got.body["enabled"] != false ||
		got.body["message"] != "bind 192.0.2.10:7788: address in use" || got.body["urls"] == nil {
		t.Fatalf("= %d %v", got.status, got.body)
	}
	if got := externalPut(e, `{}`, "127.0.0.1:1", "127.0.0.1"); got.status != http.StatusUnprocessableEntity {
		t.Fatalf("missing enabled = %d", got.status)
	}
	if got := e.call(getExternalAccess, auth.Bot, http.MethodGet, "/api/settings/external-access", ""); got.status != http.StatusForbidden || got.body["reason"] != "user_only" {
		t.Fatalf("bot = %d %v", got.status, got.body)
	}
}

func ids(v ...string) []string { return v }

func TestReorderPutsTheNamedOnesInTheGivenOrder(t *testing.T) {
	self := func(s string) (string, bool) { return s, true }
	if got := reorderBy(ids("a", "b", "c"), ids("c", "a", "b"), self); !reflect.DeepEqual(got, ids("c", "a", "b")) {
		t.Fatalf("= %v", got)
	}
}

func TestReorderUnnamedItemsKeepTheirRelativeOrderAtTheEnd(t *testing.T) {
	self := func(s string) (string, bool) { return s, true }
	if got := reorderBy(ids("a", "new1", "b", "new2"), ids("b", "a"), self); !reflect.DeepEqual(got, ids("b", "a", "new1", "new2")) {
		t.Fatalf("= %v", got)
	}
}

func TestReorderItemsWithoutAnIDSurvive(t *testing.T) {
	a, b := "a", "b"
	items := []*string{&a, nil, &b}
	got := reorderBy(items, ids("b"), func(s *string) (string, bool) {
		if s == nil {
			return "", false
		}
		return *s, true
	})
	if got[0] != &b || got[1] != &a || got[2] != nil {
		t.Fatalf("= %v", got)
	}
}

func TestReorderARepeatedNameRanksByItsLastPosition(t *testing.T) {
	self := func(s string) (string, bool) { return s, true }
	if got := reorderBy(ids("a", "b", "c"), ids("a", "b", "a"), self); !reflect.DeepEqual(got, ids("b", "a", "c")) {
		t.Fatalf("= %v", got)
	}
}

func (e *env) pos(id string) (int64, int64) {
	e.t.Helper()
	var pinned, pos int64
	if err := e.conn.QueryRow("SELECT is_primary, primary_position FROM bots WHERE id = ?", id).Scan(&pinned, &pos); err != nil {
		e.t.Fatal(err)
	}
	return pinned, pos
}

func TestWritingAnOrderSetsPositionsAndLeavesTheUnnamedAlone(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.bot("a"), e.bot("b"), e.bot("c")
	for i, id := range []string{a, b, c} {
		e.exec("UPDATE bots SET is_primary = 1, primary_position = ? WHERE id = ?", i+1, id)
	}
	got := e.call(postOrder, auth.User, http.MethodPost, "/api/order", fmt.Sprintf(`{"primary":[%q,%q]}`, c, a))
	if got.status != http.StatusOK || got.body["ok"] != true {
		t.Fatalf("= %d %v", got.status, got.body)
	}
	if _, p := e.pos(c); p != 1 {
		t.Fatalf("c = %d", p)
	}
	if _, p := e.pos(a); p != 2 {
		t.Fatalf("a = %d", p)
	}
	if _, p := e.pos(b); p != 2 {
		t.Fatalf("b unnamed = %d", p)
	}
	if !reflect.DeepEqual(e.emits.kinds(), []string{"project_changed"}) || e.emits.evts[0].payload["reason"] != "order" {
		t.Fatalf("emits = %v", e.emits.evts)
	}
}

func TestAnOrderWithAnUnknownDeletedOrRepeatedBotIsRefused(t *testing.T) {
	e := newEnv(t)
	a, b := e.bot("a"), e.bot("b")
	for _, body := range []string{
		fmt.Sprintf(`{"primary":[%q,"ghost"]}`, a),
		fmt.Sprintf(`{"primary":[%q,%q]}`, a, a),
	} {
		if got := e.call(postOrder, auth.User, http.MethodPost, "/api/order", body); got.status != http.StatusBadRequest || got.body["error"] != "bad_request" {
			t.Fatalf("%s = %d %v", body, got.status, got.body)
		}
	}
	e.exec("UPDATE bots SET deleted_at = ? WHERE id = ?", db.Now(), b)
	if got := e.call(postOrder, auth.User, http.MethodPost, "/api/order", fmt.Sprintf(`{"primary":[%q,%q]}`, a, b)); got.status != http.StatusBadRequest {
		t.Fatalf("deleted = %d", got.status)
	}
	if _, p := e.pos(a); p != 0 {
		t.Fatalf("a refused order must not be written: %d", p)
	}
	if got := e.call(postOrder, auth.User, http.MethodPost, "/api/order", fmt.Sprintf(`{"primary":[%q]}`, a)); got.status != http.StatusOK {
		t.Fatalf("live = %d %v", got.status, got.body)
	}
	if len(e.emits.kinds()) != 1 {
		t.Fatalf("only the accepted order emits: %v", e.emits.kinds())
	}
}

func TestOrderNeedsOneListAndKeepsPrimaryApartFromConfig(t *testing.T) {
	e := newEnv(t)
	for _, body := range []string{`{}`, `{"projects":null}`, `{"primary":[],"projects":[]}`, `{"primary":[],"bots":{}}`} {
		if got := e.call(postOrder, auth.User, http.MethodPost, "/api/order", body); got.status != http.StatusBadRequest {
			t.Fatalf("%s = %d %v", body, got.status, got.body)
		}
	}
}

func TestOrderReordersProjectsAndTheirBotsInConfig(t *testing.T) {
	e := newEnv(t)
	proj := portstest.NewFakeConfigProjection(portstest.NewCallLog())
	e.rt.Projection = proj
	_ = proj.UpdateAndProject(e.ctx, func(cfg map[string]any) error {
		cfg["projects"] = []any{
			map[string]any{"id": "p1", "bots": []any{map[string]any{"id": "b1"}, map[string]any{"id": "b2"}, map[string]any{"name": "no-id"}}},
			map[string]any{"id": "p2", "bots": []any{map[string]any{"id": "c1"}}},
			map[string]any{"label": "no id"},
		}
		return nil
	})
	got := e.call(postOrder, auth.User, http.MethodPost, "/api/order", `{"projects":["p2","p1"],"bots":{"p1":["b2","b1"],"ghost":["x"]}}`)
	if got.status != http.StatusOK {
		t.Fatalf("= %d %v", got.status, got.body)
	}
	var snapshot map[string]any
	_ = proj.UpdateAndProject(e.ctx, func(cfg map[string]any) error { snapshot = cfg; return nil })
	projects := snapshot["projects"].([]any)
	var order []string
	for _, p := range projects {
		id, _ := cfgID(p)
		order = append(order, id)
	}
	if !reflect.DeepEqual(order, []string{"p2", "p1", ""}) {
		t.Fatalf("projects = %v", order)
	}
	var bots []string
	for _, b := range projects[1].(map[string]any)["bots"].([]any) {
		id, _ := cfgID(b)
		bots = append(bots, id)
	}
	if !reflect.DeepEqual(bots, []string{"b2", "b1", ""}) {
		t.Fatalf("bots = %v", bots)
	}
}

func TestOrderSurfacesAProjectionConflictWithoutEmitting(t *testing.T) {
	e := newEnv(t)
	e.rt.Projection = failingProjection{err: ports.NewLcConflict("projection_refused", map[string]any{"config_written": false})}
	got := e.call(postOrder, auth.User, http.MethodPost, "/api/order", `{"projects":["p1"]}`)
	if got.status != http.StatusConflict || got.body["reason"] != "projection_refused" || len(e.emits.kinds()) != 0 {
		t.Fatalf("= %d %v %v", got.status, got.body, e.emits.kinds())
	}
	e.rt.Projection = nil
	if got := e.call(postOrder, auth.User, http.MethodPost, "/api/order", `{"projects":["p1"]}`); got.status != http.StatusServiceUnavailable || got.body["reason"] != "not_wired" {
		t.Fatalf("unwired = %d %v", got.status, got.body)
	}
}

type failingProjection struct{ err error }

func (failingProjection) PortMode() ports.Mode { return ports.ModeReplay }
func (f failingProjection) UpdateAndProject(context.Context, func(map[string]any) error) error {
	return f.err
}

type fakeDue struct {
	mu    sync.Mutex
	out   map[string]DueOutcome
	calls []string
	block chan struct{}
}

func (f *fakeDue) RestartOneWhenDue(_ context.Context, botID string) DueOutcome {
	f.mu.Lock()
	f.calls = append(f.calls, botID)
	out, ok := f.out[botID]
	block := f.block
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	if !ok {
		return DueOutcome{Kind: DueRestarted}
	}
	return out
}

func (f *fakeDue) set(id string, o DueOutcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.out == nil {
		f.out = map[string]DueOutcome{}
	}
	f.out[id] = o
}

func (e *env) scheduled(id string) bool {
	e.t.Helper()
	var n int
	if err := e.conn.QueryRow("SELECT COUNT(*) FROM bot_update_restart WHERE bot_id = ?", id).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n > 0
}

func (e *env) schedule(id string) {
	e.t.Helper()
	if _, err := db.ScheduleUpdateRestart(e.ctx, e.rt.Store, []string{id}); err != nil {
		e.t.Fatal(err)
	}
}

func TestAScheduledIdleBotIsRestartedAndItsFlagCleared(t *testing.T) {
	e := newEnv(t)
	due := &fakeDue{}
	e.rt.Due = due
	id := e.bot("idle-one")
	e.schedule(id)
	out, ok := RunOnce(e.ctx, e.rt, id)
	if !ok || out.Kind != DueRestarted {
		t.Fatalf("= %v %v", out, ok)
	}
	if e.scheduled(id) {
		t.Fatal("flag must be cleared after the restart")
	}
	if !reflect.DeepEqual(e.emits.kinds(), []string{"update_restart_changed"}) {
		t.Fatalf("emits = %v", e.emits.kinds())
	}
	due.set(id, DueOutcome{Kind: DueDropped, Reason: "restart_failed"})
	e.schedule(id)
	if out, _ := RunOnce(e.ctx, e.rt, id); out.Kind != DueDropped || e.scheduled(id) {
		t.Fatalf("dropped = %v scheduled=%v", out, e.scheduled(id))
	}
}

func TestAScheduledBotThatIsStillWorkingIsLeftAloneAndStaysScheduled(t *testing.T) {
	e := newEnv(t)
	due := &fakeDue{}
	e.rt.Due = due
	id := e.bot("busy-one")
	e.schedule(id)
	due.set(id, DueOutcome{Kind: DueNotYet, Reason: "working"})
	if out, _ := RunOnce(e.ctx, e.rt, id); out.Kind != DueNotYet || out.Reason != "working" {
		t.Fatalf("= %v", out)
	}
	if !e.scheduled(id) {
		t.Fatal("busy bots stay scheduled")
	}
	snap, err := updateRestartSnapshot(e.ctx, e.rt.Store)
	if err != nil || !reflect.DeepEqual(snap["bot_ids"], []string{id}) {
		t.Fatalf("list = %v %v", snap, err)
	}
	due.set(id, DueOutcome{Kind: DueRestarted})
	if out, _ := RunOnce(e.ctx, e.rt, id); out.Kind != DueRestarted || e.scheduled(id) {
		t.Fatalf("again = %v", out)
	}
}

func TestAnUpdateThatNoLongerNeedsApplyingDropsTheFlagWithoutRestarting(t *testing.T) {
	e := newEnv(t)
	due := &fakeDue{}
	e.rt.Due = due
	id := e.bot("already-new")
	e.schedule(id)
	due.set(id, DueOutcome{Kind: DueDropped, Reason: "no_longer_pending"})
	if out, ok := RunOnce(e.ctx, e.rt, id); !ok || out.Kind != DueDropped || out.Reason != "no_longer_pending" {
		t.Fatalf("= %v %v", out, ok)
	}
	if e.scheduled(id) {
		t.Fatal("flag must be dropped")
	}
}

func TestCancellingRemovesTheFlagAndAnUnscheduledBotIsNeverEvaluated(t *testing.T) {
	e := newEnv(t)
	due := &fakeDue{}
	e.rt.Due = due
	a, b := e.bot("a"), e.bot("b")
	due.set(a, DueOutcome{Kind: DueNotYet, Reason: "working"})
	due.set(b, DueOutcome{Kind: DueNotYet, Reason: "working"})
	got := e.call(postUpdateRestart, auth.User, http.MethodPost, "/api/bots/update-restart", fmt.Sprintf(`{"bot_ids":[%q,%q]}`, a, b))
	if got.status != http.StatusOK || len(strs(got.body["bot_ids"])) != 2 {
		t.Fatalf("post = %d %v", got.status, got.body)
	}
	got = e.call(deleteUpdateRestart, auth.User, http.MethodDelete, "/api/bots/update-restart", fmt.Sprintf(`{"bot_ids":[%q]}`, a))
	if !reflect.DeepEqual(strs(got.body["bot_ids"]), []string{b}) {
		t.Fatalf("delete one = %v", got.body)
	}
	if _, ok := RunOnce(e.ctx, e.rt, a); ok {
		t.Fatal("a cancelled bot must not be evaluated")
	}
	got = e.call(deleteUpdateRestart, auth.User, http.MethodDelete, "/api/bots/update-restart", `{}`)
	if got.raw != `{"bot_ids":[]}` {
		t.Fatalf("delete all = %s", got.raw)
	}
}

func TestTheUpdateRestartAPIIsUserOnlyAndRefusesUnknownOrChildBots(t *testing.T) {
	e := newEnv(t)
	e.rt.Due = &fakeDue{}
	id := e.bot("x")
	for _, c := range []struct {
		h      handlerFunc
		method string
	}{{postUpdateRestart, http.MethodPost}, {deleteUpdateRestart, http.MethodDelete}} {
		if got := e.call(c.h, auth.Bot, c.method, "/api/bots/update-restart", fmt.Sprintf(`{"bot_ids":[%q]}`, id)); got.status != http.StatusForbidden {
			t.Fatalf("%s by bot = %d", c.method, got.status)
		}
	}
	if got := e.call(postUpdateRestart, auth.User, http.MethodPost, "/api/bots/update-restart", `{"bot_ids":["nope"]}`); got.status != http.StatusNotFound || got.body["what"] != "bot nope" {
		t.Fatalf("unknown = %d %v", got.status, got.body)
	}
	e.exec("UPDATE bots SET managed_by='child' WHERE id=?", id)
	got := e.call(postUpdateRestart, auth.User, http.MethodPost, "/api/bots/update-restart", fmt.Sprintf(`{"bot_ids":[%q]}`, id))
	if got.status != http.StatusConflict || got.body["reason"] != "child_restart_forbidden" || got.body["bot_id"] != id {
		t.Fatalf("child = %d %v", got.status, got.body)
	}
	other := e.bot("y")
	e.exec("UPDATE bots SET parent_bot_id=? WHERE id=?", id, other)
	if got := e.call(postUpdateRestart, auth.User, http.MethodPost, "/api/bots/update-restart", fmt.Sprintf(`{"bot_ids":[%q]}`, other)); got.status != http.StatusConflict {
		t.Fatalf("parented = %d", got.status)
	}
	if e.scheduled(id) || e.scheduled(other) {
		t.Fatal("refused requests must not schedule")
	}
}

func TestTheSameBotIsNeverEvaluatedTwiceAtOnce(t *testing.T) {
	e := newEnv(t)
	due := &fakeDue{block: make(chan struct{})}
	e.rt.Due = due
	id := e.bot("solo")
	e.schedule(id)
	done := make(chan struct{})
	go func() { _, _ = RunOnce(e.ctx, e.rt, id); close(done) }()
	for {
		due.mu.Lock()
		n := len(due.calls)
		due.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if _, ok := RunOnce(e.ctx, e.rt, id); ok {
		t.Fatal("a second evaluation must be skipped while the first runs")
	}
	close(due.block)
	<-done
}

func TestScheduleRetriesOnlyTransientReasonsWithinTheBudget(t *testing.T) {
	e := newEnv(t)
	due := &fakeDue{}
	e.rt.Due = due
	var slept []time.Duration
	var mu sync.Mutex
	finished := make(chan struct{}, 1)
	e.rt.Sleep = func(_ context.Context, d time.Duration) bool {
		mu.Lock()
		slept = append(slept, d)
		mu.Unlock()
		return true
	}
	id := e.bot("retry")
	e.schedule(id)
	due.set(id, DueOutcome{Kind: DueNotYet, Reason: "turn_in_flight"})
	e.rt.Due = dueThen{inner: due, done: finished, after: len(retryAfter) + 1}
	Schedule(e.rt, id)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("retry loop did not finish")
	}
	time.Sleep(10 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(slept, retryAfter) {
		t.Fatalf("slept %v", slept)
	}
	if !e.scheduled(id) {
		t.Fatal("giving up keeps the flag for the next idle edge")
	}
	if worthRetrying("working") || worthRetrying("blocked") || !worthRetrying("state_unreadable") {
		t.Fatal("retry classification")
	}
}

type dueThen struct {
	inner *fakeDue
	done  chan struct{}
	after int
}

func (d dueThen) RestartOneWhenDue(ctx context.Context, id string) DueOutcome {
	out := d.inner.RestartOneWhenDue(ctx, id)
	d.inner.mu.Lock()
	n := len(d.inner.calls)
	d.inner.mu.Unlock()
	if n == d.after {
		d.done <- struct{}{}
	}
	return out
}

func TestForcedRestartDoneClearsTheFlagAndPublishesOnlyWhenScheduled(t *testing.T) {
	e := newEnv(t)
	id := e.bot("forced")
	ForcedRestartDone(e.ctx, e.rt, id)
	if len(e.emits.kinds()) != 0 {
		t.Fatal("nothing scheduled, nothing published")
	}
	e.schedule(id)
	ForcedRestartDone(e.ctx, e.rt, id)
	if e.scheduled(id) || !reflect.DeepEqual(e.emits.kinds(), []string{"update_restart_changed"}) {
		t.Fatalf("emits %v", e.emits.kinds())
	}
}

func ptr[T any](v T) *T { return &v }
