import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ShieldAlert, ShieldCheck, ShieldOff } from 'lucide-react'
import { authApi } from '@/api/auth'
import { NewOverloadToken } from '@/components/auth/NewOverloadToken'
import { OverloadExamples } from '@/components/auth/OverloadExamples'
import { SignInForm } from '@/components/auth/SignInForm'
import { Alert } from '@/components/ui/Alert'
import { Button } from '@/components/ui/Button'
import { Card } from '@/components/ui/Card'
import { Input } from '@/components/ui/Input'
import { useCommandAuth } from '@/hooks/useCommandAuth'
import { useStatus } from '@/hooks/useStatus'
import type { SystemConfig } from '@/lib/types'

interface Props {
  config: SystemConfig
}

export function OverloadTokenSection({ config }: Props) {
  const qc = useQueryClient()
  const { data: status } = useStatus()
  const signedIn = useCommandAuth()
  const [currentToken, setCurrentToken] = useState('')
  const [newToken, setNewToken] = useState<string | null>(null)
  const [confirmingDisable, setConfirmingDisable] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const { enabled, tokenSet } = config.overloadAuth
  const basicAuth = Boolean(status?.authEnabled)
  const locked = basicAuth && !signedIn
  const needsCurrent = enabled && !basicAuth
  const stuck = needsCurrent && !tokenSet
  const blocked = !status || (needsCurrent && !currentToken.trim())

  const run = async (action: () => Promise<void>) => {
    setBusy(true)
    setError(null)
    try {
      await action()
    } catch (e: unknown) {
      setError(e)
    } finally {
      setBusy(false)
    }
  }

  const current = needsCurrent ? currentToken.trim() : undefined

  const generate = () =>
    run(async () => {
      const { token } = await authApi.generateOverloadToken(current)
      setNewToken(token)
    })

  const activate = (token: string) =>
    run(async () => {
      await authApi.activateOverloadToken(token, current)
      setNewToken(null)
      setCurrentToken('')
      await qc.invalidateQueries({ queryKey: ['config'] })
    })

  const disable = () =>
    run(async () => {
      await authApi.disableOverloadToken(current)
      setConfirmingDisable(false)
      setCurrentToken('')
      await qc.invalidateQueries({ queryKey: ['config'] })
    })

  return (
    <Card>
      <p className="text-base font-semibold text-slate-900">Overload endpoint</p>
      <p className="text-sm text-slate-500 mt-1 mb-4">
        Other devices can call <code>/overload</code> to make the app reduce charging. You
        can require a token for that. The app&apos;s own energy monitor does not use the
        endpoint and is not affected.
      </p>

      <div className="flex items-center gap-3 text-sm mb-4">
        {!enabled && <ShieldOff size={20} className="text-slate-400 shrink-0" />}
        {enabled && tokenSet && <ShieldCheck size={20} className="text-green-500 shrink-0" />}
        {enabled && !tokenSet && <ShieldAlert size={20} className="text-red-500 shrink-0" />}
        <span className="text-slate-700">
          {!enabled && 'No token required. Anyone who can reach this port can call it.'}
          {enabled && tokenSet && 'Token required.'}
          {enabled && !tokenSet && 'Token required, but none is stored. Every call is refused.'}
        </span>
      </div>

      {newToken && (
        <NewOverloadToken
          key={newToken}
          token={newToken}
          replacing={enabled}
          confirmLabel="I saved it, use this token"
          cancelLabel="Discard"
          busy={busy}
          error={error}
          onConfirm={() => activate(newToken)}
          onRegenerate={generate}
          onCancel={() => {
            setNewToken(null)
            setError(null)
          }}
        />
      )}

      {locked && (
        <SignInForm
          title="Sign in to change the overload token"
          text="This requires your Basic Auth credentials."
        />
      )}

      {!newToken && stuck && (
        <Alert type="error">
          Basic Auth is off, so this can only be reset in <code>config/system.json</code>.
          See &ldquo;Lost overload token&rdquo; in the quick-start guide.
        </Alert>
      )}

      {!newToken && !locked && !stuck && (
        <div className="space-y-4">
          {!basicAuth && status && (
            <Alert type="info">
              Without Basic Auth you need the current token to change or turn this off
              later. If you lose it, you have to edit <code>config/system.json</code>.
            </Alert>
          )}
          {needsCurrent && (
            <Input
              id="settings-current-overload-token"
              label="Current overload token"
              type="password"
              autoComplete="off"
              value={currentToken}
              onChange={(e) => setCurrentToken(e.target.value)}
            />
          )}
          {Boolean(error) && (
            <Alert type="error">{error instanceof Error ? error.message : String(error)}</Alert>
          )}
          {confirmingDisable ? (
            <div className="flex flex-wrap items-center gap-3">
              <span className="text-sm text-slate-700">Stop requiring a token?</span>
              <Button variant="secondary" size="sm" onClick={() => setConfirmingDisable(false)}>
                Cancel
              </Button>
              <Button variant="danger" size="sm" onClick={disable} loading={busy} disabled={blocked}>
                Turn off
              </Button>
            </div>
          ) : (
            <div className="flex flex-wrap gap-3">
              <Button size="sm" onClick={generate} loading={busy} disabled={blocked}>
                {enabled ? 'Generate a new token' : 'Require a token'}
              </Button>
              {enabled && (
                <Button
                  variant="secondary"
                  size="sm"
                  onClick={() => setConfirmingDisable(true)}
                  disabled={busy || blocked}
                >
                  Turn off
                </Button>
              )}
            </div>
          )}
          {enabled && <OverloadExamples />}
        </div>
      )}
    </Card>
  )
}
