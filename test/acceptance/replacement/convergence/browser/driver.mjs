/**
 * The browser driver for the two-surface convergence proof.
 *
 * It launches a real headless Chromium through Playwright, opens the harness
 * page, and then does nothing on its own initiative: every step is taken
 * because the Go side of the scenario asked for it, over a control channel the
 * Go test serves. The two surfaces are therefore genuinely interleaved -- the
 * browser is holding a queued mutation at the same instant the CLI is holding
 * one -- rather than run one after the other and described as concurrent.
 *
 * Everything this driver reports is read out of the page. It computes nothing.
 */
import process from 'node:process'
import path from 'node:path'
import { createRequire } from 'node:module'

// Playwright is resolved from the web workspace rather than from beside this
// file. The driver lives with the acceptance package it belongs to, and the
// browser toolchain lives with the application it drives; resolving explicitly
// is what lets both stay where they belong.
const webDir = process.env['CONVERGENCE_WEB_DIR']
if (!webDir) {
  console.error('CONVERGENCE_WEB_DIR is required')
  process.exit(2)
}
const requireFromWeb = createRequire(path.join(webDir, 'package.json'))
const { chromium } = requireFromWeb('@playwright/test')

const control = process.env['CONVERGENCE_CONTROL']
const pageUrl = process.env['CONVERGENCE_PAGE']
if (!control || !pageUrl) {
  console.error('CONVERGENCE_CONTROL and CONVERGENCE_PAGE are required')
  process.exit(2)
}

const post = async (path, body) => {
  const response = await fetch(`${control}${path}`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(body),
  })
  if (!response.ok) throw new Error(`${path} answered ${response.status}`)
  return response.json()
}

const nextPhase = async () => {
  for (;;) {
    const response = await fetch(`${control}/phase`)
    if (!response.ok) throw new Error(`/phase answered ${response.status}`)
    const phase = await response.json()
    if (phase.name !== 'wait') return phase
    await new Promise((resolve) => setTimeout(resolve, 100))
  }
}

const browser = await chromium.launch()
const context = await browser.newContext()
const page = await context.newPage()
const consoleLines = []
page.on('console', (message) => consoleLines.push(`${message.type()}: ${message.text()}`))
page.on('pageerror', (error) => consoleLines.push(`pageerror: ${error.message}`))

try {
  await page.goto(pageUrl)
  await page.waitForFunction(() => globalThis.__convergence !== undefined, null, { timeout: 30_000 })

  for (;;) {
    const phase = await nextPhase()
    if (phase.name === 'done') break

    let result
    switch (phase.name) {
      case 'start':
        result = await page.evaluate((config) => globalThis.__convergence.start(config), phase.config)
        break

      case 'observe':
        result = await page.evaluate(() => globalThis.__convergence.observe())
        break

      case 'offline':
        // The page really loses the network. Playwright's offline mode is
        // enforced by the browser, so the WebSocket does not merely idle: it
        // cannot be opened, which is what a client on a train experiences.
        await context.setOffline(true)
        await page.evaluate(() => globalThis.__convergence.offline())
        result = { offline: await page.evaluate(() => !navigator.onLine) }
        break

      case 'submit':
        result = await page.evaluate(
          ({ operation, params }) => globalThis.__convergence.submit(operation, params),
          phase,
        )
        break

      case 'eligibility':
        result = await page.evaluate(
          ({ operation, params }) => globalThis.__convergence.eligibility(operation, params),
          phase,
        )
        break

      case 'queue':
        result = await page.evaluate(() => globalThis.__convergence.queue())
        break

      case 'online':
        await context.setOffline(false)
        await page.evaluate(() => globalThis.__convergence.reconnect())
        result = { offline: await page.evaluate(() => !navigator.onLine) }
        break

      case 'flush':
        result = await page.evaluate(() => globalThis.__convergence.flush())
        break

      case 'corrupt':
        await page.evaluate((queueId) => globalThis.__convergence.corrupt(queueId), phase.queueId)
        result = { corrupted: phase.queueId }
        break

      default:
        throw new Error(`unknown phase ${phase.name}`)
    }
    await post('/report', { phase: phase.name, sequence: phase.sequence, result })
  }
} catch (error) {
  await post('/report', {
    phase: 'error',
    sequence: -1,
    result: { message: String(error && error.stack ? error.stack : error), console: consoleLines },
  }).catch(() => {})
  console.error(error)
  console.error(consoleLines.join('\n'))
  process.exitCode = 1
} finally {
  await browser.close()
}
