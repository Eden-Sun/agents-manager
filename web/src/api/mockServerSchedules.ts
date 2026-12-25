import { ApiError, type ApiErrorBody } from './types'

function fail(status: number, error: string, message: string): never {
  throw new ApiError(status, { error, message } as ApiErrorBody, message)
}

type Rec = Record<string, unknown>

interface MockSchedule {
  id: string
  code: string
  project_id: string
  bot_id: string
  name: string
  prompt: string
  mode: string
  tz: string
  spec: Rec
  next_due: string | null
  enabled: boolean
  generation: number
  notify: string
  retry_count: number
  retry_interval_mins: number
  retry_deadline_mins: number
  create_crid: string | null
  create_fp: string | null
  created_at: string
  updated_at: string
  deleted_at: string | null
}

interface MockOcc {
  id: string
  schedule_id: string
  source: 'scheduled' | 'manual' | 'dry_run'
  scheduled_for: string
  generation: number
  bot_id: string
  prompt: string
  client_request_id: string | null
  status: 'pending' | 'queued' | 'done' | 'failed' | 'cancelled' | 'unknown'
  waiting_reason: string | null
  turn_status: string | null
  turn_delivery: string | null
  merged_count: number
  error: string | null
  created_at: string
  updated_at: string
}

const now = () => new Date().toISOString()
let seq = 0
const newId = (p: string) => `${p}${Date.now().toString(36)}${(seq++).toString(36)}`

const MOCK_HOLIDAYS = {
  covered_until: '2027-12-31',
  days: [
    { date: '2026-01-01', name: '中華民國開國紀念日' },
    { date: '2026-02-15', name: '小年夜' },
    { date: '2026-02-16', name: '農曆除夕' },
    { date: '2026-02-17', name: '春節' },
    { date: '2026-02-18', name: '春節' },
    { date: '2026-02-19', name: '春節' },
    { date: '2026-02-20', name: '農曆春節補假' },
    { date: '2026-02-27', name: '和平紀念日補假' },
    { date: '2026-02-28', name: '和平紀念日' },
    { date: '2026-04-03', name: '兒童節補假' },
    { date: '2026-04-04', name: '兒童節' },
    { date: '2026-04-05', name: '民族掃墓節' },
    { date: '2026-04-06', name: '民族掃墓節補假' },
    { date: '2026-05-01', name: '勞動節' },
    { date: '2026-06-19', name: '端午節' },
    { date: '2026-09-25', name: '中秋節' },
    { date: '2026-09-28', name: '孔子誕辰紀念日' },
    { date: '2026-10-09', name: '國慶日補假' },
    { date: '2026-10-10', name: '國慶日' },
    { date: '2026-10-25', name: '臺灣光復暨金門古寧頭大捷紀念日' },
    { date: '2026-10-26', name: '臺灣光復暨金門古寧頭大捷紀念日補假' },
    { date: '2026-12-25', name: '行憲紀念日' },
    { date: '2027-01-01', name: '中華民國開國紀念日' },
    { date: '2027-02-05', name: '農曆除夕' },
    { date: '2027-02-06', name: '春節' },
    { date: '2027-02-07', name: '春節' },
    { date: '2027-02-08', name: '春節' },
    { date: '2027-02-28', name: '和平紀念日' },
    { date: '2027-04-04', name: '兒童節' },
    { date: '2027-04-05', name: '民族掃墓節' },
    { date: '2027-05-01', name: '勞動節' },
    { date: '2027-06-09', name: '端午節' },
    { date: '2027-09-15', name: '中秋節' },
    { date: '2027-09-28', name: '孔子誕辰紀念日' },
    { date: '2027-10-10', name: '國慶日' },
    { date: '2027-10-25', name: '臺灣光復暨金門古寧頭大捷紀念日' },
    { date: '2027-12-25', name: '行憲紀念日' },
  ],
}

function validateSpecHolidays(spec: Rec): void {
  const h = spec.holidays
  if (h === undefined) return
  if (h !== 'skip' && h !== 'only') fail(400, 'bad_request', '不認得的 holidays 設定')
  const mode = String(spec.mode ?? '')
  if (mode === 'once' || mode === 'interval') fail(400, 'bad_request', '此排程模式不支援國定假日設定')
  if (mode === 'weekly' && h === 'only') fail(400, 'bad_request', '每週模式不支援只在國定假日執行')
}

export class MockServerSchedules {
  private schedules = new Map<string, MockSchedule>()
  private occs = new Map<string, MockOcc>()
  private codeSeq = 0
  private manualAlias = new Map<string, string>()
  manualRunCalls = 0

  private readonly botOk: (botId: string, projectId: string) => boolean

  constructor(botOk: (botId: string, projectId: string) => boolean) {
    this.botOk = botOk
  }

  private view(s: MockSchedule): Rec {
    const { create_crid: _c, create_fp: _f, deleted_at: _d, ...rest } = s
    return { ...rest, bot_available: this.botOk(s.bot_id, s.project_id), open: this.openOf(s.id) }
  }

  private openOf(scheduleId: string): Rec | null {
    for (const o of this.occs.values()) if (o.schedule_id === scheduleId && (o.status === 'pending' || o.status === 'queued')) return this.occView(o)
    return null
  }

  private occView(o: MockOcc): Rec {
    return { ...o }
  }

  private live(id: string): MockSchedule {
    const s = this.schedules.get(id)
    if (!s || s.deleted_at) fail(404, 'not_found', 'schedule')
    return s
  }

  private stopOpen(scheduleId: string, why: string, emit: Emit) {
    for (const o of this.occs.values()) {
      if (o.schedule_id === scheduleId && (o.status === 'pending' || o.status === 'queued')) {
        o.status = 'cancelled'
        o.error = why
        o.updated_at = now()
      }
    }
    emit('schedules_changed', { project_id: this.schedules.get(scheduleId)?.project_id, id: scheduleId })
  }

  handle(method: string, rawPath: string, b: Rec, emit: Emit): unknown {
    const batch = rawPath.match(/^\/projects\/([^/]+)\/schedules\/rebind$/)
    if (batch && method === 'POST') {
      const projectId = decodeURIComponent(batch[1])
      const ids = Array.isArray(b.schedule_ids) ? b.schedule_ids.map(String) : []
      const target = String(b.bot_id ?? '')
      if (!ids.length || ids.length > 100 || new Set(ids).size !== ids.length || !this.botOk(target, projectId)) fail(400, 'bad_request', '無效的排程或 Bot')
      const rows = ids.map((id) => this.live(id))
      if (rows.some((s) => s.project_id !== projectId)) fail(404, 'not_found', 'schedule')
      if (rows.some((s) => s.bot_id !== target && this.openOf(s.id))) fail(409, 'schedule_open', '排程還有未結束的執行')
      for (const s of rows) { if (s.bot_id !== target) { s.bot_id = target; s.generation++; s.updated_at = now(); emit('schedules_changed', { project_id: projectId, id: s.id }) } }
      return { ok: true, schedule_ids: ids }
    }
    const pm = rawPath.match(/^\/projects\/([^/]+)\/schedules$/)
    if (pm) {
      const projectId = decodeURIComponent(pm[1])
      if (method === 'GET') {
        return { schedules: [...this.schedules.values()].filter((s) => s.project_id === projectId && !s.deleted_at).map((s) => this.view(s)) }
      }
      if (method === 'POST') return this.create(projectId, b, emit)
    }
    if (rawPath === '/schedules/holidays' && method === 'GET') {
      return MOCK_HOLIDAYS
    }
    const sm = rawPath.match(/^\/schedules\/([^/]+)(\/run|\/history)?$/)
    if (!sm) return undefined
    const id = decodeURIComponent(sm[1])
    const sub = sm[2]
    if (!sub && method === 'GET') {
      const recent = [...this.occs.values()].filter((o) => o.schedule_id === id).sort((x, y) => (x.created_at < y.created_at ? 1 : -1)).slice(0, 10)
      return { ...this.view(this.live(id)), recent: recent.map((o) => this.occView(o)) }
    }
    if (!sub && method === 'PATCH') return this.patch(id, b, emit)
    if (!sub && method === 'DELETE') {
      const s = this.live(id)
      this.stopOpen(id, '排程已刪除', emit)
      s.deleted_at = now()
      s.enabled = false
      s.next_due = null
      s.updated_at = now()
      emit('schedules_changed', { project_id: s.project_id, id })
      return { ok: true, id }
    }
    if (sub === '/run' && method === 'POST') return this.run(id, b, emit)
    if (sub === '/history' && method === 'GET') {
      const rows = [...this.occs.values()].filter((o) => o.schedule_id === id).sort((x, y) => (x.created_at < y.created_at ? 1 : -1))
      return { occurrences: rows.map((o) => this.occView(o)), limit: 20, offset: 0 }
    }
    return undefined
  }

  private create(projectId: string, b: Rec, emit: Emit): Rec {
    const crid = String(b.client_request_id ?? '')
    if (!/^[A-Za-z0-9._:-]{1,128}$/.test(crid)) fail(400, 'bad', 'client_request_id 要是 1 到 128 個字元')
    const fp = JSON.stringify({ name: String(b.name ?? '').trim(), prompt: b.prompt, bot_id: b.bot_id, tz: b.tz, spec: b.spec, notify: b.notify ?? 'failure', retry_count: b.retry_count ?? 2, retry_interval_mins: b.retry_interval_mins ?? 1, retry_deadline_mins: b.retry_deadline_mins ?? 10080 })
    const prev = [...this.schedules.values()].find((s) => s.project_id === projectId && s.create_crid === crid)
    if (prev) {
      if (prev.create_fp !== fp) fail(409, 'client_request_id_reused', '同一個 client_request_id 已用在不同內容的排程上')
      return this.view(prev)
    }
    if (!this.botOk(String(b.bot_id), projectId)) fail(400, 'bad', '這顆 Bot 不能接收排程（需要是同專案的一般 Bot，不能是 child、分享或受限）')
    const spec = (b.spec ?? {}) as Rec
    validateSpecHolidays(spec)
    const stamp = now()
    const s: MockSchedule = {
      id: newId('sch_'),
      code: `S${++this.codeSeq}`,
      project_id: projectId,
      bot_id: String(b.bot_id),
      name: String(b.name ?? '').trim(),
      prompt: String(b.prompt ?? ''),
      mode: String(spec.mode ?? 'daily'),
      tz: String(b.tz ?? 'UTC'),
      spec,
      next_due: new Date(Date.now() + 3600_000).toISOString(),
      enabled: true,
      generation: 1,
      notify: String(b.notify ?? 'failure'),
      retry_count: Number(b.retry_count ?? 2), retry_interval_mins: Number(b.retry_interval_mins ?? 1), retry_deadline_mins: Number(b.retry_deadline_mins ?? 10080),
      create_crid: crid,
      create_fp: fp,
      created_at: stamp,
      updated_at: stamp,
      deleted_at: null,
    }
    this.schedules.set(s.id, s)
    emit('schedules_changed', { project_id: projectId, id: s.id })
    return this.view(s)
  }

  private patch(id: string, b: Rec, emit: Emit): Rec {
    const s = this.live(id)
    const enabled = b.enabled === undefined ? s.enabled : Boolean(b.enabled)
    const contentChanged = ['name', 'prompt', 'tz', 'notify', 'spec', 'bot_id'].some((k) => b[k] !== undefined)
    if ((contentChanged || (s.enabled && !enabled)) && this.openOf(id)) this.stopOpen(id, '排程已停用或已修改', emit)
    if (b.name !== undefined) s.name = String(b.name).trim()
    if (b.prompt !== undefined) s.prompt = String(b.prompt)
    if (b.tz !== undefined) s.tz = String(b.tz)
    for (const key of ['retry_count', 'retry_interval_mins', 'retry_deadline_mins'] as const) if (b[key] !== undefined) s[key] = Number(b[key])
    if (b.notify !== undefined) s.notify = String(b.notify)
    if (b.bot_id !== undefined) s.bot_id = String(b.bot_id)
    if (b.spec !== undefined) {
      validateSpecHolidays(b.spec as Rec)
      s.spec = b.spec as Rec
      s.mode = String((b.spec as Rec).mode)
    }
    if (contentChanged) s.generation += 1
    if (enabled && !s.enabled) s.next_due = new Date(Date.now() + 3600_000).toISOString()
    s.enabled = enabled
    s.updated_at = now()
    emit('schedules_changed', { project_id: s.project_id, id })
    return this.view(s)
  }

  private run(id: string, b: Rec, emit: Emit): Rec {
    const s = this.live(id)
    if (!s.enabled) fail(409, 'schedule_disabled', '排程已停用，先啟用再手動執行')
    this.manualRunCalls += 1
    const crid = typeof b.client_request_id === 'string' ? b.client_request_id : null
    const dry = b.dry_run === true
    const aliasKey = crid ? `${id}:${dry ? 'dry:' : 'manual:'}${crid}` : null
    const known = aliasKey ? this.manualAlias.get(aliasKey) : undefined
    const open = this.openOf(id)
    const previous = known ? this.occs.get(known) : undefined
    if (!previous && open && (dry || open.source === 'dry_run')) fail(409, 'schedule_open', '試跑與正式執行不能合併')
    const occ = previous ?? (open ? this.occs.get(open.id as string) : undefined) ?? this.insertManual(s, crid, dry)
    if (aliasKey) this.manualAlias.set(aliasKey, occ.id)
    if (occ.status === 'pending') {
      occ.status = 'queued'
      occ.turn_status = 'queued'
      occ.turn_delivery = 'pending'
      setTimeout(() => {
        if (occ.status !== 'queued') return
        occ.status = 'done'
        occ.turn_status = 'completed'
        occ.turn_delivery = 'ok'
        occ.updated_at = now()
        emit('schedules_changed', { project_id: s.project_id, id })
        if (occ.source !== 'dry_run') emit('schedule_notice', { project_id: s.project_id, schedule_id: id, occurrence_id: occ.id, status: 'done' })
      }, 4000)
    }
    emit('schedules_changed', { project_id: s.project_id, id })
    return { occurrence: this.occView(occ) }
  }

  private insertManual(s: MockSchedule, crid: string | null, dry: boolean): MockOcc {
    const stamp = now()
    const o: MockOcc = {
      id: newId('occ_'),
      schedule_id: s.id,
      source: dry ? 'dry_run' : 'manual',
      scheduled_for: stamp,
      generation: s.generation,
      bot_id: s.bot_id,
      prompt: dry ? `試跑：照步驟做到最後一個會產生實際效果的動作之前停下，不要按下、不要送出，回報你看到的畫面與將會執行的動作。\n\n${s.prompt}` : s.prompt,
      client_request_id: dry ? null : crid,
      status: 'pending',
      waiting_reason: null,
      turn_status: null,
      turn_delivery: null,
      merged_count: 0,
      error: null,
      created_at: stamp,
      updated_at: stamp,
    }
    this.occs.set(o.id, o)
    return o
  }
}

type Emit = (type: string, data: unknown) => void
