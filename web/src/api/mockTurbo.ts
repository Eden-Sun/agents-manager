import type { BotKind, BotTurbo } from './types'

interface TurboBot {
  id: string
  kind: BotKind
  model: string | null
  identity: string | null
  managed_by: 'user' | 'child'
  parent_bot_id?: string
}

interface TurboRun {
  agent_status: string
  runtime_model: string | null
}

export class MockTurbo {
  private enabled = false
  private skip: string[] = []
  private applied = new WeakSet<TurboRun>()
  private bots: () => TurboBot[]
  private runOf: (botId: string) => TurboRun | undefined

  constructor(bots: () => TurboBot[], runOf: (botId: string) => TurboRun | undefined) {
    this.bots = bots
    this.runOf = runOf
  }

  view(botId: string): { effective_model: string | null; turbo: BotTurbo | null } {
    const bot = this.bots().find((x) => x.id === botId)
    if (!bot) return { effective_model: null, turbo: null }
    const eligible =
      bot.kind === 'claude' && bot.managed_by === 'user' && !bot.parent_bot_id && !this.skip.includes(bot.identity ?? 'default')
    const want = this.enabled && eligible
    const effective = want ? 'fable' : bot.model
    const settled: BotTurbo | null = want ? 'switched' : this.enabled ? 'excluded' : null
    const run = this.runOf(botId)
    if (!run) return { effective_model: effective, turbo: null }
    if ((this.applied.has(run) && run.runtime_model === 'fable') !== want) {
      if (run.agent_status !== 'idle') return { effective_model: effective, turbo: 'waiting' }
      run.runtime_model = effective
      if (want) this.applied.add(run)
      else this.applied.delete(run)
    }
    return { effective_model: effective, turbo: settled }
  }

  settings() {
    const counts = { switched: 0, waiting: 0, excluded: 0 }
    for (const bot of this.bots()) {
      if (!this.runOf(bot.id)) continue
      const state = this.view(bot.id).turbo
      if (state) counts[state] += 1
    }
    return { enabled: this.enabled, model: 'fable', skip_identities: [...this.skip], counts }
  }

  update(body: Record<string, unknown>) {
    if (typeof body.enabled === 'boolean') this.enabled = body.enabled
    if (Array.isArray(body.skip_identities)) this.skip = body.skip_identities.filter((x): x is string => typeof x === 'string')
    return this.settings()
  }
}
