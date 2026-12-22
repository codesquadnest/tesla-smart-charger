import { BatteryMedium, Car, House, Sun, UtilityPole, type LucideIcon } from 'lucide-react'
import { Card } from '@/components/ui/Card'
import {
  DOT_SPACING,
  ageEnergy,
  carExceedsHome,
  describePowerError,
  estimateCarPower,
  flowDirection,
  flowDurationSecs,
  formatWatts,
  type CarEstimate,
} from '@/lib/energy'
import { cn, formatAge } from '@/lib/utils'
import type { EnergyStatus, PowerReading, VehicleStatus } from '@/lib/types'

interface Props {
  energy: EnergyStatus
  vehicles: VehicleStatus[]
  voltage: number
  secsSinceUpdate: number
}

interface FlowNode {
  key: string
  label: string
  icon: LucideIcon
  color: string
  x: number
  y: number
  labelY: number
  reading: PowerReading
  outward: boolean
  verified: boolean
  description: string
}

const HOME = { x: 160, y: 160, r: 36 }
const NODE_RADIUS = 31

function describe(reading: PowerReading, positive: string, negative: string): string {
  if (reading.state === 'pending') return 'Waiting for the first reading'
  if (reading.state === 'not_configured') return 'Not configured'
  if (reading.watts == null) return describePowerError(reading.error)
  if (reading.state === 'degraded') return `${describePowerError(reading.error)}, may read low`
  if (reading.state === 'stale') {
    const age = `Last read ${formatAge(reading.ageSecs)}`
    return reading.error ? `${describePowerError(reading.error)}. ${age}` : age
  }
  if (Math.abs(reading.watts) < 10) return 'Idle'
  return reading.watts > 0 ? positive : negative
}

function describeCar(car: CarEstimate, exceedsHome: boolean): string {
  if (car.reading.state === 'not_configured') return 'No vehicle enabled'
  if (car.reporting === 0) return 'No live vehicle data'
  if (car.supercharging > 0 && car.supercharging === car.charging) {
    return 'Supercharging, away from home'
  }
  if (car.reading.watts == null) return 'Charging, current unknown'
  if (car.reading.state === 'stale') return `Last read ${formatAge(car.reading.ageSecs)}`
  if (exceedsHome) return 'More than the home is using — may be charging elsewhere'
  const partial = car.reporting < car.total ? ` (${car.reporting} of ${car.total} reporting)` : ''
  if (car.supercharging > 0) return `Charging${partial}. Leaves out ${car.supercharging} Supercharging`
  return `${car.charging > 0 ? 'Charging' : 'Not charging'}${partial}`
}

function amount(reading: PowerReading, estimate = false): string {
  if (reading.watts == null) return '—'
  const value = formatWatts(Math.abs(reading.watts))
  return estimate && reading.watts > 0 ? `~${value}` : value
}

export function EnergyFlowCard({ energy: lastEnergy, vehicles, voltage, secsSinceUpdate }: Props) {
  const energy = ageEnergy(lastEnergy, secsSinceUpdate)
  const car = estimateCarPower(vehicles, voltage, secsSinceUpdate)
  const exceedsHome = carExceedsHome(car.reading, energy.home)
  const showSolar = energy.solar.state !== 'not_configured'
  const showBattery = energy.battery.state !== 'not_configured'

  const nodes: FlowNode[] = [
    ...(showSolar
      ? [{
          key: 'solar',
          label: 'Solar',
          icon: Sun,
          color: '#eda100',
          x: 160,
          y: 46,
          labelY: 9,
          reading: energy.solar,
          outward: false,
          verified: true,
          description: describe(energy.solar, 'Generating', 'Drawing power — check the invert setting'),
        }]
      : []),
    {
      key: 'grid',
      label: 'Grid',
      icon: UtilityPole,
      color: '#2a78d6',
      x: 40,
      y: 160,
      labelY: 208,
      reading: energy.grid,
      outward: false,
      verified: true,
      description: describe(energy.grid, 'Importing', 'Exporting'),
    },
    ...(showBattery
      ? [{
          key: 'battery',
          label: 'Battery',
          icon: BatteryMedium,
          color: '#1baf7a',
          x: 160,
          y: 274,
          labelY: 322,
          reading: energy.battery,
          outward: false,
          verified: true,
          description: describe(energy.battery, 'Discharging', 'Charging'),
        }]
      : []),
    {
      key: 'car',
      label: car.total > 1 ? 'Cars (est.)' : 'Car (est.)',
      icon: Car,
      color: '#4a3aa7',
      x: 280,
      y: 160,
      labelY: 208,
      reading: car.reading,
      outward: true,
      verified: !exceedsHome,
      description: describeCar(car, exceedsHome),
    },
  ]

  const homeDescription = describe(energy.home, 'Total use, including the car', '')

  const top = showSolar ? 0 : 112
  const bottom = showBattery ? 328 : 214
  const summary = [
    ...nodes.map((n) => `${n.label}: ${amount(n.reading, n.key === 'car')}, ${n.description}`),
    `Home: ${amount(energy.home)}, ${homeDescription}`,
  ].join('. ')

  return (
    <Card className="max-sm:px-3">
      <h2 className="text-base font-semibold text-slate-900 mb-4">Energy flow</h2>
      <div className="grid gap-6 lg:grid-cols-2 lg:items-center">
        <svg
          viewBox={`6 ${top} 308 ${bottom - top}`}
          role="img"
          aria-label={summary}
          className="w-full max-w-md mx-auto"
        >
          {nodes.map((n) => (
            <FlowLine key={n.key} node={n} />
          ))}
          {nodes.map((n) => (
            <NodeCircle
              key={n.key}
              x={n.x}
              y={n.y}
              r={NODE_RADIUS}
              color={n.color}
              icon={n.icon}
              label={n.label}
              labelY={n.labelY}
              value={amount(n.reading)}
              dimmed={n.reading.state !== 'ok'}
            />
          ))}
          <NodeCircle
            x={HOME.x}
            y={HOME.y}
            r={HOME.r}
            color="#475569"
            icon={House}
            value={amount(energy.home)}
            dimmed={energy.home.state !== 'ok'}
          />
        </svg>

        <dl className="divide-y divide-slate-100 text-sm">
          {nodes.map((n) => (
            <ReadingRow
              key={n.key}
              label={n.label}
              color={n.color}
              value={amount(n.reading, n.key === 'car')}
              description={n.description}
            />
          ))}
          <ReadingRow
            label="Home"
            color="#475569"
            value={amount(energy.home)}
            description={homeDescription}
          />
        </dl>
      </div>
      <p className="text-xs text-slate-500 mt-4">
        Home is calculated from the meters. Car power is an estimate: reported amps × {voltage} V on
        one phase, so three-phase charging reads low.
      </p>
    </Card>
  )
}

function FlowLine({ node }: { node: FlowNode }) {
  const dx = Math.sign(HOME.x - node.x)
  const dy = Math.sign(HOME.y - node.y)
  const start = { x: node.x + dx * (NODE_RADIUS + 5), y: node.y + dy * (NODE_RADIUS + 5) }
  const end = { x: HOME.x - dx * (HOME.r + 5), y: HOME.y - dy * (HOME.r + 5) }
  const measured = node.verified ? flowDirection(node.reading) : 0
  const direction = node.outward ? -measured : measured
  const path = `M${start.x} ${start.y}L${end.x} ${end.y}`

  if (direction === 0) {
    return (
      <path
        d={path}
        data-flow={node.key}
        data-direction="none"
        stroke="#cbd5e1"
        strokeWidth={2}
        strokeDasharray={node.reading.state === 'ok' ? undefined : '3 5'}
      />
    )
  }

  const tip = direction > 0 ? end : start
  const ux = dx * direction
  const uy = dy * direction
  const back = { x: tip.x - ux * 7, y: tip.y - uy * 7 }
  const arrow = `M${back.x - uy * 5} ${back.y - ux * 5}L${tip.x} ${tip.y}L${back.x + uy * 5} ${back.y + ux * 5}`

  return (
    <g data-flow={node.key} data-direction={direction > 0 ? 'to-home' : 'from-home'} fill="none">
      <path d={path} stroke={node.color} strokeWidth={2} opacity={0.25} />
      <path
        d={path}
        stroke={node.color}
        strokeWidth={5}
        strokeLinecap="round"
        strokeDasharray={`0.1 ${DOT_SPACING - 0.1}`}
        className={cn('energy-flow', direction < 0 && 'energy-flow-reverse')}
        style={{ animationDuration: `${flowDurationSecs(node.reading.watts ?? 0)}s` }}
      />
      <path d={arrow} stroke={node.color} strokeWidth={2} strokeLinecap="round" strokeLinejoin="round" />
    </g>
  )
}

interface NodeCircleProps {
  x: number
  y: number
  r: number
  color: string
  icon: LucideIcon
  value: string
  label?: string
  labelY?: number
  dimmed: boolean
}

function NodeCircle({ x, y, r, color, icon: Icon, value, label, labelY, dimmed }: NodeCircleProps) {
  return (
    <g>
      <circle
        cx={x}
        cy={y}
        r={r}
        fill="#ffffff"
        stroke={dimmed ? '#cbd5e1' : color}
        strokeWidth={2}
      />
      <Icon x={x - 9} y={y - 21} width={18} height={18} color={dimmed ? '#94a3b8' : color} />
      <text
        x={x}
        y={y + 13}
        textAnchor="middle"
        className={cn('text-[13px] font-semibold', dimmed ? 'fill-slate-500' : 'fill-slate-900')}
      >
        {value}
      </text>
      {label && (
        <text x={x} y={labelY} textAnchor="middle" className="text-[12px] fill-slate-600">
          {label}
        </text>
      )}
    </g>
  )
}

interface ReadingRowProps {
  label: string
  color: string
  value: string
  description: string
}

function ReadingRow({ label, color, value, description }: ReadingRowProps) {
  return (
    <div className="flex items-start justify-between gap-4 py-2">
      <dt className="flex items-center gap-2 text-slate-600 shrink-0">
        <span className="w-2.5 h-2.5 rounded-full" style={{ backgroundColor: color }} />
        {label}
      </dt>
      <dd className="text-right">
        <span className="font-semibold text-slate-900">{value}</span>
        <span className="block text-xs text-slate-500">{description}</span>
      </dd>
    </div>
  )
}
