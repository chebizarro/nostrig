import { expect, test, type Page } from '@playwright/test'

const ORIGIN = 'http://127.0.0.1:4173'
const REPOSITORY = `30617:${'a'.repeat(64)}:manifest/repo`

/**
 * The relay-only seam.
 *
 * Every origin except the app's own is blocked, including any relay it tries to
 * reach. What is being proven is not that the app works online -- it is that it
 * boots, navigates, reads, and reports honestly with no backend, no API, no
 * daemon, and no relay answering.
 */
test.beforeEach(async ({ context }) => {
  await context.route('**/*', async (route) => {
    const url = new URL(route.request().url())
    if (url.origin === ORIGIN) {
      await route.continue()
      return
    }
    await route.abort('blockedbyclient')
  })
})

function trackForeignRequests(page: Page): string[] {
  const failures: string[] = []
  page.on('requestfailed', (request) => {
    if (new URL(request.url()).origin !== ORIGIN) {
      failures.push(request.url())
    }
  })
  return failures
}

test('boots and renders with no backend, API, or daemon reachable', async ({ page }) => {
  const failures = trackForeignRequests(page)

  await page.goto('/')
  await expect(page.getByRole('heading', { name: 'Manifest' })).toBeVisible()

  // Nothing is configured, so nothing has been asked and nothing is claimed.
  await expect(page.getByTestId('unconfigured')).toContainText('nothing has been proven')
  await expect(page.getByTestId('repository-status')).toHaveText('no repository configured')

  // Every read view says the same thing while unconfigured, including the
  // inbox: nothing was asked, so nothing is claimed.
  await page.getByRole('link', { name: 'inbox' }).click()
  await expect(page.getByTestId('unconfigured')).toBeVisible()

  expect(failures).toEqual([])
})

test('configures a repository and still reports honestly with no relay answering', async ({ page }) => {
  await page.goto('/settings/connection')
  await page.getByTestId('repository-input').fill(REPOSITORY)
  await page.getByTestId('relays-input').fill('wss://relay.unreachable.example')
  await page.getByTestId('save-settings').click()

  await expect(page.getByTestId('repository-status')).toHaveText(REPOSITORY)

  await page.getByRole('link', { name: 'tasks' }).click()
  await expect(page.getByRole('heading', { name: 'Tasks' })).toBeVisible()

  // No relay can answer, so the verdict is partial and the empty state refuses
  // to claim the repository has no tasks.
  await expect(page.getByTestId('coverage').first()).toHaveAttribute(
    'data-coverage',
    'bounded_incomplete',
  )
  await expect(page.getByTestId('empty-state')).toHaveAttribute('data-unproven', 'true')
  await expect(page.getByTestId('empty-state')).toContainText('not a claim')

  await page.getByRole('link', { name: 'Board', exact: true }).click()
  await expect(page.getByTestId('qualified-view')).toHaveAttribute('data-qualified-state', 'nothing-proven')

  await page.getByRole('link', { name: 'projects' }).click()
  await expect(page.getByTestId('empty-state')).toContainText('not a claim')

  // The inbox needs an identity, and says so rather than fetching nothing and
  // showing an empty list.
  await page.getByRole('link', { name: 'inbox' }).click()
  await expect(page.getByTestId('inbox-unauthenticated')).toContainText(
    'no relay has been told who you are',
  )
})

test('survives a reload offline and keeps its configuration', async ({ page }) => {
  await page.goto('/settings/connection')
  await page.getByTestId('repository-input').fill(REPOSITORY)
  await page.getByTestId('save-settings').click()
  await expect(page.getByTestId('repository-status')).toHaveText(REPOSITORY)

  await page.reload()
  // The configuration survives, the worker reopens its cache, and the views
  // answer from it rather than from a network nobody can reach.
  await expect(page.getByTestId('repository-status')).toHaveText(REPOSITORY)
  await page.getByRole('link', { name: 'tasks' }).click()
  await expect(page.getByRole('heading', { name: 'Tasks' })).toBeVisible()
})

test('is installable: a manifest with icons and a registered shell service worker', async ({ page }) => {
  await page.goto('/')

  const manifestHref = await page.getAttribute('link[rel="manifest"]', 'href')
  expect(manifestHref).toBe('/manifest.webmanifest')

  const manifest = await page.evaluate(async () => {
    const response = await fetch('/manifest.webmanifest')
    return (await response.json()) as {
      name: string
      start_url: string
      display: string
      icons: { sizes: string; type: string }[]
    }
  })
  expect(manifest.name).toBe('Manifest')
  expect(manifest.display).toBe('standalone')
  expect(manifest.icons.map((icon) => icon.sizes)).toContain('192x192')
  expect(manifest.icons.map((icon) => icon.sizes)).toContain('512x512')

  await page.waitForFunction(async () => {
    const registration = await navigator.serviceWorker.getRegistration()
    return registration !== undefined
  })
})
