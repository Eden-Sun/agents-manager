const hookArgv = () => JSON.parse(process.env.AM_OPENCODE_HOOK || "[]")

export const AgmOpencodeHook = async (input) => {
  const turns = new Map()
  const identified = new Set()

  const send = async (payload) => {
    const argv = hookArgv()
    if (argv.length === 0) return
    try {
      const body = new Blob([JSON.stringify(payload)])
      const proc = Bun.spawn(argv, { stdin: body, stdout: "ignore", stderr: "ignore" })
      await proc.exited
    } catch {}
  }

  const errorText = (error) => {
    if (!error) return "opencode turn failed"
    const msg = error.data?.message ?? error.message ?? error.name ?? "opencode turn failed"
    return String(msg).slice(0, 2000)
  }

  const lastAssistantText = async (sessionID) => {
    const res = await input.client.session.messages({ path: { id: sessionID } })
    const list = res?.data ?? res ?? []
    const last = [...list].reverse().find((m) => m?.info?.role === "assistant")
    return (last?.parts ?? [])
      .filter((p) => p?.type === "text" && typeof p.text === "string")
      .map((p) => p.text)
      .join("")
  }

  return {
    event: async ({ event }) => {
      const props = event?.properties ?? {}
      const sessionID = props.sessionID
      if (event.type === "session.status" && sessionID && props.status?.type === "busy") {
        if (!identified.has(sessionID)) {
          identified.add(sessionID)
          await send({ hookEventName: "session_start", sessionId: sessionID })
        }
        if (!turns.has(sessionID)) turns.set(sessionID, { open: true, error: null })
        return
      }
      if (event.type === "session.error") {
        const t = sessionID && turns.get(sessionID)
        if (t && t.open) t.error = errorText(props.error)
        return
      }
      if (event.type === "session.idle" && sessionID) {
        const t = turns.get(sessionID)
        if (!t || !t.open) return
        turns.delete(sessionID)
        if (t.error) {
          await send({ hookEventName: "turn_failed", sessionId: sessionID, error: t.error })
          return
        }
        let text = ""
        try {
          text = await lastAssistantText(sessionID)
        } catch {}
        await send({ hookEventName: "turn_complete", sessionId: sessionID, lastAssistantMessage: text })
      }
    },
  }
}

export default AgmOpencodeHook
