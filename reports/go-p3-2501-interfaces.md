# #2501 bots／projects 路由：介面規格（ConfigWriter 由 #2510 實作）

handler 在 `godaemon/internal/api/core`：驗證、身分判斷、錯誤對應、回應形狀、後續動作都已移植；**寫 config.toml 與投影到 DB 的那一步**定成下面的介面，`ConfigWriter` 由 #2510（config 的 projects／bots 模型＋config→DB 投影）實作，其餘小介面由接線單實作，接線時 `core.Configure(core.Runtime{…})` 注入（與 #2502 共用同一個 `Runtime`：#2502 的欄位缺一就回 `ErrMissingDeps`；本單的欄位可缺，缺的那組路由回 `not_wired`）。對照表見同目錄 `go-p3-2501-test-mapping.tsv`。

## ConfigWriter（`config.go`）——#2510 實作

對應 Rust `projection::update_and_project`：同一個臨界區內讀 config、套變更、跑大量軟刪閘門（DB 快照）、寫檔、投影 DB；閘門擋下時 TOML 位元組與 DB 都不變。

| 方法 | 對應 Rust | 行為 |
|---|---|---|
| `CreateProject(ctx, NewProjectCfg{ID,Path,Label,Host})` | `create_project` 的 `update_and_project` 閉包 | 已有同 path（＋host）的專案 → 回 `ErrDuplicateProject`；否則 push `ProjectCfg{mode:"parent_child", specialist_dispatch:true, …}` 並投影 |
| `PatchProject(ctx, id, ProjectPatch)` | `patch_project` 的閉包（api.rs `update_and_project` 那段） | 依序：①`Relocate` 非 nil → 先改寫 `[agents.projects]` 的指示檔路徑（`project_relocate::rewrite_agent_md(&mut cfg.agents, &[id, Relocate.Label], Old, New, Home)`，見下）；② 找不到 id → `ErrNoProject`；③ `ManagerBotID` 非 nil：該 id 必須是**本專案** config 裡的 bot，否則回 `errors.New("manager must be a project bot")`（handler 經 `projectionErr` → 502 upstream）；是的話把它的 `role` 設 `"manager"`，本專案其他 `role=="manager"` 的 bot 清成 nil；④ 其餘欄位：nil＝不改；`HandedOffTo`／`Deputy` 是雙層指標：外層 nil 不改、內層 nil 清除；`RolePolicy` 整份取代；`Mode`／`Label`／`SpecialistDispatch` 直接寫；`Relocate` 非 nil 時最後把 path 改成 `Relocate.New` |
| `RestoreProjectPath(ctx, id, Relocation)` | relocate 後 `rewrite_db` 失敗的回寫閉包 | **反向**改寫指示檔路徑（`rewrite_agent_md(…, keys=[id, Label], New, Old, Home)`，即 old／new 對調），再把 path 改回 `Relocation.Old`；找不到專案就只改指示檔。回傳錯誤 handler 只記 log |

`rewrite_agent_md`／`rewrite_md_path`（`daemon/src/project_relocate.rs`）照抄：只改 key 等於專案 id 或 label 的 `[agents.projects]` 條目（單一路徑或陣列逐個）；`swap_prefix` 只換**完整路徑前綴**（`/a/b` 不會換掉 `/a/bc`）；原本 `~`／`~/…` 寫法以 `Home` 展開後比對，換完仍在 `Home` 底下就寫回 `~` 形式，`Home` 空字串時 `~` 路徑不改。Rust 測試 `only_an_exact_prefix_is_swapped`、`tilde_instruction_paths_keep_their_tilde`、`alias_keys_and_paths_are_normalized`（project_relocate_tests.rs）要一併移植。

| `DeleteProject(ctx, id, held map[string]bool)` | `delete_from_config(DeleteTarget::Project{id, held})` | 移除專案條目並投影；`held`＝handler 已持鎖的 bot id，閘門只放行這些列消失。不在 config → `*NotInConfig`；授權外還有列會不見 → `*DeleteRefused` |
| `DeleteBot(ctx, id)` | `delete_from_config(DeleteTarget::Bot(id))` | 同上，單顆 bot |
| `BotEntryJSON(ctx, projectID, botID) *string` | `bot_restore_cfg::snapshot` | 刪除前該 bot 在 config 的條目序列化成 JSON（找不到回 nil）；handler 寫進 `bots.deleted_cfg_json` |

錯誤型別（handler 依此對應 HTTP，#2510 照回傳即可）：

- `*ProjectionRefused{Detail, Bots, Projects}` → 409 `projection_refused`（`config_written:false`，訊息尾巴由 handler 補）。
- `config.ErrConfigChangedOnDisk`（已存在）→ 409 `config_changed_on_disk`。
- `*ConfigInvalid{Message}` → 400 `config_invalid`（同 Rust `cfg_err`）。
- `*NotInConfig`、`*DeleteRefused`：段三刪除用（見下）。
- 其他 error → 502 upstream。

| `CreateBot(ctx, projectID, NewBotCfg) (CreatedBot, error)` | `create_bot` 的 `update_and_project` 閉包 | 找不到專案 → `ErrNoProject`；`CreateRequestID` 非 nil 且已有同鍵條目：`CreateFingerprint` 相同 → 回 `CreatedBot{Replayed:true, BotID, Name}`（不寫），不同 → `*RequestIDReused{BotID}`。否則呼叫 `b.PickName(inConfig)`（`inConfig(name)`＝該專案 config 裡已有這名字；回 `ErrDuplicateName` 就原樣回傳），push `BotCfg{id, name, kind, role, model, effort, fast, persona, args, autostart, inject_hooks, auto_approve, identity, env, create_request_id, create_fingerprint, manager_use:true}` 並投影。驗證時身份不存在 → `ErrUnknownIdentity` |

| `PatchBot(ctx, botID, BotPatch)` | `patch_bot` 的 `update_and_project` 閉包 | 只處理 config 管的 bot（child 由 handler 直接寫 DB）。找不到 → `ErrNoBot`。欄位 nil＝不改；`**T` 外層 nil 不改、內層 nil 清掉；handler 已正規化（identity／persona 空白→nil、track trim、model 已 remap、effort 已 normalize、runtime_override 已驗證）。`AutoLowPriority` 寫成 `Some(v)`；`ManagerUse` 寫入 `manager_use` |

## 其他小介面（`deps.go`）——接線單或各自擁有者實作

| 介面 | 對應 Rust | 備註 |
|---|---|---|
| `Views.StateJSON` / `ViewForBot` / `HostBaseline` | `state_json`、`view_for_bot`、`host_baseline` | handler 只補 `host_baseline_*` 兩欄 |
| `Hosts.RemoteCanonicalDir(ctx, host, path) (dir, known, err)` | `create_project` 遠端分支 | 未知 host 回 known=false |
| `Relocator.Authorize/Prepare/RewriteDB` | `project_relocate` | `Prepare` 回傳的 `Release` 由 handler defer 呼叫 |
| `DeputyValidator.ValidateTarget` | `deputy::validate_target` | 已有 `relay.Deps.ValidateTarget` 可包 |
| `ProjectHooks.DetectGitHub/WithdrawDisabledSpecialists/ReconcileHost` | 專案後續動作 | 失敗只記 log |
| `Runtime.ExpertGate(host) sync.Locker` | `expert_host_gate` | 改 mode 時持有 |
| `Runtime.Locks ports.BotLock` | `app.bot_lock` | 已有實作（appstate BotLocks） |
| `DeleteGuards.GuardBotDelete/GuardProjectDelete(ctx, id, confirm *string)` | `supervisor_owned::guard_*_delete` | 含 ops alert 與 409 `supervisor_owned` |
| `DeleteIntents.Begin/Abandon/Complete/SpawnRetry` | `delete_intents` | `Begin` 失敗回 502 `cannot record the {kind} intent: …` |
| `DeleteLifecycle.StopBotLocked/MarkRunExited/PurgeBotDir` | `lifecycle::stop_bot_locked`、`mark_run_exited`、`purge_bot_dir` | 包 `lifecycle/stop`、`lifecycle/queue` 既有 Service |
| `DeleteCleanup.ScheduleRetentionAfterDelete/SweepSchedules/ClearDrafts/RevokeBotShare/RevokeProjectShares` | `api_bot`、`schedules::base::spawn_sweep`、`drafts::clear_keys`、`share::revoke_*` | |
| `Runtime.Caller func(*http.Request) string` | `config_audit::http_caller` | 沒注入＝`"-"`；寫進 intent 的 `requested_by` |

| `BotCreation`（`bots_deps.go`） | `create_bot` 用到的外部狀態 | `OpenAIConfigured`＝`openai::provider::configured`；`KindDisabled`＝`identity_prefs::kind_disabled`；`IdentityKind`＝`tools::identity_for_host`；`HostKnown`＝`app.hosts.get`；`LatestOpus`＝`share::cage::latest_opus`；`ReserveShareBot/FinishShareBot/KeepNewRemoteShare`＝`share::admin`；`AdmitIdentity`＝`identity_fence::admit`（回 release、是否進柵）；`RequestIDInConfig`＝任一專案的 bot 有這個 `create_request_id` |

| `BotPatching`（`bots_patch_deps.go`） | `patch_bot` 用到的外部狀態 | `FleetOperatorOver`＝`fleet_operator_over(caller,"PATCH",["api","bots",id],target)`；`LaunchRev/StampLaunchRevIfMissing/LaunchRevStale`＝`launch_rev::of/stamp_if_missing/is_stale`；`ApplyLiveInterrupting`＝`lifecycle::apply_live_setting_interrupting`（Go 已有 `prompt.Slash.ApplyLiveSettingInterrupting`）；`IsBusyReason/DeferLive`＝`lifecycle::is_busy_reason/defer_live`；`RelabelTab`＝`relabel_tab`（handler 用 goroutine 呼叫） |

| `BotLifecycle`（`lifecycle_deps.go`） | start／restart（stop 路由由 #2502 的 `runs.go` 經 `Runtime.Stop` 提供） | `StartBotWith/RestartBotWith`＝`lifecycle::start_bot_with/restart_bot_with`（Go 已有 `lifecycle/start`、`lifecycle/stop` Service，接線包一層）；`WakeIdleSleep`＝`supervisor::idle_sleep::wake`；`APINativeStart`＝`app.api_native_start`，錯誤用 `*APIStartError{Kind,…}`；`AdmitRestart(ctx,id,opts)`＝`restart_coalesce::admit`（回 joined run id 或 finish；finish(nil)＝失敗、讓等待者重新 admit）；`ForcedRestartDone`＝`update_restart::forced_restart_done` |

`api::detach` 不用介面：handler 內以 `context.WithoutCancel`＋goroutine 跑收尾，client 斷線也跑完。

## 已知 Rust 行為（照搬）

- `PATCH /api/projects/{id}` 的 `handed_off_to:null`、`role_policy:null` 經 HTTP 被 serde 讀成 None＝不改（Rust 單元測試直接傳 `Some(Null)` 才會清）。Go 照 HTTP 行為。
