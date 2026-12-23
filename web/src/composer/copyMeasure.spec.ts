// @vitest-environment node

import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import type { Content, Measurement } from '../api/types.ts'
import { codePoints, measureContent, placeholderIssues, type PlaceholderLengths } from './copyMeasure.ts'
import { COUNTER_EXPLANATION, counterView, encodingView, showChar } from './copyView.ts'

interface Vector {
  name: string
  content: Content
  lengths: PlaceholderLengths
  expect: { errors: string[]; measurement: Measurement }
}

const golden = JSON.parse(
  readFileSync(new URL('../../../contracts/fixtures/content/golden.json', import.meta.url), 'utf8'),
) as { vectors: Vector[] }

describe('counters equal every content golden vector', () => {
  it('has vectors to check', () => {
    expect(golden.vectors.length).toBeGreaterThan(20)
  })

  it.each(golden.vectors.map((v) => [v.name, v] as const))('%s: measurement', (_n, v) => {
    expect(measureContent(v.content, v.lengths)).toEqual(v.expect.measurement)
  })

  it.each(golden.vectors.map((v) => [v.name, v] as const))('%s: placeholder errors', (_n, v) => {
    // The client mirrors only the placeholder rules; the rest is the server's.
    const mine = new Set<string>()
    for (const f of ['sms', 'email_subject', 'email_body'] as const) {
      for (const i of placeholderIssues(v.content[f])) mine.add(`${f}:${i.code}`)
    }
    const theirs = new Set(v.expect.errors.filter((e) => /:(unknown|malformed)_placeholder$/.test(e)))
    expect(mine).toEqual(theirs)
  })
})

describe('counting', () => {
  it('counts code points, not UTF-16 units', () => {
    expect(codePoints('🎉')).toBe(1)
    expect(codePoints('a🎉b')).toBe(3)
  })

  it('counts a placeholder as the longer of the longest value and the fallback', () => {
    const m = (lengths: PlaceholderLengths) =>
      measureContent({ sms: '{{city|Türkiye}}', email_subject: 'x', email_body: 'x' }, lengths).sms.worst_case
    expect(m({ city: 12 })).toBe(12)
    expect(m({ city: 3 })).toBe(7)
    expect(m({})).toBe(7)
  })
})

// Cases the golden vectors do not cover, pinned to what the Go parser
// (content/placeholder.go) does, since the backend is the authority.
describe('agrees with the backend parser beyond the golden vectors', () => {
  const codes = (s: string) => placeholderIssues(s).map((i) => i.code)

  it('rejects a single brace, which would otherwise ship as raw text', () => {
    expect(codes('Hi {first_name}')).toEqual(['malformed_placeholder', 'malformed_placeholder'])
    expect(codes('50% off}')).toEqual(['malformed_placeholder'])
    expect(codes('a }} b')).toEqual(['malformed_placeholder'])
  })

  it('accepts an empty fallback', () => {
    expect(codes('Hi {{first_name|}}')).toEqual([])
  })

  it('counts an unknown placeholder by its fallback, like the backend', () => {
    const m = measureContent({ sms: 'x{{email|abc}}', email_subject: 'x', email_body: 'x' }, { first_name: 9 })
    expect(m.sms.worst_case).toBe(4)
    expect(codes('x{{email|abc}}')).toEqual(['unknown_placeholder'])
  })
})

describe('counterView', () => {
  const f = (length: number, worst: number, limit = 160) => ({ field: 'sms' as const, length, worst_case: worst, limit })

  it('shows the worst case against the limit and says when it is over', () => {
    expect(counterView(f(154, 165))).toEqual({ main: '165 / 160', template: 'as written 154', over: 'over by 5' })
  })
  it('at the limit is not over, and a plain text shows no "as written" note', () => {
    expect(counterView(f(160, 160))).toEqual({ main: '160 / 160', template: null, over: null })
  })
})

describe('counter wording', () => {
  it('says the limit is checked on the worst case, also when that is shorter than the text as written', () => {
    expect(COUNTER_EXPLANATION).toMatch(/checked on the worst case/)
    // A fallback longer than any real value: worst case 9 < written 20.
    expect(counterView({ field: 'sms', length: 20, worst_case: 9, limit: 160 })).toEqual({
      main: '9 / 160',
      template: 'as written 20',
      over: null,
    })
  })
})

describe('encodingView', () => {
  it('summarises GSM-7 without a warning', () => {
    const v = encodingView({ encoding: 'gsm7', units: 160, parts: 1, non_gsm: [] })
    expect(v).toEqual({ summary: 'GSM-7 · 1 part · 160 units', warning: null, multipart: false })
  })
  it('warns about the characters that force UCS-2, with control characters spelled out', () => {
    const v = encodingView({ encoding: 'ucs2', units: 71, parts: 2, non_gsm: ['Ş', 'İ', '\t'] })
    expect(v.summary).toBe('UCS-2 · 2 parts · 71 units')
    expect(v.warning).toContain('Ş İ U+0009')
    expect(v.multipart).toBe(true)
  })
  it('an empty SMS has no parts to show', () => {
    expect(encodingView({ encoding: 'gsm7', units: 0, parts: 0, non_gsm: [] }).summary).toBe('GSM-7')
  })
  it('showChar leaves printable characters alone', () => {
    expect(showChar('ş')).toBe('ş')
    expect(showChar('\x07')).toBe('U+0007')
  })
})
