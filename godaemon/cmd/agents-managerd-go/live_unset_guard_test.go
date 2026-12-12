package main

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

var liveUnsetKnown = map[string]string{}

func init() {
	for _, e := range [][2]string{
		{"botsDomain.api.runtime.ProjRuntime.Relocator.Remote", "unimplemented: remote dir probe; relocate to a remote host returns not_wired"},
		{"lifeDomain.lcRun.run.Base.Peers.ClaudeWorkingReport", "unset: lcaux default-session path reads ClaudeWorkingUnknown; hai-12 default-herdr area, reported not fixed"},
		{"lifeDomain.lcRun.run.Base.Peers.CreateImportedBot", "hai-12 owns this (default herdr session import)"},
		{"lifeDomain.lcRun.run.Base.Peers.DefaultHerdr", "hai-12 owns this (default herdr session poll)"},
		{"lifeDomain.lcRun.run.Base.Peers.WriteRemotePrivateFile", "unwired: remote claude settings write returns ErrNotWired; share/admin has WritePrivateFiles but no fenced bridge; reported not fixed"},
		{"lifeDomain.lcRun.run.Base.RT.ConfigProjection.Service.NewID", "unused by runwire callers"},
		{"lifeDomain.lcRun.run.Base.RT.ConfigProjection.Service.NewToken", "unused by runwire callers"},
		{"lifeDomain.lcRun.run.Base.RT.ControllerRuntime.Loop.enter", "optional observer, nil-checked"},
		{"lifeDomain.lcRun.run.Base.RT.ControllerRuntime.Loop.readFailed", "optional observer, nil-checked"},
		{"lifeDomain.lcRun.run.Base.RT.HerdrPort.Probe.Sleep", "optional, defaults to sleepCtx"},
		{"lifeDomain.lcRun.run.Base.RT.Transcripts.TranscriptAccess.remoteRollout", "unported: remote codex rollout read; promptcache skips remote refresh silently"},
		{"rt.Transcripts.TranscriptAccess.remoteRollout", "unported: remote codex rollout read; promptcache skips remote refresh silently"},
		{"lifeDomain.lcObs.statusline.d.Agy.Store.Herdr", "shadowed: liveAgy overrides Read and LockBot, Store fields unused"},
		{"lifeDomain.lcObs.statusline.d.Agy.Store.Locks", "shadowed: liveAgy overrides Read and LockBot, Store fields unused"},
		{"lifeDomain.lcObs.statusline.d.Agy.Store.PaneFor", "shadowed: liveAgy overrides Read and LockBot, Store fields unused"},
		{"lifeDomain.lcSend.peers.AttachTx.s.AgyImages", "unused: sendAttachments never calls it"},
		{"lifeDomain.lcSend.peers.AttachTx.s.Ingest", "unused: sendAttachments never calls it"},
		{"lifeDomain.lcSend.peers.AttachTx.s.Wake", "unused: sendAttachments never calls it"},
		{"lifeDomain.lcSend.peers.Attachments.s.AgyImages", "unused: sendAttachments never calls it"},
		{"lifeDomain.lcSend.peers.Attachments.s.Ingest", "unused: sendAttachments never calls it"},
		{"lifeDomain.lcSend.peers.Attachments.s.Wake", "unused: sendAttachments never calls it"},
		{"lifeDomain.lcObs.roots.Identities.peers.messages.afterOwnerRead", "test seam, nil-checked at call site"},
		{"lifeDomain.lcObs.roots.Identities.peers.owed.afterRecord", "test seam, nil-checked at call site"},
		{"lifeDomain.lcObs.roots.Identities.peers.queue.afterExitRead", "test seam, nil-checked at call site"},
		{"lifeDomain.lcObs.roots.Identities.peers.queue.afterQuotaLookup", "test seam, nil-checked at call site"},
		{"lifeDomain.lcObs.roots.Identities.peers.queue.beforeClaim", "test seam, nil-checked at call site"},
		{"lifeDomain.lcObs.roots.Identities.peers.queue.beforeDefer", "test seam, nil-checked at call site"},
		{"lifeDomain.lcRun.run.Base.Intents.afterRestartRead", "test seam, nil-checked at call site"},
		{"lifeDomain.lcTurn.in.Prompts.beforeTurnCommit", "test seam, nil-checked at call site"},
		{"lifeDomain.lcTurn.in.Prompts.beforeTyping", "test seam, nil-checked at call site"},
		{"lifeDomain.lcTurn.in.Prompts.d.Runs.w.Draft.OnRace", "test seam, nil-checked at call site"},
		{"rt.Transcripts.TranscriptAccess.roots.Identities.peers.messages.afterOwnerRead", "test seam, nil-checked at call site"},
		{"rt.Transcripts.TranscriptAccess.roots.Identities.peers.owed.afterRecord", "test seam, nil-checked at call site"},
		{"rt.Transcripts.TranscriptAccess.roots.Identities.peers.queue.afterExitRead", "test seam, nil-checked at call site"},
		{"rt.Transcripts.TranscriptAccess.roots.Identities.peers.queue.afterQuotaLookup", "test seam, nil-checked at call site"},
		{"rt.Transcripts.TranscriptAccess.roots.Identities.peers.queue.beforeClaim", "test seam, nil-checked at call site"},
		{"rt.Transcripts.TranscriptAccess.roots.Identities.peers.queue.beforeDefer", "test seam, nil-checked at call site"},
	} {
		liveUnsetKnown[e[0]] = e[1]
	}
}

var errorType = reflect.TypeOf((*error)(nil)).Elem()

func skipStateType(t reflect.Type) bool {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	switch t.PkgPath() {
	case "database/sql", "sync", "time", "context":
		return true
	}
	return strings.Contains(t.PkgPath(), "/db")
}

func unsetLatePorts(v reflect.Value, path string, depth int, seen map[uintptr]bool, out *[]string) {
	if depth > 12 || !v.IsValid() {
		return
	}
	if v.Type() == errorType || skipStateType(v.Type()) {
		return
	}
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		if seen[v.Pointer()] {
			return
		}
		seen[v.Pointer()] = true
		unsetLatePorts(v.Elem(), path, depth+1, seen, out)
	case reflect.Interface:
		if v.IsNil() {
			*out = append(*out, path)
			return
		}
		unsetLatePorts(v.Elem(), path, depth+1, seen, out)
	case reflect.Func:
		if v.IsNil() {
			*out = append(*out, path)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			unsetLatePorts(v.Field(i), path+"."+v.Type().Field(i).Name, depth+1, seen, out)
		}
	}
}

func TestLiveLatePortsInMyAreaAreAllAssignedOrKnown(t *testing.T) {
	opts := liveFixture(t)
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	roots := map[string]reflect.Value{
		"lifeDomain":     reflect.ValueOf(c.lifeDomain),
		"rt.Transcripts": reflect.ValueOf(c.rt.Transcripts),
		"botsDomain.api.runtime.ProjRuntime.Relocator": reflect.ValueOf(c.botsDomain.api.runtime.ProjRuntime.Relocator),
	}
	var got []string
	for name, v := range roots {
		unsetLatePorts(v, name, 0, map[uintptr]bool{}, &got)
	}
	sort.Strings(got)
	var unexpected []string
	found := map[string]bool{}
	for _, p := range got {
		if _, ok := liveUnsetKnown[p]; ok {
			found[p] = true
			continue
		}
		unexpected = append(unexpected, p)
	}
	var stale []string
	for p := range liveUnsetKnown {
		if !found[p] {
			stale = append(stale, p)
		}
	}
	sort.Strings(stale)
	if len(unexpected) > 0 || len(stale) > 0 {
		t.Fatalf("live late-bound ports changed:\n  unset but not listed: %s\n  listed but now assigned (remove from liveUnsetKnown): %s",
			strings.Join(unexpected, "\n    "), strings.Join(stale, "\n    "))
	}
}
