// @vitest-environment jsdom
import { fireEvent, render, screen } from '@testing-library/preact'
import { describe, expect, it, vi } from 'vitest'
import { formatAxeViolations, runAxe } from '../../test/a11y'
import { TaskPresence } from './task-presence'

const snapshot = {
  taskId: 'task-1', observedAt: 1, staleHint: true,
  people: [
    { rootPubkey: 'a'.repeat(64), operation: 'typing' as const, createdAt: 1, expiresAt: 10, eventId: '1'.repeat(64) },
    { rootPubkey: 'b'.repeat(64), operation: 'viewing' as const, createdAt: 1, expiresAt: 10, eventId: '2'.repeat(64) },
  ],
}

describe('accessible task presence', () => {
  it('uses explicit privacy and task-level wording, and the toggle is keyboard operable', async () => {
    const onChange = vi.fn()
    const { container } = render(<TaskPresence snapshot={snapshot} sharing={false} sharingAvailable onSharingChange={onChange} displayName={(root) => root.startsWith('a') ? 'Alice' : 'Bob'} />)
    expect(screen.getByText('Presence is relay-visible and is not confidential. Sharing is off by default for each session.')).toBeTruthy()
    expect(screen.getByText('Alice is typing on this task')).toBeTruthy()
    expect(screen.queryByText(/editing field/i)).toBeNull()
    const toggle = screen.getByRole('checkbox', { name: /share when/i })
    toggle.focus()
    fireEvent.keyDown(toggle, { key: ' ' })
    fireEvent.click(toggle)
    expect(onChange).toHaveBeenCalledWith(true)
    const results = await runAxe(container)
    expect(results.violations, formatAxeViolations(results)).toEqual([])
  })
})
