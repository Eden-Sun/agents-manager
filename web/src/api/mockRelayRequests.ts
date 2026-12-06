export function mockActiveRelayRequests(from: string | null, bots: { id: string }[]) {
  if (!from) return { requests: [] }
  const others = bots.map((b) => b.id).filter((id) => id !== from)
  const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString()
  const row = (id: string, to: string, phase: string, title: string, minutes: number, cluster: string | null = null) => ({
    id,
    from_bot_id: from,
    to_bot_id: to,
    to_run_id: null,
    to_turn_id: null,
    state: phase === 'queued' ? 'pending' : 'delivered',
    created_at: ago(minutes),
    work_started_at: phase === 'queued' ? null : ago(minutes),
    phase,
    title,
    cluster,
    origin_from_bot_id: null,
    followup: null,
  })
  const relayed = { ...row('mock-rr-5', others[4] ?? from, 'running', '轉給 hai 的那一棒', 8), from_bot_id: others[1] ?? from, origin_from_bot_id: from }
  return {
    requests: [
      row('mock-rr-1', others[0] ?? from, 'running', '#2309 接著做你回報的兩個缺口', 52),
      row('mock-rr-2', others[1] ?? from, 'blocked', '做一個量測與試拆任務：規格 task-test-build-split.md', 12),
      row('mock-rr-3', others[2] ?? from, 'queued', '#2308 驗收：做法與偏離都接受', 3, 'haiku'),
      row('mock-rr-4', others[3] ?? from, 'running', '#2310 這是一段很長很長的標題用來確認長名稱會截斷而不會擠掉右邊的時間，末端這句不會出現在收合列', 41),
      relayed,
    ],
  }
}
