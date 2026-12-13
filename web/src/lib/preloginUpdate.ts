import type { BotKind } from '../api/types'
import { harnessKind } from '../api/types'
import type { PreloginUpdate } from '../api'
import type { UpstreamItem } from '../store/upstreamUpdate'
import { t } from './i18n'

export type PreloginNotify = (kind: 'info' | 'error', text: string) => void

export const PRELOGIN_KINDS: readonly BotKind[] = ['claude', 'muse-claude', 'codex', 'grok', 'agy', 'muse']

const inflight = new Map<string, Promise<PreloginUpdate | null>>()

export function preloginKey(host: string, kind: string): string {
  return `${host || 'local'}:${kind}`
}

/** 快照說這台沒在用又落後時才需要登入前更新；其餘（在用、已是最新、沒快照）直接登入，不送請求。 */
export function preloginNeeded(item: UpstreamItem | null | undefined, host: string): boolean {
  const disk = item?.hosts.find((h) => h.host === (host || 'local'))
  return disk?.behind === true && disk.inUse === false
}

/** 登入前先更新（#2316）：同一台同一個 kind 同時只跑一份；失敗、逾時、被佔用都只提示，不擋登入。回傳 null 表示沒有發出請求。 */
export function runPreloginUpdate(
  host: string,
  kind: BotKind,
  item: UpstreamItem | null | undefined,
  call: (host: string, kind: BotKind) => Promise<PreloginUpdate>,
  notify: PreloginNotify,
  refresh: (host: string) => void,
): Promise<PreloginUpdate | null> {
  if (!PRELOGIN_KINDS.includes(kind) || !preloginNeeded(item, host)) return Promise.resolve(null)
  const h = host || 'local'
  const cliKind = harnessKind(kind)
  const key = preloginKey(h, cliKind)
  const running = inflight.get(key)
  if (running) return running
  const job = (async (): Promise<PreloginUpdate | null> => {
    notify('info', t('正在更新 {kind}，完成後開始登入（最多等 5 分鐘）', { kind: cliKind }))
    try {
      const r = await call(h, cliKind)
      if (r.state === 'updated') {
        notify('info', t('已更新 {kind} 到 {to}，開始登入', { kind: cliKind, to: r.to ?? '' }))
        refresh(h)
      } else if (r.state === 'failed' || r.state === 'timeout' || r.state === 'busy') {
        notify('error', t('{kind} 沒更新成功（{reason}），照常開登入', { kind: cliKind, reason: r.reason }))
      }
      return r
    } catch (e) {
      notify('error', t('{kind} 沒更新成功（{reason}），照常開登入', { kind: cliKind, reason: e instanceof Error ? e.message : String(e) }))
      return null
    } finally {
      inflight.delete(key)
    }
  })()
  inflight.set(key, job)
  return job
}
