import { useState } from 'react'
import { ChannelPicker, EnergySourcesSection } from './EnergySources'
import { OverloadTokenSection } from './OverloadTokenSection'
import { SaveRow } from './SaveRow'
import { useQueryClient } from '@tanstack/react-query'
import { useConfig, useUpdateConfig } from '@/hooks/useConfig'
import { toNum } from '@/lib/utils'
import { Card } from '@/components/ui/Card'
import { Button } from '@/components/ui/Button'
import { Input, Select } from '@/components/ui/Input'
import { Alert } from '@/components/ui/Alert'
import { Spinner } from '@/components/ui/Spinner'
import { authApi } from '@/api/auth'
import { SignInForm } from '@/components/auth/SignInForm'
import { useLocked } from '@/hooks/useLocked'
import { useStatus } from '@/hooks/useStatus'
import { signIn, signOut } from '@/lib/authStore'
import { passwordError, usernameError } from '@/lib/credentials'
import { Save, ShieldCheck, ShieldOff } from 'lucide-react'
import type { SystemConfig } from '@/lib/types'

export default function SettingsPage() {
  const { data: config, isLoading } = useConfig()
  const locked = useLocked()

  if (isLoading) {
    return (
      <div className="flex items-center justify-center h-64">
        <Spinner size={32} />
      </div>
    )
  }

  if (!config) return null

  return (
    <div className="p-4 sm:p-8 space-y-8 max-w-2xl">
      <div>
        <h1 className="text-2xl font-bold text-slate-900">Settings</h1>
        <p className="text-slate-500 text-sm mt-1">System-wide configuration.</p>
      </div>

      {locked && (
        <SignInForm
          title="Sign in to change settings"
          text="Changing any setting requires your Basic Auth credentials."
        />
      )}

      <SystemSection config={config} />
      <EnergyMonitorSection config={config} />
      <EnergySourcesSection config={config} />
      <CircuitSection config={config} />
      <SecuritySection config={config} />
      <OverloadTokenSection config={config} />
    </div>
  )
}

function SystemSection({ config }: { config: SystemConfig }) {
  const update = useUpdateConfig()
  const [form, setForm] = useState({
    region: config.region,
    voltage: config.voltage,
    hostIp: config.hostIp,
    apiPort: config.apiPort,
  })
  const [saved, setSaved] = useState(false)

  const save = async () => {
    await update.mutateAsync(form)
    setSaved(true)
    setTimeout(() => setSaved(false), 2000)
  }

  const regionOpts = [
    { value: 'eu', label: 'Europe (EU)' },
    { value: 'na', label: 'North America (NA)' },
    { value: 'ap', label: 'Asia Pacific (AP)' },
  ]

  return (
    <Card>
      <p className="text-base font-semibold text-slate-900 mb-4">System</p>
      <div className="space-y-4">
        <div className="grid grid-cols-2 gap-4">
          <Select
            label="Region"
            info="Tesla Fleet API region matching your vehicle's market (EU, North America, or Asia Pacific)."
            value={form.region}
            onChange={(e) => setForm((f) => ({ ...f, region: e.target.value as 'eu' | 'na' | 'ap' }))}
            options={regionOpts}
          />
          <Input
            label="Grid voltage (V)"
            info="Your home's nominal grid voltage. Used to convert power (watts) to current (amps)."
            type="number"
            value={form.voltage}
            onChange={(e) => setForm((f) => ({ ...f, voltage: toNum(e.target.valueAsNumber, f.voltage) }))}
          />
        </div>
        <div className="grid grid-cols-2 gap-4">
          <Input
            label="Server host IP"
            info="IP address the API server binds to."
            value={form.hostIp}
            onChange={(e) => setForm((f) => ({ ...f, hostIp: e.target.value }))}
          />
          <Input
            label="API port"
            info="TCP port the API server listens on."
            type="number"
            value={form.apiPort}
            onChange={(e) => setForm((f) => ({ ...f, apiPort: toNum(e.target.valueAsNumber, f.apiPort) }))}
          />
        </div>
      </div>
      <SaveRow saving={update.isPending} saved={saved} onSave={save} error={update.error} />
    </Card>
  )
}

function EnergyMonitorSection({ config }: { config: SystemConfig }) {
  const update = useUpdateConfig()
  const [form, setForm] = useState({
    energyMonitorType: config.energyMonitorType,
    energyMonitorIp: config.energyMonitorIp,
    energyMonitorChannels: config.energyMonitorChannels,
  })
  const [saved, setSaved] = useState(false)

  const save = () =>
    update.mutate(form, {
      onSuccess: () => {
        setSaved(true)
        setTimeout(() => setSaved(false), 2000)
      },
    })

  const emTypes = [{ value: 'shelly_em', label: 'Shelly EM' }]

  return (
    <Card>
      <p className="text-base font-semibold text-slate-900 mb-4">Energy Monitor</p>
      <div className="grid grid-cols-2 gap-4">
        <Select
          label="Type"
          info="Energy monitor hardware model. Currently only Shelly EM is supported."
          value={form.energyMonitorType}
          onChange={(e) => setForm((f) => ({ ...f, energyMonitorType: e.target.value }))}
          options={emTypes}
        />
        <Input
          label="IP address"
          info="IP address of the energy monitor device on the local network."
          value={form.energyMonitorIp}
          onChange={(e) => setForm((f) => ({ ...f, energyMonitorIp: e.target.value }))}
        />
      </div>
      <div className="mt-4">
        <ChannelPicker
          label="Main meter channels"
          hint="These channels are added together and drive overload protection. Untick any channel whose clamp is on a solar or battery circuit."
          value={form.energyMonitorChannels}
          onChange={(energyMonitorChannels) => setForm((f) => ({ ...f, energyMonitorChannels }))}
        />
      </div>
      <SaveRow saving={update.isPending} saved={saved} onSave={save} error={update.error} />
    </Card>
  )
}

function CircuitSection({ config }: { config: SystemConfig }) {
  const update = useUpdateConfig()
  const [form, setForm] = useState({
    homeMaxAmps: config.homeMaxAmps,
    sleepTimeSecs: config.sleepTimeSecs,
    downStepPercentage: config.downStepPercentage,
    upStepPercentage: config.upStepPercentage,
    overloadStrategy: config.overloadStrategy,
    maxSessionDuration: config.maxSessionDuration,
  })
  const [saved, setSaved] = useState(false)

  const save = async () => {
    await update.mutateAsync(form)
    setSaved(true)
    setTimeout(() => setSaved(false), 2000)
  }

  const strategyOpts = [
    { value: 'proportional', label: 'Proportional' },
    { value: 'priority', label: 'Priority' },
  ]

  return (
    <Card>
      <p className="text-base font-semibold text-slate-900 mb-4">Circuit &amp; Strategy</p>
      <div className="grid grid-cols-2 gap-4">
        <Input
          label="Home max amps (A)"
          info="Your main breaker or circuit limit. The app will not let total consumption exceed this."
          type="number"
          value={form.homeMaxAmps}
          onChange={(e) => setForm((f) => ({ ...f, homeMaxAmps: toNum(e.target.valueAsNumber, f.homeMaxAmps) }))}
        />
        <Select
          label="Overload strategy"
          info="How to distribute load reduction across vehicles when overload is detected."
          value={form.overloadStrategy}
          onChange={(e) =>
            setForm((f) => ({
              ...f,
              overloadStrategy: e.target.value as 'proportional' | 'priority',
            }))
          }
          options={strategyOpts}
        />
        <Input
          label="Sleep time (seconds)"
          info="Seconds between adjustment steps during an overload event. Lower values react faster but may cause more API calls."
          type="number"
          value={form.sleepTimeSecs}
          onChange={(e) => setForm((f) => ({ ...f, sleepTimeSecs: toNum(e.target.valueAsNumber, f.sleepTimeSecs) }))}
        />
        <Input
          label="Down step multiplier"
          info="First response when overload is detected. Current charge amps are multiplied by this factor (e.g. 0.5 = halve)."
          type="number"
          step={0.05}
          min={0.1}
          max={1}
          value={form.downStepPercentage}
          onChange={(e) => setForm((f) => ({ ...f, downStepPercentage: toNum(e.target.valueAsNumber, f.downStepPercentage) }))}
        />
        <Input
          label="Max session duration (seconds)"
          info="Maximum time a supervised overload session can run before ending. If the car is still at lower amps by then, they are raised again once the home has room."
          type="number"
          step={30}
          min={60}
          max={3600}
          value={form.maxSessionDuration}
          onChange={(e) => setForm((f) => ({ ...f, maxSessionDuration: toNum(e.target.valueAsNumber, f.maxSessionDuration) }))}
        />
      </div>
      <SaveRow saving={update.isPending} saved={saved} onSave={save} error={update.error} />
    </Card>
  )
}

function SecuritySection({ config }: { config: SystemConfig }) {
  const qc = useQueryClient()
  const { data: status } = useStatus()
  const locked = useLocked()
  const [mode, setMode] = useState<'view' | 'edit'>('view')
  const [form, setForm] = useState({
    enabled: config.auth.enabled,
    username: config.auth.username,
    password: '',
  })
  const [overloadToken, setOverloadToken] = useState('')
  const needsOverloadToken = config.overloadAuth.enabled && status?.authEnabled === false
  const [saving, setSaving] = useState(false)
  const [saved, setSaved] = useState(false)
  const [error, setError] = useState('')

  const save = async () => {
    setSaving(true)
    setError('')
    try {
      await authApi.setupBasicAuth({
        ...form,
        currentOverloadToken: needsOverloadToken ? overloadToken.trim() : undefined,
      })
      setOverloadToken('')
      if (form.enabled) signIn(form.username, form.password)
      else signOut()
      // Refresh config so the Security view reflects the new auth state.
      await qc.invalidateQueries({ queryKey: ['config'] })
      await qc.invalidateQueries({ queryKey: ['status'] })
      setSaved(true)
      setMode('view')
      setTimeout(() => setSaved(false), 2000)
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to save')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Card>
      <div className="flex items-center justify-between mb-4">
        <p className="text-base font-semibold text-slate-900">Security</p>
        {mode === 'view' ? (
          <Button variant="secondary" size="sm" onClick={() => setMode('edit')}>
            Edit
          </Button>
        ) : null}
      </div>

      {mode === 'view' ? (
        <div className="flex items-center gap-3 text-sm">
          {config.auth.enabled ? (
            <>
              <ShieldCheck size={20} className="text-green-500" />
              <span className="text-slate-900">
                Basic auth enabled (user: <strong>{config.auth.username}</strong>)
              </span>
            </>
          ) : (
            <>
              <ShieldOff size={20} className="text-slate-400" />
              <span className="text-slate-500">
                Authentication disabled — vehicle controls are locked until you
                enable it.
              </span>
            </>
          )}
        </div>
      ) : null}

      {mode === 'view' && (
        <p className="text-xs text-slate-400 mt-3">
          Basic Auth covers vehicle controls and every change to vehicles and settings.
          Anyone who can reach this port can still see the dashboard, the settings and
          the history. Don't expose this app directly to the internet; put
          it behind a firewall, VPN, or a reverse proxy with its own auth.
        </p>
      )}

      {mode === 'edit' && locked && (
        <div className="space-y-3">
          <SignInForm
            title="Sign in to change security settings"
            text="Changing these settings requires your current Basic Auth credentials."
          />
          <Button variant="secondary" size="sm" onClick={() => setMode('view')}>
            Cancel
          </Button>
        </div>
      )}

      {mode === 'edit' && !locked && (
        <div className="space-y-4">
          <label className="flex items-center gap-2 text-sm cursor-pointer">
            <input
              type="checkbox"
              checked={form.enabled}
              onChange={(e) => setForm((f) => ({ ...f, enabled: e.target.checked }))}
              className="rounded-sm border-slate-300"
            />
            <span className="font-medium">Enable Basic Auth</span>
          </label>
          {form.enabled && (
            <>
              <Input
                label="Username"
                value={form.username}
                onChange={(e) => setForm((f) => ({ ...f, username: e.target.value }))}
                error={usernameError(form.username)}
              />
              <Input
                label="New password"
                type="password"
                value={form.password}
                onChange={(e) => setForm((f) => ({ ...f, password: e.target.value }))}
                hint="Enter your current password again to keep it."
                error={passwordError(form.password)}
              />
            </>
          )}
          {needsOverloadToken && (
            <Input
              id="security-current-overload-token"
              label="Current overload token"
              type="password"
              autoComplete="off"
              hint="Needed because the overload token is the only protection in place."
              value={overloadToken}
              onChange={(e) => setOverloadToken(e.target.value)}
            />
          )}
          {error && <Alert type="error">{error}</Alert>}
          {saved && <Alert type="success">Saved!</Alert>}
          <div className="flex gap-3">
            <Button
              variant="secondary"
              size="sm"
              onClick={() => {
                setForm({
                  enabled: config.auth.enabled,
                  username: config.auth.username,
                  password: '',
                })
                setOverloadToken('')
                setMode('view')
              }}
            >
              Cancel
            </Button>
            <Button size="sm" onClick={save} loading={saving}>
              <Save size={14} />
              Save
            </Button>
          </div>
        </div>
      )}
    </Card>
  )
}
