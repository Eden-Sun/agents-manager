import { useEffect, useState } from 'react'
import type { GeminiApiBalance } from '../api/geminiApiBalance'
import { fetchGeminiApiBalance } from '../api/geminiApiBalance'

let balance: GeminiApiBalance | null = null
let generation = 0
const listeners = new Set<() => void>()

export function useGeminiApiBalance() {
  const [b, setB] = useState(balance)
  useEffect(() => {
    const l = () => setB(balance)
    listeners.add(l)
    if (!balance) void reloadGeminiApiBalance()
    return () => {
      listeners.delete(l)
    }
  }, [])
  return b
}

export async function reloadGeminiApiBalance() {
  const gen = generation
  let next: GeminiApiBalance | null
  try {
    next = await fetchGeminiApiBalance()
  } catch {
    next = null
  }
  if (gen !== generation) return
  balance = next
  for (const l of listeners) l()
}

export function resetGeminiApiBalanceForTest() {
  generation++
  balance = null
  listeners.clear()
}
