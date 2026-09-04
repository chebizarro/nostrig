import { expect, test } from '@playwright/test'

/**
 * The relay-only seam.
 *
 * Every origin except the app's own is blocked. If the foundation could only
 * boot because something answered on localhost or an API host, this fails.
 */
test.beforeEach(async ({ context }) => {
  await context.route('**/*', async (route) => {
    const url = new URL(route.request().url())
    if (url.origin === 'http://127.0.0.1:4173') {
      await route.continue()
      return
    }
    await route.abort('blockedbyclient')
  })
})

test('boots and renders with no backend, API, or daemon reachable', async ({ page }) => {
  const failures: string[] = []
  page.on('requestfailed', (request) => {
    const url = new URL(request.url())
    if (url.origin !== 'http://127.0.0.1:4173') {
      failures.push(request.url())
    }
  })

  await page.goto('/')
  await expect(page.getByRole('heading', { name: 'Manifest' })).toBeVisible()

  // The semantic core starts in the browser, in its own Worker, and answers.
  // It reports that nothing has been proven, which is the honest state for a
  // client with no repository configured -- not an empty list presented as
  // fact.
  await expect(page.getByTestId('evidence')).toContainText('nothing has been proven')

  await page.getByRole('link', { name: 'inbox' }).click()
  await expect(page.getByRole('heading', { name: 'inbox' })).toBeVisible()

  // Reaching for a blocked origin at all would be a defect even if the app
  // survived it: the foundation must not depend on one being there.
  expect(failures).toEqual([])
})
