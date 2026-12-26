import { rawTransport } from './index'
import type { Lang } from '../lib/i18n'

export type WhatsNewSource = 'summary' | 'fallback' | 'empty'

export interface DeployWhatsNew {
  from: string
  to: string
  lang: string
  source: WhatsNewSource
  items: string[]
  total: number
  more: number
}

export type MockWhatsNewMode = 'summary' | 'fallback' | 'one' | '12'

const MOCK_MODES: readonly MockWhatsNewMode[] = ['summary', 'fallback', 'one', '12']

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
  if (mode === 'fallback') {
    return {
      from: 'a1b2c3d4e',
      to: 'f5e6d7c8b',
      lang,
      source: 'fallback',
      items: en
        ? [
            'Show update highlights in the refresh banner',
            'Keep voice call microphone active across longer bursts',
            'Fix sidebar group sorting for active workers',
            'Improve mobile layout for quota status badges',
            'Keep queued prompts intact across restart windows',
          ]
        : [
            '重新整理橫幅現在會顯示新版本的更新內容',
            '提高語音通話麥克風連續輸入的容忍上限',
            '修正側欄活躍工作者分組的排序異常',
            '改善手機版額度狀態標籤的顯示排版',
            '重啟換版窗口期間保留排隊中的提示訊息',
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
      items: en
        ? [
            'Show version update highlights in the refresh banner',
            'Faster terminal scrollback rendering on long sessions',
            'Fix voice call microphone dropout on bursty audio',
            'Improve mobile layout for quota status chips',
            'Preserve queued messages across restart windows',
          ]
        : [
            '更新橫幅現在會顯示新版本的重點內容',
            '加快長對話終端機捲動的繪製速度',
            '修正語音通話麥克風偶發中斷的問題',
            '改善手機版額度狀態標籤的排版',
            '重啟換版窗口期間保留排隊中的訊息',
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

function toWhatsNew(raw: unknown): DeployWhatsNew | null {
  if (typeof raw !== 'object' || raw === null) return null
  const o = raw as Record<string, unknown>
  const src = o.source === 'summary' || o.source === 'fallback' || o.source === 'empty' ? o.source : 'empty'
  const items = Array.isArray(o.items) ? o.items.filter((v): v is string => typeof v === 'string' && v.trim() !== '') : []
  const total = typeof o.total === 'number' && Number.isFinite(o.total) ? o.total : items.length
  const more = typeof o.more === 'number' && Number.isFinite(o.more) ? Math.max(0, o.more) : 0
  return {
    from: typeof o.from === 'string' ? o.from : '',
    to: typeof o.to === 'string' ? o.to : '',
    lang: typeof o.lang === 'string' ? o.lang : 'zh-TW',
    source: src,
    items,
    total,
    more,
  }
}

export async function fetchDeployWhatsNew(from: string | null, lang: Lang): Promise<DeployWhatsNew | null> {
  if (rawTransport.mock) {
    return mockData(mockWhatsNewMode() ?? 'summary', lang)
  }
  const params = new URLSearchParams()
  if (from) params.set('from', from)
  params.set('lang', lang)
  try {
    const raw = await rawTransport.request('GET', `/deploy/whats-new?${params.toString()}`)
    return toWhatsNew(raw)
  } catch {
    return null
  }
}
