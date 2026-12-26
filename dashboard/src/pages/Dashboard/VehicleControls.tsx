import { useState } from 'react'
import { ChevronDown } from 'lucide-react'
import type { VehicleControl } from '@/api/vehicles'
import { Alert } from '@/components/ui/Alert'
import { Button } from '@/components/ui/Button'
import { Input } from '@/components/ui/Input'
import { useSetChargeAmps, useVehicleControl } from '@/hooks/useVehicles'
import type { VehicleStatus } from '@/lib/types'
import { cn } from '@/lib/utils'

interface Props {
  vehicle: VehicleStatus
  overloadActive: boolean
  overloadProtected: boolean
}

interface Action {
  label: string
  control: VehicleControl
  confirm?: { title: string; text: string; button: string }
}

interface Group {
  label: string
  state?: string
  actions: Action[]
}

function controlGroups(v: VehicleStatus): Group[] {
  return [
    {
      label: 'Climate',
      state: v.climateOn == null ? undefined : v.climateOn ? 'On' : 'Off',
      actions: [
        { label: 'Start', control: { path: 'climate/start' } },
        { label: 'Stop', control: { path: 'climate/stop' } },
      ],
    },
    {
      label: 'Charge port',
      state: v.chargePortOpen == null ? undefined : v.chargePortOpen ? 'Open' : 'Closed',
      actions: [
        {
          label: 'Open',
          control: { path: 'charge-port/open' },
          confirm: {
            title: 'Open the charge port?',
            text: 'This opens the port door, and may release a plugged-in cable so anyone nearby can remove it.',
            button: 'Open port',
          },
        },
        { label: 'Close', control: { path: 'charge-port/close' } },
      ],
    },
    {
      label: 'Doors',
      actions: [
        { label: 'Lock', control: { path: 'doors/lock' } },
        {
          label: 'Unlock',
          control: { path: 'doors/unlock' },
          confirm: {
            title: 'Unlock the car?',
            text: 'Anyone near the car will be able to open it.',
            button: 'Unlock car',
          },
        },
      ],
    },
    {
      label: 'Sentry Mode',
      actions: [
        { label: 'On', control: { path: 'sentry-mode', body: { on: true } } },
        {
          label: 'Off',
          control: { path: 'sentry-mode', body: { on: false } },
          confirm: {
            title: 'Turn off Sentry Mode?',
            text: 'The car will stop watching its surroundings.',
            button: 'Turn off',
          },
        },
      ],
    },
    {
      label: 'Lights',
      actions: [{ label: 'Flash', control: { path: 'flash-lights' } }],
    },
  ]
}

export function VehicleControls({ vehicle: v, overloadActive, overloadProtected }: Props) {
  const [open, setOpen] = useState(false)
  const [confirming, setConfirming] = useState<Action | null>(null)
  const control = useVehicleControl(v.id)

  const send = (action: Action) => {
    setConfirming(null)
    control.mutate(action.control)
  }

  const request = (action: Action) => {
    control.reset()
    if (action.confirm) setConfirming(action)
    else send(action)
  }

  return (
    <div className="mt-4 pt-3 border-t border-slate-100">
      <button
        type="button"
        aria-expanded={open}
        className="flex w-full items-center justify-between text-sm font-medium text-slate-700"
        onClick={() => {
          setOpen((current) => !current)
          setConfirming(null)
        }}
      >
        Controls
        <ChevronDown size={16} className={cn('transition-transform', open && 'rotate-180')} />
      </button>

      {open && !v.vin && (
        <Alert type="warning" className="mt-3">
          This vehicle has no VIN. Edit it on the Vehicles page to add one and use these controls.
        </Alert>
      )}

      {open && v.vin && (
        <div className="mt-3 space-y-3">
          {!v.pending && v.online === false && (
            <p className="text-xs text-slate-500">
              The car looks asleep or offline. Wake it first, or it may refuse commands.
            </p>
          )}

          <ChargeAmpsForm
            vehicle={v}
            overloadActive={overloadActive}
            overloadProtected={overloadProtected}
          />

          {confirming?.confirm ? (
            <Alert type="warning" title={confirming.confirm.title}>
              <p>{confirming.confirm.text}</p>
              <div className="mt-2 flex gap-2">
                <Button variant="danger" size="sm" onClick={() => send(confirming)}>
                  {confirming.confirm.button}
                </Button>
                <Button
                  variant="secondary"
                  size="sm"
                  autoFocus
                  onClick={() => setConfirming(null)}
                >
                  Cancel
                </Button>
              </div>
            </Alert>
          ) : (
            controlGroups(v).map((group) => (
              <div key={group.label} className="flex items-center justify-between gap-2 text-sm">
                <span className="text-slate-500">
                  {group.label}
                  {group.state && <span className="text-slate-400"> · {group.state}</span>}
                </span>
                <span className="flex gap-1">
                  {group.actions.map((action) => (
                    <Button
                      key={action.label}
                      variant="secondary"
                      size="sm"
                      aria-label={`${group.label}: ${action.label}`}
                      disabled={control.isPending}
                      onClick={() => request(action)}
                    >
                      {action.label}
                    </Button>
                  ))}
                </span>
              </div>
            ))
          )}

          <div aria-live="polite">
            {control.isPending && <p className="text-xs text-slate-500">Sending…</p>}
            {control.error && (
              <Alert type="error" onDismiss={() => control.reset()}>
                {(control.error as Error).message}
              </Alert>
            )}
            {control.data && <p className="text-xs text-green-700">{control.data.message}</p>}
          </div>
        </div>
      )}
    </div>
  )
}

function ChargeAmpsForm({ vehicle: v, overloadActive, overloadProtected }: Props) {
  const min = Math.ceil(v.chargerMinAmps)
  const max = Math.floor(v.chargerMaxAmps)
  const [draft, setDraft] = useState<number | null>(null)
  const amps = draft ?? v.chargeCurrentRequest ?? NaN
  const setChargeAmps = useSetChargeAmps(v.id)
  const locked = overloadActive || !v.enabled
  const valid = Number.isInteger(amps) && amps >= min && amps <= max

  return (
    <div className="space-y-2">
      <div className="flex items-end gap-2">
        <Input
          id={`charging-amps-${v.id}`}
          label="Charging amps"
          type="number"
          min={min}
          max={max}
          step={1}
          value={Number.isNaN(amps) ? '' : amps}
          disabled={locked}
          onChange={(e) => setDraft(e.target.valueAsNumber)}
        />
        <Button
          loading={setChargeAmps.isPending}
          disabled={!valid || locked}
          onClick={() =>
            setChargeAmps.mutate(amps, {
              onSuccess: () => setDraft((current) => (current === amps ? null : current)),
            })
          }
        >
          Set
        </Button>
      </div>
      <p className="text-xs text-slate-500">
        {!v.enabled
          ? 'This vehicle is disabled, so overload protection does not cover it. Enable it to set the amps.'
          : overloadActive
            ? 'Locked while overload protection is controlling the charging amps.'
            : overloadProtected
              ? `Between ${min} and ${max} A. Overload protection can lower it, down to ${min} A.`
              : `Between ${min} and ${max} A.`}
      </p>
      {v.enabled && !overloadProtected && (
        <Alert type="warning">
          The energy monitor is off or cannot be read, so nothing will lower these amps if your
          home goes over its limit.
        </Alert>
      )}
      {setChargeAmps.error && (
        <Alert type="error" onDismiss={() => setChargeAmps.reset()}>
          {(setChargeAmps.error as Error).message}
        </Alert>
      )}
      {setChargeAmps.data && !overloadActive && (
        <p className="text-xs text-green-700">{setChargeAmps.data.message}</p>
      )}
    </div>
  )
}
