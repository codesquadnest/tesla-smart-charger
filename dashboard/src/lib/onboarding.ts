import type { WizardState } from '@/pages/Onboarding/index'
import type { SystemConfig } from '@/lib/types'

export function meterSettings(state: WizardState): Partial<SystemConfig> {
  return {
    energyMonitorIp: state.energyMonitorIp.trim(),
    energyMonitorType: state.energyMonitorType,
    ...(state.energyMonitorChannels && {
      energyMonitorChannels: state.energyMonitorChannels,
    }),
    ...(state.solarSource && { solarSource: state.solarSource }),
    ...(state.batterySource && { batterySource: state.batterySource }),
  }
}
