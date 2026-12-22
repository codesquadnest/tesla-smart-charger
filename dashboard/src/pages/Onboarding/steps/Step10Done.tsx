import { useState } from 'react'
import type { WizardState } from '../index'
import { Button } from '@/components/ui/Button'
import { Alert } from '@/components/ui/Alert'
import { Input } from '@/components/ui/Input'
import { NewOverloadToken } from '@/components/auth/NewOverloadToken'
import { SignInForm } from '@/components/auth/SignInForm'
import { useCommandAuth } from '@/hooks/useCommandAuth'
import { useStatus } from '@/hooks/useStatus'
import { useVehicles } from '@/hooks/useVehicles'
import { useConfig } from '@/hooks/useConfig'
import { signIn } from '@/lib/authStore'
import { chargerSettings, findStored, meterSettings } from '@/lib/onboarding'
import { configApi } from '@/api/config'
import { vehiclesApi } from '@/api/vehicles'
import { authApi } from '@/api/auth'
import { CheckCircle, Zap } from 'lucide-react'

interface Props {
  state: WizardState
  update: (p: Partial<WizardState>) => void
  next: () => void
  back: () => void
  finish: () => void
}

export function Step10Done({ state, back, finish }: Props) {
  const { data: status } = useStatus()
  const signedIn = useCommandAuth()
  const locked = Boolean(status?.authEnabled) && !signedIn
  const { data: config } = useConfig()
  const tokenEnabled = Boolean(config?.overloadAuth.enabled)
  const needsCurrentToken =
    tokenEnabled && state.authEnabled && status?.authEnabled === false
  const [currentToken, setCurrentToken] = useState('')
  const [newToken, setNewToken] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [done, setDone] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const { data: storedVehicles } = useVehicles()
  const disabledNames = state.selectedTeslaVehicles.flatMap((v) => {
    const stored = findStored(storedVehicles ?? [], v.vin)
    return stored && !stored.enabled ? [stored.name || v.display_name] : []
  })

  const run = async (action: () => Promise<void>) => {
    setSaving(true)
    setError(null)
    try {
      await action()
    } catch (e: unknown) {
      setError(e)
    } finally {
      setSaving(false)
    }
  }

  const complete = async () => {
    await configApi.update({ configured: true })
    setNewToken(null)
    setDone(true)
  }

  const generateToken = async () => {
    const { token } = await authApi.generateOverloadToken()
    setNewToken(token)
  }

  const applyConfig = () =>
    run(async () => {
      if (!state.accessToken || !state.refreshToken) {
        throw new Error(
          'The Tesla sign-in was lost when the page reloaded. Go back to Authorize and sign in again.'
        )
      }
      if (state.authEnabled && !state.authPassword) {
        throw new Error(
          'The password was cleared when the page reloaded. Go back to Security and enter it again.'
        )
      }

      const stored = await vehiclesApi.list()

      // 1. Save system config (but DON'T mark configured yet — only after all
      //    writes below succeed, so a mid-way failure doesn't leave onboarding
      //    marked complete with partial data).
      await configApi.update({
        homeMaxAmps: state.homeMaxAmps,
        voltage: state.voltage,
        region: state.region as 'eu' | 'na' | 'ap',
        ...meterSettings(state),
        sleepTimeSecs: state.sleepTimeSecs,
        downStepPercentage: state.downStepPercentage,
        overloadStrategy: state.overloadStrategy as 'proportional' | 'priority',
        maxSessionDuration: state.maxSessionDuration,
      })

      // 2. Add each selected vehicle. The backend updates a VIN it already has,
      //    so applying again cannot create duplicates.
      for (const [idx, v] of state.selectedTeslaVehicles.entries()) {
        await vehiclesApi.add({
          name: findStored(stored, v.vin)?.name || v.display_name,
          vin: v.vin,
          teslaVehicleId: v.vin,
          teslaAccessToken: state.accessToken,
          teslaRefreshToken: state.refreshToken,
          teslaHttpProxy: state.proxyUrl,
          teslaClientId: state.clientId,
          region: state.region,
          ...chargerSettings(state, idx, stored),
        })
      }

      // 3. Configure auth if enabled
      if (state.authEnabled) {
        await authApi.setupBasicAuth({
          enabled: true,
          username: state.authUsername,
          password: state.authPassword,
          currentOverloadToken: needsCurrentToken ? currentToken.trim() : undefined,
        })
        signIn(state.authUsername, state.authPassword)
      }

      // 4. Show the overload token before finishing: once onboarding is marked
      //    complete, the app leaves this page and the token would be lost.
      const { overloadAuth } = await configApi.get()
      if (state.overloadToken && !overloadAuth.enabled) {
        await generateToken()
        return
      }

      // 5. Everything succeeded — now mark onboarding complete.
      await complete()
    })

  const activateToken = (token: string) =>
    run(async () => {
      await authApi.activateOverloadToken(token)
      await complete()
    })

  const finishWithoutToken = (token: string) =>
    run(async () => {
      const { overloadAuth } = await configApi.get()
      if (overloadAuth.enabled) await authApi.disableOverloadToken(token)
      await complete()
    })

  if (newToken && !done) {
    return (
      <div className="space-y-6">
        <div>
          <h2 className="text-xl font-bold text-slate-900">Overload Token</h2>
          <p className="text-sm text-slate-500 mt-1">
            Your other settings are saved. This is the last step.
          </p>
        </div>
        <div className="card p-6">
          <NewOverloadToken
            key={newToken}
            token={newToken}
            replacing={false}
            confirmLabel="I saved it, finish setup"
            cancelLabel="Finish without a token"
            busy={saving}
            error={error}
            onConfirm={() => activateToken(newToken)}
            onRegenerate={() => run(generateToken)}
            onCancel={() => finishWithoutToken(newToken)}
          />
        </div>
        {locked && !saving && (
          <SignInForm
            title="Sign in to finish setup"
            text="Turning on the token requires your Basic Auth credentials."
          />
        )}
      </div>
    )
  }

  return (
    <div className="space-y-6">
      {!done ? (
        <>
          <div>
            <h2 className="text-xl font-bold text-slate-900">Review &amp; Finish</h2>
            <p className="text-sm text-slate-500 mt-1">
              Everything is configured. Click &ldquo;Apply&rdquo; to save your settings.
            </p>
          </div>

          <div className="card p-5 space-y-3 text-sm">
            <Row label="Region" value={state.region.toUpperCase()} />
            <Row label="Voltage" value={`${state.voltage}V`} />
            <Row label="Home max amps" value={`${state.homeMaxAmps}A`} />
            <Row label="Max session duration" value={`${state.maxSessionDuration}s`} />
            <Row label="Overload strategy" value={state.overloadStrategy} />
            <Row label="Energy monitor" value={`${state.energyMonitorType} @ ${state.energyMonitorIp}`} />
            <Row
              label="Main meter channels"
              value={(state.energyMonitorChannels ?? config?.energyMonitorChannels ?? [])
                .map((c) => c + 1)
                .join(', ')}
            />
            <Row
              label="Solar & battery"
              value={
                [
                  (state.solarSource ?? config?.solarSource)?.enabled && 'Solar',
                  (state.batterySource ?? config?.batterySource)?.enabled && 'Home battery',
                ]
                  .filter(Boolean)
                  .join(', ') || 'None'
              }
            />
            <Row
              label="Vehicles"
              value={state.selectedTeslaVehicles.map((v) => v.display_name).join(', ')}
            />
            <Row label="Auth" value={state.authEnabled ? `Enabled (${state.authUsername})` : 'Disabled'} />
            <Row
              label="Overload token"
              value={
                tokenEnabled
                  ? 'Already required'
                  : state.overloadToken
                  ? 'Shown in the next step'
                  : 'Not required'
              }
            />
          </div>

          {locked && !saving && (
            <SignInForm
              title="Sign in to finish setup"
              text="Basic Auth is already set up, so saving vehicles requires those credentials."
            />
          )}

          {needsCurrentToken && (
            <Input
              label="Current overload token"
              type="password"
              autoComplete="off"
              hint="Needed to turn on Basic Auth, because this token is the only protection in place."
              value={currentToken}
              onChange={(e) => setCurrentToken(e.target.value)}
            />
          )}

          <DisabledNotice names={disabledNames} />

          {Boolean(error) && (
            <Alert type="error">
              {error instanceof Error ? error.message : 'Setup failed. Please try again.'}
            </Alert>
          )}

          <div className="flex gap-3">
            <Button variant="secondary" onClick={back}>
              Back
            </Button>
            <Button onClick={applyConfig} loading={saving} disabled={locked || (needsCurrentToken && !currentToken.trim())} className="flex-1">
              Apply &amp; Launch Dashboard
            </Button>
          </div>
        </>
      ) : (
        <div className="text-center space-y-6 py-4">
          <div className="w-20 h-20 rounded-full bg-green-100 flex items-center justify-center mx-auto">
            <CheckCircle size={40} className="text-green-500" />
          </div>
          <div>
            <h2 className="text-2xl font-bold text-slate-900">You&apos;re all set!</h2>
            <p className="text-slate-500 mt-2">
              Tesla Smart Charger is configured and ready to protect your home circuit.
            </p>
          </div>
          <DisabledNotice names={disabledNames} />
          <Button onClick={finish} size="lg" className="w-full">
            <Zap size={18} />
            Go to Dashboard
          </Button>
        </div>
      )}
    </div>
  )
}

function DisabledNotice({ names }: { names: string[] }) {
  if (names.length === 0) return null
  return (
    <Alert type="warning" title={`Disabled: ${names.join(', ')}`} className="text-left">
      Overload protection does not reduce charging for a disabled vehicle. Setup leaves it
      disabled. You can enable it under Vehicles once setup is finished.
    </Alert>
  )
}

function Row({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex justify-between gap-4">
      <span className="text-slate-500">{label}</span>
      <span className="font-medium text-slate-900 text-right">{value || '—'}</span>
    </div>
  )
}
