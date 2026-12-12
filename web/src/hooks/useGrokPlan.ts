import { kindDisabled, useStore } from '../store/store'
import { grokUpdatePlan, type GrokUpdatePlan } from '../lib/grokUpdate'

export function useGrokPlan(): GrokUpdatePlan | null {
  const key = useStore((s) => {
    const p0 = grokUpdatePlan(s.upstreamUpdates.grok)
    if (!p0) return ''
    const hosts = p0.hosts.filter((h) => !kindDisabled(s, h.host, 'grok'))
    return hosts.length === 0 ? '' : JSON.stringify({ ...p0, hosts })
  })
  return key ? (JSON.parse(key) as GrokUpdatePlan) : null
}
