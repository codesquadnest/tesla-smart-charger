import { useState, type ReactNode } from 'react'
import { Fan, Lightbulb, Lock, PlugZap, ShieldCheck } from 'lucide-react'
import { vehiclesApi, type VehicleControl } from '@/api/vehicles'
import { Alert } from '@/components/ui/Alert'
import { Button } from '@/components/ui/Button'
import type { VehicleStatus } from '@/lib/types'
import type { VehicleAction } from './useVehicleAction'

interface Props {
  vehicle: VehicleStatus
  busy: boolean
  pendingKey: string | null
  onAction: (action: VehicleAction) => void
}

interface Control {
  label: string
  control: VehicleControl
  confirm?: { title: string; text: string }
}

interface Group {
  label: string
  icon: ReactNode
  state?: string
  controls: Control[]
}

/** Offers only the change that makes sense, or both when the car does not tell its state. */
function choose(isOn: boolean | null, turnOn: Control, turnOff: Control): Control[] {
  if (isOn === null) return [turnOn, turnOff]
  return [isOn ? turnOff : turnOn]
}

function stateOf(isOn: boolean | null, on: string, off: string): string | undefined {
  return isOn === null ? undefined : isOn ? on : off
}

function portControls(v: VehicleStatus): Control[] {
  const cableConnected = v.chargingState !== null && v.chargingState !== 'Disconnected'
  const release = v.chargePortOpen === true && cableConnected
  const open: Control = {
    label: release ? 'Release cable' : 'Open',
    control: { path: 'charge-port/open' },
    confirm: {
      title: release ? 'Release the charging cable?' : 'Open the charge port?',
      text: 'Anyone nearby can then remove a plugged-in cable.',
    },
  }
  if (release) return [open]
  return choose(v.chargePortOpen, open, { label: 'Close', control: { path: 'charge-port/close' } })
}

function groupsOf(v: VehicleStatus): Group[] {
  return [
    {
      label: 'Climate',
      icon: <Fan size={18} />,
      state: stateOf(v.climateOn, 'On', 'Off'),
      controls: choose(
        v.climateOn,
        { label: 'Turn on', control: { path: 'climate/start' } },
        { label: 'Turn off', control: { path: 'climate/stop' } }
      ),
    },
    {
      label: 'Charge port',
      icon: <PlugZap size={18} />,
      state: stateOf(v.chargePortOpen, 'Open', 'Closed'),
      controls: portControls(v),
    },
    {
      label: 'Doors',
      icon: <Lock size={18} />,
      controls: [
        { label: 'Lock', control: { path: 'doors/lock' } },
        {
          label: 'Unlock',
          control: { path: 'doors/unlock' },
          confirm: {
            title: 'Unlock the car?',
            text: 'Anyone near the car will be able to open it.',
          },
        },
      ],
    },
    {
      label: 'Sentry Mode',
      icon: <ShieldCheck size={18} />,
      controls: [
        { label: 'Turn on', control: { path: 'sentry-mode', body: { on: true } } },
        {
          label: 'Turn off',
          control: { path: 'sentry-mode', body: { on: false } },
          confirm: {
            title: 'Turn off Sentry Mode?',
            text: 'The car will stop watching its surroundings.',
          },
        },
      ],
    },
    {
      label: 'Lights',
      icon: <Lightbulb size={18} />,
      controls: [{ label: 'Flash', control: { path: 'flash-lights' } }],
    },
  ]
}

const keyOf = (group: Group, control: Control) => `${group.label}: ${control.label}`

export function VehicleControls({ vehicle: v, busy, pendingKey, onAction }: Props) {
  const [confirming, setConfirming] = useState<{ key: string; control: Control } | null>(null)

  const send = (key: string, { control }: Control) => {
    setConfirming(null)
    onAction({ key, area: 'car', send: () => vehiclesApi.sendControl(v.id, control) })
  }

  return (
    <ul className="divide-y divide-slate-100">
      {groupsOf(v).map((group) => (
        <li key={group.label} className="py-2.5">
          <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
            <span className="flex min-w-32 flex-1 items-center gap-3">
              <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-slate-100 text-slate-600">
                {group.icon}
              </span>
              <span className="min-w-0 text-sm">
                <span className="block font-medium text-slate-900">{group.label}</span>
                {group.state && <span className="block text-xs text-slate-500">{group.state}</span>}
              </span>
            </span>
            <span className="ml-auto flex shrink-0 gap-2">
              {group.controls.map((control) => {
                const key = keyOf(group, control)
                return (
                  <Button
                    key={control.label}
                    variant="secondary"
                    size="sm"
                    className="min-h-9"
                    aria-label={key}
                    loading={pendingKey === key}
                    disabled={busy}
                    onClick={() =>
                      control.confirm ? setConfirming({ key, control }) : send(key, control)
                    }
                  >
                    {control.label}
                  </Button>
                )
              })}
            </span>
          </div>
          {confirming?.key.startsWith(`${group.label}: `) && confirming.control.confirm && (
            <Alert type="warning" title={confirming.control.confirm.title} className="mt-2">
              <p>{confirming.control.confirm.text}</p>
              <div className="mt-2 flex gap-2">
                <Button
                  variant="danger"
                  size="sm"
                  onClick={() => send(confirming.key, confirming.control)}
                >
                  {`Yes, ${confirming.control.label.toLowerCase()}`}
                </Button>
                <Button variant="secondary" size="sm" autoFocus onClick={() => setConfirming(null)}>
                  Cancel
                </Button>
              </div>
            </Alert>
          )}
        </li>
      ))}
    </ul>
  )
}
