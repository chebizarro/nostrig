import { expect, test } from '@playwright/test'

const repository = `30617:${'a'.repeat(64)}:offline-shell`

test('cached static shell never upgrades retained relay evidence', async ({ page, context }) => {
  await page.goto('/settings/connection')
  await page.getByTestId('repository-input').fill(repository)
  await page.getByTestId('relays-input').fill('wss://relay.unreachable.example')
  await page.getByTestId('save-settings').click()
  await expect(page.getByTestId('repository-status')).toHaveText(repository)
  await page.waitForFunction(async () => (await navigator.serviceWorker.getRegistration()) !== undefined)
  if (await page.evaluate(() => navigator.serviceWorker.controller === null)) await page.reload()

  await context.setOffline(true)
  await page.reload()
  await expect(page.getByRole('heading', { name: 'Settings' })).toBeVisible()
  await page.getByRole('link', { name: 'Tasks' }).click()
  await expect(page.getByTestId('coverage').first()).not.toHaveAttribute('data-coverage', 'complete')
  await expect(page.getByTestId('empty-state')).toHaveAttribute('data-unproven', 'true')

  const cachedUrls = await page.evaluate(async () => {
    const urls: string[] = []
    for (const name of await caches.keys()) for (const request of await (await caches.open(name)).keys()) urls.push(request.url)
    return urls
  })
  expect(cachedUrls.length).toBeGreaterThan(0)
  expect(cachedUrls.every((value) => new URL(value).origin === 'http://127.0.0.1:4173')).toBe(true)
  expect(cachedUrls.some((value) => /api|graphql|evidence|relay/i.test(new URL(value).pathname))).toBe(false)
})
