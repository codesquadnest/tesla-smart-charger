// Shared API types — mirror the Pydantic models in tesla_smart_charger/models.py
// and the JSON returned by the FastAPI routes.

export type Region = 'eu' | 'na' | 'ap'
export type OverloadStrategyType = 'proportional' | 'priority'

/** HTTP Basic Auth config. `passwordHash` is redacted by the backend. */
export interface AuthConfig {
  enabled: boolean
  username: string
}

/** Token check for GET /overload. The token itself is never returned. */
export interface OverloadAuthConfig {
  enabled: boolean
  tokenSet: boolean
}

export type EnergySourceType = 'shelly_em' | 'shelly_gen2_em1' | 'shelly_gen2_em'

export interface EnergySourceConfig {
  enabled: boolean
  type: EnergySourceType
  ip: string
  channels: number[]
  invert: boolean
}

/** System-wide configuration — GET/POST /api/v1/config. */
export interface SystemConfig {
  homeMaxAmps: number
  voltage: number
  region: Region
  energyMonitorIp: string
  energyMonitorType: string
  energyMonitorChannels: number[]
  solarSource: EnergySourceConfig
  batterySource: EnergySourceConfig
  sleepTimeSecs: number
  downStepPercentage: number
  upStepPercentage: number
  overloadStrategy: OverloadStrategyType
  maxSessionDuration: number
  hostIp: string
  apiPort: number
  corsOrigins: string[]
  auth: AuthConfig
  overloadAuth: OverloadAuthConfig
  configured: boolean
}

/** Live status for a single vehicle (config merged with telemetry). */
export interface VehicleStatus {
  id: string
  name: string
  vin: string
  teslaVehicleId: string
  teslaHttpProxy: string
  chargerMaxAmps: number
  chargerMinAmps: number
  priority: number
  enabled: boolean
  // Live fields — null when the vehicle is offline / unreachable
  online: boolean | null
  chargingState: string | null
  chargerActualCurrent: number | null
  batteryLevel: number | null
  chargeLimitSoc: number | null
  chargeCurrentRequest: number | null
  minutesToFullCharge: number | null
  chargePortOpen: boolean | null
  climateOn: boolean | null
  // True while telemetry has never been fetched yet and a background
  // refresh is in flight on the backend.
  pending: boolean
  // Seconds since the backend last fetched this vehicle's telemetry from
  // Tesla, measured server-side. null when nothing has ever been fetched.
  telemetryAgeSecs: number | null
  // True whenever a background refresh is in flight, unlike `pending` which
  // only covers the very first fetch.
  refreshing: boolean
}

export type PowerState = 'not_configured' | 'pending' | 'ok' | 'degraded' | 'stale' | 'unavailable'

export interface PowerReading {
  state: PowerState
  watts: number | null
  ageSecs: number | null
  error: string | null
}

/**
 * Watts around the home. Grid is positive when importing, solar when
 * generating, battery when discharging. `home` is derived from the others.
 */
export interface EnergyStatus {
  grid: PowerReading
  solar: PowerReading
  battery: PowerReading
  home: PowerReading
}

/** Overall system status — GET /api/v1/status. */
export interface SystemStatus {
  configured: boolean
  monitorActive: boolean
  overloadActive: boolean
  // Whether Basic Auth is configured. Vehicle commands fail closed without it,
  // so the dashboard locks its controls and explains why when this is false.
  authEnabled: boolean
  overloadProtection: boolean
  currentConsumptionAmps: number | null
  homeMaxAmps: number
  region: string
  voltage: number
  energy: EnergyStatus | null
  configWarnings?: string[]
  vehicles: VehicleStatus[]
}

/** A managed vehicle — /api/v1/vehicles (tokens redacted in responses). */
export interface Vehicle {
  id: string
  name: string
  vin: string
  teslaVehicleId: string
  teslaAccessToken: string
  teslaRefreshToken: string
  teslaHttpProxy: string
  teslaClientId: string
  region: string
  chargerMaxAmps: number
  chargerMinAmps: number
  priority: number
  enabled: boolean
}

/** A vehicle as returned by the Tesla Fleet API (via the proxy). */
export interface TeslaVehicle {
  id: number
  vehicle_id?: number
  vin: string
  display_name: string
  state: string
}

/** A persisted overload event — GET /api/v1/history. */
export interface OverloadEvent {
  id: number
  start: string
  end: string
  duration: number | string
  vehicle_id: string
}
