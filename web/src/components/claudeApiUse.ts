import type { ClaudeApiGroup, ClaudeApiUsePatch } from '../api/claudeApi'
import { msg } from '../lib/i18n'

export const USE_LABELS: Record<string, string> = {
  schedule_outcome: msg('排程結果分類'),
  changelog_impact: msg('changelog 影響分析'),
  changelog_impact_alt: msg('影響分析 changelog'),
  upstream_triage: msg('上游新版分診'),
  chat_translate: msg('對話訊息翻譯'),
  changelog_translate: msg('更新框翻譯'),
  executor_rules: msg('挑人規則轉換'),
}

export function isUseDirty(draft: ClaudeApiUsePatch, saved: ClaudeApiGroup): boolean {
  return (
    (draft.enabled ?? saved.enabled) !== saved.enabled ||
    (draft.model ?? saved.model) !== saved.model ||
    (draft.effort ?? saved.effort) !== saved.effort ||
    (draft.max_per_hour ?? saved.max_per_hour) !== saved.max_per_hour ||
    (draft.auto ?? saved.auto) !== saved.auto ||
    (draft.provider ?? saved.provider ?? 'anthropic') !== (saved.provider ?? 'anthropic') ||
    (draft.retry_model ?? saved.retry_model ?? '') !== (saved.retry_model ?? '')
  )
}

export function isTranslationUseGroup(u: ClaudeApiGroup): boolean {
  return u.id === 'translate' || u.uses.includes('message_translate') || u.uses.includes('chat_translate') || u.uses.includes('changelog_translate')
}
