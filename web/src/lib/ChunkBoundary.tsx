import { Component, type ReactNode } from 'react'
import { isChunkLoadError } from './chunkLoadError'

export class ChunkBoundary extends Component<{ fallback: ReactNode; children: ReactNode }, { caught: { error: unknown } | null }> {
  state: { caught: { error: unknown } | null } = { caught: null }
  static getDerivedStateFromError(error: unknown) {
    return { caught: { error } }
  }
  render() {
    const { caught } = this.state
    if (!caught) return this.props.children
    if (!isChunkLoadError(caught.error)) throw caught.error
    return this.props.fallback
  }
}
