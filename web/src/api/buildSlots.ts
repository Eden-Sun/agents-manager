import { rawTransport } from './index'

export interface BuildSlot {
  holder: string
  status: 'held' | 'waiting' | string
  bot_id: string | null
  purpose: string | null
  host: string
  since: string
}

export interface BuildSlots {
  max_concurrent: number
  active: number
  slots: BuildSlot[]
  total_active?: number
  total_waiting?: number
}

export async function fetchBuildSlots(): Promise<BuildSlots> {
  return (await rawTransport.request('GET', '/build-slots')) as BuildSlots
}
