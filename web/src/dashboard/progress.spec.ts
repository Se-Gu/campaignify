// @vitest-environment node

import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { SseParser } from '../api/sse.ts'
import { SSE_EVENTS, type ChannelProgress, type ProgressResponse } from '../api/types.ts'
import {
  channelSummaries,
  initialProgressState,
  reduceProgress,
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
