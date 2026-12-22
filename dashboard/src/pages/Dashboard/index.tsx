import { useStatus } from '@/hooks/useStatus'
import { useNow } from '@/hooks/useNow'
import { useCommandAuth } from '@/hooks/useCommandAuth'
import { Card, StatCard } from '@/components/ui/Card'
import { Alert } from '@/components/ui/Alert'
import { Spinner } from '@/components/ui/Spinner'
import { Zap, Thermometer, Activity, BatteryCharging } from 'lucide-react'
import { VehicleCard } from './VehicleCard'
import { CommandAccess } from './CommandAccess'
import { ageEnergy } from '@/lib/energy'
import { EnergyAlerts } from './EnergyAlerts'
import { EnergyFlowCard } from './EnergyFlowCard'

export default function DashboardPage() {
  const { data: status, isLoading, error, dataUpdatedAt } = useStatus()
  const now = useNow()
  const signedIn = useCommandAuth()
  const canCommand = Boolean(status?.authEnabled) && signedIn

  if (isLoading) {
    return (
      <div className="flex items-center justify-center h-64">
        <Spinner size={32} />
      </div>
    )
  }

  if (error) {
    return (
      <div className="p-8">
        <Alert type="error" title="Could not load status">
          {(error as Error).message}
        </Alert>
      </div>
    )
  }

  if (!status) return null

  const secsSinceUpdate = Math.max(0, (now - dataUpdatedAt) / 1000)
  const grid = status.energy && ageEnergy(status.energy, secsSinceUpdate).grid
  const consumption = grid && grid.watts == null ? null : status.currentConsumptionAmps
  const gridNote =
    grid?.state === 'stale' ? ' · not updating' : grid?.state === 'degraded' ? ' · may read low' : ''
  const hasSources =
    status.energy != null &&
    [status.energy.solar, status.energy.battery].some((r) => r.state !== 'not_configured')

  return (
    <div className="p-4 sm:p-8 space-y-8">
      <div>
        <h1 className="text-2xl font-bold text-slate-900">Dashboard</h1>
        <p className="text-slate-500 text-sm mt-1">
          Live system state — each vehicle card shows when its data was last fetched
        </p>
      </div>

      <EnergyAlerts status={status} secsSinceUpdate={secsSinceUpdate} />

      {/* Overload banner */}
      {status.overloadActive && (
        <Alert type="warning" title="Overload session active">
          An overload is currently being handled. Charging amps are being throttled.
        </Alert>
      )}

      {/* Stats row */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-4">
        <StatCard
          label={hasSources ? 'Grid draw' : 'Home consumption'}
          value={
            consumption != null
              ? `${consumption.toFixed(1)} A`
              : '—'
          }
          sub={`Max: ${status.homeMaxAmps} A${gridNote}`}
          icon={<Activity size={18} />}
          accent={
            consumption != null && consumption > status.homeMaxAmps
              ? 'red'
              : 'default'
          }
        />
        <StatCard
          label="Vehicles"
          value={status.vehicles.length}
          sub={`${status.vehicles.filter((v) => v.online).length} online`}
          icon={<Zap size={18} />}
        />
        <StatCard
          label="Monitor"
          value={status.monitorActive ? 'Active' : 'Inactive'}
          icon={<Thermometer size={18} />}
          accent={status.monitorActive ? 'green' : 'default'}
        />
        <StatCard
          label="Region"
          value={status.region.toUpperCase()}
          sub={`${status.voltage}V grid`}
          icon={<BatteryCharging size={18} />}
        />
      </div>

      {status.energy && (
        <EnergyFlowCard
          energy={status.energy}
          vehicles={status.vehicles}
          voltage={status.voltage}
          secsSinceUpdate={secsSinceUpdate}
        />
      )}

      {/* Vehicle cards */}
      <div>
        <h2 className="text-base font-semibold text-slate-900 mb-4">Vehicles</h2>
        {status.vehicles.length === 0 ? (
          <Card className="text-center py-12 text-slate-500">
            No vehicles configured yet.
          </Card>
        ) : (
          <div className="space-y-4">
            <CommandAccess authEnabled={status.authEnabled} signedIn={signedIn} />
            <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
              {status.vehicles.map((v) => (
                <VehicleCard
                  key={v.id}
                  vehicle={v}
                  now={now}
                  dataUpdatedAt={dataUpdatedAt}
                  canCommand={canCommand}
                  overloadActive={status.overloadActive}
                  overloadProtected={status.overloadProtection}
                />
              ))}
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
