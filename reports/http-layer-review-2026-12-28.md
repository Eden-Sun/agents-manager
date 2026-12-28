# HTTP Layer Review (Web + Daemon)

**Date:** 2026-12-28
**Base commit:** `7ecc7ecdb` (`origin/main`)
**Scope:** Read-only audit of all HTTP usage in `web/src/` (API client, polling hooks, store, components) and `godaemon/` (route table, `internal/api/*`, `internal/auth/policy_table.go`, outbound HTTP clients).

---

## Measurement: 60s Idle Chat Page (`VITE_MOCK=1`, `390×844`)

Measured in `agent-browser` on an idle bot chat page (`390×844`, no user interaction, bot idle, WebSocket open) by instrumenting `rawTransport.request` for 56.8 s after initial page load:

| Method & Path | Count (56.8 s) | Effective Cadence | Notes |
|---|---:|---|---|
| `GET /build-slots` | 6 | Every 10 s | Fires whenever no WS push arrived in 10 s; does **not** pause when hidden |
| `POST /push/presence` | 6 | Every 20 s (+2 s retry on error) | Fires even when `visibilityState === 'hidden'` |
| `GET /panes` | 2 | Every 30 s | Pauses when hidden |
| `GET /panes?unowned=1` | 2 | Every 30 s | **100% redundant** with `GET /panes` (already contains unowned panes) |
| `GET /relay-requests?from=<bot>&active=1` | 2 | Every 30 s | Pauses when hidden |
| `GET /claude-api/balance` | 1 | Every 60 s | Does **not** pause when hidden; doubles if `ApiBalanceInline` is mounted |
| **Total** | **19** | **~20 req/min** | Per open idle tab (more on API bots, open modals, or GitBar) |

---

## Findings (Ranked by User Impact)

### High Impact (P0) — 5 Findings

#### H1. Non-GET HTTP requests and file uploads have no timeout
- **Where:** `web/src/api/transport.ts:363-366`, `web/src/api/transport.ts:369-380`, `web/src/api/transport.ts:75-113`
- **What happens:** `HttpTransport.request()` only wraps `GET` (and `blobUrl()`) in `runGetWithResumeRetry()` with the 30 s `GET_TIMEOUT_MS` deadline. Every `POST`, `PUT`, `PATCH`, `DELETE`, and `upload()` (`xhrUpload`) runs with no timeout unless the caller passes an `AbortSignal` (almost none do).
- **Why it is unreasonable:** On mobile networks or during a daemon restart/proxy stall, a hung mutation (`POST /prompt`, `PUT /settings/*`, `POST /deploy/now`, attachment upload) can leave the UI stuck in a disabled `busy`/`saving` state indefinitely with no error feedback or recovery path.
- **Proposed fix:** Add a default timeout (e.g., 30 s for JSON mutations, configurable per-call for long actions like `POST /bots/{id}/voice/transcriptions`, and an idle-progress timeout on `xhrUpload`) that rejects with `RequestTimeoutError`. **Size:** M.
- **Changes behaviour:** Yes (stalled mutations fail fast with a timeout error instead of hanging indefinitely).

#### H2. Background tabs and PWAs keep polling 7 HTTP endpoints when hidden
- **Where:**
  - `web/src/store/buildSlots.ts:42-44` (`GET /api/build-slots` every 10 s; no `visibilityState` check, no in-flight guard)
  - `web/src/components/ApiBotUsageBar.tsx:64-67` (`GET /api/bots/{id}/api-usage` + `GET /api/claude-api/cap` every 10 s; no `visibilityState` check, no in-flight guard)
  - `web/src/lib/pushNotify.ts:167` (`POST /api/push/presence` every 20 s even while hidden, repeatedly sending `visible: false`)
  - `web/src/hooks/useClaudeApiBalance.ts:30` & `web/src/components/ApiBalanceInline.tsx:17` (`GET /api/claude-api/balance` every 60 s; no `visibilityState` check)
  - `web/src/meeting/useUpcomingMeetings.ts:119` (`GET /api/bots/{id}/meeting/upcoming` every 60 s; no `visibilityState` check)
  - `web/src/components/AgmReviewBox.tsx:50` (`GET /api/release-triage` every 5 s; no `visibilityState` check)
  - `web/src/store/store.ts:1019, 3805` (`loadQuota()` every 5 min; no `visibilityState` check)
- **What happens:** Even when the user switches away from the browser tab or backgrounds the iOS PWA, these intervals keep waking the radio and hitting the daemon. `usePollWhileVisible` already exists in `web/src/hooks/usePollWhileVisible.ts`, but only 3 components use it (`DeployNowBadge`, `GhAuth`, `SidebarPanes`).
- **Why it is unreasonable:** Wastes phone battery and cellular bandwidth, generates background noise in daemon logs, and creates unnecessary load when multiple tabs are left open. For `build-slots`, the daemon already pushes updates over WebSocket; polling every 10 s when nothing is building defeats the push model. For `push/presence`, `visibilitychange`/`pagehide` already notifies the daemon once when going hidden.
- **Proposed fix:** Route all polling hooks through an enhanced `usePollWhileVisible` (skip when hidden or `!navigator.onLine`, refresh once on return to visible, optional in-flight guard). For `push/presence`, stop the 20 s heartbeat while hidden (send once on transition to hidden, resume on visible). For `build-slots`, rely on WebSocket push + initial fetch on reconnect rather than a 10 s background poll. **Size:** M.
- **Changes behaviour:** No visible regression (data refreshes immediately when returning to the foreground).

#### H3. Unbounded `io.ReadAll(r.Body)` in `PATCH /api/schedules/{id}`
- **Where:** `godaemon/internal/api/schedules/handler.go:188`
- **What happens:** When `patchRestricted(principal, principalOK)` is true (non-user / AGM bot caller), `patchSchedule` calls `io.ReadAll(r.Body)` with no `io.LimitReader` or `http.MaxBytesReader`. Every other write handler in `godaemon/internal/api/` bounds body reads (typically 64 KB–32 MB).
- **Why it is unreasonable:** A malformed or malicious large request body on `PATCH /api/schedules/{id}` can allocate unbounded memory in the daemon before JSON validation rejects it.
- **Proposed fix:** Wrap `r.Body` with `io.LimitReader(r.Body, maxPatchBody+1)` (matching `axumjson/body.go:21`) and return `413 Request Entity Too Large` if exceeded. **Size:** S.
- **Changes behaviour:** Yes, only for oversized bodies (returns 413 instead of OOM/unbounded read).

#### H4. Duplicate and redundant HTTP requests on boot and steady-state polling
- **Where:**
  - `web/src/store/store.ts:2684-2691` + `godaemon/internal/api/c7/c7.go:68-73` (`GET /api/panes` followed by `GET /api/panes?unowned=1` every 30 s)
  - `web/src/components/ApiBalanceInline.tsx:17` vs `web/src/hooks/useClaudeApiBalance.ts:30-31` (independent 60 s pollers for `GET /api/claude-api/balance`, plus `useClaudeApiBalance` triggers a fresh fetch on every new mount regardless of cache age)
  - `web/src/hooks/useOpenAiApiBalance.ts:13` & `web/src/hooks/useGeminiApiBalance.ts:13` (no in-flight deduplication; `ApiBalanceGroup.tsx:20-26` + child chip components trigger parallel duplicate `GET /api/openai-api/balance` and `GET /api/gemini-api/balance` calls on initial mount)
- **What happens:**
  1. `refreshPanes()` fetches all panes via `GET /api/panes`, then immediately issues a second HTTP request `GET /api/panes?unowned=1`. On the server, both hit the exact same `dbview.Panes` query (the latter just adds `WHERE owned_by = 'none'`), and `store.ts:2691` already has `all.filter((p) => !p.project_id)` as its own fallback.
  2. `ApiBalanceInline` bypasses the shared `useClaudeApiBalance` singleton and runs its own 60 s interval; opening the API balance sheet or switching tabs also re-fires `GET /api/claude-api/balance` on mount.
  3. On boot, `useOpenAiApiBalance` and `useGeminiApiBalance` fire multiple concurrent identical GETs before `balance` becomes non-null.
- **Why it is unreasonable:** Doubles steady-state pane traffic and creates bursty duplicate requests on every page load and modal open for zero benefit.
- **Proposed fix:** Derive `unowned` in `refreshPanes()` from the `GET /api/panes` response (include `owned_by` / `scratch` if not already present, or sort locally). Have `ApiBalanceInline` consume `useClaudeApiBalance()`, add a short freshness TTL (e.g., 15 s) to `useClaudeApiBalance`, and add `inflight` promise deduplication to `useOpenAiApiBalance` and `useGeminiApiBalance`. **Size:** S.
- **Changes behaviour:** No.

#### H5. Expensive side effects and synchronous subprocesses run inline on `GET` requests
- **Where:**
  - `godaemon/internal/api/deploy/deploy.go:196-201` + `godaemon/internal/deploywhatsnew/whatsnew.go:367-382` (`GET /api/deploy/whats-new?retry=1`)
  - `godaemon/internal/api/miscreads/models_live.go:118-135` (`GET /api/models?refresh=1` and cache-miss refresh)
  - `godaemon/internal/deploynow/deploynow.go:383-401` (`GET /api/deploy/status`)
  - `godaemon/internal/api/projgit/handler.go:48-50` (`GET /api/projects/{id}/git`)
- **What happens:**
  1. `GET /api/deploy/whats-new?retry=1` runs `git log` and invokes a paid LLM summarizer (`SummarizeWhatsNew`) inline during a `GET` request, mutating cache and rate-limit state.
  2. `GET /api/models?refresh=1` executes live CLI/SSH model detection inline during a `GET` request; a cache miss for bot callers also triggers background refresh side effects.
  3. `GET /api/deploy/status` runs `git` commands inline on every 60 s poll per open browser tab, and `GET /api/projects/{id}/git` runs `git` inline on every 15 s `GitBar` poll.
- **Why it is unreasonable:** Violates HTTP GET safety/idempotency (retries, browser prefetch, or double-clicks can trigger paid LLM calls or expensive SSH probes). Running synchronous `git` / LLM work inside HTTP handlers ties up handler goroutines and creates latency spikes for the user (and hits the 30 s client `GET_TIMEOUT_MS`).
- **Proposed fix:** Move `retry=1` summarization to `POST /api/deploy/whats-new/retry` (or `POST /api/deploy/whats-new`), move forced model refresh to `POST /api/models/refresh`, and cache `deploy/status` (e.g., 10–15 s single-flight TTL) and `projects/{id}/git` (short single-flight TTL, invalidated on commit/push/pull). **Size:** M.
- **Changes behaviour:** Yes for the two `GET`→`POST` route splits (requires updating web/CLI callers); no for single-flight caching on `deploy/status` and `projgit`.

---

### Medium Impact (P1) — 6 Findings

#### M1. Late, uncached fetches on user tap/open (user waits after tapping)
- **Where:**
  - `web/src/components/useVoiceInput.tsx:31` (calls `fetchOpenAiApiSettings()` on demand when starting voice input)
  - `web/src/components/VoiceAndTranslatePanel.tsx:24-38` (fires 3 uncached settings GETs only when the panel opens)
  - `web/src/components/OpenAiApiSettings.tsx:27`, `GeminiApiSettings.tsx:23`, `MuseApiSettings.tsx:49`, `ClaudeApiPanel.tsx:63`, `MessageTranslationSettings.tsx:27`, `NewExpertBotForm.tsx:116` (each fetches fresh on mount with no shared cache)
  - `web/src/components/UpdateChangelog.tsx:43,53` & `web/src/components/AgmReviewBox.tsx:34-35` (both fetch `fetchChangelog` independently when opened)
- **What happens:** Tapping voice input or opening settings/changelog modals blocks on fresh HTTP round-trips even when the same settings were already loaded moments ago or could be prefetched/cached in a lightweight store.
- **Why it is unreasonable:** Adds avoidable UI latency and loading flashes right after a user tap, and causes duplicate `GET /api/changelog` calls when `UpdateChangelog` and `AgmReviewBox` render together.
- **Proposed fix:** Introduce a small shared cache (stale-while-revalidate + in-flight dedup, invalidated on `PUT`) for the AI API settings endpoints and `fetchChangelog`. Prefetch voice-input provider setting once at boot or on composer focus. **Size:** M.
- **Changes behaviour:** No (faster UI open with background revalidation).

#### M2. `useMuseApiSettings()` permanently caches `null` after a single transient failure
- **Where:** `web/src/lib/museChip.ts:18-30`
- **What happens:** On error, `loadSettings()` sets `cached = null`. Subsequent calls check `if (cached !== undefined) return Promise.resolve(cached)`, so `null` is treated as a valid cached result forever.
- **Why it is unreasonable:** If the daemon is briefly restarting when the tab opens, the Muse quota chip/row silently disappears for the entire browser session until a hard reload.
- **Proposed fix:** Leave `cached = undefined` on `.catch()` (optionally with a short backoff before retrying) so later mounts or WebSocket reconnects recover automatically. **Size:** S.
- **Changes behaviour:** Yes (recovers from transient startup errors instead of staying hidden).

#### M3. `ApiBotUsageBar` polls static global `GET /api/claude-api/cap` every 10 s and on every turn event
- **Where:** `web/src/components/ApiBotUsageBar.tsx:54-67`
- **What happens:** Inside the 10 s interval (and every time `turnSig` changes), `ApiBotUsageBar` fetches both `fetchApiBotUsage(botId)` and `fetchClaudeApiCap()`.
- **Why it is unreasonable:** `claude-api/cap` is a rarely changed global configuration setting, not live turn telemetry. Polling it every 10 s and on every turn status change wastes requests and scales linearly with turn activity.
- **Proposed fix:** Fetch `fetchClaudeApiCap()` once on mount (or via a shared cached hook) and update it locally on `putClaudeApiCap` / `putClaudeApiTurnLimits` (or on a config WS event). **Size:** S.
- **Changes behaviour:** No.

#### M4. Shared outbound `http.Transport` disables HTTP compression globally
- **Where:** `godaemon/internal/apibot/core/transport.go:120-125`
- **What happens:** `NewLiveHTTP()` sets `tr.DisableCompression = true` on the single shared `http.Transport` used by `claudeapi`, `consolebalance`, `balance`, `voice`, `changelog`, `codexreset`, and `webpush`.
- **Why it is unreasonable:** Go's `net/http` skips automatic `Accept-Encoding: gzip` negotiation and transparent decompression when `DisableCompression` is true. Large JSON usage reports (`balance/report.go`), release pages (`changelog/fetch.go`), and API responses are transferred uncompressed.
- **Proposed fix:** Remove `DisableCompression = true` from the shared transport (keep it only on a specific client if raw compressed bytes are ever required). **Size:** S.
- **Changes behaviour:** No (transparent gzip compression on outbound HTTP calls).

#### M5. `metaProxyHandler` forwards hop-by-hop response headers and lacks a body-read idle timeout
- **Where:** `godaemon/internal/api/aiapi/meta_proxy.go:22-31`, `godaemon/internal/api/aiapi/meta_proxy.go:96-101`
- **What happens:** All upstream `resp.Header` entries are copied verbatim to `w.Header()` without filtering hop-by-hop headers (`Connection`, `Keep-Alive`, `Transfer-Encoding`, `Proxy-Authenticate`, `Trailer`, `Upgrade`). In addition, `metaProxyClient` sets `ResponseHeaderTimeout: 10 * time.Minute` with no `Timeout` or read-idle deadline during SSE streaming.
- **Why it is unreasonable:** Forwarding hop-by-hop headers violates RFC 9110 §7.6.1 and can confuse reverse proxies or HTTP/2 clients. A wedged upstream stream after headers arrive can hold the handler goroutine open until the client disconnects.
- **Proposed fix:** Strip RFC 9110 hop-by-hop headers (plus any headers named in `Connection`) before copying `resp.Header`, and enforce a per-read idle deadline or context timeout on the upstream stream loop. **Size:** S.
- **Changes behaviour:** No for healthy streams; prevents hung streams and proxy header glitches.

#### M6. Polling hooks ignore `navigator.onLine`, and `ConnBanner` polls every 3 s without backoff or visibility check
- **Where:** `web/src/hooks/usePollWhileVisible.ts:3-23`, `web/src/App.tsx:243-251`
- **What happens:** `usePollWhileVisible` checks `document.visibilityState === 'visible'` but not `navigator.onLine`. Separately, `ConnBanner` runs `setInterval(retryNow, 3_000)` whenever `herdrDown || anyStale`, with no exponential backoff, no visibility check, and no online check.
- **Why it is unreasonable:** When a phone loses connectivity (subway/elevator), `ConnBanner` and other pollers hammer failed requests every 3 s in the background, draining battery and flooding console/network logs.
- **Proposed fix:** Skip ticks when `typeof navigator !== 'undefined' && navigator.onLine === false` and trigger one immediate tick on the `window` `online` event. Add exponential backoff (e.g., 3 s → 6 s → 12 s → 30 s cap) and a visibility check to `ConnBanner`. **Size:** S.
- **Changes behaviour:** No (faster recovery on `online` event; less noise while offline).

---

### Low Impact (P2) — 4 Findings

#### L1. Dead `GET` entries in `policy_table.go` for `POST`-only supervisor actions
- **Where:** `godaemon/internal/auth/policy_table.go:264, 267, 284, 286, 287, 289`
- **What happens:** `GET /api/supervisor/{setup,start,stop}`, `GET /api/supervisor/responder/{setup,start,stop}`, `GET /api/supervisor/approvals/{id}/decide`, and `GET /api/supervisor/assignments/{id}/review` are registered in `botRoutePolicies`, even though `supapi` only mounts `POST` handlers for them (so `GET` returns 405 for user/AGM and 403 for other bots).
- **Why it is unreasonable:** Misleads readers into thinking destructive supervisor actions accept `GET` and clutters the auth policy table and HTTP surface snapshots.
- **Proposed fix:** Remove the dead `GET` entries from `policy_table.go` and regenerate the pinned HTTP surface snapshots if needed. **Size:** S.
- **Changes behaviour:** Minor (bot callers hitting non-existent `GET` on those paths get 405/404 instead of 403).

#### L2. Overlapping / legacy duplicate endpoints in the daemon route table
- **Where:** `godaemon/cmd/agents-managerd-go/testdata/http_surface/routes.txt`
  - `GET /api/panes` vs `GET /api/projects/{id}/panes`
  - `POST /api/bots/{id}/send-queued-now` vs `POST /api/turns/{id}/send-now`
  - `GET /api/bots/{id}/composer-draft` vs `GET /api/drafts` + `PUT /api/drafts/{key}`
  - `GET /api/supervisor` vs `GET /api/supervisor/state`
- **What happens:** Multiple routes expose overlapping resources or actions due to incremental evolution.
- **Why it is unreasonable:** Increases auth policy surface, test matrix size, and maintenance cost when behaviour changes.
- **Proposed fix:** Audit CLI/web callers and deprecate/remove unused aliases (starting with `/api/panes?unowned=1` and `/api/projects/{id}/panes` if superseded by `GET /api/panes`). **Size:** M.
- **Changes behaviour:** Yes if any external script calls a removed alias; verify callers first.

#### L3. URL naming inconsistency (`snake_case` in a `kebab-case` API)
- **Where:** `godaemon/internal/api/core/api_retire.go:26` (`GET /api/bots/{id}/api_fresh_target`)
- **What happens:** Out of 315 routes, `/api/bots/{id}/api_fresh_target` is the only path segment using `snake_case` instead of `kebab-case`.
- **Why it is unreasonable:** Minor API ergonomics/consistency wart; easy to mistype when writing scripts or curl commands.
- **Proposed fix:** Low priority; keep as-is unless versioning or touching the retire API, or alias `api-fresh-target`. **Size:** S.
- **Changes behaviour:** Yes if renamed without an alias.

#### L4. `UpdateChangelog` polls translation without a visibility check, and polling is fragmented across 12+ ad-hoc `setInterval` loops
- **Where:** `web/src/components/UpdateChangelog.tsx:70` (plus the 7 sites in H2, `ActiveWorkers.tsx:80`, `useOutboxFiles.ts:79`, `usePendingQuestion.ts:43`, `useBlockedPrefetch.ts:60`, `GitBar.tsx:55`, `TerminalTab.tsx:76`)
- **What happens:** Each component hand-rolls its own `setInterval` + `visibilitychange` + `alive` + in-flight logic, leading to repeated bugs (forgotten visibility checks, missing in-flight guards, stale closures).
- **Why it is unreasonable:** High regression rate whenever a new polling component is added.
- **Proposed fix:** Standardize on a single `usePollWhileVisible` helper with `immediate`, `inFlightGuard`, and `onlineOnly` options, and migrate ad-hoc `setInterval` pollers to it. **Size:** M.
- **Changes behaviour:** No.

---

## Top 5 to Do First

1. **H2 — Stop background polling when hidden (`buildSlots`, `ApiBotUsageBar`, `push/presence`, `useClaudeApiBalance`, `useUpcomingMeetings`, `AgmReviewBox`, `quotaSweep`).** Immediate battery/bandwidth win on phones and cuts idle background daemon load sharply. (Size: M)
2. **H4 — Remove duplicate/redundant requests (`GET /api/panes?unowned=1`, `ApiBalanceInline` duplicate poller, in-flight dedup on OpenAI/Gemini balance hooks).** Low-risk S-sized cleanup that cuts idle pane requests in half and eliminates boot request bursts. (Size: S)
3. **H3 — Bound `r.Body` in `PATCH /api/schedules/{id}` (`handler.go:188`).** Trivial S-sized security/stability fix to close the only unbounded body read in `internal/api/`. (Size: S)
4. **H1 — Add default timeouts to non-GET requests and `xhrUpload` in `web/src/api/transport.ts`.** Prevents permanently stuck buttons/uploads on flaky mobile networks. (Size: M)
5. **H5 — Split `GET` side effects (`whats-new?retry=1`, `models?refresh=1`) to `POST` and add short single-flight caching to `deploy/status` and `projects/{id}/git`.** Prevents accidental paid LLM calls/SSH probes on GET and stops multi-tab polling from running redundant `git` subprocesses. (Size: M)
