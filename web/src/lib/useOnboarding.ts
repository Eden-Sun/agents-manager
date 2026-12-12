import { useMemo } from 'react'
import { useShallow } from 'zustand/react/shallow'
import { useStore } from '../store/store'
import * as api from '../api'
import { BOT_KINDS, LOCAL_HOST } from '../api/types'
import { herdrState, onboardingModel, type OnbModel } from './onboarding'

export function useOnboarding(): OnbModel {
  const { tools, identities, platform, connected, herdr, projectCount, disabledKinds } = useStore(
    useShallow((s) => ({
      tools: s.localTools,
      identities: s.localIdentityStatus,
      platform: s.platform,
      connected: s.connected,
      herdr: s.localHerdr,
      projectCount: s.projects.length,
      disabledKinds: s.disabledKinds,
    })),
  )
  const skipKinds = useMemo(
    () => BOT_KINDS.filter((k) => disabledKinds.includes(api.kindPrefKey(LOCAL_HOST, k))),
    [disabledKinds],
  )
  return useMemo(
    () => onboardingModel({ tools, identities, herdr: herdrState({ platform, connected, herdr, tools }), projectCount, skipKinds }),
    [tools, identities, platform, connected, herdr, projectCount, skipKinds],
  )
}
