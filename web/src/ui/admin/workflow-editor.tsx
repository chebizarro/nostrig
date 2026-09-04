import { useState } from 'preact/hooks'
import type { AdminAction } from '../../domain/mutation/admin-planner'
import type { WorkflowAdminRow } from '../../domain/entities/admin-types'

export function WorkflowEditor({ workflow, disabled, onConfirm }: { workflow: WorkflowAdminRow; disabled: boolean; onConfirm: (action: AdminAction, label: string) => void }) {
  const [names, setNames] = useState<Readonly<Record<string, string>>>(() => Object.fromEntries(workflow.states.map((state) => [state.id, state.name])))
  return <form onSubmit={(event) => { event.preventDefault(); onConfirm({ type: 'publish-workflow', workflow, stateNames: names }, `Publish workflow update for ${workflow.scope}`) }}>
    <fieldset disabled={disabled}><legend>Workflow for <code>{workflow.scope}</code></legend>
      <p>Observed state names: <strong>{workflow.states.map((state) => state.name).join(', ')}</strong></p>
      <table><caption>Typed workflow states</caption><thead><tr><th scope="col">ID</th><th scope="col">Category</th><th scope="col">Display name</th></tr></thead><tbody>
        {workflow.states.map((state) => <tr key={state.id}><th scope="row"><code>{state.id}</code></th><td>{state.category}</td><td><label><span class="visually-hidden">Name for {state.id}</span><input value={names[state.id] ?? ''} onInput={(event) => setNames((current) => ({ ...current, [state.id]: event.currentTarget.value }))} required /></label></td></tr>)}
      </tbody></table><button type="submit">Review workflow update</button>
    </fieldset>
  </form>
}
