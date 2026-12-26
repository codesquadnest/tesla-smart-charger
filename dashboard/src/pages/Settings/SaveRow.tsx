import { Save } from 'lucide-react'
import { Button } from '@/components/ui/Button'
import { useLocked } from '@/hooks/useLocked'

export function SaveRow({
  saving,
  saved,
  onSave,
  error,
}: {
  saving: boolean
  saved: boolean
  onSave: () => void
  error: unknown
}) {
  const locked = useLocked()

  return (
    <div className="flex items-center gap-4 mt-4">
      <Button onClick={onSave} loading={saving} disabled={locked} size="sm">
        <Save size={14} />
        Save
      </Button>
      {locked && <span className="text-xs text-slate-500">Sign in above to save.</span>}
      {saved && <span className="text-sm text-green-600">Saved!</span>}
      {Boolean(error) && (
        <span className="text-sm text-red-600">
          {error instanceof Error ? error.message : String(error)}
        </span>
      )}
    </div>
  )
}
