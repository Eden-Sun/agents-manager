export interface TrackedMicrophone {
  open(): Promise<{ stop(): void }>
  live(): number
  streams(): number
}

export function trackedMicrophone(gate?: () => Promise<void> | undefined): TrackedMicrophone {
  let live = 0
  let streams = 0
  return {
    async open() {
      await gate?.()
      streams += 1
      const tracks = [{ ended: false }]
      live += tracks.length
      return {
        stop() {
          for (const t of tracks) {
            if (t.ended) continue
            t.ended = true
            live -= 1
          }
        },
      }
    },
    live: () => live,
    streams: () => streams,
  }
}
