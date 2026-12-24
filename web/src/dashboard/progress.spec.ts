// @vitest-environment node

import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { SseParser } from '../api/sse.ts'
import { SSE_EVENTS, type ChannelProgress, type ProgressResponse } from '../api/types.ts'
import {
  barSegments,
  channelSummaries,
  describeReason,
  HELD_BACK,
  initialProgressState,
  reduceProgress,
  statusLabel,
  summarize,
  type ProgressEvent,
} from './progress.ts'

function fixtureEvents(): ProgressEvent[] {
  const text = readFileSync(new URL('../../../contracts/fixtures/sse/progress.sse', import.meta.url), 'utf8')
  const p = new SseParser()
  return [...p.feed(text), ...p.end()].map((e): ProgressEvent => {
    if (e.event === SSE_EVENTS.progressEnd) return { type: 'progress.end' }
    expect(e.event).toBe(SSE_EVENTS.progress)
    return { type: 'progress', data: JSON.parse(e.data) as ProgressResponse }
  })
}

const run = (events: ProgressEvent[]) => events.reduce(reduceProgress, initialProgressState())

describe('reduceProgress on progress.sse', () => {
  it('ends with the final snapshot and the stream marked ended', () => {
    const s = run(fixtureEvents())
    expect(s.ended).toBe(true)
    expect(s.snapshot?.status).toBe('completed')

    const [sms, email] = channelSummaries(s.snapshot)
    expect(sms).toMatchObject({
      channel: 'sms',
      total: 251,
      sent: 250,
      failed: 1,
      skipped: 0,
      retrying: 0,
      pending: 0,
      finished: 251,
      fraction: 1,
    })
    expect(email).toMatchObject({
      channel: 'email',
      total: 289,
      sent: 288,
      failed: 0,
      skipped: 1,
      retrying: 0,
      pending: 0,
      finished: 289,
      fraction: 1,
    })
  })

  it('shows each snapshot as sent (snapshots replace, never add up)', () => {
    const events = fixtureEvents()
    let state = initialProgressState()
    for (const ev of events) {
      state = reduceProgress(state, ev)
      if (ev.type !== 'progress') continue
      expect(state.snapshot).toBe(ev.data)
      for (const sum of channelSummaries(state.snapshot)) {
        const cp = ev.data.channels.find((c) => c.channel === sum.channel) as ChannelProgress
        // The counters account for every message: pending + retrying + final = total.
        expect(sum.pending + sum.retrying + sum.finished).toBe(cp.total)
        expect(sum.sent).toBe(cp.sent)
        expect(sum.skipped).toBe(cp.dropped)
      }
    }
  })

  it('reports a retrying message mid-send', () => {
    const events = fixtureEvents()
    const s = run(events.slice(0, 2))
    const [sms] = channelSummaries(s.snapshot)
    expect(sms?.retrying).toBe(1)
    expect(sms?.sent).toBe(91)
    expect(sms?.perSecond).toBeCloseTo(91 / 5)
    expect(s.ended).toBe(false)
  })

  it('keeps the newer snapshot when an older one arrives late', () => {
    const events = fixtureEvents()
    const s = run([events[2], events[1]].filter((e): e is ProgressEvent => e !== undefined))
    expect(s.snapshot?.at).toBe('2026-12-23T09:05:02Z')
  })

  it('ignores events after progress.end', () => {
    const events = fixtureEvents()
    const first = events[0]
    if (first === undefined) throw new Error('empty fixture')
    const s = run([...events, first])
    expect(s.snapshot?.status).toBe('completed')
  })
})

describe('summaries', () => {
  it('treats an empty channel as done and a missing one as empty', () => {
    expect(channelSummaries(null).map((c) => [c.channel, c.total, c.fraction])).toEqual([
      ['sms', 0, 1],
      ['email', 0, 1],
    ])
  })

  it('caps the fraction at 1', () => {
    const cp: ChannelProgress = {
      channel: 'sms',
      total: 1,
      queued: 0,
      sending: 0,
      retrying: 0,
      sent: 2,
      failed: 0,
      dropped: 0,
      sent_last_5s: 0,
    }
    expect(summarize(cp).fraction).toBe(1)
  })
})

describe('in-flight counts and the bar', () => {
  it('splits pending into queued and in progress at every point of the stream', () => {
    for (const ev of fixtureEvents()) {
      if (ev.type !== 'progress') continue
      for (const cp of ev.data.channels) {
        const sum = summarize(cp)
        expect(sum.queued).toBe(cp.queued)
        expect(sum.inProgress).toBe(cp.sending)
        expect(sum.pending).toBe(sum.queued + sum.inProgress)
      }
    }
  })

  it('makes the bar and its empty track add up to the channel total', () => {
    for (const ev of fixtureEvents()) {
      if (ev.type !== 'progress') continue
      for (const sum of channelSummaries(ev.data)) {
        const segs = barSegments(sum)
        const filled = segs.reduce((n, seg) => n + seg.count, 0)
        expect(filled + sum.queued + sum.inProgress).toBe(sum.total)
        const percent = segs.reduce((n, seg) => n + seg.percent, 0)
        expect(percent).toBeLessThanOrEqual(100 + 1e-9)
        expect(percent).toBeCloseTo(((sum.total - sum.queued - sum.inProgress) / sum.total) * 100)
      }
    }
  })

  it('fills the bar completely at the end and never overflows on odd input', () => {
    const final = run(fixtureEvents()).snapshot
    for (const sum of channelSummaries(final)) {
      expect(barSegments(sum).reduce((n, seg) => n + seg.percent, 0)).toBeCloseTo(100)
    }
    const odd = summarize({
      channel: 'sms',
      total: 2,
      queued: 0,
      sending: 0,
      retrying: 0,
      sent: 3,
      failed: 0,
      dropped: 0,
      sent_last_5s: 0,
    })
    expect(barSegments(odd).reduce((n, seg) => n + seg.percent, 0)).toBeLessThanOrEqual(100)
  })

  it('has no segments to draw for an empty channel', () => {
    for (const sum of channelSummaries(null)) {
      for (const seg of barSegments(sum)) expect(seg.percent).toBe(0)
    }
  })
})

describe('error wording', () => {
  it('explains the known drop reasons and passes others through', () => {
    expect(describeReason('consent_revoked')).toMatch(/consent/i)
    expect(describeReason('address_invalid')).toMatch(/address/i)
    expect(describeReason('provider returned 503')).toBe('provider returned 503')
    // A retrying row with no error is a message held back by a channel pause.
    expect(describeReason('')).toBe(HELD_BACK)
  })

  it('calls a dropped message skipped', () => {
    expect(statusLabel('dropped')).toBe('skipped')
    expect(statusLabel('failed')).toBe('failed')
    expect(statusLabel('retrying')).toBe('retrying')
  })
})
