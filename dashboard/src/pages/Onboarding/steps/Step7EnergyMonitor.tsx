import { useRef, useState } from 'react'
import type { WizardState } from '../index'
import { Button } from '@/components/ui/Button'
import { Input, Select } from '@/components/ui/Input'
import { Alert } from '@/components/ui/Alert'
import { isValidHost } from '@/lib/utils'
import { SignInForm } from '@/components/auth/SignInForm'
import { configApi } from '@/api/config'
import { useConfig } from '@/hooks/useConfig'
import { useLocked } from '@/hooks/useLocked'
import { meterSettings } from '@/lib/onboarding'
import { ChannelPicker, SolarBatteryFields } from '@/pages/Settings/EnergySources'
import { CheckCircle } from 'lucide-react'

interface Props {
  state: WizardState
  update: (p: Partial<WizardState>) => void
  next: () => void
  back: () => void
}

const emTypes = [{ value: 'shelly_em', label: 'Shelly EM' }]

export function Step7EnergyMonitor({ state, update, next, back }: Props) {
  const [testing, setTesting] = useState(false)
  const [testResult, setTestResult] = useState<'ok' | 'fail' | null>(null)

  const [checking, setChecking] = useState(false)
  const [checkError, setCheckError] = useState('')
  const { data: config } = useConfig()
  const attempt = useRef(0)

  const locked = useLocked()
  const canContinue = isValidHost(state.energyMonitorIp) && !locked

  const cancelCheck = () => {
    attempt.current += 1
    setChecking(false)
  }

  const goBack = () => {
    cancelCheck()
    back()
  }

  const change = (patch: Partial<WizardState>) => {
    cancelCheck()
    setCheckError('')
    update(patch)
  }

  const checkAndContinue = async () => {
    const started = ++attempt.current
    setChecking(true)
    setCheckError('')
    try {
      await configApi.validate(meterSettings(state))
      if (attempt.current === started) next()
    } catch (e: unknown) {
      if (attempt.current === started) setCheckError(e instanceof Error ? e.message : 'Could not check these settings.')
    } finally {
      if (attempt.current === started) setChecking(false)
    }
  }

  const testConnection = async () => {
    const ip = state.energyMonitorIp.trim()
    if (!isValidHost(ip)) {
      setTestResult('fail')
      return
    }
    setTesting(true)
    setTestResult(null)
    try {
      const res = await configApi.testEnergyMonitor(ip, state.energyMonitorType)
      setTestResult(res.ok ? 'ok' : 'fail')
    } catch {
      setTestResult('fail')
    } finally {
      setTesting(false)
    }
  }

  return (
    <div className="space-y-6">
      <div>
        <h2 className="text-xl font-bold text-slate-900">Energy Monitor</h2>
        <p className="text-sm text-slate-500 mt-1">
          Configure the device that measures your home&apos;s total power consumption.
        </p>
      </div>

      {locked && (
        <SignInForm
          title="Sign in to continue"
          text="Basic Auth is already set up, so checking the energy monitor requires those credentials."
        />
      )}

      <div className="card p-6 space-y-5">
        <Select
          label="Energy monitor type"
          info="Energy monitor hardware model. Currently only Shelly EM is supported."
          value={state.energyMonitorType}
          onChange={(e) => change({ energyMonitorType: e.target.value })}
          options={emTypes}
        />

        <Input
          label="Energy monitor IP address"
          info="IP address of the energy monitor device on the local network."
          placeholder="192.168.1.100"
          value={state.energyMonitorIp}
          onChange={(e) => change({ energyMonitorIp: e.target.value })}
        />

        <div className="flex items-center gap-3">
          <Button
            variant="secondary"
            onClick={testConnection}
            loading={testing}
            disabled={!canContinue}
          >
            Test connection
          </Button>
          {testResult === 'ok' && (
            <span className="flex items-center gap-1 text-sm text-green-600">
              <CheckCircle size={16} /> Connected
            </span>
          )}
          {testResult === 'fail' && (
            <span className="text-sm text-red-600">Connection failed</span>
          )}
        </div>

        {config && (
          <ChannelPicker
            label="Main meter channels"
            hint="These channels are added together and drive overload protection. Untick any channel whose clamp is on a solar or battery circuit."
            value={state.energyMonitorChannels ?? config.energyMonitorChannels}
            onChange={(energyMonitorChannels) => change({ energyMonitorChannels })}
          />
        )}
      </div>

      {config && (
        <div className="card p-6">
          <p className="text-base font-semibold text-slate-900">Solar &amp; Battery (optional)</p>
          <p className="text-sm text-slate-500 mt-1 mb-4">
            Extra meters shown on the dashboard. They never affect overload protection. You
            can skip this and add them later in Settings.
          </p>
          <SolarBatteryFields
            solar={state.solarSource ?? config.solarSource}
            battery={state.batterySource ?? config.batterySource}
            defaultIp={state.energyMonitorIp.trim()}
            onSolarChange={(solarSource) => change({ solarSource })}
            onBatteryChange={(batterySource) => change({ batterySource })}
          />
        </div>
      )}

      <Alert type="info">
        The app will poll your energy monitor every 15 seconds. Make sure it&apos;s
        reachable from the server running this application.
      </Alert>

      {checkError && <Alert type="error">{checkError}</Alert>}

      <div className="flex gap-3">
        <Button variant="secondary" onClick={goBack}>
          Back
        </Button>
        <Button onClick={checkAndContinue} loading={checking} disabled={!canContinue} className="flex-1">
          Continue
        </Button>
      </div>
    </div>
  )
}
