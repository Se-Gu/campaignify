// @vitest-environment node
// Renders the copy cards to HTML from the recorded SSE streams. No DOM is
// needed: the card is a pure function of its props.

import { readFileSync } from 'node:fs'
import { renderToString } from 'vue/server-renderer'
import { createSSRApp, h } from 'vue'
import { describe, expect, it } from 'vitest'
import { toContentEvent, type ContentStreamEvent } from '../api/client.ts'
import { SseParser } from '../api/sse.ts'
import type { ErrorBody } from '../api/types.ts'
import { TESTIDS } from '../testids.ts'
import CopyCards from './CopyCards.vue'
import { initialContentState, reduceContent, type ContentStreamState } from './contentStream.ts'

function events(name: string): ContentStreamEvent[] {
  const text = readFileSync(new URL(`../../../contracts/fixtures/sse/${name}`, import.meta.url), 'utf8')
  const p = new SseParser()
  return [...p.feed(text), ...p.end()]
    .map((e) => toContentEvent(e.event, e.data))
    .filter((e): e is ContentStreamEvent => e !== null)
}

const fold = (evs: ContentStreamEvent[]): ContentStreamState => evs.reduce(reduceContent, initialContentState())

interface Props {
  content: null
  stream: ContentStreamState | null
  streaming: boolean
  error: ErrorBody | null
  copyStale: boolean
  hasSegment: boolean
  editable: boolean
  placeholderLengths: Record<string, number> | null
}

async function render(p: Partial<Props>): Promise<string> {
  const props = {
    content: null,
    stream: null,
    streaming: false,
    error: null,
    copyStale: false,
    hasSegment: true,
    editable: true,
    placeholderLengths: { first_name: 11, last_name: 12, city: 10 },
    ...p,
  }
  return renderToString(createSSRApp({ render: () => h(CopyCards, props) }))
}

/** The visible text of the element with this testid, up to where its parent or it closes. */
const testid = (html: string, id: string, end = '</div>') => {
  const at = html.indexOf(`data-testid="${id}"`)
  if (at < 0) return null
  const start = html.indexOf('>', at) + 1
  const stop = html.indexOf(end, start)
  return html
    .slice(start, stop)
    .replace(/<!--[\s\S]*?-->/g, '')
    .replace(/<[^>]*>/g, '')
    .replace(/\s+/g, ' ')
    .trim()
}

describe('CopyCards while streaming', () => {
  const all = events('content-generate.sse')
  const resetAt = all.findIndex((e) => e.type === 'content.reset')

  it('has a reset in the recorded stream to test with', () => {
    expect(resetAt).toBeGreaterThan(0)
  })

  it('shows the text arriving, with a live counter', async () => {
    const stream = fold(all.slice(0, resetAt))
    const html = await render({ stream, streaming: true })
    expect(html).toContain(`data-testid="${TESTIDS.copyStreaming}"`)
    expect(testid(html, TESTIDS.copySmsCounter)).toMatch(/^\d+ \/ 160/)
    expect(html).not.toContain('data-repair')
  })

  it('on a reset clears the text and says it is repairing, not just flickers', async () => {
    const stream = fold(all.slice(0, resetAt + 1))
    expect(stream.text.sms).toBe('')
    const html = await render({ stream, streaming: true })
    expect(html).toContain('data-repair="active"')
    expect(html).toContain('Repairing')
    expect(html).toContain('(attempt 2)')
    expect(html).toContain('Rewriting…')
    expect(testid(html, TESTIDS.copySmsCounter)).toMatch(/^0 \/ 160/)
  })

  it('after the repair finishes, the saved copy shows with a note that it was fixed', async () => {
    const stream = fold(all)
    expect(stream.done).not.toBeNull()
    const html = await render({ stream, content: stream.done!.content as never, streaming: false })
    expect(html).toContain('data-repair="done"')
    expect(html).not.toContain('data-repair="active"')
    expect(html).toContain(`data-testid="${TESTIDS.copyRegenerate}"`)
  })

  it('counts the worst case: placeholders at the longest name, not at their template length', async () => {
    const stream = fold([
      { type: 'content.delta', data: { attempt: 1, field: 'sms', text: '{{first_name}}' } },
    ])
    const html = await render({ stream, streaming: true, placeholderLengths: { first_name: 25 } })
    expect(testid(html, TESTIDS.copySmsCounter)).toBe('25 / 160 · as written 14')
  })

  it('shows the SMS encoding and parts', async () => {
    const stream = fold([
      { type: 'content.delta', data: { attempt: 1, field: 'sms', text: 'Şule, İndirim fırsatı!' } },
    ])
    const html = await render({ stream, streaming: true })
    expect(testid(html, TESTIDS.copySmsEncoding, '</span>')).toBe('UCS-2 · 1 part · 22 units')
    expect(html).toContain('not in the GSM-7 alphabet')
  })

  it('says when counts rest on fallbacks only because lengths are unknown', async () => {
    const stream = fold([
      { type: 'content.delta', data: { attempt: 1, field: 'sms', text: 'Hi {{first_name}}' } },
    ])
    expect(await render({ stream, streaming: true, placeholderLengths: null })).toContain('data-approximate="true"')
    expect(await render({ stream, streaming: true })).not.toContain('data-approximate')
  })

  it('flags an unknown placeholder', async () => {
    const stream = fold([
      { type: 'content.delta', data: { attempt: 1, field: 'sms', text: 'Hi {{email}}' } },
    ])
    expect(await render({ stream, streaming: true })).toContain('{{email}} is not a known placeholder')
  })
})

describe('CopyCards errors and empty states', () => {
  it('generation_failed: shows the last attempt with its counters and a retry', async () => {
    const stream = fold(events('content-generate-error.sse'))
    expect(stream.error?.code).toBe('generation_failed')
    const html = await render({ stream, streaming: false })
    expect(html).toContain(`data-testid="${TESTIDS.copyError}"`)
    expect(html).toContain('Try again')
    expect(html).toContain('Could not write valid copy')
    // the SMS the server last saw was over the limit, and the counter says so
    expect(testid(html, TESTIDS.copySmsCounter)).toMatch(/over by \d+$/)
  })

  it('generation_failed says the text shown is the last attempt and was not saved', async () => {
    const stream = fold(events('content-generate-error.sse'))
    const html = await render({ stream, streaming: false })
    expect(html).toContain('last attempt. It was not saved')
  })

  it('a connection cut after words appeared says nothing was saved and which text is shown', async () => {
    const stream = fold([{ type: 'content.delta', data: { attempt: 1, field: 'sms', text: 'Half a sen' } }])
    const html = await render({
      stream,
      streaming: false,
      error: { code: 'model_unavailable', message: 'connection lost' },
    })
    expect(html).toContain('The copy stream was interrupted')
    expect(html).toContain('nothing from that attempt was saved')
    expect(html).not.toContain('Half a sen')
  })

  it('a dropped connection (no stream error) also offers a retry', async () => {
    const html = await render({ error: { code: 'model_unavailable', message: 'connection lost' } })
    expect(html).toContain('connection lost')
    expect(html).toContain('Try again')
  })

  it('no retry offered when not editable', async () => {
    const html = await render({ error: { code: 'internal', message: 'boom' }, editable: false })
    expect(html).not.toContain('Try again')
  })

  it('empty: no segment yet, and a segment but no copy yet', async () => {
    expect(await render({ hasSegment: false })).toContain('once the audience is ready')
    const html = await render({})
    expect(html).toContain('No copy yet.')
    expect(html).toContain(`data-testid="${TESTIDS.copyGenerate}"`)
  })

  it('loading: streaming with nothing yet shows the waiting state and a stop button', async () => {
    const html = await render({ stream: initialContentState(), streaming: true })
    expect(html).toContain('Waiting for the first words…')
    expect(html).toContain('Stop')
    expect(html).toContain('aria-busy="true"')
  })
})
