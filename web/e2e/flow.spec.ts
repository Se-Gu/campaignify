import { expect, test, type Locator, type Page } from '@playwright/test'
import { TESTIDS } from '../src/testids.ts'

// The core flow, start to finish, against the real Compose test stack (api,
// two workers, Postgres, Valkey, mock provider) on the mock LLM:
//   brief -> audience -> streamed copy -> builder edit -> stale copy ->
//   regenerate -> preview -> approve (double click) -> delivery completes.
//
// The brief is chosen for the mock planner (backend/internal/llm/mock_segment.go).
// It reads "Istanbul", "cart", "did not buy" and "last 30 days" and emits one
// AND group of three conditions, in this order:
//   1. city is İstanbul
//   2. added to cart at least once in the last 30 days
//   3. purchased exactly 0 times in the last 30 days
// The audience is small on purpose (the seed's 12 scripted demo users plus a
// few random ones, tens to low hundreds after consent), so two workers finish
// it in seconds at the 100 msg/s/channel ceiling instead of minutes.
//
// The builder edit removes the LAST condition (3, the purchase exclusion).
// That widens the audience to everyone in İstanbul who added to cart, which
// is guaranteed to be larger: the seed scripts one consented İstanbul user who
// added to cart and also bought in the last 30 days (internal/seed, k == 6).
const BRIEF =
  'Customers in Istanbul who added something to their cart in the last 30 days but did not buy'

const APPROVE_PATH = /^\/api\/campaigns\/[^/]+\/approve$/

/** "1,234" -> 1234, after the element has rendered a number. */
async function readCount(loc: Locator): Promise<number> {
  await expect(loc).toHaveText(/\d/)
  return Number((await loc.innerText()).replace(/[^\d]/g, ''))
}

/** Counts the times an element went from absent to present, however briefly. */
async function trackAppearances(page: Page, testid: string) {
  await page.addInitScript((id) => {
    const counts: Record<string, number> = {}
    ;(window as unknown as { __appearances: Record<string, number> }).__appearances = counts
    counts[id] = 0
    let present = false
    new MutationObserver(() => {
      const now = document.querySelector(`[data-testid="${id}"]`) !== null
      if (now && !present) counts[id] = (counts[id] ?? 0) + 1
      present = now
    }).observe(document, { childList: true, subtree: true, attributes: true })
  }, testid)
}

const appearances = (page: Page, testid: string) =>
  page.evaluate(
    (id) => (window as unknown as { __appearances: Record<string, number> }).__appearances[id] ?? 0,
    testid,
  )

test('brief to completed delivery', async ({ page }) => {
  test.setTimeout(240_000)

  // Any browser console error or uncaught page error fails the test.
  const browserErrors: string[] = []
  page.on('console', (msg) => {
    if (msg.type() === 'error') browserErrors.push(`console: ${msg.text()}`)
  })
  page.on('pageerror', (err) => browserErrors.push(`pageerror: ${err.message}`))

  // Every approval request that leaves the page, and what the server said.
  const approvals: string[] = []
  const approvalStatuses: number[] = []
  page.on('request', (req) => {
    if (req.method() === 'POST' && APPROVE_PATH.test(new URL(req.url()).pathname)) approvals.push(req.url())
  })
  page.on('response', (res) => {
    const req = res.request()
    if (req.method() === 'POST' && APPROVE_PATH.test(new URL(req.url()).pathname)) approvalStatuses.push(res.status())
  })

  // The streaming indicator can be visible for well under a second; a
  // MutationObserver cannot miss it the way polling can.
  await trackAppearances(page, TESTIDS.copyStreaming)
  const streaming = page.getByTestId(TESTIDS.copyStreaming)

  // 1. Brief.
  await page.goto('/campaigns/new')
  await page.getByTestId(TESTIDS.briefInput).fill(BRIEF)
  await page.getByTestId(TESTIDS.briefSubmit).click()
  await expect(page).toHaveURL(/\/campaigns\/[^/]+$/)

  // 2. Segment card: name, readable rule, per-channel counts.
  const segmentCard = page.getByTestId(TESTIDS.segmentCard)
  await expect(segmentCard).toBeVisible()
  await expect(page.getByTestId(TESTIDS.segmentName)).toContainText('İstanbul', { timeout: 30_000 })
  await expect(page.getByTestId(TESTIDS.segmentRuleText)).toHaveText(/\S/)
  const matched1 = await readCount(page.getByTestId(TESTIDS.segmentCountMatched))
  expect(matched1).toBeGreaterThan(0)
  expect(matched1).toBeLessThan(1000) // a small audience: delivery must finish in seconds
  const sms1 = await readCount(page.getByTestId(TESTIDS.segmentCountSms))
  const email1 = await readCount(page.getByTestId(TESTIDS.segmentCountEmail))
  expect(sms1).toBeLessThanOrEqual(matched1)
  expect(email1).toBeLessThanOrEqual(matched1)

  // 3. Copy streams in: the indicator appeared, then went away, and all
  // three fields and both counters are filled.
  await expect.poll(() => appearances(page, TESTIDS.copyStreaming), { timeout: 30_000 }).toBeGreaterThanOrEqual(1)
  await expect(streaming).toBeHidden({ timeout: 30_000 })
  await expect(page.getByTestId(TESTIDS.copySms)).toHaveValue(/\S/)
  await expect(page.getByTestId(TESTIDS.copySubject)).toHaveValue(/\S/)
  await expect(page.getByTestId(TESTIDS.copyBody)).toHaveValue(/\S/)
  await expect(page.getByTestId(TESTIDS.copySmsCounter)).toHaveText(/\d/)
  await expect(page.getByTestId(TESTIDS.copySubjectCounter)).toHaveText(/\d/)
  await expect(page.getByTestId(TESTIDS.copyStaleBanner)).toHaveCount(0)
  const streamsBeforeEdit = await appearances(page, TESTIDS.copyStreaming)

  // 4. Builder: drop the last condition (the purchase exclusion) and save.
  await page.getByTestId(TESTIDS.segmentEdit).click()
  const builder = page.getByTestId(TESTIDS.builder)
  await expect(builder).toBeVisible()
  const conditions = builder.getByTestId(TESTIDS.builderCondition)
  await expect(conditions).toHaveCount(3)
  await conditions.last().getByTestId(TESTIDS.builderRemoveCondition).click()
  await expect(conditions).toHaveCount(2)
  await builder.getByTestId(TESTIDS.builderSave).click()
  await expect(builder).toBeHidden({ timeout: 15_000 })

  // The audience was recounted: strictly more people match, and each channel
  // reaches at least as many as before.
  await expect
    .poll(() => readCount(page.getByTestId(TESTIDS.segmentCountMatched)), { timeout: 15_000 })
    .toBeGreaterThan(matched1)
  const matched2 = await readCount(page.getByTestId(TESTIDS.segmentCountMatched))
  const sms2 = await readCount(page.getByTestId(TESTIDS.segmentCountSms))
  const email2 = await readCount(page.getByTestId(TESTIDS.segmentCountEmail))
  expect(matched2).toBeLessThan(2000)
  expect(sms2).toBeGreaterThanOrEqual(sms1)
  expect(email2).toBeGreaterThanOrEqual(email1)

  // 5. The audience changed under the copy: the banner says so; regenerating
  // streams new copy, and the banner is gone once it has finished.
  const banner = page.getByTestId(TESTIDS.copyStaleBanner)
  await expect(banner).toBeVisible()
  await banner.getByTestId(TESTIDS.copyRegenerate).click()
  await expect
    .poll(() => appearances(page, TESTIDS.copyStreaming), { timeout: 30_000 })
    .toBeGreaterThan(streamsBeforeEdit)
  await expect(streaming).toBeHidden({ timeout: 30_000 })
  await expect(banner).toHaveCount(0)
  await expect(page.getByTestId(TESTIDS.copySms)).toHaveValue(/\S/)
  await expect(page.getByTestId(TESTIDS.copySubject)).toHaveValue(/\S/)
  await expect(page.getByTestId(TESTIDS.copyBody)).toHaveValue(/\S/)

  // 6. Preview for real recipients.
  await expect(page.getByTestId(TESTIDS.previewPanel)).toBeVisible()
  await expect(page.getByTestId(TESTIDS.previewSample).first()).toBeVisible({ timeout: 15_000 })

  // The counts the delivery must add up to: what the card shows right now.
  const reachable = {
    sms: await readCount(page.getByTestId(TESTIDS.segmentCountSms)),
    email: await readCount(page.getByTestId(TESTIDS.segmentCountEmail)),
  }
  expect(reachable.sms).toBe(sms2)
  expect(reachable.email).toBe(email2)

  // 7. Approve with a double click. The button disables itself after the
  // first click, so exactly one POST must leave the page.
  const approve = page.getByTestId(TESTIDS.approveButton)
  await expect(approve).toBeEnabled({ timeout: 15_000 })
  await approve.dblclick()
  await expect(page).toHaveURL(/\/campaigns\/[^/]+\/dashboard$/, { timeout: 15_000 })
  expect(approvals).toHaveLength(1)
  await expect.poll(() => approvalStatuses).toEqual([200])
  await expect(page.getByTestId(TESTIDS.approveError)).toHaveCount(0)

  // 8. Delivery reaches completed, and every consented message ended up
  // sent, failed or dropped: nothing lost, nothing duplicated into the totals.
  await expect(page.getByTestId(TESTIDS.dashboard)).toBeVisible()
  await expect(page.getByTestId(TESTIDS.dashboardStatus)).toHaveAttribute('data-status', 'completed', {
    timeout: 120_000,
  })
  for (const channel of ['sms', 'email'] as const) {
    const card = page.locator(`[data-testid="${TESTIDS.dashboardChannel}"][data-channel="${channel}"]`)
    await expect(card).toBeVisible()
    const read = (id: string) => readCount(card.getByTestId(id))
    await expect
      .poll(
        async () =>
          (await read(TESTIDS.dashboardSent)) +
          (await read(TESTIDS.dashboardFailed)) +
          (await read(TESTIDS.dashboardDropped)),
        { timeout: 15_000, message: `${channel}: sent + failed + dropped` },
      )
      .toBe(reachable[channel])
    expect(await read(TESTIDS.dashboardRetrying)).toBe(0)
    expect(await read(TESTIDS.dashboardSent)).toBeGreaterThan(0)
  }

  expect(browserErrors).toEqual([])
})
