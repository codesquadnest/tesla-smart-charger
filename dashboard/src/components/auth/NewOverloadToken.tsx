import { useRef, useState } from 'react'
import { ApiError } from '@/api/client'
import { Copy } from 'lucide-react'
import { Alert } from '@/components/ui/Alert'
import { Button } from '@/components/ui/Button'
import { Input } from '@/components/ui/Input'
import { OverloadExamples } from './OverloadExamples'

interface Props {
  token: string
  replacing: boolean
  confirmLabel: string
  cancelLabel: string
  busy: boolean
  error: unknown
  onConfirm: () => void
  onRegenerate: () => void
  onCancel: () => void
}

export function NewOverloadToken({
  token,
  replacing,
  confirmLabel,
  cancelLabel,
  busy,
  error,
  onConfirm,
  onRegenerate,
  onCancel,
}: Props) {
  const expired = error instanceof ApiError && error.status === 409
  const box = useRef<HTMLDivElement>(null)
  const [copyStatus, setCopyStatus] = useState('')

  const copy = async () => {
    const input = box.current?.querySelector('input')
    input?.focus()
    input?.select()
    let copied: boolean
    try {
      if (navigator.clipboard) {
        await navigator.clipboard.writeText(token)
        copied = true
      } else {
        copied = document.execCommand('copy')
      }
    } catch {
      copied = false
    }
    setCopyStatus(copied ? 'Copied.' : 'Could not copy. Copy the selected text yourself.')
  }

  return (
    <div className="space-y-4">
      <Alert type="warning" title="Copy this token now">
        It is shown only once and is <strong>not active yet</strong>.{' '}
        {replacing
          ? 'The current token keeps working until you confirm, then stops.'
          : 'Calls to /overload are refused without it once you confirm.'}
      </Alert>
      <div ref={box} className="flex items-end gap-2">
        <div className="flex-1">
          <Input
            label="New overload token"
            className="font-mono"
            value={token}
            readOnly
            onFocus={(e) => e.target.select()}
          />
        </div>
        <Button variant="secondary" onClick={copy}>
          <Copy size={14} />
          Copy
        </Button>
      </div>
      <p role="status" className="text-xs text-slate-600">
        {copyStatus}
      </p>
      <OverloadExamples token={token} />
      {Boolean(error) && (
        <Alert type="error">{error instanceof Error ? error.message : String(error)}</Alert>
      )}
      <div className="flex flex-wrap gap-3">
        <Button variant="secondary" size="sm" onClick={onCancel} disabled={busy}>
          {cancelLabel}
        </Button>
        {expired ? (
          <Button size="sm" onClick={onRegenerate} loading={busy}>
            Generate a new token
          </Button>
        ) : (
          <Button size="sm" onClick={onConfirm} loading={busy}>
            {confirmLabel}
          </Button>
        )}
      </div>
    </div>
  )
}
