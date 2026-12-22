import type { WizardState } from '../index'
import { Button } from '@/components/ui/Button'
import { Input } from '@/components/ui/Input'
import { Alert } from '@/components/ui/Alert'
import { Spinner } from '@/components/ui/Spinner'
import { useVehicles } from '@/hooks/useVehicles'
import { chargerSettings } from '@/lib/onboarding'

interface Props {
  state: WizardState
  update: (p: Partial<WizardState>) => void
  next: () => void
  back: () => void
}

export function Step6ChargerSettings({ state, update, next, back }: Props) {
  const { data: stored, isError, refetch } = useVehicles()

  const setField = (index: number, field: string, value: number) => {
    const { id } = state.selectedTeslaVehicles[index]
    update({
      vehicleSettings: {
        ...state.vehicleSettings,
        [id]: { ...chargerSettings(state, index, stored ?? []), [field]: value },
      },
    })
  }

  return (
    <div className="space-y-6">
      <div>
        <h2 className="text-xl font-bold text-slate-900">Charger Settings</h2>
        <p className="text-sm text-slate-500 mt-1">
          Set the charging limits for each vehicle. Priority 1 = highest (last to be throttled).
        </p>
      </div>

      {!stored && !isError && (
        <div className="flex justify-center py-12">
          <Spinner size={32} />
        </div>
      )}
      {!stored && isError && (
        <Alert type="error">
          Could not check for limits that are already saved.{' '}
          <button onClick={() => refetch()} className="underline font-medium">
            Retry
          </button>
        </Alert>
      )}

      <div className="space-y-4">
        {stored && state.selectedTeslaVehicles.map((v, idx) => {
          const s = chargerSettings(state, idx, stored)
          return (
            <div key={v.id} className="card p-5 space-y-4">
              <h3 className="font-semibold text-slate-900">
                {v.display_name || `Vehicle ${idx + 1}`}
              </h3>
              <div className="grid grid-cols-2 gap-4">
                <Input
                  label="Max amps (A)"
                  info="Maximum charging current for this vehicle. The overload handler will not exceed this."
                  type="number"
                  min={1}
                  max={80}
                  value={s.chargerMaxAmps}
                  onChange={(e) => setField(idx, 'chargerMaxAmps', Number(e.target.value))}
                />
                <Input
                  label="Min amps (A)"
                  info="Minimum charging current for this vehicle. The overload handler will not reduce below this."
                  type="number"
                  min={1}
                  max={80}
                  value={s.chargerMinAmps}
                  onChange={(e) => setField(idx, 'chargerMinAmps', Number(e.target.value))}
                />
              </div>
              <Input
                label="Priority (1 = highest)"
                info="In priority mode: lower number = last to be throttled. Higher numbers get reduced first."
                type="number"
                min={1}
                max={10}
                value={s.priority}
                onChange={(e) => setField(idx, 'priority', Number(e.target.value))}
                hint="In priority mode: lower number = protected from throttling."
              />
            </div>
          )
        })}
      </div>

      <div className="flex gap-3">
        <Button variant="secondary" onClick={back}>
          Back
        </Button>
        <Button onClick={next} disabled={!stored} className="flex-1">
          Continue
        </Button>
      </div>
    </div>
  )
}
