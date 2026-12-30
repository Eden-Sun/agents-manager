import type { ResumeCacheInfo } from '../api/types'
import { t } from './i18n'
import { tokenCountLabel } from './contextSize'

function usd(n: number): string {
  return n >= 10 ? n.toFixed(0) : n.toFixed(2)
}

export function resumeCacheWarning(rc: ResumeCacheInfo | null | undefined, working: boolean): string | null {
  if (!rc || working || !rc.likely_expired || rc.estimated_cache_write_usd === null) return null
  if (rc.context_tokens !== null) {
    return t('剛接回，快取已冷：送出會重讀 {tokens} ≈ ${cost}', { tokens: tokenCountLabel(rc.context_tokens), cost: usd(rc.estimated_cache_write_usd) })
  }
  return t('剛接回，快取已冷：送出約 ${cost}', { cost: usd(rc.estimated_cache_write_usd) })
}

export function resumeCacheChip(rc: ResumeCacheInfo | null | undefined, working: boolean): string | null {
  if (!resumeCacheWarning(rc, working) || !rc || rc.estimated_cache_write_usd === null) return null
  return t('接回 ≈ ${cost}', { cost: usd(rc.estimated_cache_write_usd) })
}
