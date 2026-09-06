import axe from 'axe-core'
import { expect, test, type Page } from '@playwright/test'

const ORIGIN = 'http://127.0.0.1:4173'

async function expectAxeClean(page: Page) {
  await page.addScriptTag({ content: axe.source })
  const violations = await page.evaluate(async () => {
    const result = await (window as unknown as { axe: { run(): Promise<{ violations: { id: string; help: string }[] }> } }).axe.run()
    return result.violations
  })
  expect(violations).toEqual([])
}

test('keyboard navigation skips, restores focus, and announces without reload', async ({ page }) => {
  let documents = 0
  const nonStaticHttp: string[] = []
  page.on('request', (request) => {
    const url = new URL(request.url())
    if (request.resourceType() === 'document') documents += 1
    if (
      url.protocol.startsWith('http') &&
      (url.origin !== ORIGIN || ['xhr', 'fetch', 'eventsource'].includes(request.resourceType())) &&
      url.pathname !== '/manifest.webmanifest'
    ) {
      nonStaticHttp.push(request.url())
    }
  })

  await page.goto('/')
  await page.keyboard.press('Tab')
  await expect(page.getByRole('link', { name: 'Skip to content' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.locator('#main-content')).toBeFocused()

  await page.getByRole('link', { name: 'Board', exact: true }).focus()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('heading', { name: 'Board' })).toBeFocused()
  await expect(page.getByTestId('route-announcer')).toHaveText('Navigated to Workflow board')
  expect(documents).toBe(1)
  expect(nonStaticHttp).toEqual([])
})

for (const viewport of [
  { name: 'desktop', width: 1280, height: 800 },
  { name: 'narrow', width: 360, height: 740 },
]) {
  test(`has no axe violations at ${viewport.name} width`, async ({ page }) => {
    await page.setViewportSize(viewport)
    await page.goto('/')
    await expectAxeClean(page)
    await page.getByRole('link', { name: 'Roadmap' }).click()
    await expect(page.getByRole('heading', { name: 'Roadmap' })).toBeFocused()
    await expect(page.getByTestId('unconfigured')).toContainText('No repository is configured')
    await expectAxeClean(page)
  })
}

test('the customer directory route is reachable, qualified, and discloses nothing without a grant', async ({ page }) => {
  await page.goto('/customers')
  await expect(page.getByRole('heading', { name: 'Customers' })).toBeVisible()
  // No identity is connected: the screen shows a qualified state and never a
  // row count. The directory is grants-gated with visibility before counts.
  await expect(page.locator('body')).not.toContainText(/\d+ customers?/)
  await expectAxeClean(page)
  await page.goto('/customers/acme')
  await expect(page.getByRole('heading', { name: 'Customers' })).toBeVisible()
  await expectAxeClean(page)
})
