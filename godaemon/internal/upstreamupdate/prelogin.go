package upstreamupdate

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

const PreloginTimeout = 300 * time.Second

var preloginKinds = [5]string{"claude", "codex", "grok", "agy", muse.Kind}

type PreloginResult struct {
	State  string
	From   *string
	To     *string
	Reason string
}

type PreloginPlan struct {
	Done    *PreloginResult
	From    *string
	Target  string
	Install bool
}

func done(state string, from, to *string, reason string) PreloginPlan {
	return PreloginPlan{Done: &PreloginResult{State: state, From: from, To: to, Reason: reason}}
}

func PreloginSupported(kind string) bool {
	for _, k := range preloginKinds {
		if k == kind {
			return true
		}
	}
	return false
}

func PlanPrelogin(supported, inUse bool, status *Status, host, kind string) PreloginPlan {
	if !supported {
		return done("skipped", nil, nil, fmt.Sprintf("%s 沒有需要登入前更新的來源", kind))
	}
	if inUse {
		return done("in_use", nil, nil, fmt.Sprintf("這台的 %s 正在用，先登入、不更新", kind))
	}
	if status == nil {
		return done("current", nil, nil, "還沒有上游快照，直接登入")
	}
	var disk *HostDisk
	for i := range status.Hosts {
		if status.Hosts[i].Host == host {
			disk = &status.Hosts[i]
			break
		}
	}
	if disk == nil {
		return done("current", nil, nil, "這台沒有安裝這個 CLI，直接登入")
	}
	from := disk.InstalledVersion
	target := status.TargetVersion
	if target == nil {
		target = status.LatestVersion
	}
	if target == nil {
		return done("current", from, nil, "查不到上游最新版，直接登入")
	}
	if !disk.Behind {
		return done("current", from, target, "已是最新，直接登入")
	}
	return PreloginPlan{Install: true, From: from, Target: *target}
}

type LoginInstallError struct {
	Busy bool
	Why  string
}

func (e *LoginInstallError) Error() string { return e.Why }

type LoginInstall func(ctx context.Context, host, kind, target string) (*string, *LoginInstallError)

type preloginJob struct {
	done   chan struct{}
	result PreloginResult
}

type Prelogins struct {
	mu   sync.Mutex
	jobs map[string]*preloginJob
}

func runPreloginJob(lifetime context.Context, install LoginInstall, host, kind, target string, from *string, timeout time.Duration) PreloginResult {
	ctx, cancel := context.WithTimeout(lifetime, timeout)
	defer cancel()
	type outcome struct {
		version *string
		err     *LoginInstallError
	}
	got := make(chan outcome, 1)
	go func() {
		defer gosafe.Recover("upstreamupdate.runPreloginJob")
		v, err := install(ctx, host, kind, target)
		got <- outcome{v, err}
	}()
	select {
	case <-ctx.Done():
		return PreloginResult{State: "timeout", From: from, To: &target, Reason: "超過時限仍未完成，安裝可能還在背景跑"}
	case o := <-got:
		if o.err != nil && o.err.Busy {
			return PreloginResult{State: "busy", From: from, To: &target, Reason: o.err.Why}
		}
		if o.err != nil {
			return PreloginResult{State: "failed", From: from, To: &target, Reason: fmt.Sprintf("更新失敗：%s", o.err.Why)}
		}
		to := target
		if o.version != nil {
			to = *o.version
		}
		return PreloginResult{State: "updated", From: from, To: &to, Reason: fmt.Sprintf("已更新到 %s，開始登入", to)}
	}
}

func (p *Prelogins) With(lifetime context.Context, host, kind, target string, from *string, timeout time.Duration, install LoginInstall) PreloginResult {
	key := host + ":" + kind
	p.mu.Lock()
	job, running := p.jobs[key]
	if !running {
		job = &preloginJob{done: make(chan struct{})}
		if p.jobs == nil {
			p.jobs = map[string]*preloginJob{}
		}
		p.jobs[key] = job
		go func() {
			defer gosafe.Recover("upstreamupdate.Prelogins.With")
			job.result = runPreloginJob(lifetime, install, host, kind, target, from, timeout)
			p.mu.Lock()
			delete(p.jobs, key)
			p.mu.Unlock()
			close(job.done)
		}()
	}
	p.mu.Unlock()
	<-job.done
	return job.result
}
