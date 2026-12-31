import { useState, type ReactNode } from 'react'
import { CheckCircle, Lock, Play, Power, RefreshCw, Square } from 'lucide-react'
import { vehiclesApi } from '@/api/vehicles'
import { Alert } from '@/components/ui/Alert'
import { Button } from '@/components/ui/Button'
import { Card } from '@/components/ui/Card'
import { Spinner } from '@/components/ui/Spinner'
import { explainCommandError } from '@/lib/commandErrors'
import type { VehicleStatus } from '@/lib/types'
import { cn, formatAge } from '@/lib/utils'
import { ChargingVisual } from './ChargingVisual'
import { chargingVisualState } from './chargingState'
import { useVehicleAction, type VehicleAction } from './useVehicleAction'
import { ValueSlider } from './ValueSlider'
import { VehicleControls } from './VehicleControls'

const CHARGE_LIMIT_MIN = 50
const CHARGE_LIMIT_MAX = 100
const WAKE_SECS = 60

interface Props {
  vehicle: VehicleStatus
  /** Ticking clock, so the telemetry age counts up between polls. */
  now: number
  /** When the status response that produced `vehicle` landed. */
  dataUpdatedAt: number
  /**
   * Whether command controls are usable — Basic Auth configured on the backend
   * *and* credentials held in this tab. The API fails closed either way; this
   * just stops us offering buttons that are guaranteed to 401/403.
   */
  canCommand: boolean
  overloadActive: boolean
  overloadProtected: boolean
}

export function VehicleCard({
  vehicle: v,
  now,
  dataUpdatedAt,
  canCommand,
  overloadActive,
  overloadProtected,
}: Props) {
  // A command drops the cached data, so the last known values stay on screen until the new ones come.
  const [known, setKnown] = useState(v)
  if (!v.pending && known !== v) setKnown(v)
  const [wokenAt, setWokenAt] = useState<number | null>(null)

  const action = useVehicleAction(v.id)
  const pendingKey = action.isPending ? action.variables.key : null
  const run = (next: VehicleAction, onSuccess?: () => void) => action.mutate(next, { onSuccess })

  const ageSecs =
    v.telemetryAgeSecs == null
      ? null
      : v.telemetryAgeSecs + (now - dataUpdatedAt) / 1000
  const refreshing = v.refreshing || pendingKey === 'refresh'
  const asleep = known.online === false
  const waking = asleep && wokenAt !== null && now - wokenAt < WAKE_SECS * 1000

  const notice = (area: VehicleAction['area']) =>
    action.variables?.area === area && (
      <ActionNotice
        vehicle={known}
        error={action.error}
        message={action.data?.message}
        onDismiss={action.reset}
      />
    )

  return (
    <Card>
      <div className="flex items-start justify-between gap-2 mb-4">
        <div className="min-w-0">
          <p className="font-semibold text-slate-900">{v.name || 'Tesla Vehicle'}</p>
          <p className="text-xs text-slate-500">
            {refreshing ? 'Updating…' : `Updated ${formatAge(ageSecs)}`}
          </p>
        </div>
        <div className="flex items-center gap-1">
          {v.pending ? <Spinner size={16} /> : <OnlineBadge online={v.online} />}
          {canCommand && (
            <Button
              variant="ghost"
              size="sm"
              className="min-h-9"
              disabled={refreshing || action.isPending}
              title="Update now"
              aria-label="Update now"
              onClick={() =>
                run({ key: 'refresh', area: 'charging', send: () => vehiclesApi.refresh(v.id) })
              }
            >
              <RefreshCw size={16} className={cn(refreshing && 'animate-spin')} />
            </Button>
          )}
        </div>
      </div>

      <ChargingVisual vehicle={v} />

      {known.chargerActualCurrent != null && known.chargerActualCurrent > 0 && (
        <p className="mb-4 text-sm text-slate-600">
          Drawing <strong className="text-slate-900">{known.chargerActualCurrent} A</strong> of{' '}
          {known.chargerMaxAmps} A
        </p>
      )}

      {!canCommand && (
        <p className="flex items-center gap-1 text-xs text-slate-500">
          <Lock size={12} />
          Controls locked
        </p>
      )}

      {canCommand && asleep && (
        <Button
          className="w-full"
          loading={pendingKey === 'wake' || waking}
          disabled={action.isPending || !v.teslaVehicleId}
          onClick={() =>
            run(
              {
                key: 'wake',
                area: 'charging',
                send: () => vehiclesApi.wake(v.id),
                followUps: [8, 20, 40],
              },
              () => setWokenAt(Date.now())
            )
          }
        >
          {waking ? (
            'Waking up, this can take a minute…'
          ) : (
            <>
              <Power size={16} />
              Wake the car
            </>
          )}
        </Button>
      )}
      {canCommand && !asleep && (
        <ChargeButton vehicle={known} busy={action.isPending} pendingKey={pendingKey} onAction={run} />
      )}

      {notice('charging')}

      {canCommand && (
        <>
          <Section title="Charging">
            <div className="space-y-5">
              <ValueSlider
                label="Charge limit"
                unit="%"
                min={CHARGE_LIMIT_MIN}
                max={CHARGE_LIMIT_MAX}
                current={known.chargeLimitSoc}
                saving={pendingKey === 'limit'}
                busy={action.isPending}
                hint={(limit) =>
                  limit != null && known.batteryLevel != null && limit <= known.batteryLevel
                    ? `The battery is at ${known.batteryLevel}%, so the car will not charge with this limit.`
                    : null
                }
                onSave={(percent, onSaved) =>
                  run(
                    {
                      key: 'limit',
                      area: 'charging',
                      send: () => vehiclesApi.setChargeLimit(v.id, percent),
                      followUps: [8],
                    },
                    onSaved
                  )
                }
              />
              <ValueSlider
                label="Charging current"
                unit=" A"
                min={Math.ceil(v.chargerMinAmps)}
                max={Math.floor(v.chargerMaxAmps)}
                current={known.chargeCurrentRequest}
                disabled={overloadActive || !v.enabled || !v.vin}
                saving={pendingKey === 'amps'}
                busy={action.isPending}
                hint={() => ampsHint(v, overloadActive, overloadProtected)}
                onSave={(amps, onSaved) =>
                  run(
                    { key: 'amps', area: 'charging', send: () => vehiclesApi.setChargeAmps(v.id, amps) },
                    onSaved
                  )
                }
              />
              {v.enabled && !overloadProtected && (
                <Alert type="warning">
                  The energy monitor is off or cannot be read, so nothing will lower the current if
                  your home goes over its limit.
                </Alert>
              )}
            </div>
          </Section>

          <Section title="Car">
            {v.vin ? (
              <>
                {asleep && (
                  <p className="text-xs text-slate-500">Wake the car first, or it may not answer.</p>
                )}
                <VehicleControls
                  vehicle={known}
                  busy={action.isPending}
                  pendingKey={pendingKey}
                  onAction={run}
                />
                {notice('car')}
              </>
            ) : (
              <Alert type="warning">
                This vehicle has no VIN. Edit it on the Vehicles page to add one and use these
                controls.
              </Alert>
            )}
          </Section>
        </>
      )}
    </Card>
  )
}

function ampsHint(v: VehicleStatus, overloadActive: boolean, overloadProtected: boolean) {
  if (!v.enabled) {
    return 'This vehicle is disabled, so overload protection does not cover it. Enable it to set the current.'
  }
  if (overloadActive) return 'Locked while overload protection controls it.'
  if (overloadProtected) {
    return `Overload protection can lower it, down to ${Math.ceil(v.chargerMinAmps)} A.`
  }
  return null
}

function ChargeButton({
  vehicle: v,
  busy,
  pendingKey,
  onAction,
}: {
  vehicle: VehicleStatus
  busy: boolean
  pendingKey: string | null
  onAction: (action: VehicleAction) => void
}) {
  const state = chargingVisualState(v)
  if (state === 'unplugged') {
    return <p className="text-sm text-slate-500">Plug in the cable to charge.</p>
  }
  if (state === 'charging' || state === 'starting') {
    return (
      <Button
        variant="secondary"
        className="w-full"
        loading={pendingKey === 'stop'}
        disabled={busy}
        onClick={() =>
          onAction({
            key: 'stop',
            area: 'charging',
            send: () => vehiclesApi.stopCharge(v.id),
            followUps: [8],
          })
        }
      >
        <Square size={14} />
        Stop charging
      </Button>
    )
  }
  return (
    <Button
      className="w-full"
      loading={pendingKey === 'start'}
      disabled={busy}
      onClick={() =>
        onAction({
          key: 'start',
          area: 'charging',
          send: () => vehiclesApi.startCharge(v.id),
          followUps: [8, 25],
        })
      }
    >
      <Play size={14} />
      Start charging
    </Button>
  )
}

function ActionNotice({
  vehicle,
  error,
  message,
  onDismiss,
}: {
  vehicle: VehicleStatus
  error: Error | null
  message?: string
  onDismiss: () => void
}) {
  if (error) {
    const { title, text, details } = explainCommandError(error, vehicle)
    return (
      <div role="alert" className="mt-3">
        <Alert type="error" title={title} onDismiss={onDismiss}>
          {text}
          {details && (
            <details className="mt-1 text-xs">
              <summary className="cursor-pointer">Details</summary>
              <p className="wrap-break-word">{details}</p>
            </details>
          )}
        </Alert>
      </div>
    )
  }
  return (
    <p role="status" className="mt-2 flex items-center gap-1.5 text-xs text-green-700 empty:hidden">
      {message && (
        <>
          <CheckCircle size={14} />
          {message}
        </>
      )}
    </p>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="mt-5 border-t border-slate-100 pt-4">
      <h3 className="mb-2 text-xs font-semibold uppercase tracking-wide text-slate-500">{title}</h3>
      {children}
    </section>
  )
}

function OnlineBadge({ online }: { online: boolean | null }) {
  if (online === null)
    return <span className="badge-slate">Unknown</span>
  if (online)
    return <span className="badge-green">● Online</span>
  return <span className="badge-slate">● Offline</span>
}
