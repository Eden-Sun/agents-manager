import { kindDisabled, useStore } from '../store/store'
import { agyUpdatePlan, type AgyUpdatePlan } from '../lib/agyUpdate'

export function useAgyBusy(): boolean {
  return useStore((s) => {
    const hosts = s.upstreamUpdates.agy?.hosts ?? []
    return hosts.some(
      (h) => h.behind && h.inUse !== false && !kindDisabled(s, h.host || 'local', 'agy') && s.busy[`agy-install:${h.host || 'local'}`] === true,
    )
  })
}

export function useAgyPlan(): AgyUpdatePlan | null {
  const key = useStore((s) => {
    const p0 = agyUpdatePlan(s.upstreamUpdates.agy)
    if (!p0) return ''
    const hosts = p0.hosts.filter((h) => !kindDisabled(s, h.host || 'local', 'agy'))
    return hosts.length === 0 ? '' : JSON.stringify({ ...p0, hosts })
  })
  return key ? (JSON.parse(key) as AgyUpdatePlan) : null
}
