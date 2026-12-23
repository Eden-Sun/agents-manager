package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	memberOutOfScope = "不在你可自動啟動的範圍內（管理者／代班副管理者，或專家派工開關開著時的本專案頂層執行者）"
	memberRunEnded   = "啟動中的 run 已結束"
	memberReadyLate  = "等待就緒逾時"
)

var (
	memberWait      = 25 * time.Second
	memberReadyWait = 60 * time.Second
	memberPoll      = 200 * time.Millisecond
)

type MemberStarter interface {
	StartBot(ctx context.Context, botID ports.BotID) (ports.RunID, error)
}

func memberStopped(name, reason string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{"error": "member_stopped", "message": fmt.Sprintf("%s 未啟動，且無法自動啟動：%s", name, reason), "sent": false}}
}

func runLive(r *db.Run) bool { return r != nil && (r.State == "starting" || r.State == "running") }

func dispatchableRole(b *db.Bot) bool {
	return b.Role != nil && (*b.Role == "executor" || *b.Role == "advisor" || *b.Role == "specialist")
}

func (rt *Runtime) anyBot(ctx context.Context, id string) (*db.Bot, error) {
	var b *db.Bot
	err := rt.Store.Read(func(q db.CoreConn) (err error) {
		b, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return b, err
}

func ensureRelayMemberReady(ctx context.Context, rt *Runtime, sender, target string) error {
	run, err := rt.activeRun(ctx, target)
	if err != nil {
		return upstreamErr(err)
	}
	if run != nil && run.State == "running" {
		return nil
	}
	to, err := rt.anyBot(ctx, target)
	if err != nil {
		return upstreamErr(err)
	}
	if to == nil {
		return notFound("relay target")
	}
	from, err := rt.anyBot(ctx, sender)
	if err != nil {
		return upstreamErr(err)
	}
	if from == nil {
		return notFound("relay sender")
	}
	if to.ManagerUse == 0 {
		return forbiddenBody(map[string]any{"error": "member_not_dispatchable", "message": fmt.Sprintf("%s 未啟動，且無法自動啟動：成員已停用（manager_use=false）", to.Name), "sent": false})
	}
	var project *db.Project
	if err := rt.Store.Read(func(q db.CoreConn) (err error) {
		project, err = db.ProjectByID(ctx, q, from.ProjectID)
		return err
	}); err != nil {
		return upstreamErr(err)
	}
	if project == nil {
		return memberStopped(to.Name, "專案不存在")
	}
	if from.ProjectID != to.ProjectID || project.Mode != "expert" {
		return memberStopped(to.Name, "不屬於同一個專家專案")
	}
	if to.ParentBotID != nil || to.ManagedBy != "user" || !dispatchableRole(to) {
		return memberStopped(to.Name, "目標不是可派工的頂層成員")
	}
	scope, err := rt.Cluster.SenderScope(ctx, *from)
	if err != nil {
		return upstreamErr(err)
	}
	if scope == nil || !scope.Allows(target) {
		return memberStopped(to.Name, memberOutOfScope)
	}
	if run != nil && !runLive(run) {
		return memberStopped(to.Name, "成員正在停止")
	}
	done := make(chan error, 1)
	readyWait, poll := memberReadyWait, memberPoll
	id := detachSeq.Add(1)
	rt.Tasks.Go(context.WithoutCancel(ctx), "relay member start "+target, func(bg context.Context) {
		var err error
		defer func() {
			if p := recover(); p != nil {
				slog.Error("relay member start panicked", "target", target, "panic", p, "stack", string(debug.Stack()))
				err = errors.New(panicText(id, p))
			}
			done <- err
		}()
		err = startAndWait(bg, rt, target, readyWait, poll)
	})
	timer := time.NewTimer(memberWait)
	defer timer.Stop()
	select {
	case err := <-done:
		if err == nil {
			return checkRelayPolicy(ctx, rt, sender, target)
		}
		return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "member_start_failed", "message": fmt.Sprintf("%s 無法自動啟動：Ok(Err(%s))", to.Name, axumjson.RustDebug(err.Error())), "sent": false}}
	case <-timer.C:
		return &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "member_start_timeout", "message": fmt.Sprintf("%s 自動啟動等待就緒逾時；啟動可能仍在進行", to.Name), "sent": false}}
	}
}

func startAndWait(ctx context.Context, rt *Runtime, id string, readyWait, poll time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	run, err := rt.activeRun(ctx, id)
	if err != nil {
		return err
	}
	if run == nil {
		if _, err := rt.Starter.StartBot(context.WithoutCancel(ctx), id); err != nil {
			again, rerr := rt.activeRun(ctx, id)
			if rerr != nil {
				return rerr
			}
			if !runLive(again) {
				return errors.New(ports.LcDebug(err))
			}
		}
	}
	deadline := time.Now().Add(readyWait)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return errors.New(memberReadyLate)
		}
		r, err := rt.activeRun(ctx, id)
		switch {
		case err != nil:
			return err
		case r != nil && r.State == "running" && (r.AgentStatus == "idle" || r.AgentStatus == "done"):
			return nil
		case runLive(r):
			timer := time.NewTimer(poll)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		default:
			return errors.New(memberRunEnded)
		}
	}
}
