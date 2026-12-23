// @vitest-environment node
// Node, not jsdom: the parser needs only TextDecoder, and Node's TextDecoder
// rejects jsdom's Uint8Array (a different realm).

import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { SSE_EVENTS } from './types.ts'
import { readSseStream, SseParser, type SseEvent } from './sse.ts'

const FIXTURES = ['content-generate.sse', 'content-generate-error.sse', 'progress.sse'] as const

function fixtureBytes(name: string): Uint8Array {
  return new Uint8Array(readFileSync(new URL(`../../../contracts/fixtures/sse/${name}`, import.meta.url)))
}

/** Parses the bytes cut at the given offsets (ascending, inside the buffer). */
function parseSplit(bytes: Uint8Array, cuts: number[]): SseEvent[] {
  const p = new SseParser()
  const out: SseEvent[] = []
  let from = 0
  for (const cut of [...cuts, bytes.length]) {
    out.push(...p.feedBytes(bytes.subarray(from, cut)))
    from = cut
  }
  out.push(...p.end())
  return out
}

const parseWhole = (bytes: Uint8Array) => parseSplit(bytes, [])

/** mulberry32: a tiny seeded PRNG, so the random splits are the same every run. */
function prng(seed: number) {
  let a = seed >>> 0
  return () => {
    a = (a + 0x6d2b79f5) >>> 0
    let t = a
    t = Math.imul(t ^ (t >>> 15), t | 1)
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61)
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

function randomCuts(rand: () => number, length: number, count: number): number[] {
  const set = new Set<number>()
  while (set.size < Math.min(count, length - 1)) set.add(1 + Math.floor(rand() * (length - 1)))
  return [...set].sort((a, b) => a - b)
}

const encoder = new TextEncoder()
const decoder = new TextDecoder()
/** The same stream with every line ending rewritten (fixtures use "\n"). */
const withLineEnding = (bytes: Uint8Array, eol: string) =>
  encoder.encode(decoder.decode(bytes).replace(/\n/g, eol))

describe('SseParser on the recorded streams', () => {
  it.each(FIXTURES)('%s: whole-file parse matches the file', (name) => {
    const bytes = fixtureBytes(name)
    const text = decoder.decode(bytes)
    const events = parseWhole(bytes)

    // One event per `event:` line, in order, with the names the file has.
    const names = [...text.matchAll(/^event: (.*)$/gm)].map((m) => m[1])
    expect(events.map((e) => e.event)).toEqual(names)
    expect(events.length).toBeGreaterThan(0)
    // Every data payload is one complete JSON value.
    for (const e of events) expect(() => JSON.parse(e.data)).not.toThrow()
    // The keepalive comment is not an event.
    expect(events.some((e) => e.data.includes('keepalive'))).toBe(false)
  })

  it('content-generate.sse ends with content.done, and the error stream with content.error', () => {
    expect(parseWhole(fixtureBytes('content-generate.sse')).at(-1)?.event).toBe(SSE_EVENTS.contentDone)
    expect(parseWhole(fixtureBytes('content-generate-error.sse')).at(-1)?.event).toBe(
      SSE_EVENTS.contentError,
    )
    expect(parseWhole(fixtureBytes('progress.sse')).at(-1)?.event).toBe(SSE_EVENTS.progressEnd)
  })

  // The fixtures hold multi-byte UTF-8 (ğ, ş, İ), so byte cuts also land
  // inside characters, not only inside lines and between events.
  it.each(FIXTURES)('%s: one cut at every byte offset gives the same events', (name) => {
    const bytes = fixtureBytes(name)
    const want = parseWhole(bytes)
    for (let cut = 1; cut < bytes.length; cut++) {
      const got = parseSplit(bytes, [cut])
      if (got.length !== want.length || JSON.stringify(got) !== JSON.stringify(want)) {
        // Report the failing offset rather than a giant diff for each one.
        expect({ cut, got }).toEqual({ cut, got: want })
      }
    }
  })

  it.each(FIXTURES)('%s: one byte at a time gives the same events', (name) => {
    const bytes = fixtureBytes(name)
    const cuts = Array.from({ length: bytes.length - 1 }, (_, i) => i + 1)
    expect(parseSplit(bytes, cuts)).toEqual(parseWhole(bytes))
  })

  it.each(FIXTURES)('%s: 300 random multi-cut splits (fixed seed) give the same events', (name) => {
    const bytes = fixtureBytes(name)
    const want = parseWhole(bytes)
    const rand = prng(0xc0ffee)
    for (let run = 0; run < 300; run++) {
      const cuts = randomCuts(rand, bytes.length, 1 + Math.floor(rand() * 60))
      const got = parseSplit(bytes, cuts)
      if (JSON.stringify(got) !== JSON.stringify(want)) {
        expect({ cuts, got }).toEqual({ cuts, got: want })
      }
    }
  })

  // "\r\n" split between its two bytes must not read as an extra blank line.
  it.each(['\r\n', '\r'])('progress.sse with %j line endings: every cut gives the same events', (eol) => {
    const want = parseWhole(fixtureBytes('progress.sse'))
    const bytes = withLineEnding(fixtureBytes('progress.sse'), eol)
    expect(parseWhole(bytes)).toEqual(want)
    for (let cut = 1; cut < bytes.length; cut++) {
      const got = parseSplit(bytes, [cut])
      if (JSON.stringify(got) !== JSON.stringify(want)) {
        expect({ cut, got }).toEqual({ cut, got: want })
      }
    }
  })
})

describe('SseParser rules', () => {
  const parse = (text: string) => {
    const p = new SseParser()
    return [...p.feed(text), ...p.end()]
  }

  it('joins several data lines with a newline and defaults the name to "message"', () => {
    expect(parse('data: a\ndata: b\n\n')).toEqual([{ event: 'message', data: 'a\nb', id: null }])
  })

  it('strips one leading space only, and takes a field with no colon as empty', () => {
    expect(parse('data:  two\n\n')[0]?.data).toBe(' two')
    expect(parse('data\n\n')[0]?.data).toBe('')
  })

  it('skips comments and events without data', () => {
    expect(parse(': keepalive\n\nevent: x\n\n')).toEqual([])
  })

  it('drops an event that is not closed by a blank line before the end', () => {
    expect(parse('event: a\ndata: 1\n\nevent: b\ndata: 2\n')).toEqual([
      { event: 'a', data: '1', id: null },
    ])
  })

  it('ignores a leading byte order mark', () => {
    expect(parse('\uFEFFdata: x\n\n')).toEqual([{ event: 'message', data: 'x', id: null }])
  })
})

describe('readSseStream', () => {
  it('reads a body that arrives in uneven chunks', async () => {
    const bytes = fixtureBytes('progress.sse')
    const cuts = randomCuts(prng(7), bytes.length, 25)
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        let from = 0
        for (const cut of [...cuts, bytes.length]) {
          controller.enqueue(bytes.slice(from, cut))
          from = cut
        }
        controller.close()
      },
    })
    const got: SseEvent[] = []
    await readSseStream(body, (e) => got.push(e))
    expect(got).toEqual(parseWhole(bytes))
  })

  it('rejects with an AbortError when the signal aborts mid-stream', async () => {
    const ctrl = new AbortController()
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(encoder.encode('event: a\ndata: 1\n\n'))
        // never closes: only the abort can end the read
      },
    })
    const got: SseEvent[] = []
    const done = readSseStream(
      body,
      (e) => {
        got.push(e)
        ctrl.abort()
      },
      ctrl.signal,
    )
    await expect(done).rejects.toMatchObject({ name: 'AbortError' })
    expect(got).toHaveLength(1)
  })
})
