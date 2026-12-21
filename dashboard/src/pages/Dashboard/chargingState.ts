import type { VehicleStatus } from '@/lib/types'

export type ChargingVisualState =
  | 'disabled'
  | 'pending'
  | 'asleep'
  | 'charging'
  | 'starting'
  | 'complete'
  | 'plugged'
  | 'unplugged'
  | 'unknown'

export function chargingVisualState(v: VehicleStatus): ChargingVisualState {
  if (!v.enabled) return 'disabled'
  if (v.pending) return 'pending'
  if (!v.online) return 'asleep'
  switch (v.chargingState) {
    case 'Charging':
    case 'Supercharging':
      return 'charging'
    case 'Starting':
      return 'starting'
    case 'Complete':
      return 'complete'
    case 'Stopped':
    case 'NoPower':
      return 'plugged'
    case 'Disconnected':
      return 'unplugged'
    default:
      return (v.chargerActualCurrent ?? 0) > 0 ? 'charging' : 'unknown'
  }
}

export function formatMinutes(minutes: number): string {
  const h = Math.floor(minutes / 60)
  const m = Math.round(minutes % 60)
  if (h === 0) return `${m} min`
  return m === 0 ? `${h} h` : `${h} h ${m} min`
}
