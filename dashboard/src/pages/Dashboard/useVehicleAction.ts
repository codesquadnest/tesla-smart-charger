import { useEffect, useRef } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { vehiclesApi } from '@/api/vehicles'

export interface VehicleAction {
  key: string
  area: 'charging' | 'car'
  send: () => Promise<{ message: string }>
  /** Seconds after which to fetch the data again, for changes that take the car a while. */
  followUps?: number[]
}

export function useVehicleAction(vehicleId: string) {
  const qc = useQueryClient()
  const timers = useRef<number[]>([])
  const reload = () => qc.invalidateQueries({ queryKey: ['status'] })

  useEffect(() => {
    const pending = timers
    return () => pending.current.forEach((timer) => window.clearTimeout(timer))
  }, [])

  return useMutation({
    mutationFn: (action: VehicleAction) => action.send(),
    onSuccess: (_, { followUps = [] }) => {
      timers.current.forEach((timer) => window.clearTimeout(timer))
      timers.current = followUps.map((seconds) =>
        window.setTimeout(() => {
          vehiclesApi
            .refresh(vehicleId)
            .then(reload)
            .catch(() => undefined)
        }, seconds * 1000)
      )
      return reload()
    },
  })
}
