import type { Run } from '../api/types'
import { backgroundJobs, backgroundStuck } from './backgroundJobs'

export interface BackgroundGroup {
  n: number
  tasks: string[]
  since: string | null
  stuck: boolean
}

export function backgroundGroupOf(run: Run | null | undefined): BackgroundGroup | null {
  const n = backgroundJobs(run)
  if (n === 0) return null
  const tasks = (run?.background_tasks ?? []).map((task) => task.description || task.command || task.id)
  return { n, tasks, since: run?.background_since ?? null, stuck: backgroundStuck(run) }
}
