interface Props {
  token?: string
}

export function OverloadExamples({ token = 'YOUR_TOKEN' }: Props) {
  const url = `${window.location.origin}/overload`
  return (
    <div className="space-y-2 text-xs text-slate-500">
      <p>With a header, if the caller supports it:</p>
      <Code>{`curl -H "Authorization: Bearer ${token}" ${url}`}</Code>
      <p>In the URL, for callers that cannot send headers, such as Shelly webhooks:</p>
      <Code>{`${url}?token=${token}`}</Code>
      <p>
        The app removes the token from its own logs, but a reverse proxy or the
        calling device may still log the full URL. Prefer the header.
      </p>
    </div>
  )
}

function Code({ children }: { children: string }) {
  return (
    <code className="block p-2 rounded-sm bg-slate-100 text-slate-700 break-all">{children}</code>
  )
}
