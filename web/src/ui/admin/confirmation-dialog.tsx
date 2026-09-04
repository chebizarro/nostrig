import { useEffect, useRef } from 'preact/hooks'

export function AdminConfirmationDialog({ label, onConfirm, onClose }: { label: string; onConfirm: () => void; onClose: () => void }) {
  const region = useRef<HTMLElement>(null)
  const cancel = useRef<HTMLButtonElement>(null)
  useEffect(() => { const opener = document.activeElement as HTMLElement | null; cancel.current?.focus(); return () => opener?.focus() }, [])
  return <div class="dialog-backdrop"><section ref={region} role="dialog" aria-modal="true" aria-labelledby="admin-confirm-heading" class="conflict-dialog" onKeyDown={(event) => {
    if (event.key === 'Escape') { event.preventDefault(); onClose(); return }
    if (event.key !== 'Tab') return
    const controls = [...(region.current?.querySelectorAll<HTMLElement>('button:not([disabled])') ?? [])]
    const first = controls[0], last = controls[controls.length - 1]
    if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
    else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
  }}>
    <h3 id="admin-confirm-heading">Confirm signed administration</h3><p>{label}</p>
    <p>The displayed snapshot changes only after the newly signed event is observed and projected from relays.</p>
    <div class="dialog-actions"><button ref={cancel} type="button" onClick={onClose}>Cancel</button><button type="button" onClick={onConfirm}>Sign and publish</button></div>
  </section></div>
}
