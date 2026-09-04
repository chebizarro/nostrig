import { useEffect, useRef, useState } from 'preact/hooks'
import type { TriageChoice } from '../../domain/mutation/triage-planner'

export type TriageAction = TriageChoice['action']

export function TriageActionDialog({ action, title, onConfirm, onClose }: { action: TriageAction; title: string; onConfirm: (choice: TriageChoice) => void; onClose: () => void }) {
  const [value, setValue] = useState('')
  const [extra, setExtra] = useState(title)
  const [reason, setReason] = useState(action === 'decline' ? 'out-of-scope' : action === 'snooze' ? 'deferred' : action === 'route' ? 'owned-elsewhere' : '')
  const region = useRef<HTMLElement>(null)
  const cancel = useRef<HTMLButtonElement>(null)
  useEffect(() => { const opener = document.activeElement as HTMLElement | null; cancel.current?.focus(); return () => opener?.focus() }, [])
  const needsValue = action === 'accept' || action === 'merge' || action === 'snooze' || action === 'route'
  const confirm = () => {
    if (action === 'accept') onConfirm({ action, taskId: value.trim(), title: extra.trim() })
    else if (action === 'merge') onConfirm({ action, taskId: value.trim() })
    else if (action === 'snooze') onConfirm({ action, until: Math.floor(new Date(value).getTime() / 1000), reason: reason as 'deferred' })
    else if (action === 'route') onConfirm({ action, queue: value.trim(), reason: reason as 'owned-elsewhere' })
    else if (action === 'decline') onConfirm({ action, reason: reason as 'out-of-scope' })
    else onConfirm({ action: 'withdraw' })
  }
  return <div class="dialog-backdrop"><section ref={region} role="dialog" aria-modal="true" aria-labelledby="triage-action-heading" class="conflict-dialog" onKeyDown={(event) => {
    if (event.key === 'Escape') { event.preventDefault(); onClose(); return }
    if (event.key !== 'Tab') return
    const controls = [...(region.current?.querySelectorAll<HTMLElement>('button:not([disabled]), input:not([disabled]), select:not([disabled])') ?? [])]
    const first = controls[0], last = controls[controls.length - 1]
    if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() } else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
  }}>
    <h3 id="triage-action-heading">{action === 'withdraw' ? 'Withdraw request' : `${action[0]?.toUpperCase()}${action.slice(1)} request`}</h3>
    <p>The displayed state changes only after this signed operation is observed and folded from relays.</p>
    {(action === 'decline' || action === 'snooze' || action === 'route') && <label>Reason <select value={reason} onChange={(event) => setReason(event.currentTarget.value)}>{(action === 'decline' ? ['duplicate','out-of-scope','not-reproducible','needs-more-information','spam','abuse'] : action === 'snooze' ? ['needs-more-information','deferred','capacity'] : ['out-of-scope','capacity','owned-elsewhere']).map((item) => <option value={item}>{item}</option>)}</select></label>}
    {action === 'accept' && <><label>Task ID <input value={value} onInput={(event) => setValue(event.currentTarget.value)} /></label><label>Task title <input value={extra} onInput={(event) => setExtra(event.currentTarget.value)} /></label></>}
    {action === 'merge' && <label>Surviving task ID <input value={value} onInput={(event) => setValue(event.currentTarget.value)} /></label>}
    {action === 'snooze' && <label>Snooze until <input type="datetime-local" value={value} onInput={(event) => setValue(event.currentTarget.value)} /></label>}
    {action === 'route' && <label>Queue <input value={value} onInput={(event) => setValue(event.currentTarget.value)} /></label>}
    <div class="dialog-actions"><button ref={cancel} type="button" onClick={onClose}>Cancel</button><button type="button" disabled={needsValue && value.trim() === ''} onClick={confirm}>Sign {action}</button></div>
  </section></div>
}
