import type { ComponentChildren } from 'preact'

export function LiveRegion({
  children,
  politeness = 'polite',
  testId,
}: {
  children: ComponentChildren
  politeness?: 'polite' | 'assertive'
  testId?: string
}) {
  return (
    <div class="visually-hidden" role="status" aria-live={politeness} aria-atomic="true" data-testid={testId}>
      {children}
    </div>
  )
}
