import { Save } from 'lucide-react'
import { Button } from '@/components/ui/Button'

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
  return (
    <div className="flex items-center gap-4 mt-4">
      <Button onClick={onSave} loading={saving} size="sm">
        <Save size={14} />
        Save
      </Button>
      {saved && <span className="text-sm text-green-600">Saved!</span>}
      {Boolean(error) && (
        <span className="text-sm text-red-600">
          {error instanceof Error ? error.message : String(error)}
        </span>
      )}
    </div>
  )
}
