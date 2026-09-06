import axe from 'axe-core'
import { expect, test, type Page } from '@playwright/test'
import { REALTIME_OWNER, RealtimeRelayControl } from './support/realtime-relay'

async function axeClean(page: Page) {
  await page.addScriptTag({ content: axe.source })
  const violations = await page.evaluate(async () => (await (window as any).axe.run()).violations.map((item: any) => item.id))
  expect(violations).toEqual([])
}

const routes = ['/tasks','/board','/roadmap','/projects','/projects/example','/cycles','/cycles/example','/dashboards','/dashboards/example','/inbox','/triage','/customers','/customers/acme','/admin','/admin/customer-ops','/settings','/settings/connection','/settings/evidence','/settings/appearance','/settings/storage','/settings/service-worker','/settings/queue','/outbox']
for (const viewport of [{ width: 1280, height: 800 }, { width: 360, height: 740 }]) {
  test(`every product route is axe-clean at ${viewport.width}px`, async ({ page }) => {
    await page.setViewportSize(viewport)
    for (const route of routes) {
      await page.goto(route); await expect(page.locator('[data-route-heading]')).toBeVisible(); await axeClean(page)
    }
  })
}

test('realtime presence, relay health, and pending ghost are axe-clean under reduced motion', async ({ page }) => {
  const relay = new RealtimeRelayControl()
  await relay.install(page, 'a', 'nip07')
  await page.goto('/settings/identity')
  await page.getByTestId('connect-nip07').click()
  await page.evaluate(() => document.documentElement.setAttribute('data-reduced-motion', 'reduce'))

  await relay.ephemeralFanOut('a', 'a', 'typing', 15)
  await page.evaluate(() => { history.pushState(null, '', '/tasks/task-1'); dispatchEvent(new PopStateEvent('popstate')) })
  await expect(page.getByRole('list', { name: 'People on this task' })).toContainText('is typing on this task')
  await axeClean(page)

  await relay.forceDisconnect('a')
  await relay.reconnectWithDelayedEOSE('a')
  await page.evaluate(() => { history.pushState(null, '', '/settings/evidence'); dispatchEvent(new PopStateEvent('popstate')) })
  await expect(page.getByRole('heading', { name: 'Relay socket health' })).toBeVisible()
  await axeClean(page)

  await relay.acknowledgeBoardMove('a', 'q-a11y')
  await page.evaluate(() => { history.pushState(null, '', '/board'); dispatchEvent(new PopStateEvent('popstate')) })
  await expect(page.getByTestId('board-move-ghost')).toContainText('NON-COUNTING')
  await expect(page.locator('html')).toHaveAttribute('data-reduced-motion', 'reduce')
  await axeClean(page)
  expect(await page.evaluate(() => (window as any).__realtime.signerPubkey)).toBe(REALTIME_OWNER)
})

test('keyboard-only shell journey and explicit reduced motion', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('manifest.web.settings.v2', JSON.stringify({ repository: `30617:${'a'.repeat(64)}:a11y`, coordinator: null, relays: ['wss://relay.invalid'], signerMode: 'read-only', staleAfterSeconds: 300, theme: 'system', reducedMotion: false, nip46BunkerUrl: null })))
  await page.goto('/settings/appearance')
  await page.keyboard.press('Tab'); await expect(page.getByRole('link', { name: 'Skip to content' })).toBeFocused()
  await page.keyboard.press('Enter'); await expect(page.locator('#main-content')).toBeFocused()
  const reduced = page.getByRole('checkbox', { name: 'Reduce motion' }); await reduced.check()
  await page.getByRole('button', { name: 'Save appearance' }).click()
  await expect(page.locator('html')).toHaveAttribute('data-reduced-motion', 'reduce')
  await page.getByRole('link', { name: 'Tasks' }).focus(); await page.keyboard.press('Enter')
  await expect(page.getByRole('heading', { name: 'Tasks' })).toBeFocused()
  await expect(page.getByTestId('route-announcer')).toContainText('Navigated to Tasks')
})
