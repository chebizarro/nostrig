import { useCallback, useEffect, useMemo, useRef, useState } from 'preact/hooks'
import { matchRoute, routeHref, type ProductRoute } from './router'
import { ProductShell } from '../ui/shell/ProductShell'
import { createSemanticCoreWorker, type SemanticCoreClient } from './worker-client'
import { PresenceClient } from './presence-client'
import { TabCoordinator } from './tab-coordinator'
import { TaskPresence } from '../ui/task/task-presence'
import type { TaskPresenceSnapshot } from '../worker/messages'
import { UNPROVEN, configureCore, reconfigureSession, runQuery, syncCore, type QueryOutcome } from './session'
import { connectNip07, connectNip46FromWindow, type Signer } from './identity-client'
import {
  EMPTY_SETTINGS,
  clearSettings,
  loadSettings,
  type Settings,
  type SettingsDraft,
} from './settings-client'
import { registerApplicationShell, type ApplicationShellState } from './pwa'
import { applyAppearance } from './appearance'
import { exportLocalDiagnostics, getStorageDiagnostics, resetLocalStorageData, type StorageDiagnostics, type StorageResetMode } from './storage-client'
import { SettingsView } from '../ui/SettingsView'
import { InboxView, ScopeListView, TaskListView } from '../ui/views'
import { DashboardDetailScreen, DashboardsScreen } from '../ui/dashboards/dashboards'
import { planDashboardDelete, planDashboardPublish, signDashboardPlan, withSignedDashboardEvent, type DashboardPlan } from '../domain/mutation/dashboard-planner'
import { Board } from '../ui/board/board'
import { TaskWorkspaceView } from '../ui/task/task-workspace'
import { RoadmapView } from '../ui/roadmap/roadmap'
import { TriageQueue } from '../ui/triage/triage-queue'
import { IntakeDetail } from '../ui/triage/intake-detail'
import { CustomersScreen } from '../ui/customers/customers-screen'
import type { CustomerDirectoryModel } from '../domain/entities/customer-directory-types'
import { AdminScreen } from '../ui/admin/admin-screen'
import type { RoadmapResult } from '../domain/entities/roadmap-types'
import type { IntakeQueueItem, TriageQueueModel } from '../domain/entities/intake-types'
import type { AdminSnapshot } from '../domain/entities/admin-types'
import { planAdminAction, signAdminPlan, withSignedAdminEvent, type AdminAction } from '../domain/mutation/admin-planner'
import { CONSENT_TTL_SECONDS, appInstallReturnUrl, planAppInstall, signAppInstallChallenge, type AppInstallRequest } from '../domain/mutation/app-install-planner'
import { consentNonce, handOffToInstallTarget } from './install-client'
import type { ResolutionAvailability, WorkspaceConflict } from '../ui/task/conflict-resolution-dialog'
import { QualifiedView } from '../ui/components/qualified-view'
import { CommentForm, CreateTaskForm, MutationOutcomeNotice, QueueView, TransitionControl } from '../ui/mutations'
import { describeDisposition, openMutationSession, type MutationSession } from './mutations'
import { derivePendingIntentOverlays, intentsForTask, type PendingIntentReceipt, type VolatileIntentReceipt } from './pending-intents'
import { planConflictResolution } from '../domain/mutation/conflict-planner'
import { planBoardMove } from '../domain/mutation/board-move-planner'
import { planTriageAction, signTriagePlan, withSignedTriageEvent, type TriageChoice } from '../domain/mutation/triage-planner'
import type { FreshnessEvidence } from './view-models'
import type {
  BoardModel,
  BoardTask,
  InboxEntry,
  QueueEntrySummary,
  RelayHealthView,
  ScopeSummary,
  TaskSummary,
  TaskWorkspace,
  DashboardRenderModel,
  DashboardSummary,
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
  const [shellState, setShellState] = useState<ApplicationShellState>({ lifecycle: 'installing', offline: !navigator.onLine, error: null })
  const [applyUpdate, setApplyUpdate] = useState<(() => void) | null>(null)
  const [storageDiagnostics, setStorageDiagnostics] = useState<StorageDiagnostics | null>(null)
  const [settingsStatus, setSettingsStatus] = useState<string | null>(null)
  const [tasks, setTasks] = useState<QueryOutcome<TaskSummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [workspace, setWorkspace] = useState<QueryOutcome<TaskWorkspace>>({ payload: null, evidence: UNPROVEN, error: null })
  const [board, setBoard] = useState<QueryOutcome<BoardModel>>({ payload: null, evidence: UNPROVEN, error: null })
  const [roadmap, setRoadmap] = useState<QueryOutcome<RoadmapResult>>({ payload: null, evidence: UNPROVEN, error: null })
  const [triage, setTriage] = useState<QueryOutcome<TriageQueueModel>>({ payload: null, evidence: UNPROVEN, error: null })
  const [customers, setCustomers] = useState<QueryOutcome<CustomerDirectoryModel>>({ payload: null, evidence: UNPROVEN, error: null })
  const [intake, setIntake] = useState<QueryOutcome<IntakeQueueItem>>({ payload: null, evidence: UNPROVEN, error: null })
  const [admin, setAdmin] = useState<QueryOutcome<AdminSnapshot>>({ payload: null, evidence: UNPROVEN, error: null })
  const [intentReceipts, setIntentReceipts] = useState<readonly PendingIntentReceipt[]>([])
  const [projects, setProjects] = useState<QueryOutcome<ScopeSummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [cycles, setCycles] = useState<QueryOutcome<ScopeSummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [dashboards, setDashboards] = useState<QueryOutcome<DashboardSummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [dashboardRender, setDashboardRender] = useState<QueryOutcome<DashboardRenderModel | null>>({ payload: null, evidence: UNPROVEN, error: null })
  const [dashboardWindow, setDashboardWindow] = useState<{ from: number; to: number } | null>(null)
  const [inbox, setInbox] = useState<QueryOutcome<InboxEntry[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [queue, setQueue] = useState<QueryOutcome<QueueEntrySummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [mutations, setMutations] = useState<MutationSession | null>(null)
  const [outcome, setOutcome] = useState<string | null>(null)
  const [mutating, setMutating] = useState(false)
  const [online, setOnline] = useState(() => navigator.onLine)
  const [presenceSharing, setPresenceSharing] = useState(false)
  const [presenceSnapshot, setPresenceSnapshot] = useState<TaskPresenceSnapshot | null>(null)
  const [presenceStatus, setPresenceStatus] = useState<string | null>(null)
  const [relayHealth, setRelayHealth] = useState<readonly RelayHealthView[]>([])
  const [syncLeader, setSyncLeader] = useState(false)
  const presenceClient = useRef<PresenceClient | null>(null)
  const typingIdleTimer = useRef<number | null>(null)
  const reconfigureController = useRef<AbortController | null>(null)

  const client: SemanticCoreClient = useMemo(() => createSemanticCoreWorker(), [])
  const intentOverlays = useMemo(() => derivePendingIntentOverlays(queue.payload ?? [], intentReceipts), [queue.payload, intentReceipts])
  const tabCoordinator = useMemo(() => new TabCoordinator({ scope: settings.repository || 'unconfigured' }), [settings.repository])
  useEffect(() => () => client.close(), [client])
  useEffect(() => {
    tabCoordinator.start({
      onLeadership: setSyncLeader,
      onHealth: setRelayHealth,
      onPresence: setPresenceSnapshot,
    })
    return () => tabCoordinator.dispose()
  }, [tabCoordinator])
  useEffect(() => client.observe((message) => {
    if (message.type === 'relay-health') {
      setRelayHealth(message.health)
      tabCoordinator.broadcastHealth(message.health)
    }
  }), [client, tabCoordinator])

  const navigate = useCallback((target: ProductRoute) => {
    window.history.pushState(null, '', routeHref(target))
    setRoute(target)
  }, [])

  useEffect(() => {
    const registration = registerApplicationShell(setShellState)
    setApplyUpdate(() => registration.applyUpdate)
    return registration.dispose
  }, [])

  useEffect(() => applyAppearance(settings), [settings])

  useEffect(() => {
    const onPopState = () => setRoute(matchRoute(window.location.pathname))
    window.addEventListener('popstate', onPopState)
    return () => window.removeEventListener('popstate', onPopState)
  }, [])

  const apply = useCallback(
    async (next: Settings, recipient: string | null) => {
      const failure = await configureCore(client, next, recipient, undefined, syncLeader)
      setSettingsError(failure)
      setConfigured(failure === null)
      return failure === null
    },
    [client, syncLeader],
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
    if (route?.name === 'customers') setCustomers(await runQuery<CustomerDirectoryModel>(client, 'customers'))
    if (route?.name === 'admin') setAdmin(await runQuery<AdminSnapshot>(client, 'admin-snapshot'))
    if (route?.name === 'triage' && route.intakeId !== undefined) {
      setIntake(await runQuery<IntakeQueueItem>(client, 'intake-detail', { intakeId: route.intakeId }))
    }
    setProjects(await runQuery<ScopeSummary[]>(client, 'projects'))
    setCycles(await runQuery<ScopeSummary[]>(client, 'cycles'))
    setDashboards(await runQuery<DashboardSummary[]>(client, 'dashboards'))
    if (route?.name === 'dashboard') {
      setDashboardRender(await runQuery<DashboardRenderModel | null>(client, 'dashboard-render', {
        dashboard: route.dashboardId,
        ...(dashboardWindow === null ? {} : { windowFrom: String(dashboardWindow.from), windowTo: String(dashboardWindow.to) }),
      }))
    }
    setInbox(await runQuery<InboxEntry[]>(client, 'inbox'))
    setQueue(await runQuery<QueueEntrySummary[]>(client, 'queue'))
    if (route?.name === 'task') {
      setWorkspace(await runQuery<TaskWorkspace>(client, 'task-workspace', { taskId: route.taskId }))
    }
  }, [client, configured, dashboardWindow, route])

  useEffect(() => {
    void refresh()
  }, [refresh])

  useEffect(() => {
    presenceClient.current?.close()
    presenceClient.current = null
    setPresenceSharing(false)
    setPresenceSnapshot(null)
    if (!syncLeader || signer === null || settings.repository === '') return
    const presence = new PresenceClient(client, signer, settings.repository, {
      visibility: document,
      onSharingDisabled: (reason) => { setPresenceSharing(false); setPresenceStatus(reason) },
    })
    presenceClient.current = presence
    return () => { presence.close(); if (presenceClient.current === presence) presenceClient.current = null }
  }, [client, settings.repository, signer, syncLeader, tabCoordinator])

  useEffect(() => {
    const taskId = route?.name === 'task' ? route.taskId : null
    presenceClient.current?.viewTask(taskId)
    setPresenceSnapshot(null)
    if (taskId === null || presenceClient.current === null) return
    let cancelled = false
    const update = () => { void presenceClient.current?.snapshot(taskId).then((snapshot) => {
      if (cancelled || snapshot === null) return
      setPresenceSnapshot(snapshot)
      tabCoordinator.broadcastPresence(snapshot)
    }).catch(() => undefined) }
    update()
    const timer = window.setInterval(update, 5_000)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [route, signer, settings.repository, syncLeader, tabCoordinator])

  useEffect(() => {
    if (route?.name !== 'task') return
    const onInput = (event: Event) => {
      const target = event.target
      if (!(target instanceof HTMLInputElement || target instanceof HTMLTextAreaElement) || target.type === 'checkbox') return
      presenceClient.current?.typingStarted()
      if (typingIdleTimer.current !== null) window.clearTimeout(typingIdleTimer.current)
      typingIdleTimer.current = window.setTimeout(() => { typingIdleTimer.current = null; presenceClient.current?.typingStopped() }, 5_000)
    }
    const onFocusOut = () => presenceClient.current?.typingStopped()
    document.addEventListener('input', onInput)
    document.addEventListener('focusout', onFocusOut)
    return () => {
      document.removeEventListener('input', onInput)
      document.removeEventListener('focusout', onFocusOut)
      if (typingIdleTimer.current !== null) window.clearTimeout(typingIdleTimer.current)
      typingIdleTimer.current = null
      presenceClient.current?.typingStopped()
    }
  }, [route])

  const onPresenceSharingChange = useCallback((enabled: boolean) => {
    presenceClient.current?.setSharing(enabled)
    setPresenceSharing(presenceClient.current?.sharing === true)
    setPresenceStatus(null)
  }, [])

  useEffect(() => {
    const update = () => setOnline(navigator.onLine)
    window.addEventListener('online', update)
    window.addEventListener('offline', update)
    return () => {
      window.removeEventListener('online', update)
      window.removeEventListener('offline', update)
    }
  }, [])

  useEffect(() => {
    if (!configured) return
    void client.request((requestId) => ({ type: 'network-status', requestId, online })).catch(() => undefined)
  }, [client, configured, online])

  // The mutation transport opens only once there is an identity to sign with
  // and a repository to address. Anything less and there is no command to build.
  useEffect(() => {
    if (signer === null || settings.repository.length === 0) {
      return
    }
    let session: MutationSession | null = null
    let cancelled = false
    void openMutationSession(settings, signer, Date.now, (receipt) => {
      setIntentReceipts((current) => [...current.filter((item) => item.queueId !== receipt.queueId), receipt])
    }).then((opened) => {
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
      setIntentReceipts([])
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
        await mutations.service.reconcile()
        await refresh()
      }
    },
    [mutations, refresh],
  )

  const onSync = useCallback(async () => {
    if (!syncLeader) return
    setSyncing(true)
    await syncCore(client)
    await mutations?.service.reconcile()
    await refresh()
    setSyncing(false)
  }, [client, mutations, refresh, syncLeader])

  const onSave = useCallback((draft: SettingsDraft) => {
    reconfigureController.current?.abort()
    const controller = new AbortController()
    reconfigureController.current = controller
    void reconfigureSession({ client, draft, storage: window.localStorage, recipient: signer?.pubkey ?? null, signal: controller.signal, environment: import.meta.env.PROD ? 'production' : 'development-test', socketOwner: syncLeader })
      .then((next) => { setSettings(next); setConfigured(true); setSettingsError(null); setSettingsStatus('Local settings saved and session reconfigured.') })
      .catch((error) => { if ((error as Error).name !== 'AbortError') setSettingsError((error as Error).message) })
    }, [client, signer, syncLeader])

  useEffect(() => {
    if (!configured) { setStorageDiagnostics(null); return }
    void getStorageDiagnostics(client).then(setStorageDiagnostics).catch(() => setStorageDiagnostics(null))
  }, [client, configured, queue])

  const onExportStorage = useCallback(() => {
    void exportLocalDiagnostics(client, settings)
      .then(() => setSettingsStatus('Redacted local diagnostics exported.'))
      .catch((error) => setSettingsError((error as Error).message))
  }, [client, settings])

  const onResetStorage = useCallback((mode: StorageResetMode) => {
    void resetLocalStorageData(client, mode).then(async (diagnostics) => {
      setStorageDiagnostics(diagnostics)
      setSettingsStatus('Local storage reset completed.')
      if (mode === 'all-local-data') {
        clearSettings(window.localStorage)
        await signer?.disconnect()
        setSigner(null)
        setSettings(EMPTY_SETTINGS)
        setConfigured(false)
      } else {
        await refresh()
      }
    }).catch((error) => setSettingsError((error as Error).message))
  }, [client, refresh, signer])

  const onConnectNip07 = useCallback(async () => {
    try {
      setSigner(await connectNip07(window as never))
      setSignerError(null)
    } catch (error) {
      setSignerError((error as Error).message)
    }
  }, [])

  const onConnectNip46 = useCallback(async (uri: string) => {
    try {
      if (uri.trim() === '') throw new Error('paste a bunker:// URI from your remote signer')
      setSigner(await connectNip46FromWindow(window as never, uri))
      setSignerError(null)
    } catch (error) {
      setSignerError((error as Error).message)
    }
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
      presentation: {
        kind: 'conflict-resolution', subjectId: workspace.payload!.task.taskId,
        label: `Resolve ${conflict.field} conflict`, field: conflict.field,
        requestedValue: String(plan.params[conflict.field]),
      },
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
    setMutating(true)
    void mutations.service.submit({
      cliOperation: plan.cliOperation,
      params: plan.params,
      expectedBaseEventId: plan.expectedBaseEventId,
      presentation: {
        kind: 'board-move', subjectId: task.taskId, label: `Move ${task.displayLabel} to ${target.name}`,
        targetStateId: target.id, targetStateName: target.name,
      },
    }).then((disposition) => {
      setOutcome(describeDisposition(disposition))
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
        const receipt: VolatileIntentReceipt = {
          queueId: null, id: `direct-${event.id}`, phase: 'publishing', at: Date.now(), baseRevision: intake.payload!.currentRevision,
          presentation: { kind: 'triage-action', subjectId: intake.payload!.coordinate, label: 'Withdraw intake request' },
        }
        setIntentReceipts((current) => [...current.filter((item) => item.queueId !== null || item.id !== receipt.id), receipt])
        const published = await mutations.publishDirect(event)
        setIntentReceipts((current) => current.map((item) => item.queueId === null && item.id === receipt.id
          ? { ...item, phase: published.kind === 'accepted' ? 'published' : 'rejected', at: Date.now() }
          : item))
        setOutcome(published.kind === 'accepted' ? 'Withdrawal published. It remains unchanged here until observed and folded from relays.' : published.reason)
      } else {
        const disposition = await mutations.service.submit({
          cliOperation: plan.cliOperation, params: withSignedTriageEvent(plan, event), expectedBaseEventId: intake.payload!.currentRevision,
          presentation: { kind: 'triage-action', subjectId: intake.payload!.coordinate, label: `${choice.action} intake request` },
        })
        setOutcome(describeDisposition(disposition))
      }
    }).catch((error) => setOutcome((error as Error).message)).finally(async () => { setMutating(false); await refresh() })
  }, [intake, mutations, online, refresh, settings.repository, signer, triage])

  const dashboardPlanContext = useCallback(() => ({
    repository: settings.repository, signerPubkey: signer?.pubkey ?? null,
    createdAt: Math.floor(Date.now() / 1000),
  }), [settings.repository, signer])

  const runDashboardPlan = useCallback((plan: DashboardPlan) => {
    if (plan.kind === 'refused') { setOutcome(plan.reason); return }
    if (signer === null || mutations === null) { setOutcome('Connect a signer before acting.'); return }
    setMutating(true)
    void signDashboardPlan(plan, signer).then(async (event) => {
      const disposition = await mutations.service.submit({
        cliOperation: plan.cliOperation,
        params: withSignedDashboardEvent(plan, event),
        presentation: { kind: 'admin-action', subjectId: plan.coordinate, label: `Dashboard ${plan.cliOperation}` },
      })
      setOutcome(`${describeDisposition(disposition)} The dashboard listing remains unchanged until the signed entity is observed and projected from relays.`)
    }).catch((error) => setOutcome((error as Error).message)).finally(async () => { setMutating(false); await refresh() })
  }, [mutations, refresh, signer])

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
        presentation: { kind: 'admin-action', subjectId: action.type, label: `Administrative ${action.type}` },
      })
      setOutcome(`${describeDisposition(disposition)} The administrative snapshot remains unchanged until the signed event is observed and projected from relays.`)
    }).catch((error) => setOutcome((error as Error).message)).finally(async () => { setMutating(false); await refresh() })
  }, [admin, mutations, online, refresh, settings.coordinator, signer])

  /**
   * Delegated app installation, from consent to hand-off.
   *
   * NIP-07 is the primary signer because it needs no configuration. When the
   * extension declines or is gone mid-session and a remote signer is
   * configured, NIP-46 is the fallback -- and the consent is REPLANNED against
   * the remote key rather than re-signed with the old plan, because
   * `installer_pubkey` is inside the challenge and therefore inside the state
   * token's preimage. Signing an old plan with a new key would derive a token
   * for a consent nobody gave.
   *
   * Nothing is handed to another origin unless a signature succeeded. A refusal
   * ends here, in this app, with the coordinator's own words.
   */
  const runAppInstall = useCallback((request: AppInstallRequest) => {
    const snapshot = admin.payload
    if (snapshot === null) return
    if (signer === null) { setOutcome('Connect a signer before acting.'); return }
    const attempt = async (active: Signer): Promise<boolean> => {
      const plan = planAppInstall(snapshot, request, {
        online, signerPubkey: active.pubkey, createdAt: Math.floor(Date.now() / 1000),
        nonce: consentNonce(), ttlSeconds: CONSENT_TTL_SECONDS,
      })
      if (plan.kind === 'refused') { setOutcome(plan.reason); return false }
      const event = await signAppInstallChallenge(plan, active)
      handOffToInstallTarget(appInstallReturnUrl(plan, event))
      return true
    }
    setMutating(true)
    void (async () => {
      try {
        await attempt(signer)
      } catch (error) {
        const bunker = settings.nip46BunkerUrl
        if (signer.kind !== 'nip07' || bunker === null || bunker.trim() === '') throw error
        const remote = await connectNip46FromWindow(window as never, bunker)
        setSigner(remote)
        await attempt(remote)
      }
    })()
      .catch((error) => setOutcome(`${(error as Error).message} — the consent challenge was not signed, so nothing was handed to another origin.`))
      .finally(() => setMutating(false))
  }, [admin, online, settings.nip46BunkerUrl, signer])

  useEffect(() => {
    if (intake.payload === null) return
    setIntentReceipts((current) => current.filter((receipt) =>
      receipt.queueId !== null || receipt.baseRevision === undefined || receipt.baseRevision === intake.payload?.currentRevision,
    ))
  }, [intake.payload?.currentRevision])

  return (
    <ProductShell
      route={route}
      onNavigate={navigate}
      status={(
        <>
          <span data-testid="repository-status">
            {settings.repository.length === 0 ? 'no repository configured' : settings.repository}
          </span>
          <button type="button" onClick={onSync} disabled={!configured || !syncLeader || syncing} data-testid="sync">
            {syncing ? 'syncing…' : 'sync'}
          </button>
        </>
      )}
    >
      {applyUpdate !== null && shellState.lifecycle === 'update-available' && (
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
    if (route.name === 'settings') {
      return (
        <SettingsView
          settings={settings}
          signer={signer}
          error={settingsError}
          signerError={signerError}
          section={route.section}
          evidence={tasks.evidence}
          diagnostics={storageDiagnostics}
            queue={queue.payload ?? []}
            relayHealth={relayHealth}
            shellState={shellState}
          status={settingsStatus}
          onNavigate={(section) => navigate({ name: 'settings', section })}
          onSave={onSave}
          onConnectNip07={() => void onConnectNip07()}
          onConnectNip46={(uri) => void onConnectNip46(uri)}
          onDisconnect={() => void onDisconnect()}
          onExport={onExportStorage}
          onReset={onResetStorage}
          onApplyUpdate={() => applyUpdate?.()}
        />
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
        return <><AdminScreen snapshot={admin.payload} evidence={evidenceOf(admin)} section={route.section} busy={mutating} intents={intentOverlays} onNavigate={(section) => navigate({ name: 'admin', section })} onAction={runAdminAction} onInstall={runAppInstall} /><MutationOutcomeNotice outcome={outcome} /></>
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
              intents={intentsForTask(intentOverlays, route.taskId)}
            />
            <TaskPresence
              snapshot={presenceSnapshot}
              sharing={presenceSharing}
              sharingAvailable={signer !== null && configured}
              onSharingChange={onPresenceSharingChange}
            />
            {presenceStatus !== null && <p role="status">{presenceStatus}</p>}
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
                          presentation: { kind: 'field-change', subjectId: route.taskId, label: `Change status to ${status}`, field: 'status', requestedValue: status },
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
            intents={intentOverlays}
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
            : <IntakeDetail item={intake.payload} evidence={evidenceOf(intake)} canTriage={triage.payload?.canTriage === true} intents={intentOverlays} onBack={() => navigate({ name: 'triage' })} onAction={actOnIntake} />}
          <MutationOutcomeNotice outcome={outcome} />
        </>
      case 'customers':
        return <CustomersScreen
          model={customers.payload}
          evidence={evidenceOf(customers)}
          customerId={route.customerId}
          onOpenCustomer={(customerId) => navigate(customerId === undefined ? { name: 'customers' } : { name: 'customers', customerId })}
          onOpenIntake={(intakeId) => navigate({ name: 'triage', intakeId })}
        />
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
      case 'dashboards':
        return (
          <>
            <MutationOutcomeNotice outcome={outcome} />
            <DashboardsScreen
              dashboards={dashboards.payload ?? []}
              evidence={evidenceOf(dashboards)}
              busy={mutating}
              onOpen={(coordinate) => navigate({ name: 'dashboard', dashboardId: coordinate })}
              onPublish={(document) => runDashboardPlan(planDashboardPublish(document, null, dashboardPlanContext()))}
              onUpdate={(document, expectedEventId) => runDashboardPlan(planDashboardPublish(document, expectedEventId, dashboardPlanContext()))}
              onDelete={(summary) => runDashboardPlan(planDashboardDelete(summary, dashboardPlanContext()))}
            />
          </>
        )
      case 'dashboard':
        return (
          <DashboardDetailScreen
            render={dashboardRender.payload}
            evidence={evidenceOf(dashboardRender)}
            onBack={() => navigate({ name: 'dashboards' })}
            onWindow={(from, to) => setDashboardWindow({ from, to })}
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
    return { settings: loadSettings(window.localStorage, import.meta.env.PROD ? 'production' : 'development-test') ?? EMPTY_SETTINGS, storageError: null }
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
