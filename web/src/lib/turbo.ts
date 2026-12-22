import type { Bot, BotTurbo } from '../api/types.ts'
import { modelMatches } from './modelMatches.ts'

export const TURBO_MODEL = 'fable'

export function toTurbo(v: unknown): BotTurbo | null {
  return v === 'switched' || v === 'waiting' || v === 'excluded' ? v : null
}

export function turboPatch(v: unknown): Partial<Bot> {
  if (!v || typeof v !== 'object') return {}
  const raw = v as Record<string, unknown>
  const out: Partial<Bot> = {}
  if ('effective_model' in raw) {
    out.effective_model = typeof raw.effective_model === 'string' && raw.effective_model.trim() ? raw.effective_model : null
  }
  if ('turbo' in raw) out.turbo = toTurbo(raw.turbo)
  return out
}

export function turboApplies(bot: Pick<Bot, 'model' | 'effective_model' | 'turbo'> | null | undefined): boolean {
  if (!bot || bot.turbo === 'excluded') return false
  if (bot.turbo === 'switched') return true
  return modelMatches(bot.effective_model, TURBO_MODEL) && (bot.turbo === 'waiting' || !modelMatches(bot.model, TURBO_MODEL))
}
