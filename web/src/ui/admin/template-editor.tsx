import { useState } from 'preact/hooks'
import type { AdminAction } from '../../domain/mutation/admin-planner'
import type { TemplateAdminRow } from '../../domain/entities/admin-types'

export function TemplateEditor({ row, disabled, onConfirm }: { row: TemplateAdminRow; disabled: boolean; onConfirm: (action: AdminAction, label: string) => void }) {
  const [name, setName] = useState(row.template.name)
  const [description, setDescription] = useState(row.template.description ?? '')
  return <form onSubmit={(event) => { event.preventDefault(); onConfirm({ type: 'publish-template', template: row, name, description }, `Publish template update for ${row.template.template_id}`) }}>
    <fieldset disabled={disabled}><legend>Template <code>{row.template.template_id}</code> ({row.template.variant})</legend>
      <p>Observed revision: <strong>{row.template.name}</strong></p>
      <label>Name <input value={name} onInput={(event) => setName(event.currentTarget.value)} required /></label>
      <label>Description <textarea value={description} onInput={(event) => setDescription(event.currentTarget.value)} /></label>
      <button type="submit">Review template update</button>
    </fieldset>
  </form>
}
