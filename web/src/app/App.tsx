import { useCallback, useEffect, useMemo, useState } from 'preact/hooks'
import { matchRoute, routeHref, type ProductRoute } from './router'
import { ProductShell } from '../ui/shell/ProductShell'
import { createSemanticCoreWorker, type SemanticCoreClient } from './worker-client'
import { UNPROVEN, configureCore, runQuery, syncCore, type QueryOutcome } from './session'
import { connectNip07, type Signer } from './identity-client'
import {
  EMPTY_SETTINGS,
  loadSettings,
  parseSettings,
  saveSettings,
  type Settings,
  type SettingsDraft,
} from './settings-client'
import { registerApplicationShell } from './pwa'
import { SettingsView } from '../ui/SettingsView'
import { InboxView, ScopeListView, TaskListView } from '../ui/views'
import { Board } from '../ui/board/board'
import { TaskWorkspaceView } from '../ui/task/task-workspace'
import { RoadmapView } from '../ui/roadmap/roadmap'
import { TriageQueue } from '../ui/triage/triage-queue'
import { IntakeDetail } from '../ui/triage/intake-detail'
import { AdminScreen } from '../ui/admin/admin-screen'
import type { RoadmapResult } from '../domain/entities/roadmap-types'
import type { IntakeQueueItem, TriageQueueModel } from '../domain/entities/intake-types'
import type { AdminSnapshot } from '../domain/entities/admin-types'
import { planAdminAction, signAdminPlan, withSignedAdminEvent, type AdminAction } from '../domain/mutation/admin-planner'
import type { ResolutionAvailability, WorkspaceConflict } from '../ui/task/conflict-resolution-dialog'
import { QualifiedView } from '../ui/components/qualified-view'
import { CommentForm, CreateTaskForm, MutationOutcomeNotice, QueueView, TransitionControl } from '../ui/mutations'
import { describeDisposition, openMutationSession, type MutationSession } from './mutations'
import { planConflictResolution } from '../domain/mutation/conflict-planner'
import { planBoardMove } from '../domain/mutation/board-move-planner'
import { planTriageAction, signTriagePlan, withSignedTriageEvent, type TriageChoice } from '../domain/mutation/triage-planner'
import type { FreshnessEvidence } from '../domain/store/evidence'
import type {
  BoardModel,
  BoardTask,
  InboxEntry,
  QueueEntrySummary,
  ScopeSummary,
  TaskSummary,
  TaskWorkspace,
} from '../worker/messages'

/**
 * The foundation shell.
 *
 * Two rules shape it. The app is unconfigured until an operator names a
 * repository, because guessing one would mean reading somebody's project
 * unasked. And every view renders from an answer that carries its own evidence,
 * so no screen can show a list without also showing how far that list can be
 * relied on.
 */
export function App() {
  const [route, setRoute] = useState<ProductRoute | null>(() => matchRoute(window.location.pathname))
  const [initialSettings] = useState(loadInitialSettings)
  const [settings, setSettings] = useState<Settings>(initialSettings.settings)
  const [configured, setConfigured] = useState(false)
  const [settingsError, setSettingsError] = useState<string | null>(null)
  const [signer, setSigner] = useState<Signer | null>(null)
  const [signerError, setSignerError] = useState<string | null>(null)
  const [syncing, setSyncing] = useState(false)
  const [applyUpdate, setApplyUpdate] = useState<(() => void) | null>(null)
  const [tasks, setTasks] = useState<QueryOutcome<TaskSummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [workspace, setWorkspace] = useState<QueryOutcome<TaskWorkspace>>({ payload: null, evidence: UNPROVEN, error: null })
  const [board, setBoard] = useState<QueryOutcome<BoardModel>>({ payload: null, evidence: UNPROVEN, error: null })
  const [roadmap, setRoadmap] = useState<QueryOutcome<RoadmapResult>>({ payload: null, evidence: UNPROVEN, error: null })
  const [triage, setTriage] = useState<QueryOutcome<TriageQueueModel>>({ payload: null, evidence: UNPROVEN, error: null })
  const [intake, setIntake] = useState<QueryOutcome<IntakeQueueItem>>({ payload: null, evidence: UNPROVEN, error: null })
  const [admin, setAdmin] = useState<QueryOutcome<AdminSnapshot>>({ payload: null, evidence: UNPROVEN, error: null })
  const [pendingMoves, setPendingMoves] = useState<Readonly<Record<string, string>>>({})
  const [projects, setProjects] = useState<QueryOutcome<ScopeSummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [cycles, setCycles] = useState<QueryOutcome<ScopeSummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [inbox, setInbox] = useState<QueryOutcome<InboxEntry[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [queue, setQueue] = useState<QueryOutcome<QueueEntrySummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [mutations, setMutations] = useState<MutationSession | null>(null)
  const [outcome, setOutcome] = useState<string | null>(null)
  const [mutating, setMutating] = useState(false)
  const [online, setOnline] = useState(() => navigator.onLine)

  const client: SemanticCoreClient = useMemo(() => createSemanticCoreWorker(), [])
  useEffect(() => () => client.close(), [client])

  const navigate = useCallback((target: ProductRoute) => {
    window.history.pushState(null, '', routeHref(target))
    setRoute(target)
  }, [])

  useEffect(() => {
    const apply = registerApplicationShell(() => setApplyUpdate(() => apply))
  }, [])

  useEffect(() => {
    const onPopState = () => setRoute(matchRoute(window.location.pathname))
    window.addEventListener('popstate', onPopState)
    return () => window.removeEventListener('popstate', onPopState)
  }, [])

  const apply = useCallback(
    async (next: Settings, recipient: string | null) => {
      const failure = await configureCore(client, next, recipient)
      setSettingsError(failure)
      setConfigured(failure === null)
      return failure === null
    },
    [client],
  )

  // Reconfiguring on a stored setting is what makes an offline reload work: the
  // Worker reopens the cache and every view answers from it, qualified as stale
  // rather than presented as current.
  useEffect(() => {
    if (settings.repository.length === 0) {
      return
    }
    void apply(settings, signer?.pubkey ?? null)
  }, [apply, settings, signer])

  const refresh = useCallback(async () => {
    if (!configured) {
      return
    }
    setTasks(await runQuery<TaskSummary[]>(client, 'tasks'))
    setBoard(await runQuery<BoardModel>(
      client,
      route?.name === 'board' && route.view !== undefined ? 'saved-view-board' : 'workflow-board',
      route?.name === 'board' && route.view !== undefined ? { viewId: route.view } : undefined,
    ))
    setRoadmap(await runQuery<RoadmapResult>(client, 'roadmap'))
    setTriage(await runQuery<TriageQueueModel>(client, 'triage'))
    if (route?.name === 'admin') setAdmin(await runQuery<AdminSnapshot>(client, 'admin-snapshot'))
    if (route?.name === 'triage' && route.intakeId !== undefined) {
      setIntake(await runQuery<IntakeQueueItem>(client, 'intake-detail', { intakeId: route.intakeId }))
    }
    setProjects(await runQuery<ScopeSummary[]>(client, 'projects'))
    setCycles(await runQuery<ScopeSummary[]>(client, 'cycles'))
    setInbox(await runQuery<InboxEntry[]>(client, 'inbox'))
    setQueue(await runQuery<QueueEntrySummary[]>(client, 'queue'))
    if (route?.name === 'task') {
      setWorkspace(await runQuery<TaskWorkspace>(client, 'task-workspace', { taskId: route.taskId }))
    }
  }, [client, configured, route])

  useEffect(() => {
    void refresh()
  }, [refresh])

  useEffect(() => {
    const update = () => setOnline(navigator.onLine)
    window.addEventListener('online', update)
    window.addEventListener('offline', update)
    return () => {
      window.removeEventListener('online', update)
      window.removeEventListener('offline', update)
    }
  }, [])

  // The mutation transport opens only once there is an identity to sign with
  // and a repository to address. Anything less and there is no command to build.
  useEffect(() => {
    if (signer === null || settings.repository.length === 0) {
      return
    }
    let session: MutationSession | null = null
    let cancelled = false
    void openMutationSession(settings, signer).then((opened) => {
      if (cancelled) {
        opened.close()
        return
      }
      session = opened
      setMutations(opened)
    })
    return () => {
      cancelled = true
      session?.close()
      setMutations(null)
    }
  }, [settings, signer])

  const runMutation = useCallback(
    async (run: (session: MutationSession) => Promise<string>) => {
      if (mutations === null) {
        setOutcome('Connect a signer and configure a coordinator before submitting a command.')
        return
      }
      setMutating(true)
      try {
        setOutcome(await run(mutations))
      } catch (error) {
        setOutcome((error as Error).message)
      } finally {
        setMutating(false)
        await refresh()
      }
    },
    [mutations, refresh],
  )

  const onSync = useCallback(async () => {
    setSyncing(true)
    await syncCore(client)
    await refresh()
    setSyncing(false)
  }, [client, refresh])

  const onSave = useCallback(
    (draft: SettingsDraft) => {
      try {
        const next = parseSettings(draft)
        saveSettings(window.localStorage, next)
        setSettings(next)
        setSettingsError(null)
      } catch (error) {
        setSettingsError((error as Error).message)
      }
    },
    [],
  )

  const onConnectNip07 = useCallback(async () => {
    try {
      setSigner(await connectNip07(window as never))
      setSignerError(null)
    } catch (error) {
      setSignerError((error as Error).message)
    }
  }, [])

  const onConnectNip46 = useCallback((uri: string) => {
    // A remote signer needs a live NIP-46 transport, which arrives with the
    // caller-signed command path. Refusing clearly beats a button that appears
    // to work and quietly does nothing.
    setSignerError(
      uri.trim().length === 0
        ? 'paste a bunker:// URI from your remote signer'
        : 'remote signing connects with the caller-signed command transport; it is not wired in the read foundation yet',
    )
  }, [])

  const onDisconnect = useCallback(async () => {
    await signer?.disconnect()
    setSigner(null)
    setSignerError(null)
  }, [signer])

  const conflictAvailability = useCallback((conflict: WorkspaceConflict): ResolutionAvailability => {
    const availability = (side: 'winner' | 'loser') => {
      if (workspace.payload === null) return { automatic: false, reason: 'workspace unavailable' }
      const plan = planConflictResolution(workspace.payload, conflict, {
        side,
        observedCheckpointEventId: workspace.payload.checkpointEventId,
        online,
      })
      return plan.kind === 'task-update'
        ? { automatic: true, reason: null }
        : { automatic: false, reason: plan.reason }
    }
    return { winner: availability('winner'), loser: availability('loser') }
  }, [online, workspace])

  const resolveConflict = useCallback((conflict: WorkspaceConflict, side: 'winner' | 'loser') => {
    if (workspace.payload === null) return
    const plan = planConflictResolution(workspace.payload, conflict, {
      side,
      observedCheckpointEventId: workspace.payload.checkpointEventId,
      online,
    })
    if (plan.kind === 'manual-only') {
      setOutcome(`Manual resolution required: ${plan.reason}`)
      return
    }
    void runMutation(async (session) => describeDisposition(await session.service.submit({
      cliOperation: plan.cliOperation,
      params: plan.params,
      expectedBaseEventId: plan.params.base_event_id as string,
    })))
  }, [online, runMutation, workspace])

  const moveTask = useCallback((task: BoardTask, targetStateId: string) => {
    if (board.payload === null) return
    const target = board.payload.workflowStates.find((state) => state.id === targetStateId)
    if (target === undefined) {
      setOutcome('The target workflow state is not part of the observed workflow revision.')
      return
    }
    const plan = planBoardMove(task, target, {
      eventId: board.payload.sourceRevision,
      observedTaskCheckpointEventId: task.checkpointEventId,
      online,
    })
    if ('refusal' in plan) {
      setOutcome(plan.refusal)
      return
    }
    if (mutations === null) {
      setOutcome('Connect a signer and configure a coordinator before submitting a command.')
      return
    }
    setPendingMoves((current) => ({ ...current, [task.taskId]: target.name }))
    setMutating(true)
    void mutations.service.submit({
      cliOperation: plan.cliOperation,
      params: plan.params,
      expectedBaseEventId: plan.expectedBaseEventId,
    }).then((disposition) => {
      setOutcome(describeDisposition(disposition))
      if (disposition.kind === 'refused' || disposition.kind === 'rejected' || disposition.kind === 'conflicted') {
        setPendingMoves((current) => {
          const next = { ...current }
          delete next[task.taskId]
          return next
        })
      }
    }).catch((error) => setOutcome((error as Error).message)).finally(async () => {
      setMutating(false)
      await refresh()
    })
  }, [board, mutations, online, refresh])

  const actOnIntake = useCallback((choice: TriageChoice) => {
    if (intake.payload === null) return
    const plan = planTriageAction(intake.payload, choice, {
      repository: settings.repository,
      observedRevision: intake.payload.currentRevision,
      evidenceComplete: intake.evidence.coverage === 'complete' && triage.payload?.complete === true,
      online,
      canTriage: triage.payload?.canTriage === true,
      signerPubkey: signer?.pubkey ?? null,
      createdAt: Math.floor(Date.now() / 1000),
    })
    if (plan.kind === 'refused') { setOutcome(plan.reason); return }
    if (signer === null || mutations === null) { setOutcome('Connect a signer before acting.'); return }
    setMutating(true)
    void signTriagePlan(plan, signer).then(async (event) => {
      if (plan.kind === 'direct') {
        const published = await mutations.publishDirect(event)
        setOutcome(published.kind === 'accepted' ? 'Withdrawal published. It remains unchanged here until observed and folded from relays.' : published.reason)
      } else {
        const disposition = await mutations.service.submit({ cliOperation: plan.cliOperation, params: withSignedTriageEvent(plan, event), expectedBaseEventId: intake.payload!.currentRevision })
        setOutcome(describeDisposition(disposition))
      }
    }).catch((error) => setOutcome((error as Error).message)).finally(async () => { setMutating(false); await refresh() })
  }, [intake, mutations, online, refresh, settings.repository, signer, triage])

  const runAdminAction = useCallback((action: AdminAction) => {
    if (admin.payload === null) return
    const plan = planAdminAction(admin.payload, action, {
      online, signerPubkey: signer?.pubkey ?? null, configuredCoordinator: settings.coordinator ?? '',
      createdAt: Math.floor(Date.now() / 1000),
    })
    if (plan.kind === 'refused') { setOutcome(plan.reason); return }
    if (signer === null || mutations === null) { setOutcome('Connect a signer before acting.'); return }
    setMutating(true)
    void signAdminPlan(plan, signer).then(async (event) => {
      const disposition = await mutations.service.submit({
        cliOperation: plan.cliOperation,
        params: withSignedAdminEvent(plan, event),
      })
      setOutcome(`${describeDisposition(disposition)} The administrative snapshot remains unchanged until the signed event is observed and projected from relays.`)
    }).catch((error) => setOutcome((error as Error).message)).finally(async () => { setMutating(false); await refresh() })
  }, [admin, mutations, online, refresh, settings.coordinator, signer])

  useEffect(() => {
    if (board.payload === null) return
    setPendingMoves((current) => {
      const next = { ...current }
      let changed = false
      for (const task of board.payload?.tasks ?? []) {
        const pending = current[task.taskId]
        const observed = board.payload?.workflowStates.find((state) => state.id === task.workflowStateId)?.name
        if (pending !== undefined && pending === observed) {
          delete next[task.taskId]
          changed = true
        }
      }
      return changed ? next : current
    })
  }, [board.payload])

  return (
    <ProductShell
      route={route}
      onNavigate={navigate}
      status={(
        <>
          <span data-testid="repository-status">
            {settings.repository.length === 0 ? 'no repository configured' : settings.repository}
          </span>
          <button type="button" onClick={onSync} disabled={!configured || syncing} data-testid="sync">
            {syncing ? 'syncing…' : 'sync'}
          </button>
        </>
      )}
    >
      {applyUpdate !== null && (
        <p class="notice" role="status" data-testid="update-available">
          A new version of the application shell is available.{' '}
          <button type="button" onClick={applyUpdate}>reload</button>
        </p>
      )}
      {renderRoute()}
    </ProductShell>
  )

  function renderRoute() {
    if (initialSettings.storageError !== null) {
      return (
        <section aria-labelledby="storage-heading">
          <h2 id="storage-heading" data-route-heading>Local storage unavailable</h2>
          <QualifiedView state={{ kind: 'fatal-storage', evidence: UNPROVEN, message: initialSettings.storageError }} />
        </section>
      )
    }
    if (route === null) {
      return <section aria-labelledby="unknown-heading"><h2 id="unknown-heading" data-route-heading>Unknown address</h2><p>This address does not name a view.</p></section>
    }
    if (route.name === 'settings' && route.section === undefined) {
      return (
        <SettingsView
          settings={settings}
          signer={signer}
          error={settingsError}
          signerError={signerError}
          onSave={onSave}
          onConnectNip07={() => void onConnectNip07()}
          onConnectNip46={onConnectNip46}
          onDisconnect={() => void onDisconnect()}
        />
      )
    }
    if (route.name === 'settings' && route.section !== undefined) {
      const label = route.name[0]?.toUpperCase() + route.name.slice(1)
      return (
        <section aria-labelledby="placeholder-heading" data-testid="route-placeholder">
          <h2 id="placeholder-heading" data-route-heading>{label}</h2>
          <p>This product surface is not implemented yet. No relay query was issued for it.</p>
        </section>
      )
    }
    if (settings.repository.length === 0) {
      return (
        <section aria-labelledby="unconfigured-heading">
          <h2 id="unconfigured-heading" data-route-heading>{route.name[0]?.toUpperCase() + route.name.slice(1)}</h2>
          <p data-testid="unconfigured">
          No repository is configured, so no relay has been asked anything and nothing has been
          proven. Name one in{' '}
          <a
            href={routeHref({ name: 'settings' })}
            onClick={(event) => {
              event.preventDefault()
              navigate({ name: 'settings' })
            }}
          >
            settings
          </a>
          .
          </p>
        </section>
      )
    }
    switch (route.name) {
      case 'admin':
        return <><AdminScreen snapshot={admin.payload} evidence={evidenceOf(admin)} section={route.section} busy={mutating} onNavigate={(section) => navigate({ name: 'admin', section })} onAction={runAdminAction} /><MutationOutcomeNotice outcome={outcome} /></>
      case 'tasks':
        return (
          <TaskListView
            tasks={tasks.payload ?? []}
            evidence={evidenceOf(tasks)}
            onOpen={(taskId) => navigate({ name: 'task', taskId })}
          />
        )
      case 'task':
        return (
          <>
            <TaskWorkspaceView
              workspace={workspace.payload}
              taskId={route.taskId}
              evidence={evidenceOf(workspace)}
              onBack={() => navigate({ name: 'tasks' })}
              availabilityFor={conflictAvailability}
              onResolve={resolveConflict}
            />
            <MutationOutcomeNotice outcome={outcome} />
            {workspace.payload !== null && (
              <>
                <CommentForm
                  disabled={mutations === null || mutating}
                  onComment={(body) =>
                    void runMutation(async (session) =>
                      describeDisposition(
                        await session.service.submit({
                          cliOperation: 'task-comment-add',
                          params: { task_id: route.taskId, body },
                        }),
                      ),
                    )
                  }
                />
                <TransitionControl
                  task={workspace.payload.task}
                  states={(board.payload?.workflowStates ?? []).map((state) => ({
                    id: state.id,
                    name: state.name,
                  }))}
                  online={online}
                  disabled={mutations === null || mutating}
                  onTransition={(status) =>
                    void runMutation(async (session) =>
                      describeDisposition(
                        await session.service.submit({
                          cliOperation: 'task-update',
                          params: { task_id: route.taskId, status },
                        }),
                      ),
                    )
                  }
                />
              </>
            )}
          </>
        )
      case 'board':
        return (
          <Board
            model={board.payload}
            evidence={evidenceOf(board)}
            pendingMoves={pendingMoves}
            onOpen={(taskId) => navigate({ name: 'task', taskId })}
            onPlanMove={moveTask}
          />
        )
      case 'roadmap':
        return <RoadmapView result={roadmap.payload} evidence={evidenceOf(roadmap)} />
      case 'triage':
        return <>
          {route.intakeId === undefined
            ? <TriageQueue model={triage.payload} evidence={evidenceOf(triage)} onOpen={(intakeId) => navigate({ name: 'triage', intakeId })} />
            : <IntakeDetail item={intake.payload} evidence={evidenceOf(intake)} canTriage={triage.payload?.canTriage === true} onBack={() => navigate({ name: 'triage' })} onAction={actOnIntake} />}
          <MutationOutcomeNotice outcome={outcome} />
        </>
      case 'project':
        return <RoadmapView result={roadmap.payload} evidence={evidenceOf(roadmap)} scope={{ kind: 'project', id: route.projectId }} />
      case 'cycle':
        return <RoadmapView result={roadmap.payload} evidence={evidenceOf(roadmap)} scope={{ kind: 'cycle', id: route.cycleId }} />
      case 'projects':
        return (
          <ScopeListView
            heading="Projects"
            noun="project"
            scopes={projects.payload ?? []}
            evidence={evidenceOf(projects)}
            onOpen={(projectId) => navigate({ name: 'project', projectId })}
          />
        )
      case 'cycles':
        return (
          <ScopeListView
            heading="Cycles"
            noun="cycle"
            scopes={cycles.payload ?? []}
            evidence={evidenceOf(cycles)}
            onOpen={(cycleId) => navigate({ name: 'cycle', cycleId })}
          />
        )
      case 'inbox':
        return (
          <InboxView
            entries={inbox.payload ?? []}
            evidence={evidenceOf(inbox)}
            authenticated={signer !== null}
          />
        )
      case 'outbox':
        return (
          <>
            <MutationOutcomeNotice outcome={outcome} />
            <QueueView
              entries={queue.payload ?? []}
              busy={mutating}
              onFlush={() =>
                void runMutation(async (session) => {
                  const dispositions = await session.service.flush()
                  if (dispositions.length === 0) {
                    return 'Nothing was owing an outcome.'
                  }
                  return dispositions.map(describeDisposition).join(' ')
                })
              }
              onRebase={(queueId) =>
                void runMutation(async (session) =>
                  describeDisposition(await session.service.rebase(queueId)),
                )
              }
            />
            <CreateTaskForm
              disabled={mutations === null || mutating}
              disabledReason={
                mutations === null ? 'Connect a signer and configure a coordinator first.' : null
              }
              onCreate={(input) =>
                void runMutation(async (session) =>
                  describeDisposition(
                    await session.service.submit({
                      cliOperation: 'task-create',
                      params: {
                        task_id: input.taskId,
                        title: input.title,
                        ...(input.description.length === 0 ? {} : { description: input.description }),
                      },
                    }),
                  ),
                )
              }
            />
          </>
        )
    }
  }
}

function loadInitialSettings(): { settings: Settings; storageError: string | null } {
  try {
    return { settings: loadSettings(window.localStorage) ?? EMPTY_SETTINGS, storageError: null }
  } catch (error) {
    return {
      settings: EMPTY_SETTINGS,
      storageError: `Manifest could not read local settings: ${(error as Error).message}`,
    }
  }
}

/** A failed query is unproven, never quietly complete. */
function evidenceOf(outcome: QueryOutcome<unknown>): FreshnessEvidence {
  return outcome.error === null ? outcome.evidence : UNPROVEN
}
