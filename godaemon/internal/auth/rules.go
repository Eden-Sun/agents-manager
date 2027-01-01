package auth

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

const (
	verdictNone = iota
	verdictAllow
	verdictDenyNoResource
	verdictTargetBot
)

func (rv Resolver) botTargetVerdict(ctx context.Context, caller, method string, segs []string) (int, error) {
	id := segs[2]
	if method == http.MethodPost && len(segs) > 3 && segs[3] == "prompt" {
		return verdictAllow, nil
	}
	if method == http.MethodDelete && len(segs) == 3 && id == caller {
		role, err := rv.roleOf(caller)
		if err != nil {
			return verdictNone, err
		}
		if role == "" {
			return verdictDenyNoResource, nil
		}
	}
	tb, found, err := rv.bot(id)
	if err != nil {
		return verdictNone, err
	}
	if !found {
		return verdictNone, nil
	}
	if ok, err := rv.descendsOrIs(caller, id); err != nil || ok {
		return allowOr(ok, err)
	}
	sub := subSegment(segs)
	if isGetOrHead(method) {
		if ok, err := rv.expertOverRow(caller, tb); err != nil || ok {
			return allowOr(ok, err)
		}
	}
	if method == http.MethodPut && len(segs) == 4 && segs[3] == "role" {
		if ok, err := rv.expertOverRow(caller, tb); err != nil || ok {
			return allowOr(ok, err)
		}
	}
	snapshot := (len(segs) == 4 && sub == "base-snapshot") || (len(segs) == 5 && sub == "base-snapshot" && segs[4] == "build")
	if snapshot {
		if ok, err := rv.expertOverRow(caller, tb); err != nil || ok {
			return allowOr(ok, err)
		}
	}
	if ok, err := rv.managerLifecycle(caller, method, segs, tb); err != nil || ok {
		if ok && sub == "interrupt" {
			slog.Info("manager interrupt allowed", "caller", caller, "target_bot", tb.id)
		}
		return allowOr(ok, err)
	}
	if rv.relayMayRestart(caller, method, segs, tb) {
		return verdictAllow, nil
	}
	if method == http.MethodPost && len(segs) == 4 && (sub == "restart" || sub == "start") && !tb.parent.Valid && !tb.deleted.Valid {
		role, err := rv.roleOf(caller)
		if err != nil {
			return verdictNone, err
		}
		if role == "patrol" {
			return verdictAllow, nil
		}
	}
	ok, shared, err := rv.fleetOperatorDecision(ctx, caller, method, segs, tb)
	if ok {
		logFleetOperation(ctx, caller, method, segs, tb, shared)
	}
	if err != nil || ok {
		return allowOr(ok, err)
	}
	return verdictTargetBot, nil
}

func allowOr(ok bool, err error) (int, error) {
	if err != nil {
		return verdictNone, err
	}
	if ok {
		return verdictAllow, nil
	}
	return verdictNone, nil
}

func subSegment(segs []string) string {
	if len(segs) > 3 {
		return segs[3]
	}
	return ""
}

func (rv Resolver) expertOver(caller, targetID string) (bool, error) {
	tb, found, err := rv.bot(targetID)
	if err != nil || !found {
		return false, err
	}
	return rv.expertOverRow(caller, tb)
}

func (rv Resolver) expertOverRow(caller string, tb botRow) (bool, error) {
	ownChild := tb.managedBy == "child" && tb.parent.Valid && tb.parent.String == caller
	if tb.id == caller || (tb.parent.Valid && !ownChild) || tb.deleted.Valid {
		return false, nil
	}
	me, found, err := rv.bot(caller)
	if err != nil || !found {
		return false, err
	}
	if me.deleted.Valid || me.parent.Valid || !roleIs(me, "manager") || me.projectID != tb.projectID {
		return false, nil
	}
	p, found, err := rv.project(me.projectID)
	if err != nil || !found {
		return false, err
	}
	return !p.deleted.Valid && p.mode == "expert", nil
}

func roleIs(b botRow, role string) bool {
	return b.role.Valid && b.role.String == role
}

func (rv Resolver) managerMayStart(caller, method string, segs []string) (bool, error) {
	if len(segs) < 3 || segs[0] != "api" || segs[1] != "bots" {
		return false, nil
	}
	tb, found, err := rv.bot(segs[2])
	if err != nil || !found {
		return false, err
	}
	if rv.relayMayRestart(caller, method, segs, tb) {
		return true, nil
	}
	return rv.managerLifecycle(caller, method, segs, tb)
}

func (rv Resolver) managerLifecycle(caller, method string, segs []string, tb botRow) (bool, error) {
	if !managerLifecycleOp(method, segs, tb) {
		return false, nil
	}
	if ok, err := rv.expertOverRow(caller, tb); err != nil || !ok || subSegment(segs) != "interrupt" {
		return ok, err
	}
	if role, err := rv.roleOf(tb.id); err != nil || role != "" {
		return false, err
	}
	shared, err := rv.isShareBot(tb.id)
	return err == nil && !shared, err
}

func (rv Resolver) managerBaseSnapshot(caller string, segs []string) (bool, error) {
	n := len(segs)
	snapshot := (n == 4 || n == 5) && segs[3] == "base-snapshot" && (n == 4 || segs[4] == "build")
	if !snapshot || segs[0] != "api" || segs[1] != "bots" {
		return false, nil
	}
	tb, found, err := rv.bot(segs[2])
	if err != nil || !found {
		return false, err
	}
	return rv.expertOverRow(caller, tb)
}

func managerLifecycleOp(method string, segs []string, tb botRow) bool {
	sub := subSegment(segs)
	switch {
	case method == http.MethodPost && len(segs) == 4 && (sub == "start" || sub == "restart"):
		return tb.managerUse != 0
	case method == http.MethodPost && len(segs) == 4 && sub == "stop":
		return roleIs(tb, "executor") || roleIs(tb, "specialist")
	case method == http.MethodPost && len(segs) == 4 && sub == "interrupt":
		return !tb.parent.Valid && tb.managedBy != "child" && roleIs(tb, "executor") && !kinds.IsAPI(tb.kind)
	case method == http.MethodDelete && len(segs) == 3:
		return !tb.parent.Valid && (roleIs(tb, "executor") || roleIs(tb, "specialist"))
	case method == http.MethodPatch && len(segs) == 3:
		return !tb.parent.Valid && !roleIs(tb, "manager")
	}
	return false
}

func (rv Resolver) relayMayRestart(caller, method string, segs []string, tb botRow) bool {
	sub := subSegment(segs)
	restart := method == http.MethodPost && len(segs) == 4 && (sub == "start" || sub == "restart")
	patch := method == http.MethodPatch && len(segs) == 3
	if !restart && !patch {
		return false
	}
	if tb.id == caller || tb.deleted.Valid || tb.parent.Valid || tb.managerUse == 0 || roleIs(tb, "manager") {
		return false
	}
	me, found, err := rv.bot(caller)
	if err != nil || !found || me.deleted.Valid {
		return false
	}
	return me.projectID == tb.projectID && rv.activeRelayDeputy(caller)
}

func fleetOperatorOp(method string, segs []string) bool {
	if len(segs) < 3 || segs[0] != "api" || segs[1] != "bots" {
		return false
	}
	sub := subSegment(segs)
	switch {
	case method == http.MethodPost && len(segs) == 4 && (sub == "start" || sub == "restart" || sub == "stop" || sub == "interrupt" || sub == "restore"):
		return true
	case isGetOrHead(method) && len(segs) == 4 && sub == "terminal":
		return true
	case (method == http.MethodPatch || method == http.MethodDelete) && len(segs) == 3:
		return true
	}
	return false
}

func fleetShareOp(method string, segs []string) bool {
	sub := subSegment(segs)
	return method == http.MethodPost && len(segs) == 4 && (sub == "start" || sub == "restart")
}

func (rv Resolver) fleetOperatorOver(ctx context.Context, caller, method string, segs []string, tb botRow) (bool, error) {
	ok, _, err := rv.fleetOperatorDecision(ctx, caller, method, segs, tb)
	return ok, err
}

func (rv Resolver) fleetOperatorDecision(ctx context.Context, caller, method string, segs []string, tb botRow) (ok, shared bool, err error) {
	restore := subSegment(segs) == "restore"
	patch := method == http.MethodPatch && len(segs) == 3
	if !fleetOperatorOp(method, segs) || tb.id == caller && !patch || tb.parent.Valid || tb.managedBy == "child" || (tb.deleted.Valid && !restore) {
		return false, false, nil
	}
	fleet, err := rv.isFleetOperator(ctx, caller)
	if err != nil || !fleet {
		return false, false, err
	}
	shared, err = rv.isShareBot(tb.id)
	if err != nil {
		return false, false, nil
	}
	if shared && !patch && !fleetShareOp(method, segs) {
		return false, shared, nil
	}
	if restore || subSegment(segs) == "stop" || method == http.MethodDelete {
		role, err := rv.roleOf(tb.id)
		if err != nil || role != "" {
			return false, shared, err
		}
	}
	return true, shared, nil
}

func logFleetOperation(ctx context.Context, caller, method string, segs []string, tb botRow, share bool) {
	op := "patch"
	switch {
	case len(segs) > 3:
		op = segs[3]
	case method == http.MethodDelete:
		op = "delete"
	}
	slog.Info("fleet operator cross-project bot operation", "http", configcheck.HTTPCaller(ctx),
		"fleet_operator", caller, "target_bot", tb.id, "target_name", tb.name, "target_project", tb.projectID,
		"method", method, "op", op, "share", share)
}

func (rv Resolver) FleetOperatorOverPatch(ctx context.Context, caller string, target db.Bot) (bool, error) {
	tb := botRow{id: target.ID, managedBy: target.ManagedBy}
	if target.ParentBotID != nil {
		tb.parent = sql.NullString{String: *target.ParentBotID, Valid: true}
	}
	if target.DeletedAt != nil {
		tb.deleted = sql.NullString{String: *target.DeletedAt, Valid: true}
	}
	if target.ID == caller {
		return false, nil
	}
	ok, shared, err := rv.fleetOperatorDecision(ctx, caller, http.MethodPatch, []string{"api", "bots", target.ID}, tb)
	return ok && !shared, err
}

func (rv Resolver) ModelOnlyPatch(ctx context.Context, caller, target string) (bool, error) {
	role, err := rv.roleOf(caller)
	if err != nil || role != "" {
		return false, err
	}
	shared, err := rv.isShareBot(target)
	if err != nil || (target != caller && !shared) {
		return false, err
	}
	manager, err := rv.managerMayStart(caller, http.MethodPatch, []string{"api", "bots", target})
	return err == nil && !manager, err
}

func (rv Resolver) fleetOperatorRoute(ctx context.Context, caller, method string, segs []string) (bool, error) {
	if !fleetOperatorOp(method, segs) {
		return false, nil
	}
	tb, found, err := rv.bot(segs[2])
	if err != nil || !found {
		return false, err
	}
	return rv.fleetOperatorOver(ctx, caller, method, segs, tb)
}

func (rv Resolver) isFleetOperator(ctx context.Context, caller string) (bool, error) {
	listed := false
	var ops []string
	if rv.FleetOperators != nil {
		ops = rv.FleetOperators(ctx)
	}
	for _, id := range ops {
		if id == caller {
			listed = true
			break
		}
	}
	if !listed {
		return false, nil
	}
	me, found, err := rv.bot(caller)
	if err != nil || !found {
		return false, err
	}
	return !me.deleted.Valid && !me.parent.Valid && me.managedBy != "child", nil
}

func executorRulesOp(method string, segs []string) bool {
	if len(segs) < 2 || segs[0] != "api" || segs[1] != "executor-rules" {
		return false
	}
	if method == http.MethodPost {
		return len(segs) == 4 && segs[2] == "order" && segs[3] == "propose"
	}
	return isGetOrHead(method) || method == http.MethodPut
}

func (rv Resolver) fleetListedBot(ctx context.Context, caller string) (bool, error) {
	shared, err := rv.isShareBot(caller)
	if err != nil || shared {
		return false, err
	}
	return rv.isFleetOperator(ctx, caller)
}

func (rv Resolver) fleetCodexStopHookRoute(ctx context.Context, caller, method string, segs []string) (bool, error) {
	codex := len(segs) == 3 && segs[0] == "api" && segs[1] == "codex" && segs[2] == "stop-hook" && isGetOrHead(method)
	trust := len(segs) == 4 && segs[0] == "api" && segs[1] == "codex" && segs[2] == "stop-hook" && segs[3] == "trust" && method == http.MethodPost
	if !codex && !trust {
		return false, nil
	}
	return rv.isFleetOperator(ctx, caller)
}

func (rv Resolver) scheduleReadAllows(ctx context.Context, caller string, mayCross bool, segs []string) (bool, error) {
	shared, err := rv.isShareBot(caller)
	if err != nil || shared {
		return false, err
	}
	if mayCross {
		role, err := rv.roleOf(caller)
		if err != nil {
			return false, err
		}
		if role != "" {
			return true, nil
		}
		fleet, err := rv.isFleetOperator(ctx, caller)
		if err != nil || fleet {
			return fleet, err
		}
	}
	home, ok, err := rv.rootProject(caller)
	if err != nil || !ok {
		return false, err
	}
	if len(segs) < 3 || segs[0] != "api" {
		return false, nil
	}
	var target string
	found := false
	switch {
	case len(segs) == 4 && segs[1] == "projects" && segs[3] == "schedules":
		target, found = segs[2], true
	case (len(segs) == 3 || (len(segs) == 4 && segs[3] == "history")) && segs[1] == "schedules":
		key := segs[2]
		if n, ok := parseScheduleCode(key); ok {
			id, idFound, err := rv.scalarString("SELECT id FROM schedules WHERE code_no = ?", n)
			if err != nil {
				return false, err
			}
			if idFound {
				key = id
			}
		}
		projectID, pfound, err := rv.scalarString("SELECT project_id FROM schedules WHERE id = ?", key)
		if err != nil {
			return false, err
		}
		target, found = projectID, pfound
	}
	return found && target == home, nil
}

func parseScheduleCode(key string) (int64, bool) {
	if len(key) < 2 || (key[0] != 'S' && key[0] != 's') {
		return 0, false
	}
	digits := key[1:]
	if len(digits) > 9 {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func serviceAllows(id, method, path string) bool {
	switch {
	case id == daemonSwap && method == http.MethodGet:
		return oneOf(path, "/api/supervisor", "/api/supervisor/health", "/api/supervisor/state", "/api/supervisor/leases", "/api/supervisor/maintenance/safety")
	case id == daemonSwap && method == http.MethodPost:
		return oneOf(path, "/api/services/daemon-swap/restart-window", "/api/supervisor/leases/restart/renew", "/api/supervisor/leases/restart/release") ||
			oneIDUnder(path, "/api/services/daemon-swap/probe/")
	case id == herdrUpgrade && method == http.MethodGet:
		return oneOf(path, "/api/capabilities", "/api/supervisor/state", "/api/panes", "/api/supervisor/health")
	case id == herdrUpgrade && method == http.MethodPost:
		return path == "/api/services/herdr-upgrade/notify" || oneIDUnder(path, "/api/services/herdr-upgrade/resume/")
	}
	return false
}

const (
	daemonSwap   = "daemon-swap"
	herdrUpgrade = "herdr-upgrade"
)

func oneOf(path string, options ...string) bool {
	for _, o := range options {
		if path == o {
			return true
		}
	}
	return false
}

func oneIDUnder(path, prefix string) bool {
	id, ok := strings.CutPrefix(path, prefix)
	if !ok || id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
