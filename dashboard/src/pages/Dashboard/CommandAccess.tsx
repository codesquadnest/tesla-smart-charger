import { Link } from 'react-router-dom'
import { LockOpen } from 'lucide-react'
import { Alert } from '@/components/ui/Alert'
import { Button } from '@/components/ui/Button'
import { SignInForm } from '@/components/auth/SignInForm'
import { signOut } from '@/lib/authStore'

interface Props {
  /** Whether the backend has Basic Auth configured. */
  authEnabled: boolean
  /** Whether this tab currently holds credentials. */
  signedIn: boolean
}

/**
 * Gate for the vehicle command controls.
 *
 * The backend fails closed: with Basic Auth unconfigured it refuses commands
 * outright, so there is nothing to sign into and we point at Settings instead.
 */
export function CommandAccess({ authEnabled, signedIn }: Props) {
  if (!authEnabled) {
    return (
      <Alert type="warning" title="Vehicle controls are disabled">
        Charging, climate, lock and other controls change your car's physical
        state, so they require HTTP Basic Auth. It is not enabled, and the API refuses these
        commands until it is. Turn it on under{' '}
        <Link to="/settings" className="underline font-medium">
          Settings → Security
        </Link>
        . Note that Basic Auth only covers these commands, vehicle changes and
        the credentials themselves. The rest of the API stays open, so this
        isn't a substitute for keeping the app off the public internet.
      </Alert>
    )
  }

  if (signedIn) return <SignedInBar />

  return (
    <SignInForm
      title="Sign in to use vehicle controls"
      text="Vehicle controls, including unlock, require your Basic Auth credentials."
    />
  )
}

function SignedInBar() {
  return (
    <div className="flex items-center justify-between gap-3 p-3 rounded-lg border border-green-200 bg-green-50 text-sm text-green-800">
      <span className="flex items-center gap-2">
        <LockOpen size={16} />
        Vehicle controls unlocked for this tab.
      </span>
      <Button variant="secondary" size="sm" onClick={signOut}>
        Lock
      </Button>
    </div>
  )
}
