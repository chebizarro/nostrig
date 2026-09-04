import type { TaskTimelineEntry } from '../../worker/messages'

export function ActivityTimeline({
  entries,
  historyBeforeCheckpointAvailable,
}: {
  entries: readonly TaskTimelineEntry[]
  historyBeforeCheckpointAvailable: boolean
}) {
  return (
    <section aria-labelledby="activity-heading">
      <h3 id="activity-heading">Activity timeline</h3>
      {!historyBeforeCheckpointAvailable && (
        <p class="timeline-boundary" role="note" data-testid="timeline-boundary">
          History before checkpoint unavailable. Activity below begins at the retained checkpoint boundary and is not a complete timeline.
        </p>
      )}
      {entries.length === 0 ? (
        <p>No post-checkpoint activity is proven.</p>
      ) : (
        <ol class="task-timeline" data-testid="task-timeline">
          {entries.map((entry) => (
            <li key={entry.eventId} data-outcome={entry.outcome}>
              <p><strong>{entry.summary}</strong></p>
              <dl>
                <dt>Event</dt><dd><code>{entry.eventId}</code></dd>
                <dt>When</dt><dd>{new Date(entry.createdAt * 1000).toISOString()}</dd>
                <dt>Signer</dt><dd><code>{entry.signer}</code></dd>
                <dt>Actor root</dt><dd><code>{entry.actorRoot}</code></dd>
                <dt>Outcome</dt><dd>{entry.outcome}</dd>
                <dt>Parents</dt><dd>{entry.parents.length === 0 ? 'none' : entry.parents.join(', ')}</dd>
              </dl>
            </li>
          ))}
        </ol>
      )}
    </section>
  )
}
