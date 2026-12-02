import { useMemo } from 'react'
import { useShallow } from 'zustand/react/shallow'
import { useStore } from '../store/store'
import { herdrState, onboardingModel, type OnbModel } from './onboarding'

export function useOnboarding(): OnbModel {
  const { tools, identities, platform, connected, herdr, projectCount } = useStore(
    useShallow((s) => ({
      tools: s.localTools,
      identities: s.localIdentityStatus,
      platform: s.platform,
      connected: s.connected,
      herdr: s.localHerdr,
      projectCount: s.projects.length,
    })),
  )
  return useMemo(
    () => onboardingModel({ tools, identities, herdr: herdrState({ platform, connected, herdr, tools }), projectCount }),
    [tools, identities, platform, connected, herdr, projectCount],
  )
}
