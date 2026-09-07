/**
 * The browser port of the project graph and its rollup
 * (internal/project/graph.go, internal/project/rollup.go).
 *
 * The existing web roadmap port (domain/entities/roadmap.ts) is a different
 * derivation: it answers a screen's question with a simplified descendant
 * walk. The project trend needs THIS one — the same reduction the CLI rolls
 * up, including the signed rollup policy, subproject tallies, and the gap
 * vocabulary that goes inside the facts digest.
 */
export const MAX_GRAPH_DEPTH = 16
export const MAX_GRAPH_NODES = 10_000

export type GraphEdgeKind = 'parent' | 'dependency'

/** The gap reason vocabulary this reduction can declare. */
export const REASON_PROJECT_ABSENT = 'project_absent'
export const REASON_HIERARCHY_UNRESOLVED = 'project_hierarchy_unresolved'
export const REASON_HIERARCHY_INVALID_PARENT = 'project_hierarchy_invalid_parent'
export const REASON_HIERARCHY_CYCLE = 'project_hierarchy_cycle'
export const REASON_HIERARCHY_DEPTH = 'project_hierarchy_depth'
export const REASON_DEPENDENCY_UNRESOLVED = 'project_dependency_unresolved'
export const REASON_DEPENDENCY_CYCLE = 'project_dependency_cycle'
export const REASON_GRAPH_NODE_LIMIT = 'project_graph_node_limit'
export const REASON_GRAPH_TASK_LIMIT = 'project_graph_task_limit'
export const REASON_INCOMPLETE_PROJECT_EVIDENCE = 'incomplete_project_evidence'

export type ProjectVariant = 'project' | 'initiative' | 'milestone'
export type SubprojectRollupMode = 'none' | 'direct' | 'recursive'

export interface ProjectRollupPolicy {
  readonly include_tasks: boolean
  readonly subprojects: SubprojectRollupMode
  readonly include_archived_subprojects?: boolean
}

/** The project payload fields this reduction reads. */
export interface GraphProject {
  readonly coordinate: string
  readonly variant: ProjectVariant
  readonly repository: string
  readonly status: string
  readonly parent: string
  readonly dependsOn: readonly string[]
  readonly archived: boolean
  readonly rollupPolicy: ProjectRollupPolicy
  readonly eventId: string
  readonly completeness: 'complete' | 'bounded_incomplete' | 'nothing_proven'
  readonly reason: string
}

export interface GraphTask {
  readonly task_id: string
  readonly status_category: string
  readonly deleted: boolean
  readonly archived: boolean
  readonly completeness: 'complete' | 'bounded_incomplete' | 'nothing_proven'
}

export interface GraphTaskMembership {
  readonly task: GraphTask
  readonly projects: readonly string[]
}

export interface GraphGap {
  readonly kind?: GraphEdgeKind
  readonly coordinate?: string
  readonly reference?: string
  readonly reason: string
}

export interface GraphInput {
  readonly repository: string
  readonly projects: readonly GraphProject[]
  readonly tasks: readonly GraphTaskMembership[]
  readonly coverageIncomplete?: boolean
  readonly coverageReason?: string
  readonly truncated?: boolean
}

export interface GraphNode {
  readonly project: GraphProject
  depth: number
}

export interface GraphSnapshot {
  readonly repository: string
  readonly nodes: Map<string, GraphNode>
  readonly children: Map<string, string[]>
  readonly dependsOn: Map<string, string[]>
  readonly members: Map<string, GraphTask[]>
  readonly gaps: GraphGap[]
}

export interface TaskRollup {
  total_count: number
  triage_count: number
  backlog_count: number
  unstarted_count: number
  started_count: number
  completed_count: number
  canceled_count: number
  deleted_count: number
  archived_count: number
  actionable_denominator: number
  completed_numerator: number
  progress_ppm: number
}

export interface SubprojectRollup {
  total_count: number
  direct_count: number
  backlog_count: number
  unstarted_count: number
  started_count: number
  completed_count: number
  canceled_count: number
  archived_count: number
  actionable_denominator: number
  completed_numerator: number
  progress_ppm: number
}

export interface RollupResult {
  readonly tasks: TaskRollup
  readonly subprojects: SubprojectRollup
  readonly includedTaskIds: string[]
  readonly includedProjects: string[]
  readonly gaps: GraphGap[]
}

/**
 * The closed project status vocabulary and the rollup category each counts
 * under, mirroring protocol.projectStatusCategories. The hyphen in
 * "in-progress" is the signed spelling; a status outside this map counts in
 * no category at all, exactly as Go's lookup miss does.
 */
const PROJECT_STATUS_CATEGORIES: Readonly<Record<string, string>> = {
  'backlog': 'backlog', 'planned': 'unstarted', 'in-progress': 'started',
  'completed': 'completed', 'canceled': 'canceled',
}

const emptyTaskRollup = (): TaskRollup => ({
  total_count: 0, triage_count: 0, backlog_count: 0, unstarted_count: 0, started_count: 0,
  completed_count: 0, canceled_count: 0, deleted_count: 0, archived_count: 0,
  actionable_denominator: 0, completed_numerator: 0, progress_ppm: 0,
})

const emptySubprojectRollup = (): SubprojectRollup => ({
  total_count: 0, direct_count: 0, backlog_count: 0, unstarted_count: 0, started_count: 0,
  completed_count: 0, canceled_count: 0, archived_count: 0,
  actionable_denominator: 0, completed_numerator: 0, progress_ppm: 0,
})

/**
 * Parts per million rather than a percentage, so a caller never has to decide
 * how to round a ratio that has to compare equal across two independent
 * readers.
 */
function progressPPM(numerator: number, denominator: number): number {
  if (denominator <= 0) return 0
  return Math.floor((numerator * 1_000_000) / denominator)
}

const sortedCoordinates = (nodes: Map<string, GraphNode>): string[] => [...nodes.keys()].sort()

/** Why a parent edge cannot be accepted, or undefined. */
function parentEdgeRefusal(node: GraphNode, parent: string, nodes: Map<string, GraphNode>): string | undefined {
  const target = nodes.get(parent)
  if (target === undefined) return REASON_HIERARCHY_UNRESOLVED
  if (target.project.repository !== node.project.repository) return REASON_HIERARCHY_UNRESOLVED
  if (target.project.variant === 'milestone') return REASON_HIERARCHY_INVALID_PARENT
  if (node.project.variant === 'initiative' && target.project.variant !== 'initiative') {
    return REASON_HIERARCHY_INVALID_PARENT
  }
  return undefined
}

function parentEdgeAccepted(snapshot: GraphSnapshot, coordinate: string): boolean {
  const parent = snapshot.nodes.get(coordinate)?.project.parent ?? ''
  return (snapshot.children.get(parent) ?? []).includes(coordinate)
}

/**
 * Returns a coordinate participating in a cycle, or undefined. Iteration is
 * over sorted coordinates so a graph with several cycles always names the
 * same one.
 */
function detectCycle(nodes: Map<string, GraphNode>, edges: (coordinate: string) => string[]): string | undefined {
  const state = new Map<string, 'active' | 'done'>()
  const walk = (coordinate: string): string | undefined => {
    const seen = state.get(coordinate)
    if (seen === 'active') return coordinate
    if (seen === 'done') return undefined
    state.set(coordinate, 'active')
    for (const next of edges(coordinate)) {
      if (!nodes.has(next)) continue
      const found = walk(next)
      if (found !== undefined) return found
    }
    state.set(coordinate, 'done')
    return undefined
  }
  for (const coordinate of sortedCoordinates(nodes)) {
    const found = walk(coordinate)
    if (found !== undefined) return found
  }
  return undefined
}

function assignDepths(snapshot: GraphSnapshot, addGap: (gap: GraphGap) => void): void {
  for (const coordinate of sortedCoordinates(snapshot.nodes)) {
    let depth = 0
    const seen = new Set<string>([coordinate])
    let current = coordinate
    for (;;) {
      if (!parentEdgeAccepted(snapshot, current)) break
      const parent = snapshot.nodes.get(current)?.project.parent ?? ''
      if (seen.has(parent)) break
      seen.add(parent)
      depth += 1
      if (depth > MAX_GRAPH_DEPTH) {
        addGap({ kind: 'parent', coordinate, reason: REASON_HIERARCHY_DEPTH })
        break
      }
      current = parent
    }
    const node = snapshot.nodes.get(coordinate) as GraphNode
    node.depth = depth
  }
}

/** The root and every project beneath it, in deterministic order. */
export function descendants(snapshot: GraphSnapshot, root: string, recursive: boolean): string[] {
  if (!snapshot.nodes.has(root)) return []
  const out: string[] = []
  const seen = new Set<string>([root])
  let frontier = [root]
  for (;;) {
    const next: string[] = []
    for (const coordinate of frontier) {
      for (const child of snapshot.children.get(coordinate) ?? []) {
        if (seen.has(child)) continue
        seen.add(child)
        out.push(child)
        next.push(child)
      }
    }
    if (!recursive || next.length === 0) break
    frontier = next
  }
  return out
}

/** Mirrors Go BuildGraph. */
export function buildGraph(input: GraphInput): GraphSnapshot {
  const snapshot: GraphSnapshot = {
    repository: input.repository,
    nodes: new Map(), children: new Map(), dependsOn: new Map(), members: new Map(), gaps: [],
  }
  const addGap = (gap: GraphGap): void => { snapshot.gaps.push(gap) }

  if (input.projects.length > MAX_GRAPH_NODES) {
    addGap({ reason: REASON_GRAPH_NODE_LIMIT })
    return snapshot
  }

  for (const project of input.projects) {
    snapshot.nodes.set(project.coordinate, { project, depth: 0 })
    if (project.completeness !== 'complete') {
      addGap({ coordinate: project.coordinate, reason: project.reason })
    }
  }

  for (const coordinate of sortedCoordinates(snapshot.nodes)) {
    const node = snapshot.nodes.get(coordinate) as GraphNode
    const parent = node.project.parent
    if (parent !== '') {
      const refusal = parentEdgeRefusal(node, parent, snapshot.nodes)
      if (refusal !== undefined) {
        addGap({ kind: 'parent', coordinate, reference: parent, reason: refusal })
      } else {
        snapshot.children.set(parent, [...(snapshot.children.get(parent) ?? []), coordinate])
      }
    }
    for (const dependency of node.project.dependsOn) {
      if (!snapshot.nodes.has(dependency)) {
        addGap({ kind: 'dependency', coordinate, reference: dependency, reason: REASON_DEPENDENCY_UNRESOLVED })
        continue
      }
      snapshot.dependsOn.set(coordinate, [...(snapshot.dependsOn.get(coordinate) ?? []), dependency])
    }
  }
  for (const [parent, values] of snapshot.children) snapshot.children.set(parent, [...values].sort())
  for (const [coordinate, values] of snapshot.dependsOn) snapshot.dependsOn.set(coordinate, [...values].sort())

  // The two graphs are checked separately, so a cycle in one is never
  // reported as a cycle in the other.
  const parentCycle = detectCycle(snapshot.nodes, (coordinate) => {
    const parent = snapshot.nodes.get(coordinate)?.project.parent ?? ''
    return parent !== '' && snapshot.nodes.has(parent) && parentEdgeAccepted(snapshot, coordinate) ? [parent] : []
  })
  if (parentCycle !== undefined) {
    addGap({ kind: 'parent', coordinate: parentCycle, reason: REASON_HIERARCHY_CYCLE })
  }
  const dependencyCycle = detectCycle(snapshot.nodes, (coordinate) => snapshot.dependsOn.get(coordinate) ?? [])
  if (dependencyCycle !== undefined) {
    addGap({ kind: 'dependency', coordinate: dependencyCycle, reason: REASON_DEPENDENCY_CYCLE })
  }

  assignDepths(snapshot, addGap)

  for (const membership of input.tasks) {
    for (const coordinate of membership.projects) {
      if (!snapshot.nodes.has(coordinate)) {
        addGap({ coordinate, reference: membership.task.task_id, reason: REASON_PROJECT_ABSENT })
        continue
      }
      snapshot.members.set(coordinate, [...(snapshot.members.get(coordinate) ?? []), membership.task])
    }
  }
  for (const [coordinate, members] of snapshot.members) {
    snapshot.members.set(coordinate, [...members].sort((a, b) => (a.task_id < b.task_id ? -1 : a.task_id > b.task_id ? 1 : 0)))
  }

  if (input.truncated === true) addGap({ reason: REASON_GRAPH_TASK_LIMIT })
  if (input.coverageIncomplete === true) {
    addGap({ reason: input.coverageReason !== undefined && input.coverageReason !== '' ? input.coverageReason : REASON_INCOMPLETE_PROJECT_EVIDENCE })
  }
  sortGaps(snapshot.gaps)
  return snapshot
}

function sortGaps(gaps: GraphGap[]): void {
  gaps.sort((a, b) => {
    const ac = a.coordinate ?? '', bc = b.coordinate ?? ''
    if (ac !== bc) return ac < bc ? -1 : 1
    const ar = a.reference ?? '', br = b.reference ?? ''
    if (ar !== br) return ar < br ? -1 : 1
    return a.reason < b.reason ? -1 : a.reason > b.reason ? 1 : 0
  })
}

function accumulateTask(rollup: TaskRollup, task: GraphTask): void {
  rollup.total_count += 1
  switch (task.status_category) {
    case 'triage': rollup.triage_count += 1; break
    case 'backlog': rollup.backlog_count += 1; break
    case 'started': rollup.started_count += 1; break
    case 'completed': rollup.completed_count += 1; break
    case 'canceled': rollup.canceled_count += 1; break
    default: rollup.unstarted_count += 1; break
  }
  if (task.deleted) { rollup.deleted_count += 1; return }
  if (task.archived) { rollup.archived_count += 1; return }
  switch (task.status_category) {
    case 'completed':
      // A completed task is both numerator and denominator: it is finished
      // work that was in scope.
      rollup.completed_numerator += 1
      rollup.actionable_denominator += 1
      break
    case 'canceled':
      // Canceled work is neither done nor outstanding.
      break
    default:
      rollup.actionable_denominator += 1
      break
  }
}

function accumulateSubproject(rollup: SubprojectRollup, node: GraphNode, direct: boolean): void {
  rollup.total_count += 1
  if (direct) rollup.direct_count += 1
  const category = PROJECT_STATUS_CATEGORIES[node.project.status]
  switch (category) {
    case 'backlog': rollup.backlog_count += 1; break
    case 'unstarted': rollup.unstarted_count += 1; break
    case 'started': rollup.started_count += 1; break
    case 'completed': rollup.completed_count += 1; break
    case 'canceled': rollup.canceled_count += 1; break
    default: break
  }
  if (node.project.archived) { rollup.archived_count += 1; return }
  switch (category) {
    case 'completed':
      rollup.completed_numerator += 1
      rollup.actionable_denominator += 1
      break
    case 'canceled':
      break
    default:
      rollup.actionable_denominator += 1
      break
  }
}

/**
 * Mirrors Go ComputeRollup: one project's progress under its OWN signed
 * policy, so two readers of the same project always compute the same number.
 * Tasks and subprojects are deduplicated by canonical id — a task in a
 * project and in its child is one thing counted once.
 */
export function computeRollup(snapshot: GraphSnapshot, root: string): RollupResult {
  const gaps = [...snapshot.gaps]
  const node = snapshot.nodes.get(root)
  if (node === undefined) {
    gaps.push({ coordinate: root, reason: REASON_PROJECT_ABSENT })
    return {
      tasks: emptyTaskRollup(), subprojects: emptySubprojectRollup(),
      includedTaskIds: [], includedProjects: [], gaps,
    }
  }
  const policy = node.project.rollupPolicy

  // Which projects contribute is decided once, here, so the task walk and the
  // subproject walk can never disagree about the scope they are counting.
  const scope = [root]
  if (policy.subprojects === 'direct') scope.push(...descendants(snapshot, root, false))
  else if (policy.subprojects === 'recursive') scope.push(...descendants(snapshot, root, true))

  const includedProjects = new Set<string>()
  for (const coordinate of scope) {
    const child = snapshot.nodes.get(coordinate)
    if (child === undefined) continue
    if (coordinate !== root && child.project.archived && policy.include_archived_subprojects !== true) continue
    includedProjects.add(coordinate)
  }

  const seenTasks = new Map<string, GraphTask>()
  if (policy.include_tasks) {
    for (const coordinate of includedProjects) {
      for (const task of snapshot.members.get(coordinate) ?? []) seenTasks.set(task.task_id, task)
    }
  }
  const includedTaskIds = [...seenTasks.keys()].sort()
  const tasks = emptyTaskRollup()
  for (const taskId of includedTaskIds) {
    const task = seenTasks.get(taskId) as GraphTask
    accumulateTask(tasks, task)
    if (task.completeness !== 'complete') {
      gaps.push({ coordinate: root, reference: taskId, reason: REASON_INCOMPLETE_PROJECT_EVIDENCE })
    }
  }
  tasks.progress_ppm = progressPPM(tasks.completed_numerator, tasks.actionable_denominator)

  const direct = new Set(descendants(snapshot, root, false))
  const includedProjectList = [...includedProjects].filter((coordinate) => coordinate !== root).sort()
  const subprojects = emptySubprojectRollup()
  for (const coordinate of includedProjectList) {
    accumulateSubproject(subprojects, snapshot.nodes.get(coordinate) as GraphNode, direct.has(coordinate))
  }
  subprojects.progress_ppm = progressPPM(subprojects.completed_numerator, subprojects.actionable_denominator)

  return { tasks, subprojects, includedTaskIds, includedProjects: includedProjectList, gaps }
}

/**
 * Flattens gaps into the stable declaration strings the trend digests. The
 * free-text detail is deliberately excluded: the reason code, edge kind, and
 * coordinates identify the gap, and prose must never enter a digest.
 */
export function gapStrings(gaps: readonly GraphGap[]): string[] {
  const out = gaps.map((gap) => `${gap.reason}:${gap.kind ?? ''}:${gap.coordinate ?? ''}:${gap.reference ?? ''}`)
  return [...new Set(out)].sort()
}
