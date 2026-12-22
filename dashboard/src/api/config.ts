import { api } from './client'
import type { SystemConfig } from '@/lib/types'

export const configApi = {
  get: () => api.get<SystemConfig>('/api/v1/config'),
  update: (body: Partial<SystemConfig>) => api.post<SystemConfig>('/api/v1/config', body),
  validate: (body: Partial<SystemConfig>) =>
    api.post<{ valid: boolean }>('/api/v1/config/validate', body),
  testEnergyMonitor: (ip: string, type: string) =>
    api.post<{ ok: boolean; emeters?: number; readings?: (number | null)[]; error?: string }>('/api/v1/test-energy-monitor', { ip, type }),
}
