import type { IntakeDecision, IntakeDecisionOperation, IntakeFoldInput, IntakeFoldResult, IntakeRevision } from './intake-types';

const stateFor: Partial<Record<IntakeDecisionOperation, string>> = {
  'triage/accept': 'accepted', 'triage/decline': 'declined', 'triage/merge': 'merged',
  'triage/snooze': 'snoozed', 'triage/route': 'routed', 'triage/withdraw': 'withdrawn',
};
const stateOps = new Set(Object.keys(stateFor));
const dispositionOps = new Set<IntakeDecisionOperation>(['triage/accept', 'triage/admission-set']);
const order = (a: { created_at: number; event_id: string }, b: { created_at: number; event_id: string }) => a.created_at - b.created_at || a.event_id.localeCompare(b.event_id);
const sorted = (values: Iterable<string>) => [...new Set(values)].sort();

function baseline(input: IntakeFoldInput, current: IntakeRevision | undefined) {
  const empty = { disposition: '' as const, mode: '', policy_event_id: '', submitter_is_writer: false };
  if (current === undefined || !input.policy_resolved) return { value: empty, resolved: false };
  const mode = input.policy.Settings.intake?.mode ?? 'disabled';
  const owner = input.policy.Repository.split(':')[1] ?? '';
  const writer = current.evidence.Author === owner || (input.policy.Settings.writers ?? []).includes(current.evidence.Author);
  let disposition: 'admitted' | 'quarantined' = 'admitted';
  let reasons: string[] | undefined;
  if (!writer && mode === 'disabled') { disposition = 'quarantined'; reasons = ['intake-disabled']; }
  if (!writer && mode === 'allowlist' && !(input.policy.Settings.intake?.allowlist ?? []).includes(current.evidence.Author)) {
    disposition = 'quarantined'; reasons = ['submitter-not-allowlisted'];
  }
  return { value: { disposition, mode, ...(reasons ? { reasons } : {}), policy_event_id: input.policy.PolicyEventID, submitter_is_writer: writer }, resolved: true };
}

function classify(input: IntakeFoldInput, revisions: IntakeRevision[], decisions: IntakeDecision[]) {
  const byRevision = new Map(revisions.map((revision) => [revision.event_id, revision]));
  const dispositions: IntakeFoldResult['dispositions'] = {};
  const reasons: Record<string, string> = {};
  for (const decision of decisions) {
    const revision = byRevision.get(decision.payload.intake_event_id);
    if (revision === undefined) {
      const known = input.known_revisions[decision.payload.intake_event_id];
      dispositions[decision.event_id] = known !== undefined && known.coordinate !== input.coordinate ? 'rejected' : 'pending';
      reasons[decision.event_id] = dispositions[decision.event_id] === 'rejected' ? 'intake_pin_mismatch' : 'intake_revision_unknown';
    } else if (decision.created_at < revision.created_at) {
      dispositions[decision.event_id] = 'rejected'; reasons[decision.event_id] = 'intake_decision_incoherent';
    } else dispositions[decision.event_id] = 'applied';
  }
  for (let changed = true; changed;) {
    changed = false;
    for (const decision of decisions) {
      if (dispositions[decision.event_id] === 'rejected') continue;
      for (const parent of decision.parents ?? []) {
        const parentDisposition = dispositions[parent];
        if (parentDisposition === 'rejected' && dispositions[decision.event_id] !== 'rejected') {
          dispositions[decision.event_id] = 'rejected'; reasons[decision.event_id] = 'intake_invalid_ancestry'; changed = true;
        } else if ((parentDisposition === undefined || parentDisposition === 'pending') && dispositions[decision.event_id] === 'applied') {
          const foreign = input.known_decision_intake[parent];
          if (foreign !== undefined && foreign !== input.coordinate) {
            dispositions[decision.event_id] = 'rejected'; reasons[decision.event_id] = 'intake_foreign_parent';
          } else { dispositions[decision.event_id] = 'pending'; reasons[decision.event_id] = 'missing_parent'; }
          changed = true;
        }
      }
    }
  }
  return { dispositions, reasons };
}

function causal(applied: IntakeDecision[]) {
  const byId = new Map(applied.map((decision) => [decision.event_id, decision]));
  const remaining = new Map(byId);
  const ancestors = new Map<string, Set<string>>();
  const history: string[] = [];
  while (remaining.size) {
    const ready = [...remaining.values()].filter((decision) => (decision.parents ?? []).every((parent) => !byId.has(parent) || !remaining.has(parent))).sort(order);
    const next = (ready.length ? ready : [...remaining.values()].sort(order))[0]!;
    const set = new Set<string>();
    for (const parent of next.parents ?? []) if (byId.has(parent)) { set.add(parent); for (const ancestor of ancestors.get(parent) ?? []) set.add(ancestor); }
    ancestors.set(next.event_id, set); history.push(next.event_id); remaining.delete(next.event_id);
  }
  return { ancestors, history };
}

function winner(applied: IntakeDecision[], ancestors: Map<string, Set<string>>, ops: Set<string>): IntakeDecision | undefined {
  const members = applied.filter((decision) => ops.has(decision.op));
  const dominated = new Set<string>();
  for (const member of members) for (const ancestor of ancestors.get(member.event_id) ?? []) dominated.add(ancestor);
  return members.filter((member) => !dominated.has(member.event_id)).sort(order).at(-1);
}

export function foldIntakeHistory(input: IntakeFoldInput): IntakeFoldResult {
  const revisions = [...(input.revisions ?? [])].filter((revision) => revision.event_id && revision.coordinate === input.coordinate)
    .filter((revision, index, all) => all.findIndex((other) => other.event_id === revision.event_id) === index).sort(order);
  const current = revisions.at(-1);
  const decisions = [...(input.decisions ?? [])].filter((decision) => decision.event_id && decision.payload.intake === input.coordinate)
    .filter((decision, index, all) => all.findIndex((other) => other.event_id === decision.event_id) === index).sort(order);
  const { dispositions, reasons } = classify(input, revisions, decisions);
  const applied = decisions.filter((decision) => dispositions[decision.event_id] === 'applied');
  const pending = sorted(decisions.filter((decision) => dispositions[decision.event_id] === 'pending').map((decision) => decision.event_id));
  const rejected = sorted(decisions.filter((decision) => dispositions[decision.event_id] === 'rejected').map((decision) => decision.event_id));
  const appliedIds = sorted(applied.map((decision) => decision.event_id));
  const { ancestors, history } = causal(applied);
  const dominated = new Set<string>();
  for (const decision of applied) for (const ancestor of ancestors.get(decision.event_id) ?? []) dominated.add(ancestor);
  const appliedFrontier = sorted(applied.filter((decision) => !dominated.has(decision.event_id)).map((decision) => decision.event_id));
  const observed = decisions.filter((decision) => dispositions[decision.event_id] !== 'rejected');
  const observedIds = new Set(observed.map((decision) => decision.event_id));
  const observedDominated = new Set(observed.flatMap((decision) => (decision.parents ?? []).filter((parent) => observedIds.has(parent))));
  const observedFrontier = sorted(observed.filter((decision) => !observedDominated.has(decision.event_id)).map((decision) => decision.event_id));
  const admission = baseline(input, current);
  const stateWinner = winner(applied, ancestors, stateOps);
  const dispositionWinner = winner(applied, ancestors, dispositionOps);
  const configurationResolved = current === undefined || !current.request.sla_policy || (input.configuration_resolved && input.configuration_event_id === current.request.configuration_event_id);
  const completeness = { request_observed: current !== undefined, admission_resolved: admission.resolved, configuration_resolved: configurationResolved, decisions_settled: pending.length === 0, template_deferred: Boolean(current?.request.form?.template_event_id) };
  const fold = {
    coordinate: input.coordinate, has_request: current !== undefined,
    ...(current ? { current_event_id: current.event_id, submitter: current.author, submitted_at: current.created_at, retained_revisions: sorted(revisions.map((revision) => revision.event_id)) } : {}),
    // The current revision's own description of itself. Both are emitted only
    // when non-empty, matching the Go fold's omitempty so the certified corpus
    // stays byte-identical across the two implementations.
    ...(current?.request.title ? { title: current.request.title } : {}),
    ...(current?.request.source ? { source: current.request.source } : {}),
    baseline: admission.value, baseline_resolved: admission.resolved,
    state: stateWinner ? stateFor[stateWinner.op]! : 'new',
    ...(stateWinner ? { state_event_id: stateWinner.event_id } : {}),
    ...(admission.resolved || dispositionWinner ? { disposition: dispositionWinner?.op === 'triage/accept' ? 'admitted' as const : dispositionWinner?.payload.disposition ?? admission.value.disposition } : {}),
    ...(dispositionWinner ? { disposition_event_id: dispositionWinner.event_id } : {}),
    ...(stateWinner?.payload.linked_task ? { linked_task: stateWinner.payload.linked_task } : {}),
    ...(stateWinner?.payload.merge_target ? { merge_target: stateWinner.payload.merge_target } : {}),
    ...(stateWinner?.payload.snooze_until ? { snooze_until: stateWinner.payload.snooze_until } : {}),
    ...(stateWinner?.payload.route_target ? { route_target: stateWinner.payload.route_target } : {}),
    ...(appliedIds.length ? { applied: appliedIds } : {}), ...(pending.length ? { pending } : {}), ...(rejected.length ? { rejected } : {}),
    ...(appliedFrontier.length ? { applied_frontier: appliedFrontier } : {}), ...(observedFrontier.length ? { observed_frontier: observedFrontier } : {}),
    ...(history.length ? { history } : {}),
    sla: { applies: false, settled: true }, completeness,
  };
  return { fold, dispositions: Object.fromEntries(Object.entries(dispositions).sort()), reasons: Object.fromEntries(Object.entries(reasons).sort()) } as IntakeFoldResult;
}
