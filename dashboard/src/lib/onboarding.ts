import type { WizardState } from '@/pages/Onboarding/index'
import type { SystemConfig, Vehicle } from '@/lib/types'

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

export function findStored(vehicles: Vehicle[], vin: string): Vehicle | undefined {
  const wanted = vin.trim().toUpperCase()
  return vehicles.find((v) => wanted && v.vin.trim().toUpperCase() === wanted)
}

export function chargerSettings(
  state: WizardState,
  index: number,
  stored: Vehicle[]
): WizardState['vehicleSettings'][number] {
  const selected = state.selectedTeslaVehicles[index]
  const { chargerMaxAmps, chargerMinAmps, priority } =
    state.vehicleSettings[selected.id] ??
      findStored(stored, selected.vin) ?? {
        chargerMaxAmps: 25,
        chargerMinAmps: 6,
        priority: index + 1,
      }
  return { chargerMaxAmps, chargerMinAmps, priority }
}
