import type { PowerReading, VehicleStatus } from './types'

export const IDLE_WATTS = 10
const MAX_TELEMETRY_AGE_SECS = 120
const FULL_SPEED_WATTS = 11000
export const DOT_SPACING = 14

const errorText: Record<string, string> = {
  monitor_inactive: 'Energy monitor is not running',
  no_recent_reading: 'No recent reading',
  unreachable: 'Meter unreachable',
  auth_required: 'Meter is password protected',
  bad_response: 'Unexpected reply from the meter',
  channel_missing: 'Channel not found on the meter',
  channel_invalid: 'Meter reports a channel fault',
  misconfigured: 'Check this source in Settings',
  missing_source: 'Needs a live reading from every configured meter',
  inconsistent: 'Readings do not add up — check clamp direction and the invert setting',
}

export function describePowerError(code: string | null): string {
  if (!code) return 'No reading'
  return errorText[code] ?? code
}

export function formatWatts(watts: number): string {
  const abs = Math.abs(watts)
  if (abs >= 1000) return `${(watts / 1000).toFixed(1)} kW`
  return `${Math.round(watts) || 0} W`
}

export function flowDurationSecs(watts: number): number {
  const share = Math.min(1, Math.sqrt(Math.abs(watts) / FULL_SPEED_WATTS))
  return Number((DOT_SPACING / (10 + 70 * share)).toFixed(2))
}

export function flowDirection(reading: PowerReading): -1 | 0 | 1 {
  if (reading.state !== 'ok' || reading.watts == null) return 0
  if (Math.abs(reading.watts) < IDLE_WATTS) return 0
  return reading.watts > 0 ? 1 : -1
}

export interface CarEstimate {
  reading: PowerReading
  charging: number
  reporting: number
  total: number
}

export function estimateCarPower(vehicles: VehicleStatus[], voltage: number): CarEstimate {
  const enabled = vehicles.filter((v) => v.enabled)
  const reporting = enabled.filter((v) => v.online && v.telemetryAgeSecs != null)
  const charging = reporting.filter((v) => v.chargingState === 'Charging')
  const measured = charging.filter((v) => v.chargerActualCurrent != null)
  const counts = { charging: charging.length, reporting: reporting.length, total: enabled.length }

  if (enabled.length === 0) {
    return { ...counts, reading: { state: 'not_configured', watts: null, ageSecs: null, error: null } }
  }
  if (reporting.length === 0 || measured.length < charging.length) {
    return { ...counts, reading: { state: 'unavailable', watts: null, ageSecs: null, error: null } }
  }
  const ageSecs = Math.max(...reporting.map((v) => v.telemetryAgeSecs ?? 0))
  const watts = measured.reduce((sum, v) => sum + (v.chargerActualCurrent ?? 0) * voltage, 0)
  const state = ageSecs > MAX_TELEMETRY_AGE_SECS ? 'stale' : 'ok'
  return { ...counts, reading: { state, watts, ageSecs, error: null } }
}

export function carExceedsHome(car: PowerReading, home: PowerReading): boolean {
  if (car.state !== 'ok' || home.state !== 'ok' || car.watts == null || home.watts == null) return false
  return car.watts > home.watts * 1.1 + 200
}
