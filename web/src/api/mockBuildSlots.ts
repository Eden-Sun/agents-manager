import type { BuildSlots } from './buildSlots'

export type MockBuildScene = 'idle' | 'busy' | 'queued'

const ago = (s: number) => new Date(Date.now() - s * 1000).toISOString()

export function mockBuildSlots(scene: MockBuildScene, botIds: string[]): BuildSlots {
  const [a = null, b = null] = botIds
  if (scene === 'idle') return { max_concurrent: 2, active: 0, slots: [], total_active: 0, total_waiting: 0 }
  const slots = [{ holder: 'mock:1', status: 'held', bot_id: a, purpose: 'test -p agents-managerd', host: 'local', since: ago(95) }]
  if (scene === 'queued') {
    slots.push({ holder: 'mock:2', status: 'held', bot_id: b, purpose: 'build --release', host: 'local', since: ago(40) })
    slots.push({ holder: 'mock:3', status: 'waiting', bot_id: a, purpose: 'clippy --workspace', host: 'local', since: ago(12) })
  }
  return {
    max_concurrent: 2,
    active: slots.filter((s) => s.status === 'held').length,
    slots,
    total_active: slots.filter((s) => s.status === 'held').length,
    total_waiting: slots.filter((s) => s.status === 'waiting').length,
  }
}
