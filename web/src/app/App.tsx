import { useCallback, useEffect, useMemo, useState } from 'preact/hooks'
import { matchRoute, routeHref, type Route } from './router'
import { createSemanticCoreWorker, type SemanticCoreClient } from './worker-client'
import { UNPROVEN, configureCore, runQuery, syncCore, type QueryOutcome } from './session'
import { connectNip07, type Signer } from '../domain/auth/signer'
import {
  EMPTY_SETTINGS,
  loadSettings,
  parseSettings,
  saveSettings,
  type Settings,
  type SettingsDraft,
} from '../domain/config/settings'
import { registerApplicationShell } from './pwa'
import { SettingsView } from '../ui/SettingsView'
import { BoardView, InboxView, ScopeListView, TaskDetailView, TaskListView } from '../ui/views'
import { CommentForm, CreateTaskForm, MutationOutcomeNotice, QueueView, TransitionControl } from '../ui/mutations'
import { describeDisposition, openMutationSession, type MutationSession } from './mutations'
import type { FreshnessEvidence } from '../domain/store/evidence'
import type {
  BoardResult,
  InboxEntry,
  QueueEntrySummary,
  ScopeSummary,
  TaskDetail,
  TaskSummary,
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
  const [route, setRoute] = useState<Route | null>(() => matchRoute(window.location.pathname))
  const [settings, setSettings] = useState<Settings>(() => loadSettings(window.localStorage) ?? EMPTY_SETTINGS)
  const [configured, setConfigured] = useState(false)
  const [settingsError, setSettingsError] = useState<string | null>(null)
  const [signer, setSigner] = useState<Signer | null>(null)
  const [signerError, setSignerError] = useState<string | null>(null)
  const [syncing, setSyncing] = useState(false)
  const [applyUpdate, setApplyUpdate] = useState<(() => void) | null>(null)
  const [tasks, setTasks] = useState<QueryOutcome<TaskSummary[]>>({ payload: null, evidence: UNPROVEN, error: null })
  const [detail, setDetail] = useState<QueryOutcome<TaskDetail>>({ payload: null, evidence: UNPROVEN, error: null })
  const [board, setBoard] = useState<QueryOutcome<BoardResult>>({ payload: null, evidence: UNPROVEN, error: null })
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

  const navigate = useCallback((target: Route) => {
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
    setBoard(await runQuery<BoardResult>(client, 'board'))
    setProjects(await runQuery<ScopeSummary[]>(client, 'projects'))
    setCycles(await runQuery<ScopeSummary[]>(client, 'cycles'))
    setInbox(await runQuery<InboxEntry[]>(client, 'inbox'))
    setQueue(await runQuery<QueueEntrySummary[]>(client, 'queue'))
  }, [client, configured])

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

  useEffect(() => {
    if (route?.name !== 'task' || !configured) {
      return
    }
    void runQuery<TaskDetail>(client, 'task', { taskId: route.taskId }).then(setDetail)
  }, [client, configured, route])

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

  const links: readonly Route[] = [
    { name: 'tasks' },
    { name: 'board' },
    { name: 'projects' },
    { name: 'cycles' },
    { name: 'inbox' },
    { name: 'outbox' },
    { name: 'settings' },
  ]

  return (
    <div class="app">
      <header class="app-header">
        <h1>Manifest</h1>
        <nav aria-label="Primary">
          {links.map((target) => (
            <a
              key={target.name}
              href={routeHref(target)}
              onClick={(event) => {
                event.preventDefault()
                navigate(target)
              }}
            >
              {target.name}
            </a>
          ))}
        </nav>
        <div class="app-status">
          <span data-testid="repository-status">
            {settings.repository.length === 0 ? 'no repository configured' : settings.repository}
          </span>
          <button type="button" onClick={onSync} disabled={!configured || syncing} data-testid="sync">
            {syncing ? 'syncing…' : 'sync'}
          </button>
        </div>
      </header>
      {applyUpdate !== null && (
        <p class="notice" role="status" data-testid="update-available">
          A new version of the application shell is available.{' '}
          <button type="button" onClick={applyUpdate}>
            reload
          </button>
        </p>
      )}
      <main>{renderRoute()}</main>
    </div>
  )

  function renderRoute() {
    if (route === null) {
      return <p>This address does not name a view.</p>
    }
    if (route.name === 'settings') {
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
    if (settings.repository.length === 0) {
      return (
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
      )
    }
    switch (route.name) {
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
            <TaskDetailView
              task={detail.payload}
              taskId={route.taskId}
              evidence={evidenceOf(detail)}
              onBack={() => navigate({ name: 'tasks' })}
            />
            <MutationOutcomeNotice outcome={outcome} />
            {detail.payload !== null && (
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
                  task={detail.payload}
                  states={(board.payload?.columns ?? []).map((column) => ({
                    id: column.id,
                    name: column.name,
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
          <BoardView
            board={board.payload}
            evidence={evidenceOf(board)}
            onOpen={(taskId) => navigate({ name: 'task', taskId })}
          />
        )
      case 'projects':
        return (
          <ScopeListView
            heading="Projects"
            noun="project"
            scopes={projects.payload ?? []}
            evidence={evidenceOf(projects)}
          />
        )
      case 'cycles':
        return (
          <ScopeListView
            heading="Cycles"
            noun="cycle"
            scopes={cycles.payload ?? []}
            evidence={evidenceOf(cycles)}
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

/** A failed query is unproven, never quietly complete. */
function evidenceOf(outcome: QueryOutcome<unknown>): FreshnessEvidence {
  return outcome.error === null ? outcome.evidence : UNPROVEN
}
