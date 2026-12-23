// @vitest-environment node

import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { toContentEvent, type ContentStreamEvent } from '../api/client.ts'
import { SseParser } from '../api/sse.ts'
import type { Content } from '../api/types.ts'
import { initialContentState, isFinished, reduceContent } from './contentStream.ts'

function fixtureEvents(name: string): ContentStreamEvent[] {
  const text = readFileSync(new URL(`../../../contracts/fixtures/sse/${name}`, import.meta.url), 'utf8')
  const p = new SseParser()
  return [...p.feed(text), ...p.end()]
    .map((e) => toContentEvent(e.event, e.data))
    .filter((e): e is ContentStreamEvent => e !== null)
}

const run = (events: ContentStreamEvent[]) => events.reduce(reduceContent, initialContentState())

describe('reduceContent on the recorded streams', () => {
  it('content-generate.sse: the repaired attempt streams exactly the copy that was saved', () => {
    const events = fixtureEvents('content-generate.sse')
    const done = events.at(-1)
    expect(done?.type).toBe('content.done')
    if (done?.type !== 'content.done') return
    const saved = done.data.campaign.content as Content

    // Before content.done, the text on screen is the concatenated deltas of
    // attempt 2 only: the reset threw attempt 1 away.
    const beforeDone = run(events.slice(0, -1))
    expect(beforeDone.attempt).toBe(2)
    expect(beforeDone.text).toEqual(saved)
    expect(beforeDone.resets).toHaveLength(1)
    expect(beforeDone.resets[0]?.errors[0]?.code).toBe('too_long')
    expect(isFinished(beforeDone)).toBe(false)

    const end = run(events)
    expect(end.done?.status).toBe('ready')
    expect(end.done?.version).toBe(3)
    expect(end.text).toEqual(saved)
    expect(end.error).toBeNull()
  })

  it('content-generate-error.sse: ends in generation_failed showing the last attempt', () => {
    const end = run(fixtureEvents('content-generate-error.sse'))
    expect(end.done).toBeNull()
    expect(end.error?.code).toBe('generation_failed')
    expect(end.error?.attempts).toBe(3)
    expect(end.attempt).toBe(3)
    expect(end.resets).toHaveLength(2)
    // What the human is left to fix is what the server says it last saw.
    expect(end.text).toEqual(end.error?.last_output)
  })

  it('the text never shrinks within an attempt, and is empty right after a reset', () => {
    let state = initialContentState()
    for (const ev of fixtureEvents('content-generate.sse')) {
      const prev = state
      state = reduceContent(state, ev)
      if (ev.type === 'content.delta' && ev.data.attempt === prev.attempt) {
        expect(state.text[ev.data.field].startsWith(prev.text[ev.data.field])).toBe(true)
      }
      if (ev.type === 'content.reset') {
        expect(state.text).toEqual({ sms: '', email_subject: '', email_body: '' })
      }
    }
  })
})

describe('reduceContent edge cases', () => {
  const delta = (attempt: number, text: string): ContentStreamEvent => ({
    type: 'content.delta',
    data: { attempt, field: 'sms', text },
  })

  it('ignores a late delta from an attempt that was already reset', () => {
    const s = run([
      delta(1, 'old'),
      { type: 'content.reset', data: { attempt: 2, errors: [] } },
      delta(1, 'late'),
      delta(2, 'new'),
    ])
    expect(s.text.sms).toBe('new')
  })

  it('ignores everything after the final event', () => {
    const s = run([
      { type: 'content.error', data: { code: 'model_refused', message: 'no' } },
      delta(1, 'after'),
    ])
    expect(s.text.sms).toBe('')
    expect(s.error?.code).toBe('model_refused')
  })
})

describe('toContentEvent', () => {
  it('ignores event names it does not know', () => {
    expect(toContentEvent('content.something_new', '{}')).toBeNull()
  })

  it('throws on a known event whose data is not a JSON object', () => {
    expect(() => toContentEvent('content.delta', '"text"')).toThrow()
    expect(() => toContentEvent('content.delta', '{broken')).toThrow()
  })
})
