import { windowScale } from './quotaScale'

export function timeMark(windowName: string, resetsAt: string | null | undefined, now: number): number | null {
  return windowScale(windowName, resetsAt, now).mark
}
