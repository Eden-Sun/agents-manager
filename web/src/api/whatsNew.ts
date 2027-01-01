import { rawTransport } from './index'
import type { Lang } from '../lib/i18n'

export type WhatsNewSource = 'summary' | 'fallback' | 'empty'
export type WhatsNewRetryRefused = 'attempts_cap' | 'rate_limit' | 'busy' | 'disabled'

export interface DeployWhatsNew {
  from: string
  to: string
  lang: string
  source: WhatsNewSource
  items: string[]
  total: number
  more: number
  retryRefused?: WhatsNewRetryRefused
}

export type MockWhatsNewMode = 'summary' | 'fallback' | 'fallback-busy' | 'fallback-fail' | 'one' | '12' | 'empty'

const MOCK_MODES: readonly MockWhatsNewMode[] = ['summary', 'fallback', 'fallback-busy', 'fallback-fail', 'one', '12', 'empty']

function parseMockMode(raw: string | null): MockWhatsNewMode | null {
  return raw && (MOCK_MODES as readonly string[]).includes(raw) ? (raw as MockWhatsNewMode) : null
}

const INITIAL_MOCK_MODE: MockWhatsNewMode | null =
  typeof location !== 'undefined' ? parseMockMode(new URLSearchParams(location.search).get('mock_whats_new')) : null

export function mockWhatsNewMode(): MockWhatsNewMode | null {
  if (typeof location === 'undefined') return null
  return parseMockMode(new URLSearchParams(location.search).get('mock_whats_new')) ?? INITIAL_MOCK_MODE ?? parseMockMode(sessionStorage.getItem('mock_whats_new'))
}

function mockData(mode: MockWhatsNewMode, lang: Lang): DeployWhatsNew {
  const en = lang === 'en'
  if (mode === 'empty') return { from: 'a1b2c3d4e', to: 'f5e6d7c8b', lang, source: 'empty', items: [], total: 0, more: 0 }
  if (mode === 'one') {
    return {
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang,
      source: 'summary',
      items: [en ? 'Other internal fixes' : '其他內部修正'],
      total: 1,
      more: 0,
    }
  }
  if (mode === 'fallback' || mode === 'fallback-busy' || mode === 'fallback-fail') {
    return {
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang,
      source: 'fallback',
      items: [
        'call sheets and the question dialog fit a landscape phone',
        'keep voice call microphone active across longer bursts',
        'fix sidebar group sorting for active workers',
        'improve mobile layout for quota status badges',
        'keep queued prompts intact across restart windows',
      ],
      total: 8,
      more: 3,
    }
  }
  if (mode === '12') {
    return {
      from: '112233445',
      to: 'f5e6d7c8b',
      lang,
      source: 'fallback',
      items: [
        'show version update highlights in the refresh banner',
        'faster terminal scrollback rendering on long sessions',
        'fix voice call microphone dropout on bursty audio',
        'improve mobile layout for quota status chips',
        'preserve queued messages across restart windows',
      ],
      total: 12,
      more: 7,
    }
  }
  return {
    from: 'a1b2c3d4e',
    to: 'f5e6d7c8b',
    lang,
    source: 'summary',
    items: en
      ? [
          'Refresh banner now summarizes what changed in the new version',
          'Voice calls handle longer microphone bursts without dropping audio',
          'Active workers stay grouped reliably in the sidebar',
          'Mobile quota badges fit cleanly on narrow screens',
        ]
      : [
          '重新整理橫幅現在會列出新版本的重點更新內容',
          '語音通話對連續麥克風輸入更穩定，減少偶發中斷',
          '側欄活躍工作者分組顯示更穩定',
          '修正手機窄螢幕上的額度標籤排版',
        ],
    total: 6,
    more: 0,
  }
}

function parseRetryRefused(v: unknown): WhatsNewRetryRefused | undefined {
  return v === 'attempts_cap' || v === 'rate_limit' || v === 'busy' || v === 'disabled' ? v : undefined
}

function toWhatsNew(raw: unknown): DeployWhatsNew | null {
  if (typeof raw !== 'object' || raw === null) return null
  const o = raw as Record<string, unknown>
  const src = o.source === 'summary' || o.source === 'fallback' || o.source === 'empty' ? o.source : 'empty'
  const items = Array.isArray(o.items) ? o.items.filter((v): v is string => typeof v === 'string' && v.trim() !== '') : []
  const total = typeof o.total === 'number' && Number.isFinite(o.total) ? o.total : items.length
  const more = typeof o.more === 'number' && Number.isFinite(o.more) ? Math.max(0, o.more) : 0
  const retryRefused = parseRetryRefused(o.retry_refused)
  return {
    from: typeof o.from === 'string' ? o.from : '',
    to: typeof o.to === 'string' ? o.to : '',
    lang: typeof o.lang === 'string' ? o.lang : 'zh-TW',
    source: src,
    items,
    total,
    more,
    ...(retryRefused ? { retryRefused } : {}),
  }
}

export async function fetchDeployWhatsNew(from: string | null, lang: Lang, opts?: { to?: string | null; retry?: boolean }): Promise<DeployWhatsNew | null> {
  if (rawTransport.mock) {
    const mode = mockWhatsNewMode() ?? 'summary'
    if (opts?.retry) {
      if (mode === 'fallback-busy') return new Promise(() => {})
      if (mode === 'fallback-fail') return mockData('fallback', lang)
      return mockData('summary', lang)
    }
    return mockData(mode, lang)
  }
  const params = new URLSearchParams()
  if (from) params.set('from', from)
  if (opts?.to) params.set('to', opts.to)
  params.set('lang', lang)
  if (opts?.retry) params.set('retry', '1')
  try {
    const raw = await rawTransport.request('GET', `/deploy/whats-new?${params.toString()}`)
    return toWhatsNew(raw)
  } catch {
    return null
  }
}
