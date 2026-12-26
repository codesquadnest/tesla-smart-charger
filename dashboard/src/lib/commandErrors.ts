import { ApiError } from '@/api/client'
import type { VehicleStatus } from '@/lib/types'

export interface Explanation {
  title: string
  text?: string
  details?: string
}

const REJECTED = /^Vehicle rejected (\w+): (?:car could not execute command: )?(.*)$/

function explainRefusal(command: string, reason: string, v: VehicleStatus): Explanation | null {
  const code = reason.trim().toLowerCase().replace(/[\s-]+/g, '_')
  if (code === 'complete' || code === 'charge_complete') {
    return {
      title: 'The battery is already at its charge limit',
      text:
        v.batteryLevel != null && v.chargeLimitSoc != null
          ? `It is at ${v.batteryLevel}% and the limit is ${v.chargeLimitSoc}%. Raise the charge limit to charge more.`
          : 'Raise the charge limit to charge more.',
    }
  }
  if (code === 'disconnected') {
    return { title: 'The car is not plugged in', text: 'Connect the charging cable and try again.' }
  }
  if (code === 'no_power') {
    return { title: 'The charger has no power', text: 'Check the charger and its breaker, then try again.' }
  }
  if (/unavailable|offline|asleep|timeout/.test(code)) return ASLEEP
  if (command === 'charge_port_door_close' && /cable|connected|charging/.test(code)) {
    return { title: 'The cable is still connected', text: 'Unplug it before closing the charge port.' }
  }
  return null
}

const ASLEEP: Explanation = {
  title: 'The car did not answer',
  text: 'It is probably asleep or has no signal. Wake it, wait a few seconds and try again.',
}

export function explainCommandError(error: Error, v: VehicleStatus): Explanation {
  const status = error instanceof ApiError ? error.status : null
  const rejected = REJECTED.exec(error.message)
  if (rejected) {
    const [, command, reason] = rejected
    return (
      explainRefusal(command, reason, v) ?? {
        title: 'The car refused this',
        text: `Its answer was “${reason.replace(/_/g, ' ')}”.`,
      }
    )
  }
  if (status === 504) return { ...ASLEEP, details: error.message }
  if (status === 429) {
    return {
      title: 'Tesla is limiting requests',
      text: 'Wait a minute and try again.',
      details: error.message,
    }
  }
  if (status === 502) {
    return {
      title: 'Could not reach the car through Tesla',
      text: 'Check the internet connection and the Tesla proxy, then try again.',
      details: error.message,
    }
  }
  if (status === 503) return { title: 'The app is busy', text: 'Try again in a few seconds.' }
  if (status === null) {
    return { title: 'Could not reach the app', text: 'Check your connection to the server.', details: error.message }
  }
  return { title: error.message }
}
