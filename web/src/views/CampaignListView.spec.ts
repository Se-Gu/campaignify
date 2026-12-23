// The campaign list with the real view and client over a fake `fetch` that
// answers from the frozen fixture (contracts/fixtures/http/campaign-list.json).

import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { readFixture } from '../__tests__/fixtures.ts'
import type { CampaignListResponse, ErrorResponse } from '../api/types.ts'
import { createAppRouter } from '../router.ts'
import { TESTIDS } from '../testids.ts'
import CampaignListView from './CampaignListView.vue'

enableAutoUnmount(afterEach)

const list = readFixture<CampaignListResponse>('campaign-list.json')
const notFound = readFixture<ErrorResponse>('error-not-found.json')

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

afterEach(() => {
  vi.unstubAllGlobals()
})

type Reply = Response | Promise<Response>
function stubFetch(...replies: (() => Reply)[]) {
  let i = 0
  const fn = vi.fn(async (_url: string) => {
    const reply = replies[Math.min(i, replies.length - 1)]
    i++
    if (reply === undefined) throw new Error('no reply configured')
    return reply()
  })
  vi.stubGlobal('fetch', fn)
  return fn
}

async function mountList(): Promise<VueWrapper> {
  const router = createAppRouter(createMemoryHistory())
  await router.push('/')
  await router.isReady()
  const w = mount(CampaignListView, { global: { plugins: [router] } })
  await flushPromises()
  return w
}

const sel = (id: string) => `[data-testid="${id}"]`
const rowFor = (w: VueWrapper, status: string) => w.get(`${sel(TESTIDS.campaignRow)}[data-status="${status}"]`)
const hrefs = (row: VueWrapper | ReturnType<VueWrapper['get']>) =>
  row.findAll('a').map((a) => a.attributes('href'))

describe('CampaignListView', () => {
  it('asks the API for the list and shows one row per campaign', async () => {
    const fetch = stubFetch(() => json(list))
    const w = await mountList()
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(fetch.mock.calls[0]?.[0]).toBe('/api/campaigns')

    expect(w.find(sel(TESTIDS.campaignList)).exists()).toBe(true)
    const rows = w.findAll(sel(TESTIDS.campaignRow))
    expect(rows).toHaveLength(list.campaigns.length)
    // Newest first, as the API sent them.
    expect(rows.map((r) => r.attributes('data-status'))).toEqual(list.campaigns.map((c) => c.status))
  })

  it('shows the segment name, brief, status and times of each row', async () => {
    stubFetch(() => json(list))
    const w = await mountList()

    const sending = rowFor(w, 'sending')
    expect(sending.text()).toContain('İstanbul sepeti terk edenler')
    expect(sending.text()).toContain('sepete ürün ekleyip')
    expect(sending.text()).toContain('Sending')
    expect(sending.text()).toContain('approved')
    expect(sending.text()).not.toContain('finished')

    const draft = rowFor(w, 'draft')
    expect(draft.text()).toContain('Untitled draft')
    expect(draft.text()).toContain('Draft')
    expect(draft.text()).not.toContain('approved')

    const done = rowFor(w, 'completed')
    expect(done.text()).toContain('London product viewers')
    expect(done.text()).toContain('Completed')
    expect(done.text()).toContain('finished')
    const times = done.findAll('time').map((t) => t.attributes('datetime'))
    expect(times).toEqual(['2026-12-21T11:00:00Z'])
  })

  it('links a draft to the composer and sending or completed campaigns to the dashboard', async () => {
    stubFetch(() => json(list))
    const w = await mountList()

    const [sendingC, draftC, doneC] = list.campaigns
    expect(hrefs(rowFor(w, 'draft'))).toEqual([`/campaigns/${draftC?.id}`])
    expect(hrefs(rowFor(w, 'sending'))).toEqual([`/campaigns/${sendingC?.id}/dashboard`])
    expect(hrefs(rowFor(w, 'completed'))).toEqual([`/campaigns/${doneC?.id}/dashboard`])
    // The link says where it goes to a screen reader; sighted users get the row.
    const label = (status: string) => rowFor(w, status).get('a').attributes('aria-label')
    expect(label('draft')).toContain('Continue editing')
    expect(label('sending')).toContain('Live status')
    expect(label('completed')).toContain('View results')
  })

  it('links a ready campaign to the composer, where it is approved', async () => {
    const first = list.campaigns[0]
    if (first === undefined) throw new Error('empty fixture')
    stubFetch(() => json({ campaigns: [{ ...first, status: 'ready', approved_at: null }] }))
    const w = await mountList()
    expect(hrefs(rowFor(w, 'ready'))).toEqual([`/campaigns/${first.id}`])
    expect(rowFor(w, 'ready').text()).toContain('Ready to approve')
  })

  it('has the brief box for a new campaign above the list', async () => {
    stubFetch(() => json(list))
    const w = await mountList()
    const form = w.get(sel(TESTIDS.newCampaign))
    expect(form.find(sel(TESTIDS.briefInput)).exists()).toBe(true)
    expect(form.find(sel(TESTIDS.briefSubmit)).exists()).toBe(true)
  })

  it('search filters the loaded rows by segment name or brief, without a request', async () => {
    const fetch = stubFetch(() => json(list))
    const w = await mountList()
    const search = w.get('input[type="search"]')

    await search.setValue('london')
    expect(w.findAll(sel(TESTIDS.campaignRow)).map((r) => r.attributes('data-status'))).toEqual(['completed'])
    expect(w.text()).toContain('1 of 3 campaigns')

    // Case, accents and the Turkish i are ignored: "SEPET" finds "sepete",
    // "istanbul" and "ISTANBUL" find "İstanbul".
    for (const q of ['SEPET', 'istanbul', 'ISTANBUL', 'İstanbul']) {
      await search.setValue(q)
      expect(w.findAll(sel(TESTIDS.campaignRow)).map((r) => r.attributes('data-status')), q).toContain('sending')
    }

    await search.setValue('nothing like this')
    expect(w.findAll(sel(TESTIDS.campaignRow))).toHaveLength(0)
    expect(w.text()).toContain('No campaign matches')

    await search.setValue('')
    expect(w.findAll(sel(TESTIDS.campaignRow))).toHaveLength(3)
    expect(w.text()).toContain('3 campaigns')
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('shows loading until the list arrives', async () => {
    let release!: (r: Response) => void
    const pending = new Promise<Response>((r) => (release = r))
    stubFetch(() => pending)
    const w = await mountList()
    expect(w.get('[data-role="loading"]').text()).toContain('Loading')
    expect(w.find(sel(TESTIDS.campaignList)).exists()).toBe(false)

    release(json(list))
    await flushPromises()
    expect(w.find('[data-role="loading"]').exists()).toBe(false)
    expect(w.findAll(sel(TESTIDS.campaignRow))).toHaveLength(3)
  })

  it('shows an empty state, with the brief box still there', async () => {
    stubFetch(() => json({ campaigns: [] }))
    const w = await mountList()
    expect(w.get('[data-role="empty"]').text()).toContain('No campaigns yet')
    expect(w.find(sel(TESTIDS.campaignList)).exists()).toBe(false)
    expect(w.find(sel(TESTIDS.newCampaign)).exists()).toBe(true)
  })

  it('shows the API error with a retry that reloads the list', async () => {
    const fetch = stubFetch(
      () => json(notFound, 500),
      () => json(list),
    )
    const w = await mountList()
    expect(w.get('[role="alert"]').text()).toContain('Could not load the campaigns')
    expect(w.find(sel(TESTIDS.campaignList)).exists()).toBe(false)
    expect(w.find('[data-role="empty"]').exists()).toBe(false)

    const retry = w.findAll('button').find((b) => b.text() === 'Try again')
    expect(retry).toBeDefined()
    await retry?.trigger('click')
    await flushPromises()
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(w.find('[role="alert"]').exists()).toBe(false)
    expect(w.findAll(sel(TESTIDS.campaignRow))).toHaveLength(3)
  })

  it('shows an error when the network is down', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        throw new TypeError('Failed to fetch')
      }),
    )
    const w = await mountList()
    expect(w.find('[role="alert"]').exists()).toBe(true)
    expect(w.find(sel(TESTIDS.campaignRow)).exists()).toBe(false)
  })
})
