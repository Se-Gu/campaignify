// The dashboard view driven by the recorded progress stream
// (contracts/fixtures/sse/progress.sse) through a fake EventSource: the real
// view, composable, reducer and cards, with only the browser's EventSource
// replaced. It proves what the user sees at several points of a send, after
// `completed`, and in every non-happy state.

import { readFileSync } from 'node:fs'
// Node's own URL: under the jsdom environment the global URL is jsdom's.
import { URL as NodeURL } from 'node:url'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { SseParser, type SseEvent } from '../api/sse.ts'
import type { ProgressResponse } from '../api/types.ts'
import { createAppRouter } from '../router.ts'
import { TESTIDS } from '../testids.ts'
import DashboardView from './DashboardView.vue'

enableAutoUnmount(afterEach)

const CAMPAIGN = '7c9e6679-7425-40de-944b-e07fc1f90ae7'

function fixtureEvents(): SseEvent[] {
  const text = readFileSync(new NodeURL('../../../contracts/fixtures/sse/progress.sse', import.meta.url), 'utf8')
  const p = new SseParser()
  return [...p.feed(text), ...p.end()]
}

/** The browser's EventSource, reduced to what the app uses, with hooks for the test. */
class FakeEventSource {
  static CONNECTING = 0
  static OPEN = 1
  static CLOSED = 2
  static instances: FakeEventSource[] = []

  readyState = FakeEventSource.CONNECTING
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  private listeners = new Map<string, ((e: MessageEvent<string>) => void)[]>()

  constructor(readonly url: string) {
    FakeEventSource.instances.push(this)
  }

  addEventListener(type: string, fn: (e: MessageEvent<string>) => void) {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn])
  }

  close() {
    this.readyState = FakeEventSource.CLOSED
  }

  get closed() {
    return this.readyState === FakeEventSource.CLOSED
  }

  open() {
    this.readyState = FakeEventSource.OPEN
    this.onopen?.()
  }

  send(ev: SseEvent) {
    for (const fn of this.listeners.get(ev.event) ?? []) fn({ data: ev.data } as MessageEvent<string>)
  }

  /** The connection dropped and the browser is retrying by itself. */
  drop() {
    this.readyState = FakeEventSource.CONNECTING
    this.onerror?.()
  }

  /** The browser gave up (e.g. a 404). */
  giveUp() {
    this.readyState = FakeEventSource.CLOSED
    this.onerror?.()
  }
}

const latest = () => {
  const es = FakeEventSource.instances.at(-1)
  if (es === undefined) throw new Error('no EventSource was opened')
  return es
}

async function mountDashboard(): Promise<VueWrapper> {
  const router = createAppRouter(createMemoryHistory())
  await router.push(`/campaigns/${CAMPAIGN}/dashboard`)
  await router.isReady()
  const w = mount(DashboardView, { props: { id: CAMPAIGN }, global: { plugins: [router] } })
  await flushPromises()
  return w
}

const sel = (id: string) => `[data-testid="${id}"]`
const card = (w: VueWrapper, channel: 'sms' | 'email') =>
  w.get(`${sel(TESTIDS.dashboardChannel)}[data-channel="${channel}"]`)
const text = (w: VueWrapper, channel: 'sms' | 'email', id: string) => card(w, channel).get(sel(id)).text()
const role = (w: VueWrapper, channel: 'sms' | 'email', r: string) =>
  card(w, channel).get(`[data-role="${r}"]`).text()

/** Plays fixture events [0, upTo) on the open stream. */
async function play(w: VueWrapper, events: SseEvent[]) {
  for (const ev of events) latest().send(ev)
  await flushPromises()
  return w
}

beforeEach(() => {
  FakeEventSource.instances = []
  vi.stubGlobal('EventSource', FakeEventSource)
})
afterEach(() => {
  vi.unstubAllGlobals()
})

describe('DashboardView on the recorded progress stream', () => {
  it('opens the progress stream of the campaign', async () => {
    await mountDashboard()
    expect(FakeEventSource.instances).toHaveLength(1)
    expect(latest().url).toBe(`/api/campaigns/${CAMPAIGN}/progress`)
  })

  it('shows loading until the first snapshot arrives', async () => {
    const w = await mountDashboard()
    expect(w.find('[data-role="loading"]').exists()).toBe(true)
    expect(w.find(sel(TESTIDS.dashboardChannel)).exists()).toBe(false)

    latest().open()
    await play(w, fixtureEvents().slice(0, 1))
    expect(w.find('[data-role="loading"]').exists()).toBe(false)
    expect(w.findAll(sel(TESTIDS.dashboardChannel))).toHaveLength(2)
  })

  it('shows everything queued at the start', async () => {
    const w = await mountDashboard()
    latest().open()
    await play(w, fixtureEvents().slice(0, 1))

    expect(w.get(sel(TESTIDS.dashboardStatus)).text()).toContain('Sending')
    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('0')
    expect(role(w, 'sms', 'queued')).toBe('251')
    expect(role(w, 'sms', 'in-progress')).toBe('0')
    expect(card(w, 'sms').text()).toContain('0 of 251 finished')
    expect(role(w, 'email', 'queued')).toBe('289')
    // Nothing finished yet: no coloured segment.
    expect(w.findAll('[data-segment]')).toHaveLength(0)
  })

  it('shows sent, retrying, in-progress, throughput and the error mid-send', async () => {
    const w = await mountDashboard()
    latest().open()
    await play(w, fixtureEvents().slice(0, 2))

    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('91')
    expect(text(w, 'sms', TESTIDS.dashboardRetrying)).toBe('1')
    expect(text(w, 'sms', TESTIDS.dashboardFailed)).toBe('0')
    expect(role(w, 'sms', 'queued')).toBe('155')
    expect(role(w, 'sms', 'in-progress')).toBe('4')
    expect(text(w, 'sms', TESTIDS.dashboardThroughput)).toBe('18.2 msg/s')
    expect(text(w, 'email', TESTIDS.dashboardSent)).toBe('90')
    expect(text(w, 'email', TESTIDS.dashboardThroughput)).toBe('18 msg/s')

    const errors = w.get(sel(TESTIDS.dashboardErrors)).text()
    expect(errors).toContain('provider returned 503')
    expect(errors).toContain('HTTP 503')
    expect(errors).toContain('SMS')
  })

  it('explains that in progress includes waiting for the rate limit', async () => {
    const w = await mountDashboard()
    latest().open()
    await play(w, fixtureEvents().slice(0, 2))
    expect(card(w, 'sms').text()).toMatch(/waiting for their turn under the 100 messages per second limit/)
  })

  it('keeps showing the live rate while the campaign is still sending', async () => {
    const w = await mountDashboard()
    latest().open()
    await play(w, fixtureEvents().slice(0, 2))
    expect(w.get(sel(TESTIDS.dashboardStatus)).attributes('data-status')).toBe('sending')
    expect(text(w, 'sms', TESTIDS.dashboardThroughput)).toMatch(/msg\/s$/)
  })

  it('says in progress also covers messages waiting for a rate-limit slot, and only while some are', async () => {
    const w = await mountDashboard()
    latest().open()
    await play(w, fixtureEvents())
    expect(card(w, 'sms').text()).not.toMatch(/waiting for their turn/)
  })

  it('draws a bar whose segments and empty track add up to the channel total', async () => {
    const w = await mountDashboard()
    latest().open()
    await play(w, fixtureEvents().slice(0, 2))

    const sms = card(w, 'sms')
    const filled = sms.findAll('[data-segment]').reduce((n, seg) => n + Number(seg.attributes('data-count')), 0)
    // 91 sent + 1 retrying; the other 159 are queued (155) or in progress (4).
    expect(filled).toBe(92)
    expect(filled + 155 + 4).toBe(251)
    const bar = sms.get('[role="progressbar"]')
    expect(bar.attributes('aria-valuetext')).toBe('91 of 251 finished')
    expect(bar.attributes('aria-valuenow')).toBe(String(Math.round((91 / 251) * 100)))
  })

  it('replaces the figures with each snapshot instead of adding them up', async () => {
    const w = await mountDashboard()
    latest().open()
    const events = fixtureEvents()
    await play(w, events.slice(0, 2))
    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('91')
    await play(w, events.slice(2, 3))
    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('187')
    await play(w, events.slice(3, 4))
    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('250')
    expect(text(w, 'email', TESTIDS.dashboardDropped)).toBe('1')
    // Still sending: one SMS retry is outstanding.
    expect(w.get(sel(TESTIDS.dashboardStatus)).attributes('data-status')).toBe('sending')
    expect(w.get(sel(TESTIDS.dashboardErrors)).text()).toContain('Consent was withdrawn before sending')
  })

  it('shows the final figures after completed and closes the stream on progress.end', async () => {
    const w = await mountDashboard()
    latest().open()
    const events = fixtureEvents()
    // Everything except progress.end: completed but the stream is still open.
    await play(w, events.slice(0, -1))
    expect(latest().closed).toBe(false)
    expect(w.get(sel(TESTIDS.dashboardStatus)).attributes('data-status')).toBe('completed')

    await play(w, events.slice(-1))
    expect(latest().closed).toBe(true)
    expect(w.get(sel(TESTIDS.dashboard)).attributes('data-connection')).toBe('closed')

    const status = w.get(sel(TESTIDS.dashboardStatus)).text()
    expect(status).toContain('Completed')
    expect(status).toContain('Final figures')

    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('250')
    expect(text(w, 'sms', TESTIDS.dashboardFailed)).toBe('1')
    expect(text(w, 'sms', TESTIDS.dashboardRetrying)).toBe('0')
    expect(text(w, 'sms', TESTIDS.dashboardDropped)).toBe('0')
    expect(role(w, 'sms', 'queued')).toBe('0')
    expect(role(w, 'sms', 'in-progress')).toBe('0')
    expect(card(w, 'sms').text()).toContain('251 of 251 finished')
    expect(text(w, 'email', TESTIDS.dashboardSent)).toBe('288')
    expect(text(w, 'email', TESTIDS.dashboardDropped)).toBe('1')
    expect(card(w, 'email').text()).toContain('289 of 289 finished')
    expect(card(w, 'email').get('[role="progressbar"]').attributes('aria-valuenow')).toBe('100')
    // A finished campaign has no live rate: the last one would read as current.
    expect(text(w, 'sms', TESTIDS.dashboardThroughput)).toBe('—')
    expect(text(w, 'email', TESTIDS.dashboardThroughput)).toBe('—')
    expect(w.text()).not.toMatch(/msg\/s/)

    const errors = w.get(sel(TESTIDS.dashboardErrors)).text()
    expect(errors).toContain('may have accepted')
  })

  it('does not open a second stream once the campaign has completed', async () => {
    const w = await mountDashboard()
    latest().open()
    await play(w, fixtureEvents())
    expect(FakeEventSource.instances).toHaveLength(1)
    // A late error event from the closed source changes nothing.
    latest().giveUp()
    await flushPromises()
    expect(w.get(sel(TESTIDS.dashboard)).attributes('data-connection')).toBe('closed')
    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('250')
  })

  it('closes the stream when the view goes away', async () => {
    const w = await mountDashboard()
    latest().open()
    const es = latest()
    w.unmount()
    expect(es.closed).toBe(true)
  })
})

describe('DashboardView states', () => {
  it('says reconnecting when the connection drops, keeps the figures, and recovers', async () => {
    const w = await mountDashboard()
    latest().open()
    const events = fixtureEvents()
    await play(w, events.slice(0, 2))

    latest().drop()
    await flushPromises()
    expect(w.get('[data-role="reconnecting"]').text()).toMatch(/reconnecting/i)
    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('91')
    expect(latest().closed).toBe(false)

    // The server starts the new connection with a full snapshot.
    latest().open()
    await play(w, events.slice(2, 3))
    expect(w.find('[data-role="reconnecting"]').exists()).toBe(false)
    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('187')
    expect(FakeEventSource.instances).toHaveLength(1)
  })

  it('says reconnecting even before the first snapshot', async () => {
    const w = await mountDashboard()
    latest().drop()
    await flushPromises()
    expect(w.find('[data-role="reconnecting"]').exists()).toBe(true)
    expect(w.find('[data-role="loading"]').exists()).toBe(false)
  })

  it('shows an error with a way to reconnect when the browser gives up', async () => {
    const w = await mountDashboard()
    latest().giveUp()
    await flushPromises()

    expect(w.get('[role="alert"]').text()).toContain('Live status unavailable')
    expect(w.find(sel(TESTIDS.dashboardChannel)).exists()).toBe(false)
    expect(w.find('[data-role="loading"]').exists()).toBe(false)

    const retry = w.findAll('button').find((b) => b.text() === 'Reconnect')
    expect(retry).toBeDefined()
    await retry?.trigger('click')
    await flushPromises()
    expect(FakeEventSource.instances).toHaveLength(2)
    expect(w.find('[role="alert"]').exists()).toBe(false)
    expect(w.find('[data-role="loading"]').exists()).toBe(true)

    latest().open()
    await play(w, fixtureEvents().slice(0, 1))
    expect(w.findAll(sel(TESTIDS.dashboardChannel))).toHaveLength(2)
  })

  it('shows an error, not a blank page, when a snapshot cannot be read', async () => {
    const w = await mountDashboard()
    latest().open()
    latest().send({ event: 'progress', data: '{not json', id: null })
    await flushPromises()
    expect(w.get('[role="alert"]').text()).toContain('could not read')
    expect(latest().closed).toBe(true)
  })

  it('keeps the last figures on screen next to the error when the stream fails mid-send', async () => {
    const w = await mountDashboard()
    latest().open()
    await play(w, fixtureEvents().slice(0, 2))
    latest().giveUp()
    await flushPromises()
    expect(w.find('[role="alert"]').exists()).toBe(true)
    expect(text(w, 'sms', TESTIDS.dashboardSent)).toBe('91')
  })

  it('shows an empty channel as such, with no bar', async () => {
    const w = await mountDashboard()
    latest().open()
    const base = JSON.parse(fixtureEvents()[0]?.data ?? '{}') as ProgressResponse
    const snapshot: ProgressResponse = {
      ...base,
      channels: base.channels.map((c) =>
        c.channel === 'email'
          ? { ...c, total: 0, queued: 0, sending: 0, sent_last_5s: 0 }
          : c,
      ),
    }
    latest().send({ event: 'progress', data: JSON.stringify(snapshot), id: null })
    await flushPromises()

    const email = card(w, 'email')
    expect(email.text()).toContain('Nobody in this audience is reachable by Email')
    expect(email.find('[role="progressbar"]').exists()).toBe(false)
    expect(email.find(sel(TESTIDS.dashboardSent)).exists()).toBe(false)
    // The other channel is unaffected.
    expect(card(w, 'sms').find('[role="progressbar"]').exists()).toBe(true)
    expect(text(w, 'email', TESTIDS.dashboardThroughput)).toBe('0 msg/s')
  })

  it('says there are no problems when the list is empty', async () => {
    const w = await mountDashboard()
    latest().open()
    await play(w, fixtureEvents().slice(0, 1))
    expect(w.get(sel(TESTIDS.dashboardErrors)).text()).toContain('None so far')
  })

  it('says the campaign is not sent yet for a draft', async () => {
    const w = await mountDashboard()
    latest().open()
    const base = JSON.parse(fixtureEvents()[0]?.data ?? '{}') as ProgressResponse
    latest().send({
      event: 'progress',
      data: JSON.stringify({ ...base, status: 'ready' }),
      id: null,
    })
    await flushPromises()
    expect(w.get(sel(TESTIDS.dashboardStatus)).text()).toContain('Not sent yet')
  })
})
