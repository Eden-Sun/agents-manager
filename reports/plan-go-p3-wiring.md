# go-p3 接線計畫（#2512）

對象：接 `cmd/agents-managerd-go` 組裝的 7 顆 worker 與 lead。基準：`origin/main` 6aa36dd9e（2026-12-10）＋14 條審查中分支
（go/2491、2480m、2492、2470c、2487c、2490、2473c、2482b、2486、2494b、2495、2499、2501、2502）。

## 0. 盤點方法與數字

- 介面清單不是 grep 來的：用 `go/packages`＋`go/types` 對 `godaemon/internal/...` 做型別檢查，逐一問「哪個非測試、非 `portstest`／`shadow`／`golden` 的具名型別滿足這個介面」。
  main 跑一次，14 條分支各跑一次，只留與 main 不同的列。完整結果在 `reports/plan-go-p3-wiring-interfaces.tsv`（475 列；欄位 `source package interface methods live_impls status`）。
- 結果：**475 個介面，177 個已有正式型別滿足（has_impl），298 個沒有（todo）**。main 387 個裡 242 個 todo；分支新增 88 個裡 56 個 todo。

| 領域 | todo 介面 | todo 方法數 |
|---|---:|---:|
| lifecycle | 132 | 479 |
| runners | 83 | 228 |
| ports | 26 | 144 |
| api（cclass／core／lineage） | 12 | 24 |
| supervisor | 10 | 34 |
| share | 8 | 21 |
| preview | 5 | 12 |
| webpush | 5 | 9 |
| apibot | 2 | 14 |
| 其他（hosts、memproc、transcriptread、spawnhints…） | 15 | 26 |

- 判讀限制（接線者要自己再確認的三件事）：
  1. `has_impl` 只代表「方法集合對得上」。單方法介面可能被無關型別湊巧滿足（例 `judge.Deps = api/schedules.host`、`ports.MaintenancePort = api/schedules.unreadableWindow` 是佔位，不能當正式實作）。下表已把我看得出來的佔位標成「佔位」。
  2. 每條分支單獨分析，**跨分支才湊得起來的實作看不到**（例 go/2490 的 `start.RestartHolds` 要等 intents 的 `*Holds`、go/2502 的 `core.QueuedSender` 要等 go/2487c 的 owed）。下表以人工補上。
  3. todo 不等於要寫新邏輯：Rust 這一層是 `impl <Trait> for App`／`App*` 包裝（`daemon/src/app_ports_p*.rs` 共 18 檔、`runners/s6_l.rs` 903 行），絕大多數是 5–20 行的轉接。Go 這邊對應的就是本計畫的 adapter。
- s6_l 對照表（origin/go/2492 `reports/go-p3-4m-s6l-mapping.tsv`，133 列）：implemented 39、**consumer_only 36、gap 58**。
  consumer_only＝Go 消費端已宣告介面方法、沒有實作，直接歸到下面各接線單寫 adapter；gap＝Go 連消費端都沒有，見 §1.9 逐群歸屬（多數要先補地基或確認 Rust 呼叫點已被別的路徑取代）。

## 1. 介面 → 實作

寫法：`介面(方法數)`。「已有」寫型別；「新寫」寫 adapter 名與放的檔案（全部在 `cmd/agents-managerd-go/wire_<領域>.go`，型別不匯出）。
adapter 一律是 `struct{ c *core }`，方法內在**呼叫時**從 `c` 取別的領域的服務（對應 Rust `impl Trait for App`），所以建構順序不會卡循環依賴（queue↔prompt↔stop↔start 互相引用）。

### 1.1 ports（`internal/ports`，RuntimeSet 37 欄）

| 介面 | 正式實作 | 狀態 | 歸單 |
|---|---|---|---|
| Clock、Timer | `apibot/core.liveClock`／`liveTimer`（未匯出，只在 apibot 用） | 要搬：抽成 `internal/ports/live` 或在 W0 新寫 `sysClock` | W0 |
| BotLock、BotLockGuard、BgTasks | `appstate.BotLocks`、`appstate.Background`／`State` | 已有 | W0 |
| ConfigReader | `config.Reader` | 已有（[agents]、codex.stop_hook、[judge] 仍缺，見 task 46、52） | W6 |
| EventSink、TurnEvents | `eventbus.Sink`、`eventbus.Turns` | 已有 | W8 |
| HostAuthority | `hostauth.Manager` | 已有 | W6 |
| HostExecPort、SandboxExecPort、StdioSpawner、StdioProcess | `hostexec.Port`、`hostexec.Stdio` | 已有 | W6 |
| LocalFS、FileHandle、AppendHandle | `localfs.FS` | 已有 | W0 |
| CaptureParser | `capture/claude.Parser`（只有 claude） | 部分：codex／agy／grok 的 parser 分派要新寫 `captureByKind` | W1A |
| PaneProbe | `memproc.LivePaneProbe` | 已有 | W6 |
| PushHTTPClient、APIHTTPPort | `webpush.HTTPSender`、`apibot/core.liveHTTP` | 已有 | W4 |
| MaintenancePort | `supervisor/maint.WindowPort`（go/2480m）；main 上的 `api/schedules.unreadableWindow` 是佔位 | 待合併 | W3 |
| DBContext(3) | 新寫 `shadowDB`（包 `shadow.ShadowDBContext`）；Live 版 P4 才寫 | 新寫 | W0 |
| HerdrPort(33)、HerdrSubscription(2)、RunPaneReader(2)、StyledRunPaneReader(2) | 新寫 `internal/herdr.Port`（包 `herdr.Client`，對應 Rust `AppHerdrPort`）；`ProcessInfo.argv` 以空格接成 `Command`、空時退回 argv0（task 105、113） | 新寫（放 internal，因 shadow-replay 也要型別對齊） | W6 |
| HostRuntime(5)、DaemonConnection(2) | 新寫 `hostRuntime`（包 `hostauth.Manager`＋`hosts/mgr`） | 新寫 | W6 |
| ConfigProjection(2) | 新寫 `configProjection`（包 `config.Store`；go/2473c 的 `config.Hooks`＋go/2501 `core.ConfigWriter` 同一顆 store） | 新寫 | W6 |
| RuntimeMeta(8)、ProcEnv(2) | 新寫 `runtimeMeta`（port、exe、data dir、boot id、instance slug）、`procEnv` | 新寫 | W0 |
| KindProbe(2) | 新寫 `kindProbe`（包 `tools`＋`kinds`） | 新寫 | W6 |
| QuotaAccess(6) | 新寫 `quotaAccess`（包 `runners/quota.Store`＋`quota.SQLCache`；Rust `AppQuotaAccess`、`TurnErrorQuotaAccess`） | 新寫 | W2 |
| SystemMessageWriter(3) | 新寫 `systemMessages`（包 `lifecycle/messages.Service`；Rust `AppSystemMessageWriter`） | 新寫 | W1A |
| TranscriptAccess(4) | 新寫 `transcripts`（包 `lifecycle/transcript`＋`transcriptread`；Rust `AppTranscriptRoots`、`AppCodexRolloutAccess`） | 新寫 | W1A |
| TurnControl(7)、TurnCloseServices(5) | 新寫 `turnControl`（包 `lifecycle/turnctl`＋`fence`）、`turnClose`（包 `lifecycle/turnclose`）；**keepwarm 用的 TurnControl 必須在 bot 鎖內重查在飛與排隊回合**（task 42） | 新寫 | W1B |
| SupervisorTurnOps(14)、SupervisorQuotaOps(11)、JudgeOps(4)、JudgeLLM(2)、IncidentState(6)、BotLamp(2)、ControllerRuntime(2)、CandidateSwitch(2)、LocalAccountView(4)、HostProbes(9) | 新寫 `sup*` adapter 十顆；JudgeLLM 包 `services/ai`；CandidateSwitch 包 go/2492 `supapi.Switch` | 新寫 | W3 |

RuntimeSet 只在 `wire_ports.go` 的 `newRuntimeSet(mode)` 建一次並 `Validate()`；各領域檔只讀 `c.rt`，**不得自己 new herdr／hostexec／DB**（守門測試見 §2.6）。

### 1.2 lifecycle A：run 生命週期（W1A）

| 消費端套件 | todo 介面 | 實作來源 | 已有 |
|---|---|---|---|
| `lifecycle/start` | APIBots(1)、Effects(9)、Events(3)、Flags(1)、ForkSources(1)、Hosts(7)、Identities(6)、Launcher(1)、NamingPolicy(1)、Preflight(6)、Routes(4)、Transcripts(3)；go/2490 再加 BackgroundJobs(2)、ChildOps(4)、ChildSafety(4)、Exits(1)、Prompts(8)、RestartHolds(1)、RestartIntents(4)、Sends(8) | `startAPIBots`→`apibot/runtime`；`startHosts`→`hostauth.Manager`＋`hosts/mgr`；`startIdentities`→`tools`＋`config`；`startPreflight`→`lifecycle/setup`；`startPrompts`／`startSends`→`prompt.Orchestrator`＋`queue.Service`；`startRestartHolds`→**唯一的** `*intents.Holds`；`startRestartIntents`→`intents` store；`startExits`→`runstate.Settler`；`startBackgroundJobs`→`lcaux.BackgroundCounts`；其餘（Effects、Launcher、Routes、Flags、NamingPolicy、ForkSources、ChildOps、ChildSafety）新寫 | HerdrClient=`herdr.Client`、MessageWriter=`messages.Service`、Nudges=`prompt.Nudger`、Queue=`queue.Service`、Settler=`runstate.Settler`、Status=`eventbus.Sink`、Stopper=`stop.Service` |
| `lifecycle/stop` | Hosts(6)、Runtime(7)、SentProof(1)、Trash(8)、TurnSupport(10) | `stopHosts`→hostauth；`stopRuntime`→appstate＋intents（`RestartInProgress` 用同一顆 Holds）；`stopSentProof`→`lateproof.Service`；`stopTrash`、`stopTurnSupport` 新寫；`Queue.RevokeOrphaned` 對到 `RevokeOrphanedQueuedTurns`（task 60） | APIBots、Events、Queue、RemoteHosts |
| `lifecycle/setup` | CLIHooks(4)、CodexHooks(7)、Hosts(4)、Inbox(1)、ModelLister(1)、RemoteGuard(3)、Share(2) | `setupCodexHooks`→`codexhook`；`setupInbox`→`supervisorinbox`；`setupModelLister`→`runaux.ModelsCache`；`setupShare`→`share/admin`（consumer_only：cage_settings、write_remote_private_file）；`setupRemoteGuard`→`killguard`；CLIHooks（grok／agy hook 安裝）**Go 尚未移植**（task 48），先接回報未支援的 stub 並列風險 | FS=`localfs.FS` |
| `lifecycle/hookproc` | Host(33) | 新寫 `hookHost`（最大的一顆；逐方法對 `runners/events.rs`／`hookrecv.rs` 的呼叫點） | Interrupts=`stop.Service` |
| `lifecycle/transcript`、`observed`、`poller`、`compaction`、`codexrollout`、`lateproof` | transcript.Host(12)、observed.Client(3)／Host(9)／Screen(6)、poller.Effects(7)／Fallback(1)／Observed(3)／Pane(1)／State(4)、compaction.Host(6)、codexrollout.CodexHistoryHost(5)／CodexHistoryState(1)、lateproof.Client(2)／Host(8) | 每套件一顆 `<pkg>Host` adapter；Pane／Client／Screen 類統一包 `c.rt.HerdrPort`＋`lifecycle/live.HerdrScreens`；claude LiveActivity 必注入 parser（task 91） | poller.Screen=`poller.Screens`、HistorySource=`AppServerSource` |
| `lifecycle/stuckturns`、`messages`、`live`、`lcaux`、`judge`、`spoolreplay`、`turnclose`、`agybusy` | stuckturns.Host(9)／Housekeeping(5)、messages.AgentLister(1)／Hooks(3)／ProbeWorkspaces(1)／Reconciler(3)、live.Emitter(2)／RelayHooks(11)、lcaux 7 個、judge.AskDeps(3)／CollisionDeps(2)／HostFence(3)／PendingQuestion(1)／ReportDeps(2)／StuckDeps(2)、spoolreplay.Hosts(2)、turnclose.StatusEmitter(1) | `messagesReconciler`→`reconcile.Runner`；`liveRelayHooks`→`runners/relay`；`judgeHostFence`→hostauth；`spoolHosts` 的 root **只能傳 `hosts.RemoteRootFor` 的結果**、MaxOutput ≥256 MiB（task 65、76）；`stuckHousekeeping` 含 consumer_only 的 sweep_child_alerts／sweep_child_done／codex_exact_reply；`judge.Deps` 目前被 `api/schedules.host` 湊巧滿足＝佔位，要新寫 | judge.Spawner=`appstate.Background`、Processor=`hookproc.Processor`、RunRetainer |

relay watch 的 `ScreensFor` 要用 80 行 styled snapshot 並拒絕 truncated／pane 或 source 不符；`Applier.MigrationPrompt` 必須非 nil（task 100）。

### 1.3 lifecycle B：送達（W1B）

| 消費端套件 | todo 介面 | 實作來源 | 已有 |
|---|---|---|---|
| `lifecycle/prompt`（52 個介面，main 上 33 個 todo；其中 AgyInsert、OwedDelivery 等 go/2470c、go/2487c 合併後就有實作） | APIBot(1)、APINative(1)、AgmOwnership(1)、AgyBusy(2)、AgyDialogs(2)、AgyImages(1)、AgyServices(3)、AttachTx(1)、Attachments(3)、BotStatusEmitter(1)、Client(7)、CodexLive(6)、CodexScreens(4)、ComposerDraft(2)、DangerousRmNotifier(1)、DeliveryExec(2)、ExecTargets(1)、GrokTrust(1)、Handoffs(1)、Hosts(2)、IdleWake(1)、Ledger(1)、LiveDebt(3)、NudgeServices(3)、PaneTypedMemo(1)、ReplyComposer(1)、ResumeGate(1)、Runs(2)、SendNowConfig(3)、Shares(2)、Watchers(3) | `promptAPIBot`／`APINative`→`apibot/runtime`；`AgyBusy`→`agybusy.Tracker`；`ComposerDraft`→go/2470c `composerdraft`；`DeliveryExec`→`delivery.Services`；`IdleWake`→go/2480m `idlesleep`（prompt 走 `WakeLocked`，task 114）；`Ledger`→`ledger`；`Shares`→`share/admin`；`Watchers`→`poller.Service`＋`live`；`BotStatusEmitter`→`eventbus.Sink`；`DangerousRmNotifier`→`runners/events`；其餘新寫 | AgyInsert／OwedDelivery（go/2470c、go/2487c 合併後變 has_impl）、BusySend、Flushes、Grace、Interrupt*、KeepWarm、MessageSink、ProgressArm、Revoker、SendNowDeliver、Steering、TurnEvents 等 21 個 |
| `lifecycle/queue` | AfterDelivery(3)、Delivery(2)、Gates(12)、QueuedPane(4)、QuotaServices(7)、RunHooks(5)、SendNowServices(7)；Owed(4) 等 go/2487c | `queueGates`（12 方法，含 consumer_only 的 resume_gate、relay_queue_denial、interrupt_grace_left、pane_ready_for_prompt）；`queueDelivery`→`delivery.Services`；`queueQuota`→`runners/quota.Store`（host_target、billing_identity…；next_reset_for_bot／limit_cleared_since 的 error 對應回空值／false 並記 warn，task 70）；`queueSendNow`（confirm_send_now、prepare_delivery、send_now_landed、type_delivery_text）；`queueRunHooks`（note_run_gone、arm_stall_and_progress、schedule_reconcile_settle、watch_late_proof） | BotStatus、Interruption、Messages |
| `lifecycle/delivery` | AgyScreen(1)、ClaudeResumeMenu(1)、CodexCwdPrompt(1)、CodexNotices(2)、DeadPanes(1)、Host(6)、Pane(3)、PasteCheck(1)；go/2470c 再加 CodexHistory(2)、LateProof(2)、PaneMarker(2)、PromptGuard(1)、Typist(9) | `deliveryHost`、`deliveryPane`／`Typist`→`c.rt.HerdrPort`＋`composer`；`LateProof`→`lateproof.Service`；`CodexHistory`→`codexrollout`；`PromptGuard`→**FinalAgentPromptGuard 接在送字最後一道**（Rust delivery.rs:947，task 108）；`DeadPanes`→`runners/events` paneclose（gap：maintenance_window_active 要接 W3 的 MaintenancePort） | AgyInsertGate／AgyInsertState=`agyinsert.Inserter`（go/2470c） |
| `lifecycle/agyinsert`、`composerdraft`（go/2470c）、`owed`（go/2487c） | agyinsert.Busy(3)／Host(13)／Pane(1)、composerdraft.Dialogs(1)／Host(3)／Pane(3) | `agyInsertHost`（13 方法）、`composerDraftHost` 新寫 | owed 四個介面都已有（`prompt.Prompts`、`messages.Service`、`lateproof.Service`、`queue.Service`） |

待歸單的六項（Owed、ResumeGate、RelayQueueDenial、agy busy、composer warning、RestartInProgress，task 60）全部在這張單收掉。

### 1.4 runners（W2）

| 消費端套件 | todo 介面 | 實作來源 |
|---|---|---|
| `runners/reconcile`（main 上 14 個 todo；HostReconciler、StartupRecovery 等 go/2486、RestartLifecycle 等 go/2490 合併後有實作） | BackgroundJobs(2)、BootRecovery(4)、HostState(4)、IntentStore(9)、Lifecycle(5)、PaneHerdr(6)、PaneHosts(2)、PaneSideEffects(3)、RestartHold(2)、Reviver(1)、SupervisorLock(1)；go/2486 再加 AgentCover(1)、BotStatus(1)、ChildModels(6)、ChildRetirement(3)、PaneSurvey(6)、PaneWatch(4)、PassHerdr(10)、PassHosts(3)、PassRuns(4)、SharedOwned(2)、SpawnHintStore(4)、TurnCommands(10) | `reconcileLifecycle`／`RestartLifecycle`→`start.Service`（go/2490 後 has_impl）；`IntentStore`、`RestartHold`→`intents`（同一顆 Holds）；`PaneHerdr`／`PassHerdr`→`c.rt.HerdrPort`（factsFrom 的 Command 規則，task 105）；`HostState`／`PassHosts`→hostauth，**RunIfCurrent 回呼內不得再取同一把 gate，附 writer 排隊不死鎖測試**（task 54）；`SpawnHintStore`→`spawnhints`；`TurnCommands`→`turnctl`；`SupervisorLock`→W3；`BotStatus`→`eventbus.Sink`；其餘新寫。已有：BotStarter、Events、HostFences、HostNames、PaneProbe、Deferrer、HostReconciler、StartupRecovery |
| `runners/relay` | APIBots(3)、ActivityProbe(1)、BackgroundJobs(2)、ClusterClaimer(1)、HerdrAgents(1)、Ledger(2)、Policy(2)、Prompter(1)、SpawnFence(5)、SpawnHerdr(2)、SpawnHosts(1)、SpawnRoles(1)、SpawnSupport(6) | `relayActivity`／`BackgroundJobs` **必接**（nil 會當不忙，子 agent 忙時也發完成通知，task 106）；`Prompter`→`prompt.Orchestrator`；`SpawnFence`→hostauth；`SpawnRoles`→`supervisor/persona`；`Ledger`→`ledger`；ParsePatch 的呼叫端用 `UseNumber`（task 107）。已有：Announcer=`queue.Service`、Queueable=`prompt.Orchestrator` |
| `runners/quota` | HostChangedEmitter(1)、KickNotifier(3)、KickProbes(3)、KickTools(3)、LoginExpiryPush(2) | `quotaHostChanged`→`eventbus.Sink`；`KickNotifier`／`LoginExpiryPush`→`webpush.Service`（**Push 非阻塞**，task 87）；`KickProbes`→`runaux`；`KickTools`→`tools`。其餘 12 個已有 |
| `runners/runaux` | AgyPanePort(1)、KindPrefs(2)、ToolLookup(3) | `agyPane`→`c.rt.HerdrPort`；`kindPrefs`→`api/prefs` store；`toolLookup`→`tools` |
| `runners/supapi` | Controller(6)、Maintenance(4)、Reads(5)、Setup(6)、Status(4)；go/2492 再加 LoopController(4)、SwitchPorts(5) | 歸 W3（實作在 supervisor）；W2 只負責 `supapi.Configure` 的呼叫點留給 `wire_supervisor.go` |
| `quota`、`memproc`、`promptcache`、`cacheclock`、`spawnhints`、`transcriptread`、`schedcore`、`webpush`(5) | quota.Hosts(1)、memproc.BotDirectory(1)／HostSource(1)、cacheclock.Querier(1)、spawnhints.Sessions(1)、transcriptread.Roots(5)、schedcore.Model(1)、webpush.BlockedTextProvider(2)／MessageTranslator(3)／PushWorthEvaluator(2)／ReadMarksChecker(1)／ResetSnoozeReader(1) | 小 adapter；`PushWorthEvaluator`→`judge`（P3-2h2 未移植部分回保守值並列風險）；`MessageTranslator`→`msgtranslate`；`ReadMarksChecker`→`api/readmarks` store |

### 1.5 supervisor（W3）

| 消費端 | todo 介面 | 實作來源 |
|---|---|---|
| `supervisor/controller`（go/2491） | CandidateSwitch(1)、Judge(2)、Quota(9)、RoleFaults(2)、Segments(9)、TurnFeed(1)、Turns(5)；Maintenance(1) 目前只有佔位 | `ctlJudge`→`lifecycle/judge.Service`；`ctlQuota`→`runners/quota.Store`；`ctlRoleFaults`→新寫記憶體表（Rust `RoleFaultTable`，單一實例）；`ctlSegments`→`supervisor/store`；`ctlTurns`／`TurnFeed`→`queue.Service`＋`eventbus.Turns`；`Maintenance`→`maint.WindowPort`；`CandidateSwitch`→`supapi.Switch`（go/2492） |
| `supervisor/idlesleep`（go/2480m） | BackgroundJobs(1)、Probes(1)、TurnOps(3) | `lcaux.BackgroundCounts`、`memproc`、`queue.Service`；idle_sleep 四個接點（restart 清睡眠標記、prompt 走 WakeLocked、events ObserveStatus、s6 RetainRuns，task 114） |
| `runners/supapi` | Controller(6)、Maintenance(4)、Reads(5)、Setup(6)、Status(4)、LoopController(4)、SwitchPorts(5) | `Controller`／`LoopController`→`supervisor/controller`；`Maintenance`→`supervisor/maint`（**Release 在 token 不符時回確切字串 `lease_token_mismatch`**，task 111）；`Reads`／`Status`→`supervisor/store`＋`health`；`Setup`→`supervisor/persona`＋`maint`；cmd 補 `cmds_supapi.go` blank import 並 `supapi.Configure`；Access 要支援 service principal（ops-alerts）；child 憑證請求維持轉 Rust（task 109） |
| ports 十顆 | 見 §1.1 | `sup*` adapter |
| `intents.FailureInbox` | 已有 `intents.SupervisorInbox` | **必接**（沒接會拒絕，task 115） |

`ports.DeployBehindInfo` 要補 `CodeCommits`（task 114），屬地基小單，W3 開工前由 lead 決定併入或另開。

### 1.6 apibot（W4）

| 消費端 | todo 介面 | 實作來源 |
|---|---|---|
| `apibot/runtime` | SpawnPorts(10)；go/2482b 再加 StartPreflight(4) | `apibotSpawn`→appstate.Background＋`eventbus`＋`queue.Service`；`apibotPreflight`→`lifecycle/setup`＋`config`。BotStopper=`stop.Service`（已有） |
| `lifecycle/start.APIBots`、`prompt.APIBot`／`APINative`、`relay.APIBots` | 由 W1A／W1B／W2 寫 adapter，W4 提供 `c.apibot` 上要呼叫的方法並確認簽章 | — |
| 啟動序 | `StartupSteps=runtime.RecoverySteps`（已有）：startup barrier 要排在 HTTP 開 503 之後、reconcile 之前（Rust serve.rs:175） | — |
| 背景 | retention ticker、sweeper（Rust serve.rs:305–306） | — |

5i 後續：Complete 失敗時從 body 取 usage 記帳（task 89）不在本單，列風險。

### 1.7 share／preview／outbox（W5）

| 消費端 | todo 介面 | 實作來源 |
|---|---|---|
| `share/admin` | ConnInfo(3)、HostConns(1)、Identities(1)、Models(1)、ShareConfig(2)、SiteEnv(4)、Transport(2) | `shareConns`／`Transport`→`hosts/mgr`（**Stream 的 Close 必須能打斷進行中的 Read**，task 117）；`shareIdentities`→`tools`；`shareModels`→`runaux.ModelsCache`；`shareConfig`→`config.Store`；`shareSiteEnv` 新寫。已有：四個 Store、Authority、LocalShare |
| `share/portal`（go/2495） | Env(7) | 新寫 `portalEnv`；Bus=`eventbus.Bus`、Locks=`appstate.BotLocks`（已有，**必須是 W0 那一顆**） |
| `preview` | Envs(4)、ExternalAccess(2)、RemoteShell(1)、Settings(2)；TunnelOps(3) 等 go/2494b（`hosts/mgr.Tunnel`） | `previewEnvs` 新寫；`ExternalAccess` 與 go/2499 `cclass.ExternalAccess(5)` **共用一顆 `externalAccess`**（W6 寫、W5 取用）；`RemoteShell`→`hostexec.Port`；`Settings`→`config.Store`；`Events` 目前被 `api/schedules.host` 湊巧滿足＝佔位，改接 `eventbus.Sink` |
| `api/outbox`（P2 已上線的群組） | 下載 handler 補每塊重設的 60 秒閒置 watchdog、`defer Close()`、不補零、M2 守門測試換目錄（task 110、117 三條） | 改 `internal/api/outbox`，不新增介面 |

### 1.8 hosts／cclass（W6）、api core（W7）、events／ws（W8）

| 單 | 消費端 | todo 介面 | 實作來源 |
|---|---|---|---|
| W6 | `hosts`、`hosts/mgr` | hosts.Fence(2)、mgr.ToolCache(2)；mgr.Hooks 目前是 `NopHooks` | `hostFence`→`hostauth.Manager`；`toolCache`→`tools`；`mgrHooks` 新寫（重連時刷新 sshSource／home；`[[hosts]]` 缺 name／ssh 要報錯；Reconnect 回呼進行中要等、`fence_for_generation`、Reconnect 回的 Ticket=0 要另呼叫 Fence，task 62、66） |
| W6 | `api/cclass`（go/2499） | ExternalAccess(5) | 新寫 `externalAccess`（Rust `external_access.rs`）；ConfigStore=`config.Store`、DueRestarter=`cclass.BulkDue`（已有）；`cclass.Configure(Runtime{…})`，`Background` 傳 daemon 生命週期 ctx |
| W6 | ports | HerdrPort 等四個、HostRuntime、DaemonConnection、ConfigProjection、KindProbe | 見 §1.1 |
| W7 | `api/core`（go/2501、go/2502） | ConfigWriter(3)、Hosts(1)、ProjectHooks(3)、Relocator(3)、Views(3)、Abandoner(1)、DraftSubmitter(1)、QueuedSender(1)、StartingPrompter(1) | `ConfigWriter`→`config.Store`（與 W6 的 ConfigProjection 同一顆）；`Hosts`→hostauth；`Views`→`dbview`；`Relocator`、`ProjectHooks` 新寫；`Abandoner`／`QueuedSender`→`queue.Service`＋owed；`DraftSubmitter`→`api/drafts`；`StartingPrompter`→`start.Service`。已有：DeputyValidator、Prompter、Stopper、Withdrawer。兩條分支各有一個 `Configure`（`deps.go:63`、`runs.go:56` 簽章不同），合併時要併成一個 |
| W7 | header 安全 | X-AM-Bot-Id／X-AM-Bot-Token 存在但非 UTF-8 或空白時傳非 nil 空字串；inbox 路由 header 經 `ParseRole`、ok=false 一律拒絕；`MarkRoleDelivered` 的 ids 只來自角色過濾後的 `ListFor`；`DeployFiles` 的 Dir 非空（task 98、101、102） | — |
| W7 | durable hook | `POST /hook/{provider}`：先讀 bot、讀取失敗視同 Found=false（401）；409 補 `bot_kind`、`provider`；寫入完成才回 200、失敗 503（task 96） | — |
| W8 | `runners/events`（37 個介面，28 個 todo） | BlockedReasons(2)、BotStatusEmitter(1)、ChildAlerts(2)、CloseStore(5)、CodexAsyncQuestions(1)、CodexMigration(1)、CodexNoticeCapture(1)、ComposerDraftWatch(2)、DangerousRmBlocked(1)、DangerousRmStatus(1)、ExternalTurnBegin(1)、FallbackTimers(2)、FalseBlockedSettler(1)、GlobalHooks(3)、IdleTranscriptSync(1)、ProjectChanges(1)、PromptSuggestions(2)、QueueFlush(2)、ResumeNudger(1)、RunExiter(1)、RunSessions(1)、SessionPauser(1)、Sessions(4)、StallCanceller(1)、StatusObservers(2)、StatusStore(6)、SurveyDismisser(1)、UpdateRestarter(1) | 多數是對 lifecycle／runners 既有服務的一行轉接：`QueueFlush`→`queue.Service`；`RunExiter`→`runstate.Settler`；`SessionPauser`→`sessionpaused`；`ComposerDraftWatch`→go/2470c；`StatusObservers`→go/2480m `idlesleep.ObserveStatus`；`CloseStore.ClearWorkspaceBinding` 帶 `handed_off_to IS NULL`；**`StatusDeps.Receipt`／`DangerousRm` 必要，nil 時走 Unknown**（task 99、103）。已有：Client、HookProcessor、HookStore、HostReconciler、PaneHooks、RemoteDrainer、StatusProcessor、Stream、ClaudeReceipt |
| W8 | `internal/ws`、`eventbus` | 無 todo 介面；工作是把 `/ws` 掛上 handler、`deps.Emitter` 換成本機 `eventbus.Bus`（目前是打 Rust 的 internal emit） | 切換點見 docs/GO-DAEMON.md「P3 事件匯流排與 /ws」 |

### 1.9 s6_l 的 58 個 gap 歸屬

| Rust trait（gap 方法） | 歸單 | 處置 |
|---|---|---|
| StartServices（apply_grok_startup_effort、cage_environment、emit_lifecycle_event、flush_once_running、install_restricted_prompt、lock_bot_for_start、prepare_restricted_bot、restricted_launch_args、session_connected_with_host_fence、spawn_adopted_capture） | W1A | lock_bot_for_start→`appstate.BotLocks`；cage／restricted 三項→`share/admin`（W5 提供）；其餘在 `start.Effects` 補方法 |
| StopServices（lock_bot_for_stop、notify_bot_status、publish_lifecycle_event）、TurnEventHostServices（ask_answers_after_fallback、publish_lifecycle_turn）、TranscriptOriginServices、TurnErrorServices（claude_limit_recorded、host_utc_offset_secs、read_run_pane_recent_unwrapped）、InterruptionServices（三個 log_*） | W1A | 接 `eventbus.Sink`／`Turns`、`transcript`、`c.rt.StyledPaneReader` |
| GrokTranscriptServices（7 個）、IdentityAccess（2 個） | W1A | `tools`＋`hostexec`；agy_session_* 對 `agy` 套件 |
| ScreenServices（8 個：apply_codex_limit_hit_quota、insert_system_notice、mark_codex_limit_hit、observe_codex_hook_review、post_codex_security_banner_notice、push_codex_security_banner_alert、read_run_pane_recent_unwrapped、shadow_limit_hit） | W1A（quota 兩項找 W2 要方法） | 消費端在 `lifecycle/screen`，目前沒宣告介面：先補消費端介面再接 |
| OwedDeliveryServices（mark_delivery、queue_put_back、queue_release_claim、watch_late_proof_after_owed）、BusySendServices.prompt_message_added、CodexSteerServices.execute_delivery、QueueServices.collect_hooks、QuotaHoldServices.schedule_queue_flush、SuggestionServices（submit_gates、submit_locked）、ResumeNudgeServices（3 個）、DeferredLiveContext、LiveApplyDebtContext | W1B | go/2487c 合併後 owed 四項消失；其餘在 `prompt`／`queue` 補方法 |
| DeadPanesServices.maintenance_window_active、StuckTurnServices.retain_supervisor_runs | W3 提供、W1A 接 | `maint.WindowPort`、idle_sleep RetainRuns |
| RelayWatchServices.spawn_relay_watch、RestartHoldHostServices.open_restart_intents | W2 | `runners/relay`、`intents` |

gap 的方法若查出 Rust 呼叫點在 Go 已由別的路徑取代，在各單的 `reports/go-p3-<單號>-test-mapping.tsv` 記一列 `superseded` 並寫取代者，不默默略過。

## 2. `cmd/agents-managerd-go` 的分檔與啟動／關機

### 2.1 分檔（每張單只動自己的檔）

| 檔案 | 擁有者 | 內容 |
|---|---|---|
| `wire.go` | W0 | `type core struct`、`buildCore(opts) (*core, error)`、`(*core).validate()`、`(*core).start(ctx)`、`(*core).shutdown()`、領域登錄表 |
| `wire_ports.go` | W0 | `newRuntimeSet(mode)`、`shadowDB`、`sysClock`、`runtimeMeta`、`procEnv`；之後各單把自己的 ports adapter **加在自己的領域檔**，這裡只留一行指派 |
| `wire_lifecycle_run.go` | W1A | start／stop／setup／hookproc／transcript／observed／poller／stuckturns／messages／live／lcaux／judge／spoolreplay |
| `wire_lifecycle_send.go` | W1B | prompt／queue／delivery／owed／agyinsert／composerdraft／lateproof／turnctl／turnclose／keepwarm |
| `wire_runners.go` | W2 | reconcile／relay／quota／runaux＋webpush、memproc、promptcache 等小套件 |
| `wire_supervisor.go`、`cmds_supapi.go` | W3 | controller／idlesleep／maint／health／responder／supapi |
| `wire_apibot.go` | W4 | apibot runtime／runner、services/ai |
| `wire_share.go`、`wire_preview.go` | W5 | share admin／portal、preview；outbox 只改 `internal/api/outbox` |
| `wire_hosts.go`、`cmds_cclass.go` | W6 | hostauth／hosts/mgr／hostexec／herdr port／config／external access／cclass |
| `wire_api.go`、`cmds_core.go` | W7 | api/core Configure、header 解析、durable hook 路由 |
| `wire_events.go` | W8 | eventbus／ws／runners/events（Worker、StatusPath、global loop） |
| `wire_<領域>_test.go` | 各單 | 接線測試（§3 驗收） |
| `wire_test.go` | W0 | 全域守門（§2.6） |

`main.go`、`api.go` 只有 W0 動：`run()` 在 `initAPI` 之後加 `if opts.shadowDB != "" { c, err := buildCore(...); … }`。其他單要改這兩檔就回報 W0／lead，不自己改。

### 2.2 `core` 的形狀（W0 先推，其餘六張照這個寫）

```go
type core struct {
	opts    options
	rt      ports.RuntimeSet
	state   *appstate.State
	store   *db.CoreStore
	cfg     *config.Store
	bus     *eventbus.Bus
	holds   *intents.Holds
	hosts   *hostauth.Manager
	lc      lifecycleWiring
	run     runnersWiring
	sup     supervisorWiring
	apibot  apibotWiring
	share   shareWiring
	preview previewWiring
	api     apiWiring
	events  eventsWiring
	loops   []loop
	recover []step
}

type loop struct {
	name        string
	restartable bool
	run         func(context.Context)
}

type step struct {
	order int
	name  string
	run   func(context.Context) error
}
```

- 每個領域檔提供 `func wire<領域>(c *core) error`：只**建構**服務、把指標放進自己的 `<領域>Wiring`、把背景迴圈 append 到 `c.loops`、把啟動復原步驟 append 到 `c.recover`。**不得在 wire 函式裡 `go`、不得連外、不得寫 DB**。
- `<領域>Wiring` 的欄位是具體型別指標（`*queue.Service`），不是介面；別的領域的 adapter 在方法內讀 `c.lc.queue`。
- `(*core).validate()` 用 reflect 走訪所有 `<領域>Wiring` 與各服務的 `Deps` struct：任何 nil 介面欄位、typed-nil 都報錯並列出欄位路徑。刻意允許 nil 的欄位要登記在 `allowedNil` 表並寫理由（表在 `wire.go`，新增要過審）。

### 2.3 shadow 開關

| 開關 | 效果 |
|---|---|
| 不帶 `--shadow-db`（預設） | 與現況完全相同：不建 `core`，P3 路由全部轉 Rust。 |
| `--shadow-db <絕對路徑>` | `db.OpenShadowRW(path, dataDir)`→`db.NewCoreStore`；`newRuntimeSet(ports.ModeReplay)`；建 `core` 並 `validate()`。**不啟動 `c.loops`、不跑 `c.recover`**。P3 路由群組仍照 `AM_GO_P2_GROUPS` 的同一套 `deps.RouteWrite(…, group, …)` 逐群開。 |
| `--shadow-db … --shadow-run` | 另外跑 `c.recover` 與 `c.loops`，但 RuntimeSet 仍是 Replay：HerdrPort＝`shadow.ReplayHerdr`、JudgeLLM＝`shadow.ReplayLLM`、HostExec／PushHTTP／APIHTTP 用拒絕一切呼叫並計數的 `denyPort`（W0 寫）。用途是接線測試與 shadow-replay。 |
| `ModeLive` | P3 不開。`buildCore` 在 `mode==ModeLive` 時直接回錯（P4 切換單才拿掉），因為 `RuntimeSet.Validate()` 的 Live 要求非 shadow DB，而 P3 的 Go 不寫正式 DB。 |

正式 7788、Rust 的資料目錄鎖、正式 herdr session 在 P3 都不碰：shadow 模式不取 `startup::open_instance` 那把鎖，也不建真的 `herdr.Client`。

### 2.4 啟動順序（對照 `daemon/src/serve.rs`）

| 階段 | Go | Rust 行號 |
|---|---|---|
| 1 開檔 | flags、`config.Load`、唯讀 DB、ui-token／service tokens、shadow 寫池 | 97–105、131–133 |
| 2 單一實例物件 | `appstate.Daemon()`、`eventbus.Bus`、`intents.NewHolds()`、`hostauth.Manager`、`config.Store` | 134–150（`App::new`） |
| 3 RuntimeSet | `newRuntimeSet` → `Validate()` | — |
| 4 建構 | `wireHosts → wireLifecycleRun → wireLifecycleSend → wireRunners → wireSupervisor → wireAPIBot → wireShare → wirePreview → wireAPI → wireEvents`，最後 `c.validate()` | — |
| 5 綁埠 | listener 先綁、`Startup.SetReady(false)`（請求回 503） | 130、154、172 |
| 6 復原（`c.recover`，照 order） | 10 external access start；20 apibot startup barrier；30 recover_live_apply_debts；40 judge settle_interrupted；50 quota sync_no_five_hour＋load_cache；60 restart_hold adopt_open_intents；70 keepwarm rearm_windows；80 hosts apply_config＋rebase host epoch；90 reconcile_host(local)；100 rearm_progress；110 lateproof recover；120 relay_watch rearm_host；130 cli_update／update_chain recover；140 purge_deleted_bot_dirs；150 shim refresh；160 grok／agy hook heal；170 attach reconcile_orphans；180 preview reconcile_all；190 supervisor merge_into_manager_project／strip_remote_control_args／cli_refresh；200 maintenance release_restart_on_startup；210 herdr_maintenance arm；220 deploy_wait startup | 173–245、248、293–302、324–326 |
| 7 背景（`c.loops`） | 見 §2.5 | 216–322 |
| 8 就緒 | supervisor runtime respawn（步驟 190 之後）→ `SetReady(true)` → autostart_after_reconcile（背景）→ share portal listener → tickers → 才開始聽關機訊號 | 302、333–345 |

復原步驟的 order 值就是上表的數字；各單只在自己的區間 append，不改別人的。步驟失敗的處置照 Rust：除了階段 1–5 與 hosts 連線，其餘都是記 warn 繼續。

### 2.5 背景 goroutine 的 start／join 責任

- **唯一啟動點**：`(*core).start(ctx)` 走訪 `c.loops`，`restartable` 用 `state.Background.SpawnRestartable(name, fn)`，其餘用 `state.Go(ctx, name, fn)`。領域檔與 internal 套件都不得自己 `go` 長駐迴圈（短命的 per-request goroutine 不在此限）。
- **唯一 join 點**：`(*core).shutdown()`。順序對照 Rust `finish_serve`：`state.Stop()`（取消 shutdown ctx）→ `srv.Shutdown`，上限 20 秒（`HTTP_SHUTDOWN_WAIT`），逾時 `srv.Close()` → `state.Background.WaitFor(30s)`（`BACKGROUND_SHUTDOWN_WAIT`），逾時把 `Unfinished()` 的名字記 warn 後放棄 → `hosts.Shutdown()` → 關 DB 池。
- 傳給迴圈的 ctx 一律是 daemon 生命週期 ctx（`state.Shutdown()` 衍生）。下列呼叫**不得**用 HTTP 請求 ctx 或 GlobalLoop ctx：StatusLine `Submit`、`ClosePane`／`CloseWorkspace` 重試、`cclass.Runtime.Background`、`Host.Dispatch`（task 75、97、103）。
- 各單要登記的迴圈（名稱固定，測試會比對）：

| 單 | 迴圈（Rust 出處） |
|---|---|
| W1A | late-proof sweep、stuck-turn sweeper、agy-images collect、attach sweep、hook spool scanner、bot-trash gc、survey watcher |
| W1B | keep-warm、codex-live、relay-watch（per host，重連時 rearm） |
| W2 | quota codex／claude／grok／agy poller、agy login watcher、agy identity poller、**agy kickstart 60 秒 loop**、reset-credit expiry、memstat、models refresh、default-session poller、autostart pane-gone sweeper、remote purge、background-stuck、pane scanner、build scheduler sweeper、build counts push、webpush incident／main／extra notifier、message pretranslate |
| W3 | supervisor health、supervisor runtime（respawn）、deploy-wait ticker、herdr maintenance |
| W4 | apibot retention ticker、apibot sweeper |
| W5 | share portal listener、share budget ticker、share outbox keeper（**不得在啟動路徑上 await**，Rust #1286）、preview watcher |
| W6 | tools detect／alias poller、host baseline poller、herdr version poller、remote perms poller、host supervisor（per host） |
| W7 | schedules poller（**5f 接線前不得開 schedules 群組**：`host.Maintenance` 恆回 unreadable、Dispatch／AnnounceRevoked 只記 warn，task 78） |
| W8 | events global loop（per session）、**hook inbox worker（單一）**、status repair（`StatusPath.RunRepairLoop`）、title poller、update watcher、upstream update、claude session watch |

db_pool／db_optimize／golden recording 是 Rust 專屬，Go 不接。

### 2.6 全域守門（`wire_test.go`，W0）

1. `TestCoreValidatesInShadowMode`：`testdb.Fresh` 複製出 shadow DB，`buildCore` 後 `validate()` 無 nil。
2. `TestOnlyWirePortsBuildsSideEffectingPorts`：掃 `wire_*.go` 原始碼，`herdr.New`／`hostexec.New`／`db.Open*`／`intents.NewHolds`／`events.NewWorker`／`eventbus.New` 各只出現在指定檔一次。
3. `TestEveryLoopIsNamedOnceAndJoined`：`--shadow-run` 起、立刻 `shutdown()`，`Unfinished()` 為空；`c.loops` 名稱不重複且與 §2.5 表一致。
4. `TestWireFunctionsDoNotSpawn`：`wire<領域>` 跑完時 `Background` 計數為 0、`denyPort` 呼叫數為 0。
5. `TestLiveModeIsRefusedInP3`。
6. 沿用 `p2_wiring_test.go` 三條：每條寫入路由恰屬一個群組、群組沒開就原封不動轉 Rust、開了才由 Go 接手。P3 路由加進同一張 `p2Groups` 表（或並列 `p3Groups`），不另造機制。

## 3. 接線單

共同規則：基底 `origin/main`＋W0 分支；只動 §2.1 自己的檔與自己領域的 `internal` 套件；介面不夠用時在**消費端套件**補方法（不進 `ports`，task 21）；發現地基缺口停下回報；SQL 逐字並加守門；對照表 `reports/go-p3-<單號>-test-mapping.tsv` 登記 `scripts/ci-rules.tsv`；每段 `CHECK_MAX_LOAD=300 scripts/check.sh changed` 綠就推。

共同驗收（照 `p2_wiring_test.go` 的做法，放 `wire_<領域>_test.go`）：
- (a) `buildCore` 後，本領域 `Deps` 無 nil（`validate()` 的本領域子集）；`allowedNil` 沒有新增或有寫理由。
- (b) 每個新寫 adapter 至少一條「呼叫穿到真實作」的測試：用 `testdb.Fresh` 的 shadow DB 與 `portstest`／`shadow` 替身，斷言 DB 列或 `CallLog`，不是只斷言不 panic。
- (c) 本領域路由：群組沒開→原封轉 Rust（狀態碼 418、`seen` 只有一筆）；開了→由 Go 服務（讀回 200／寫入先撞 readiness gate 503）。
- (d) 本領域迴圈：`--shadow-run` 起得來、`shutdown()` 30 秒內 join。
- (e) §1 表中標粗體的接線條件各有一條具名測試。

| 單 | 範圍 | 依賴的未合併分支 | 專屬驗收 |
|---|---|---|---|
| **W0 地基**（由 W8 的人先做，目標 30 分鐘內推分支） | `wire.go`、`wire_ports.go`、`wire_test.go`、各領域檔的空殼（`wire<領域>` 回 nil、`<領域>Wiring` 空 struct）、`--shadow-db`／`--shadow-run`、`denyPort`、shutdown 順序 | 無 | §2.6 六條 |
| **W1A lifecycle run** | §1.2；ports 的 CaptureParser 分派、SystemMessageWriter、TranscriptAccess | go/2490（start 的 9 個新介面）、go/2470c（composerdraft 被 events 用）、go/2473c（config hooks） | startLocked 帶主機換代護欄路徑的測試（task 116）；負向快取／observation 狀態機端到端（task 64）；spool root 只收 `RemoteRootFor`；Unwatch 後 watcher 在寫入前查 `ctx.Err()`（task 49） |
| **W1B lifecycle send** | §1.3；ports 的 TurnControl、TurnCloseServices | go/2470c、go/2487c | keepwarm TurnControl 在 bot 鎖內重查；FinalAgentPromptGuard 是最後一道；owed 六項歸位；`queued_turn_wake_is_rearmed_after_restart`（task 44） |
| **W2 runners** | §1.4；ports 的 QuotaAccess | go/2486（reconcile 13 個新介面）、go/2490（RestartLifecycle）、go/2491（BotStarter／Queueable 基底） | RunIfCurrent 回呼不重入＋writer 排隊不死鎖；relay Activity／Background 非 nil；agy kickstart 60 秒；Notify.Push 非阻塞；factsFrom Command 規則 |
| **W3 supervisor** | §1.5；ports 十顆＋MaintenancePort | go/2491（controller）、go/2480m（idlesleep、WindowPort）、go/2492（supapi Switch、mapping） | `lease_token_mismatch` 字串→403；service principal 可過 Access；idle_sleep 四接點；intents inbox 已接 |
| **W4 apibot** | §1.6；`services/ai` | go/2482b | startup barrier 排在 503 之後、reconcile 之前；sweeper／retention 可 join |
| **W5 share／preview／outbox** | §1.7 | go/2495（portal）、go/2494b（TunnelOps）、go/2499（ExternalAccess 共用） | 下載閒置 watchdog 每塊重設、Close 打斷 Read、不補零；outbox keeper 不擋啟動；portal 用的 BotLocks 與 queue 是同一顆 |
| **W6 hosts／cclass** | §1.8 W6；ports 的 HerdrPort 四個、HostRuntime、DaemonConnection、ConfigProjection、KindProbe | go/2499、go/2473c、go/2494b | Reconnect 三條（task 62）；`[[hosts]]` 缺欄位報錯；herdr argv→Command；ConfigWriter 與 ConfigProjection 同一顆 store |
| **W7 api core** | §1.8 W7 | go/2501、go/2502（兩個 `Configure` 要先併）、go/2487c（QueuedSender） | header 非 UTF-8／空白不降級；`ParseRole` ok=false 拒絕；durable hook 401／409／503；schedules 群組在 5f 接線前維持關閉的守門 |
| **W8 events／ws** | §1.8 W8；先做 W0 | go/2470c（ComposerDraftWatch）、go/2480m（StatusObservers） | 只有一個 `events.Worker`；`Submit` 用生命週期 ctx；`Receipt`／`DangerousRm` nil 走 Unknown；ClosePane 重試不綁 GlobalLoop ctx；`/ws` 由 Go 送出的事件與 Rust 錄製逐位元組相同（沿用 shadow-replay） |

7 顆 worker 的建議分法：W8 的人先做 W0 再做 W8；W1A、W1B、W2、W3 各一顆；W4＋W5 一顆（apibot 只有 2 個 todo 介面）；W6＋W7 一顆做完 W6 再做 W7，或 W7 等 go/2501／2502 合併後另派。

合併順序建議：W0 →（go/2490、2487c、2470c、2486、2491、2480m、2492 先合）→ W6、W8 → W1A、W1B、W2 → W3、W4、W5 → W7。依賴分支還沒合的單，先在自己分支上 merge 那條分支開工，合併前 rebase。

## 4. 風險與必須單一實例的物件

### 4.1 單一實例（全部只在 W0 的 `buildCore` 建，守門測試 §2.6-2）

| 物件 | 為什麼 | 誰會想再建一個 |
|---|---|---|
| `*intents.Holds`（必用 `NewHolds()`，零值 `Begin` 會 nil map panic） | restart 路徑與撤孤兒路徑（queue／stop 的 RestartInProgress）要看到同一份 hold（task 115） | start、stop、queue、reconcile |
| `*events.Worker` | 撞題 lane 上限是 Worker 的欄位，兩個 Worker 上限加倍（task 97） | events、hookrecv |
| `appstate.Daemon()`（BotLocks、Background、TimerGens、Startup） | queue／rewind／portal 的寫入路徑要同一組 bot 鎖；組裝端不得另建 State（task 79） | portal、rewind、apibot |
| `*eventbus.Bus`（Sink、Turns 由它衍生） | seq 與 `/ws` 訂閱者是 Bus 的狀態；兩顆會漏事件、seq 重號 | share/portal、preview、api |
| `*hostauth.Manager` | 主機世代與 authority gate；兩顆等於沒有圍籬 | hosts/mgr、share、preview、quota、reconcile |
| `*db.CoreStore`（shadow 寫池只有一條連線） | 第二個寫池會互卡到逾時；`Write` 回呼內不得再呼叫 `Read`／其他 store 方法 | 每個領域 |
| `*config.Store` | 寫入序列化、外部改檔偵測與稽核紀錄（go/2473c）綁在同一顆 | cclass、api/core、ConfigProjection |
| `externalAccess` | 對外入口的鎖與狀態；preview 與 cclass 共用 | preview、cclass |
| `runaux.ModelsCache`、`runners/quota.Store`、`quota.SQLCache` | 記憶體快取；多顆會各自過期、探測加倍 | live、setup、share、supervisor |
| `agybusy.Tracker`、`observed.Tracker`、`compacting.Tracker`、`keepwarm.Windows`、`cacheclock.Clock` | 跨 hook／poller 的記憶體狀態（Rust 是 `App` 的欄位） | hookproc、poller、prompt |
| supervisor 的 RoleFaults 表、watchdog deadlines、judge fuse | Rust `impl … for App` 的記憶體表 | controller、judge |
| `StatusPath` | repair loop 與即時路徑共用排序狀態 | events |

### 4.2 風險

1. **lifecycle 的量**：132 個 todo 介面、479 個方法，是其他領域總和的一倍多；`hookproc.Host` 一個就 33 個方法。拆成 W1A／W1B 後仍各約 240 方法。若 3 小時內看不到收斂，建議再把 hookproc＋transcript＋observed 從 W1A 拆給做完 W4＋W5 的人。
2. **shadow 模式雙重驅動**：`--shadow-run` 若誤接真 herdr 或真 ssh，Go 會和 Rust 同時對同一個 pane 送字。靠三層擋：只有 `wire_ports.go` 能建 port、P3 拒絕 ModeLive、`denyPort` 計數測試。審查時這三條不得放寬。
3. **跨分支簽章漂移**：go/2501 與 go/2502 各有 `api/core.Configure`；go/2490 改了 `start.HerdrClient`（12 方法）；多條分支的基底比 main 舊（BotStarter、Queueable 在舊基底是 todo、main 已有）。開工前先 merge 最新 main，不要照舊基底寫 adapter。
4. **Go 尚未移植、接線只能放 stub 的**：grok／agy／codex hook 安裝、遠端 kill guard、role overlay（task 48）；judge 的 stuck／report／ask_option／collision／push_worth（P3-2h2，task 51）；svg_check、share budget（task 58）；`ports.DeployBehindInfo.CodeCommits`（task 114）；ConfigReader 的 [agents]／codex.stop_hook／[judge]（task 46、52）。stub 一律回「未支援」錯誤或保守值，列進 `allowedNil` 或該單回報，不得回成功。
5. **ctx 來源**：把 HTTP 請求 ctx 傳進會延續到請求之後的工作（StatusLine Submit、Dispatch、ClosePane 重試）會靜默丟狀態；Go 沒有 Rust 的 detached spawn 語意，要明確用生命週期 ctx。
6. **鎖順序**：bot 鎖 → host authority gate（讀側）→ DB 寫交易。adapter 內不得反向取鎖；`RunIfCurrent` 回呼內不得再取 gate；`CoreStore.Write` 回呼內不得呼叫任何會再開連線的服務方法。
7. **nil 的語意不一致**：`relay.Deps.Activity` nil＝不忙、`StatusDeps.Receipt` nil 應走 Unknown、`Applier.MigrationPrompt` nil 會回 PickerOpen=true、header 值 nil＝沒帶身份。`validate()` 預設一律不准 nil 就是為了擋這類。
8. **schema**：P3 的 Go 不做 migrate；shadow DB 複製自 live。接線測試用 `testdb.Fresh`，不得在測試裡補 DDL 讓測試過。
9. **平台**：Mac 上 `t.TempDir()` 在 `/var` 之下是 symlink（task 86）；bwrap 需 Linux ≥5.11；Windows 的 hostexec.Stdio、localfs 寫入不支援。接線測試遇到要 `EvalSymlinks` 的地方照 task 86 處理。
10. **本文件的 has_impl 是機器判定**：佔位型別（`api/schedules.host`、`unreadableWindow`、`mgr.NopHooks`、`config.noHooks`）會讓介面看起來已有實作。各單開工第一步：對自己領域的 has_impl 列逐一確認不是佔位。

## 附：重跑盤點

盤點程式約 90 行（`go/packages` 載入 `./internal/... ./cmd/...`，對每個非泛型介面用 `types.Implements` 比對所有具名型別與其指標），未進 repo。合併幾條分支後要更新 TSV 時，請 lead 派單重跑；輸出格式見 `reports/plan-go-p3-wiring-interfaces.tsv` 表頭。
