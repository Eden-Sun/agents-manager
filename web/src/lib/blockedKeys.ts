export interface BlockedKeyContext {
  passthrough: boolean
  dangerous: boolean
  inside: boolean
  tag: string | null
  key: string
  defaultPrevented: boolean
  floating?: boolean
}

export type BlockedKeyAction = 'pane' | 'close' | 'browser'

export function passthroughLive(passthrough: boolean, dangerous: boolean): boolean {
  return passthrough && !dangerous
}

export interface PassthroughGateDeps {
  readDangerous: () => Promise<boolean>
  send: (keys: string[]) => void
  notifyBlocked: () => void
}

export interface PassthroughGate {
  push: (key: string) => void
  cancel: () => void
}

export function makePassthroughGate(deps: PassthroughGateDeps): PassthroughGate {
  let pending: string[] = []
  let running = false
  let generation = 0
  let notified = false

  const pump = async (gen: number): Promise<void> => {
    while (pending.length > 0) {
      const batch = pending
      pending = []
      let dangerous = true
      try {
        dangerous = await deps.readDangerous()
      } catch {
        dangerous = true
      }
      if (gen !== generation) return
      if (dangerous) {
        pending = []
        if (!notified) {
          notified = true
          deps.notifyBlocked()
        }
        return
      }
      deps.send(batch)
    }
  }

  const kick = (): void => {
    if (running) return
    running = true
    void pump(generation).finally(() => {
      running = false
      if (pending.length > 0) kick()
      else notified = false
    })
  }

  return {
    push: (key) => {
      pending.push(key)
      kick()
    },
    cancel: () => {
      generation += 1
      pending = []
      notified = false
    },
  }
}

export function blockedKeyAction(c: BlockedKeyContext): BlockedKeyAction {
  if (c.floating && !c.inside) return 'browser'
  if (c.inside && (c.tag === 'input' || c.tag === 'textarea' || c.tag === 'select')) return 'browser'
  if (c.key === 'Tab') return 'browser'
  if (c.inside && (c.tag === 'button' || c.tag === 'a') && (c.key === 'Enter' || c.key === ' ')) return 'browser'
  if (!passthroughLive(c.passthrough, c.dangerous)) {
    return c.key === 'Escape' && !c.defaultPrevented ? 'close' : 'browser'
  }
  return 'pane'
}
