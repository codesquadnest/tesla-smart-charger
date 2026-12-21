import { useId, useState, type CSSProperties } from 'react'
import type { VehicleStatus } from '@/lib/types'
import { cn } from '@/lib/utils'
import {
  chargingVisualState,
  formatMinutes,
  type ChargingVisualState,
} from './chargingState'
import './ChargingVisual.css'

const BATTERY_X = 112
const BATTERY_WIDTH = 168
const CABLE = 'M36 46 C 62 46, 62 34, 82 34 L 106 34'

const TITLES: Record<ChargingVisualState, string> = {
  disabled: 'Vehicle disabled',
  pending: 'Fetching vehicle data…',
  asleep: 'Asleep or offline',
  charging: 'Charging',
  starting: 'Starting to charge',
  complete: 'Charge complete',
  plugged: 'Plugged in, not charging',
  unplugged: 'Not plugged in',
  unknown: 'Charging state unknown',
}

interface Props {
  vehicle: VehicleStatus
}

function clampPercent(value: number): number {
  return Math.max(0, Math.min(100, value))
}

export function ChargingVisual({ vehicle: v }: Props) {
  const clipId = useId()
  const state = chargingVisualState(v)
  const [announced, setAnnounced] = useState(state)
  if (state !== 'pending' && announced !== state) setAnnounced(state)
  const hasData = !['disabled', 'pending', 'asleep'].includes(state)
  const level = hasData && v.batteryLevel != null ? clampPercent(v.batteryLevel) : null
  const limit = hasData && v.chargeLimitSoc != null ? clampPercent(v.chargeLimitSoc) : null
  const charging = state === 'charging'
  const connected = ['charging', 'starting', 'complete', 'plugged'].includes(state)

  const ratio =
    v.chargerActualCurrent != null && v.chargerMaxAmps > 0
      ? Math.max(0, Math.min(1, v.chargerActualCurrent / v.chargerMaxAmps))
      : 0.5
  const flowStyle = { '--flow-duration': `${(2.2 - 1.5 * ratio).toFixed(2)}s` } as CSSProperties

  const levelWidth = ((level ?? 0) / 100) * BATTERY_WIDTH
  const limitX = BATTERY_X + ((limit ?? 0) / 100) * BATTERY_WIDTH
  const remaining =
    level != null && limit != null ? ((limit - level) / 100) * BATTERY_WIDTH : 0

  const detail = [
    level != null && `Battery ${level}%`,
    limit != null && `limit ${limit}%`,
    charging && v.chargerActualCurrent != null && `${v.chargerActualCurrent} A`,
    charging &&
      v.minutesToFullCharge != null &&
      v.minutesToFullCharge > 0 &&
      `${formatMinutes(v.minutesToFullCharge)} left`,
  ]
    .filter(Boolean)
    .join(' · ')

  return (
    <div className={cn('charging-visual mb-4', `charging-visual--${state}`)}>
      <svg
        viewBox="0 0 296 76"
        className="w-full"
        role="img"
        aria-label={detail ? `${TITLES[state]}. ${detail}` : TITLES[state]}
        style={flowStyle}
      >
        <defs>
          <clipPath id={clipId}>
            <rect x={BATTERY_X} y={14} width={BATTERY_WIDTH} height={40} rx={7} />
          </clipPath>
        </defs>

        <rect className="cv-post" x={10} y={16} width={24} height={46} rx={5} />
        <rect className="cv-lamp" x={16} y={23} width={12} height={4} rx={2} />
        <path className="cv-bolt" d="M23 34 L17 44 H21.5 L20 52 L27 41 H22.5 Z" />

        {connected ? (
          <>
            <path className="cv-cable" d={CABLE} />
            {(charging || state === 'starting') && <path className="cv-flow" d={CABLE} />}
            <rect className="cv-plug" x={100} y={27} width={10} height={14} rx={2} />
          </>
        ) : (
          <path className="cv-cable cv-cable--loose" d="M36 46 C 54 46, 48 64, 70 64" />
        )}

        <g clipPath={`url(#${clipId})`}>
          <rect className="cv-shell" x={BATTERY_X} y={14} width={BATTERY_WIDTH} height={40} />
          {charging && remaining > 0 && (
            <rect
              className="cv-target"
              x={BATTERY_X + levelWidth}
              y={14}
              width={remaining}
              height={40}
            />
          )}
          <rect
            className="cv-level"
            x={BATTERY_X}
            y={14}
            width={BATTERY_WIDTH}
            height={40}
            style={{ transform: `scaleX(${(level ?? 0) / 100})` }}
          />
        </g>
        <rect
          className="cv-outline"
          x={BATTERY_X}
          y={14}
          width={BATTERY_WIDTH}
          height={40}
          rx={7}
        />
        <rect className="cv-terminal" x={282} y={26} width={5} height={16} rx={2} />

        {limit != null && (
          <g>
            <line className="cv-limit" x1={limitX} x2={limitX} y1={10} y2={58} />
            <text className="cv-limit-label" x={Math.min(limitX, 270)} y={71} textAnchor="middle">
              Limit {limit}%
            </text>
          </g>
        )}

        {level != null && (
          <text className="cv-percent" x={BATTERY_X + 12} y={40}>
            {level}%
          </text>
        )}
        {state === 'complete' && (
          <path className="cv-check" d={`M${BATTERY_X + levelWidth - 28} 34 l6 6 l12 -13`} />
        )}
        {state === 'asleep' && (
          <g className="cv-sleep">
            <text x={182} y={42} fontSize={20}>z</text>
            <text x={196} y={35} fontSize={15}>z</text>
            <text x={207} y={29} fontSize={11}>z</text>
          </g>
        )}
      </svg>
      <p role="status" className="sr-only">
        {v.name || 'Tesla Vehicle'}: {TITLES[announced]}
      </p>
      <p className="flex justify-between gap-2 text-xs" aria-hidden="true">
        <span className="font-medium text-slate-700">{TITLES[state]}</span>
        {charging && v.minutesToFullCharge != null && v.minutesToFullCharge > 0 && (
          <span className="text-slate-500">{formatMinutes(v.minutesToFullCharge)} left</span>
        )}
        {state === 'asleep' && <span className="text-slate-400">No live data</span>}
      </p>
    </div>
  )
}
