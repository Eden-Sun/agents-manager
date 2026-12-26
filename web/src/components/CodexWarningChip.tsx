import './codexWarningChip.css'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'

export function CodexWarningChip({ botId, short = false }: { botId: string; short?: boolean }) {
  const t = useT()
  const count = useStore((s) => s.runs[botId]?.codex_warnings ?? 0)
  if (count <= 0) return null
  const label = t('⚠ {n} 則警告', { n: count })
  return <span className="codex-warning-chip" role="img" aria-label={label} title={`${label}\n${t('Codex 警告數；在終端按 F2 查看內容')}`}>{short ? `⚠ ${count}` : label}</span>
}
