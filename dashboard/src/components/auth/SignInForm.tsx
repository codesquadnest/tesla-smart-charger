import { useState } from 'react'
import { Lock } from 'lucide-react'
import { Alert } from '@/components/ui/Alert'
import { Button } from '@/components/ui/Button'
import { Input } from '@/components/ui/Input'
import { authApi } from '@/api/auth'
import { signIn } from '@/lib/authStore'

interface Props {
  title: string
  text: string
}

export function SignInForm({ title, text }: Props) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const submit = () => {
    setBusy(true)
    setError(null)
    // Verified up front so a typo surfaces here rather than as a failed wake.
    authApi
      .verify(username, password)
      .then(() => signIn(username, password))
      .catch((e: Error) => setError(e.message))
      .finally(() => setBusy(false))
  }

  const canSubmit = username.trim().length > 0 && password.length > 0 && !busy

  return (
    <div className="p-4 rounded-lg border border-slate-200 bg-white space-y-3">
      <p className="flex items-center gap-2 text-sm font-medium text-slate-700">
        <Lock size={16} />
        {title}
      </p>
      <p className="text-xs text-slate-500">
        {text} They are kept in this tab only and cleared when you close it.
      </p>
      <div className="grid gap-3 sm:grid-cols-2">
        <Input
          label="Username"
          value={username}
          onChange={(e) => setUsername(e.target.value)}
        />
        <Input
          label="Password"
          type="password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && canSubmit) submit()
          }}
        />
      </div>
      {error && <Alert type="error">{error}</Alert>}
      <Button size="sm" loading={busy} disabled={!canSubmit} onClick={submit}>
        Sign in
      </Button>
    </div>
  )
}
