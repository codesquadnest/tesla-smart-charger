import { useId, useState } from 'react'
import { Button } from '@/components/ui/Button'

interface Props {
  label: string
  unit: string
  min: number
  max: number
  /** What the car reports, or null when that is unknown. */
  current: number | null
  disabled?: boolean
  saving: boolean
  busy: boolean
  hint?: (value: number | null) => string | null
  onSave: (value: number, onSaved: () => void) => void
}

export function ValueSlider({
  label,
  unit,
  min,
  max,
  current,
  disabled = false,
  saving,
  busy,
  hint,
  onSave,
}: Props) {
  const id = useId()
  const [draft, setDraft] = useState<number | null>(null)
  const [saved, setSaved] = useState<number | null>(null)
  const [seen, setSeen] = useState(current)
  if (seen !== current) {
    setSeen(current)
    if (draft === saved) setDraft(null)
    setSaved(null)
  }

  const value = draft ?? current
  const changed = draft !== null && draft !== current && draft !== saved
  const locked = disabled || current === null
  const note = hint?.(value)

  return (
    <div>
      <div className="flex items-baseline justify-between">
        <label htmlFor={id} className="text-sm text-slate-600">
          {label}
        </label>
        <span className="text-base font-semibold text-slate-900">
          {value === null ? '—' : `${value}${unit}`}
        </span>
      </div>
      <input
        id={id}
        type="range"
        min={min}
        max={max}
        step={1}
        value={value ?? min}
        disabled={locked || saving}
        aria-valuetext={value === null ? 'unknown' : `${value}${unit}`}
        className="my-1 h-8 w-full cursor-pointer accent-brand-600 disabled:cursor-not-allowed disabled:opacity-40"
        onChange={(e) => setDraft(e.target.valueAsNumber)}
      />
      <div className="flex justify-between text-xs text-slate-500">
        <span>{`${min}${unit}`}</span>
        <span>{`${max}${unit}`}</span>
      </div>
      {note && <p className="mt-1 text-xs text-slate-500">{note}</p>}
      {changed && !locked && (
        <div className="mt-2 flex gap-2">
          <Button
            className="flex-1"
            loading={saving}
            disabled={busy}
            onClick={() => onSave(draft, () => setSaved(draft))}
          >
            {`Set to ${draft}${unit}`}
          </Button>
          <Button variant="secondary" disabled={saving} onClick={() => setDraft(null)}>
            Cancel
          </Button>
        </div>
      )}
    </div>
  )
}
