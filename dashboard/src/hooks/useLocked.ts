import { useCommandAuth } from '@/hooks/useCommandAuth'
import { useStatus } from '@/hooks/useStatus'

export function useLocked(): boolean {
  const { data: status } = useStatus()
  const signedIn = useCommandAuth()
  return Boolean(status?.authEnabled) && !signedIn
}
