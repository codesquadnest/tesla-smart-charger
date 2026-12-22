import { Alert } from '@/components/ui/Alert'
import { STALE_AFTER_SECS, describePowerError } from '@/lib/energy'
import { formatAge } from '@/lib/utils'
import type { SystemStatus } from '@/lib/types'

interface Props {
  status: SystemStatus
  secsSinceUpdate: number
}

export function EnergyAlerts({ status, secsSinceUpdate }: Props) {
  const grid = status.energy?.grid
  const fault = status.monitorActive ? grid?.error : null
  const meterFailed = fault != null && (grid?.state === 'unavailable' || fault !== 'unreachable')

  return (
    <>
      {secsSinceUpdate > STALE_AFTER_SECS && (
        <Alert type="warning" title="Not receiving updates">
          The dashboard last heard from the server {formatAge(secsSinceUpdate)}. Everything below may
          be out of date.
        </Alert>
      )}
      {meterFailed && (
        <Alert
          type="error"
          title={
            fault === 'channel_invalid'
              ? 'Overload protection may be reading too low'
              : 'Overload protection is not working'
          }
        >
          Main meter: {describePowerError(fault)}. Check the Energy Monitor section in Settings.
        </Alert>
      )}
      {(status.configWarnings ?? []).map((warning) => (
        <Alert key={warning} type="warning" title="Check your configuration">
          {warning}
        </Alert>
      ))}
    </>
  )
}
