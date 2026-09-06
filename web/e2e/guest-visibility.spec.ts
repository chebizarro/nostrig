import { expect, test } from '@playwright/test'

const origin = 'http://127.0.0.1:4173'
const owner = 'a'.repeat(64)
const guest = 'b'.repeat(64)
const repository = `30617:${owner}:guest-e2e`
const evidence = { coverage: 'complete', reasons: [], relays: ['wss://relay.invalid'], relaysAnswering: ['wss://relay.invalid'], filterDigests: ['guest'], lastSuccessAt: 1, highWaterCreatedAt: 1 }

test('guest identity sees exactly two granted tasks and no unrelated surface counts', async ({ page, context }) => {
  const forbidden: string[] = []
  await context.route('**/*', async (route) => { const url = new URL(route.request().url()); if (url.origin !== origin) { forbidden.push(url.href); await route.abort('blockedbyclient') } else await route.continue() })
  await page.addInitScript(({ repo, pubkey, qualified }) => {
    const makeTask = (taskId: string) => ({ taskId, displayLabel: taskId, aliasStanding: 'canonical-id', certifiedAlias: null, otherAliases: [], title: `Granted ${taskId}`, status: 'open', statusCategory: 'unstarted', workflowStateId: null, assignee: null, cycleId: null, projectIds: [], updatedAt: 1, completeness: 'complete', completenessReason: 'complete', foldSource: 'history', conflictCount: 0, pendingOperationCount: 0, checkpointEventId: 'c'.repeat(64) })
    const tasks = [makeTask('task-1'), makeTask('task-2')]
    class WorkerMock {
      listeners: Array<(event: MessageEvent) => void> = []
      addEventListener(_type: string, listener: (event: MessageEvent) => void) { this.listeners.push(listener) }
      postMessage(request: any) {
        const emptyRoadmap = { rows: [], rollups: [], unscheduled_task_ids: [], complete: true }
        const board = { kind: 'workflow', name: 'Guest tasks', sourceRevision: 'r', columns: [{ id: 'open', name: 'Open', category: 'unstarted', disabled: false, unresolved: false, taskIds: tasks.map((item: any) => item.taskId), count: { value: 2, qualification: 'proven', reasons: [] } }], tasks, unknownTaskIds: [], truncated: false, count: { value: 2, qualification: 'proven', reasons: [] }, workflowStates: [], evidence: qualified }
        const payload = request.query === 'tasks' ? tasks : String(request.query).includes('board') ? board : request.query === 'roadmap' ? emptyRoadmap : request.query === 'customers' ? { visible: false, reason: 'guest profile', count: 0, rows: [], slaTiers: null, slaPolicyEventId: null, requests: [], evaluatedAt: 1 } : []
        const response = request.type === 'configure' ? { type: 'ready', requestId: request.requestId, semanticVersion: 'e2e', repository: repo, relays: ['wss://relay.invalid'], rebuilt: false } : { type: 'query-result', requestId: request.requestId, query: request.query, payload, coverage: qualified.coverage, evidence: qualified }
        queueMicrotask(() => this.listeners.forEach((listener) => listener({ data: response } as MessageEvent)))
      }
      terminate() {}
    }
    ;(window as any).Worker = WorkerMock
    ;(window as any).nostr = { getPublicKey: async () => pubkey, signEvent: async (event: any) => ({ ...event, pubkey, id: '1'.repeat(64), sig: '2'.repeat(128) }) }
  }, { repo: repository, pubkey: guest, qualified: evidence })
  await page.goto('/settings/connection')
  await page.getByTestId('repository-input').fill(repository); await page.getByTestId('relays-input').fill('wss://relay.invalid'); await page.getByTestId('coordinator-input').fill(owner); await page.getByTestId('save-settings').click()
  await page.goto('/tasks')
  await expect(page.getByText('Granted task-1')).toBeVisible(); await expect(page.getByText('Granted task-2')).toBeVisible(); await expect(page.getByText('Granted task-3')).toHaveCount(0)
  await page.goto('/board')
  await expect(page.getByText('Granted task-1')).toBeVisible(); await expect(page.getByText('Granted task-2')).toBeVisible(); await expect(page.getByText('Granted task-3')).toHaveCount(0)
  for (const path of ['/cycles/demo', '/dashboards', '/customers']) { await page.goto(path); await expect(page.locator('main')).not.toContainText('3') }
  expect(forbidden).toEqual([])
})
