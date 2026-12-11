package runtime

import (
	"fmt"
	"log/slog"
)

func (p FullKey) String() string { return "FullKey { ids: 3 }" }

func (p FullKey) GoString() string { return "runtime." + p.String() }

func (p FullKey) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p RunKey) String() string { return "RunKey { ids: 2 }" }

func (p RunKey) GoString() string { return "runtime." + p.String() }

func (p RunKey) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (s JoinState) String() string { return fmt.Sprintf("JoinState { kind: %d }", s.kind) }

func (s JoinState) GoString() string { return "runtime." + s.String() }

func (s JoinState) LogValue() slog.Value { return slog.StringValue(s.String()) }

func (p Finalized) String() string { return fmt.Sprintf("Finalized { revision: %d }", p.Revision) }

func (p Finalized) GoString() string { return "runtime." + p.String() }

func (p Finalized) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p SessionCursor) String() string {
	return fmt.Sprintf("SessionCursor { revision: %d }", p.Revision)
}

func (p SessionCursor) GoString() string { return "runtime." + p.String() }

func (p SessionCursor) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p StopEvidence) String() string {
	return fmt.Sprintf("StopEvidence { no_live_runner: %t }", p.NoLiveRunner)
}

func (p StopEvidence) GoString() string { return "runtime." + p.String() }

func (p StopEvidence) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p StopProof) String() string {
	return fmt.Sprintf("StopProof { no_live_runner: %t }", p.Evidence.NoLiveRunner)
}

func (p StopProof) GoString() string { return "runtime." + p.String() }

func (p StopProof) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p RetireCandidate) String() string {
	return fmt.Sprintf("RetireCandidate { generation: %d, revision: %d }", p.Generation, p.Revision)
}

func (p RetireCandidate) GoString() string { return "runtime." + p.String() }

func (p RetireCandidate) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p PriorRef) String() string { return fmt.Sprintf("PriorRef { proof: %t }", p.Proof != nil) }

func (p PriorRef) GoString() string { return "runtime." + p.String() }

func (p PriorRef) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p RunSpec) String() string { return fmt.Sprintf("RunSpec { prior: %t }", p.Prior != nil) }

func (p RunSpec) GoString() string { return "runtime." + p.String() }

func (p RunSpec) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p Installed) String() string { return fmt.Sprintf("Installed { live: %t }", p.Cancel != nil) }

func (p Installed) GoString() string { return "runtime." + p.String() }

func (p Installed) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p RunnerOutcome) String() string {
	return fmt.Sprintf("RunnerOutcome { deadline_elapsed: %t }", p.DeadlineElapsed)
}

func (p RunnerOutcome) GoString() string { return "runtime." + p.String() }

func (p RunnerOutcome) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p TakenNotes) String() string {
	return fmt.Sprintf("TakenNotes { failure: %t, cap: %t, time_limit: %t }", p.FailReason != nil, p.CapReached != nil, p.TimeLimited != nil)
}

func (p TakenNotes) GoString() string { return "runtime." + p.String() }

func (p TakenNotes) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p Guard) String() string { return fmt.Sprintf("Guard { held: %t }", p.release != nil) }

func (p Guard) GoString() string { return "runtime." + p.String() }

func (p Guard) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p Config) String() string { return fmt.Sprintf("Config { store: %t }", p.Store != nil) }

func (p Config) GoString() string { return "runtime." + p.String() }

func (p Config) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (g ExplicitRetireGuard) String() string { return "ExplicitRetireGuard { held: true }" }

func (g ExplicitRetireGuard) GoString() string { return "runtime.ExplicitRetireGuard(<private>)" }

func (g ExplicitRetireGuard) LogValue() slog.Value { return slog.StringValue(g.String()) }

func (g StartupGuard) String() string { return "StartupGuard { held: true }" }

func (g StartupGuard) GoString() string { return "runtime.StartupGuard(<private>)" }

func (g StartupGuard) LogValue() slog.Value { return slog.StringValue(g.String()) }

func (r *Runtime) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("Runtime { controls: %d, sessions: %d }", len(r.controls), len(r.sessions))
}

func (r *Runtime) GoString() string { return "runtime." + r.String() }

func (r *Runtime) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (g *StartupGate) String() string { return fmt.Sprintf("StartupGate { ready: %t }", g.Ready()) }

func (g *StartupGate) GoString() string { return "runtime." + g.String() }

func (g *StartupGate) LogValue() slog.Value { return slog.StringValue(g.String()) }

func (a APIBots) String() string { return "APIBots(<runtime>)" }

func (a APIBots) GoString() string { return "runtime.APIBots(<runtime>)" }

func (a APIBots) LogValue() slog.Value { return slog.StringValue("APIBots(<runtime>)") }

func (o CompletionOwner) String() string { return "CompletionOwner(<private>)" }

func (o CompletionOwner) GoString() string { return "runtime.CompletionOwner(<private>)" }

func (o CompletionOwner) LogValue() slog.Value { return slog.StringValue(o.String()) }

func (s DBCompletionStore) String() string { return "DBCompletionStore(<store>)" }

func (s DBCompletionStore) GoString() string { return "runtime.DBCompletionStore(<store>)" }

func (s DBCompletionStore) LogValue() slog.Value { return slog.StringValue(s.String()) }

func (e OwnerEnv) String() string { return "OwnerEnv(<ports>)" }

func (e OwnerEnv) GoString() string { return "runtime.OwnerEnv(<ports>)" }

func (e OwnerEnv) LogValue() slog.Value { return slog.StringValue(e.String()) }

func (c SessionCommit) String() string { return "SessionCommit(<ids>)" }

func (c SessionCommit) GoString() string { return "runtime.SessionCommit(<ids>)" }

func (c SessionCommit) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (s Settled) String() string { return "Settled { published: " + fmt.Sprint(s.Published) + " }" }

func (s Settled) GoString() string { return "runtime." + s.String() }

func (s Settled) LogValue() slog.Value { return slog.StringValue(s.String()) }

func (h SettleHooks) String() string { return "SettleHooks(<hooks>)" }

func (h SettleHooks) GoString() string { return "runtime.SettleHooks(<hooks>)" }

func (h SettleHooks) LogValue() slog.Value { return slog.StringValue(h.String()) }

func (v Recovery) String() string { return "Recovery(<ports>)" }

func (v Recovery) GoString() string { return "runtime.Recovery(<ports>)" }

func (v Recovery) LogValue() slog.Value { return slog.StringValue(v.String()) }

func (v RecoveryHooks) String() string { return "RecoveryHooks(<hooks>)" }

func (v RecoveryHooks) GoString() string { return "runtime.RecoveryHooks(<hooks>)" }

func (v RecoveryHooks) LogValue() slog.Value { return slog.StringValue(v.String()) }

func (v RecoveryPage) String() string { return "RecoveryPage(<counts>)" }

func (v RecoveryPage) GoString() string { return "runtime.RecoveryPage(<counts>)" }

func (v RecoveryPage) LogValue() slog.Value { return slog.StringValue(v.String()) }

func (v RecoverySteps) String() string { return "RecoverySteps(<ports>)" }

func (v RecoverySteps) GoString() string { return "runtime.RecoverySteps(<ports>)" }

func (v RecoverySteps) LogValue() slog.Value { return slog.StringValue(v.String()) }

func (v RecoveryCounts) String() string { return "RecoveryCounts(<numbers>)" }

func (v RecoveryCounts) GoString() string { return "runtime.RecoveryCounts(<numbers>)" }

func (v RecoveryCounts) LogValue() slog.Value { return slog.StringValue(v.String()) }

func (a Attachment) String() string { return "Attachment(<bytes>)" }

func (a Attachment) GoString() string { return "runtime.Attachment(<bytes>)" }

func (a Attachment) LogValue() slog.Value { return slog.StringValue(a.String()) }

func (p TurnPlan) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (e ResumeProofError) String() string {
	return fmt.Sprintf("ResumeProofError { kind: %d, from: %d bytes, to: %d bytes }", e.Kind, len(e.From), len(e.To))
}

func (e ResumeProofError) GoString() string { return "runtime." + e.String() }

func (e ResumeProofError) LogValue() slog.Value { return slog.StringValue(e.String()) }

func (p FreshTarget) String() string {
	return fmt.Sprintf("FreshTarget { session: %d bytes, generation: %d }", len(p.SessionID), p.Generation)
}

func (p FreshTarget) GoString() string { return "runtime." + p.String() }

func (p FreshTarget) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p StartMode) String() string {
	return fmt.Sprintf("StartMode { fresh: %t, required: %t }", p.Fresh != nil, p.Required)
}

func (p StartMode) GoString() string { return "runtime." + p.String() }

func (p StartMode) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p StartResult) String() string {
	return fmt.Sprintf("StartResult { run: %d bytes, resumed: %t }", len(p.RunID), p.Resumed)
}

func (p StartResult) GoString() string { return "runtime." + p.String() }

func (p StartResult) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (e StartError) String() string {
	return fmt.Sprintf("StartError { kind: %d, reason: %d bytes, from: %d bytes, to: %d bytes, run: %d bytes }", e.Kind, len(e.Reason), len(e.From), len(e.To), len(e.RunID))
}

func (e StartError) GoString() string { return "runtime." + e.String() }

func (e StartError) LogValue() slog.Value { return slog.StringValue(e.String()) }

func (n *Native) String() string { return "Native" }

func (n *Native) GoString() string { return "runtime.Native" }

func (n *Native) LogValue() slog.Value { return slog.StringValue("Native") }

func (d NativeDeps) String() string { return "NativeDeps" }

func (d NativeDeps) GoString() string { return "runtime.NativeDeps" }

func (d NativeDeps) LogValue() slog.Value { return slog.StringValue("NativeDeps") }

func (h NativeHooks) String() string { return "NativeHooks" }

func (h NativeHooks) GoString() string { return "runtime.NativeHooks" }

func (h NativeHooks) LogValue() slog.Value { return slog.StringValue("NativeHooks") }

func (p Production) String() string { return "Production(<ports>)" }

func (p Production) GoString() string { return "runtime.Production(<ports>)" }

func (p Production) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (d ProductionDeps) String() string { return "ProductionDeps(<ports>)" }

func (d ProductionDeps) GoString() string { return "runtime.ProductionDeps(<ports>)" }

func (d ProductionDeps) LogValue() slog.Value { return slog.StringValue(d.String()) }

func (t Retention) String() string { return "Retention(<ports>)" }

func (t Retention) GoString() string { return "runtime.Retention(<ports>)" }

func (t Retention) LogValue() slog.Value { return slog.StringValue(t.String()) }

func (l TurnLimits) String() string {
	return fmt.Sprintf("TurnLimits { max_api_calls_per_turn: %d, turn_timeout_secs: %d, max_output_tokens: %d }", l.MaxAPICallsPerTurn, l.TurnTimeoutSecs, l.MaxOutputTokens)
}

func (l TurnLimits) GoString() string { return "runtime." + l.String() }

func (l TurnLimits) LogValue() slog.Value { return slog.StringValue(l.String()) }
