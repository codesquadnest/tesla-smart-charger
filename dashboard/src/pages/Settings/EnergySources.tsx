import { useState } from 'react'
import { useUpdateConfig } from '@/hooks/useConfig'
import { useLocked } from '@/hooks/useLocked'
import { configApi } from '@/api/config'
import { describePowerError, formatWatts } from '@/lib/energy'
import { Card } from '@/components/ui/Card'
import { Button } from '@/components/ui/Button'
import { Input, Select } from '@/components/ui/Input'
import { SaveRow } from './SaveRow'
import type { EnergySourceConfig, EnergySourceType, SystemConfig } from '@/lib/types'

const CHANNELS = [0, 1, 2]

const meterTypes: { value: EnergySourceType; label: string }[] = [
  { value: 'shelly_em', label: 'Shelly EM / 3EM (Gen1)' },
  { value: 'shelly_gen2_em1', label: 'Shelly Pro EM / Pro 3EM monophase' },
  { value: 'shelly_gen2_em', label: 'Shelly Pro 3EM triphase' },
]

interface ChannelPickerProps {
  label: string
  hint?: string
  value: number[]
  onChange: (channels: number[]) => void
}

export function ChannelPicker({ label, hint, value, onChange }: ChannelPickerProps) {
  const toggle = (channel: number) =>
    onChange(
      value.includes(channel)
        ? value.filter((c) => c !== channel)
        : [...value, channel].sort((a, b) => a - b)
    )

  return (
    <fieldset>
      <legend className="label">{label}</legend>
      <div className="flex flex-wrap gap-4">
        {CHANNELS.map((channel) => (
          <label key={channel} className="flex items-center gap-2 text-sm cursor-pointer">
            <input
              type="checkbox"
              checked={value.includes(channel)}
              onChange={() => toggle(channel)}
              className="rounded-sm border-slate-300"
            />
            Channel {channel + 1}
          </label>
        ))}
      </div>
      {hint && <p className="text-xs text-slate-500 mt-1">{hint}</p>}
    </fieldset>
  )
}

export function EnergySourcesSection({ config }: { config: SystemConfig }) {
  const update = useUpdateConfig()
  const [solar, setSolar] = useState(config.solarSource)
  const [battery, setBattery] = useState(config.batterySource)
  const [saved, setSaved] = useState(false)

  const save = () =>
    update.mutate(
      { solarSource: solar, batterySource: battery },
      {
        onSuccess: () => {
          setSaved(true)
          setTimeout(() => setSaved(false), 2000)
        },
      }
    )

  return (
    <Card>
      <p className="text-base font-semibold text-slate-900">Solar &amp; Battery</p>
      <p className="text-sm text-slate-500 mt-1 mb-4">
        Optional meters shown on the dashboard. They never affect overload protection.
      </p>
      <SolarBatteryFields
        solar={solar}
        battery={battery}
        defaultIp={config.energyMonitorIp}
        onSolarChange={setSolar}
        onBatteryChange={setBattery}
      />
      <SaveRow saving={update.isPending} saved={saved} onSave={save} error={update.error} />
    </Card>
  )
}

interface SolarBatteryFieldsProps {
  solar: EnergySourceConfig
  battery: EnergySourceConfig
  defaultIp: string
  onSolarChange: (source: EnergySourceConfig) => void
  onBatteryChange: (source: EnergySourceConfig) => void
}

export function SolarBatteryFields({
  solar,
  battery,
  defaultIp,
  onSolarChange,
  onBatteryChange,
}: SolarBatteryFieldsProps) {
  return (
    <div className="space-y-6">
      <SourceFields
        id="solar"
        title="Solar"
        signHint="Should read positive while the panels generate."
        source={solar}
        defaultIp={defaultIp}
        onChange={onSolarChange}
      />
      <SourceFields
        id="battery"
        title="Home battery"
        signHint="Should read positive while discharging and negative while charging."
        source={battery}
        defaultIp={defaultIp}
        onChange={onBatteryChange}
      />
    </div>
  )
}

interface SourceFieldsProps {
  id: string
  title: string
  signHint: string
  source: EnergySourceConfig
  defaultIp: string
  onChange: (source: EnergySourceConfig) => void
}

function SourceFields({ id, title, signHint, source, defaultIp, onChange }: SourceFieldsProps) {
  const locked = useLocked()
  const [testing, setTesting] = useState(false)
  const [result, setResult] = useState<string | null>(null)

  const set = (patch: Partial<EnergySourceConfig>) => {
    setResult(null)
    onChange({ ...source, ...patch })
  }

  const test = async () => {
    setTesting(true)
    setResult(null)
    try {
      const { readings = [] } = await configApi.testEnergyMonitor(source.ip, source.type)
      setResult(
        readings
          .map((w, i) => `Channel ${i + 1}: ${w == null ? 'no valid reading' : formatWatts(w)}`)
          .join(' · ')
      )
    } catch (e: unknown) {
      setResult(describePowerError(e instanceof Error ? e.message : null))
    } finally {
      setTesting(false)
    }
  }

  return (
    <div className="space-y-4">
      <label className="flex items-center gap-2 text-sm cursor-pointer">
        <input
          type="checkbox"
          checked={source.enabled}
          onChange={(e) =>
            set({ enabled: e.target.checked, ip: source.ip || (e.target.checked ? defaultIp : '') })
          }
          className="rounded-sm border-slate-300"
        />
        <span className="font-medium">{title}</span>
      </label>
      {source.enabled && (
        <div className="space-y-4 pl-6">
          <div className="grid sm:grid-cols-2 gap-4">
            <Select
              id={`${id}-type`}
              label="Meter type"
              value={source.type}
              onChange={(e) => set({ type: e.target.value as EnergySourceType })}
              options={meterTypes}
            />
            <Input
              id={`${id}-ip`}
              label="IP address"
              value={source.ip}
              onChange={(e) => set({ ip: e.target.value.trim() })}
            />
          </div>
          <ChannelPicker
            label="Channels"
            hint="Pick one, or all three for a three-phase circuit. A channel can belong to one source only."
            value={source.channels}
            onChange={(channels) => set({ channels })}
          />
          <label className="flex items-start gap-2 text-sm cursor-pointer">
            <input
              type="checkbox"
              checked={source.invert}
              onChange={(e) => set({ invert: e.target.checked })}
              className="rounded-sm border-slate-300 mt-0.5"
            />
            <span>
              Invert sign
              <span className="block text-xs text-slate-500">{signHint}</span>
            </span>
          </label>
          <div className="flex flex-wrap items-center gap-3">
            <Button variant="secondary" size="sm" onClick={test} loading={testing} disabled={!source.ip || locked}>
              Read channels
            </Button>
            {result && (
              <span role="status" className="text-sm text-slate-600">
                {result}
              </span>
            )}
          </div>
        </div>
      )}
    </div>
  )
}
