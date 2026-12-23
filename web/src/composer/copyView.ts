// Wording for the copy cards' counters, kept out of the component so it can be
// tested without mounting it.

import type { FieldMeasure, SMSInfo } from '../api/types.ts'

export interface CounterView {
  /** the number the limit is checked against: worst case / limit, "165 / 160" */
  main: string
  /** shown after it when the worst case differs from the text as typed: "as written 154" */
  template: string | null
  /** "over by 5", or null while within the limit */
  over: string | null
}

/**
 * One sentence on what the counters count, shown once above them. The limit is
 * checked on the worst case, as the backend does, which can be shorter than the
 * text as written (a fallback longer than every real value never applies).
 */
export const COUNTER_EXPLANATION =
  'Limits are checked on the worst case: every placeholder filled with the longest value in this audience ' +
  '(or its fallback), counted in characters. "As written" is the text as typed, for comparison only.'

export function counterView(m: FieldMeasure): CounterView {
  const over = m.worst_case - m.limit
  return {
    main: `${m.worst_case} / ${m.limit}`,
    template: m.worst_case !== m.length ? `as written ${m.length}` : null,
    over: over > 0 ? `over by ${over}` : null,
  }
}

/** A character for display: control characters by code point, others as is. */
export function showChar(ch: string): string {
  const cp = ch.codePointAt(0) ?? 0
  if (cp < 0x20 || cp === 0x7f) return `U+${cp.toString(16).toUpperCase().padStart(4, '0')}`
  return ch
}

export interface EncodingView {
  /** "GSM-7 · 1 part · 160 units" */
  summary: string
  /** why it is UCS-2, or null */
  warning: string | null
  /** the multipart cost: more than one part */
  multipart: boolean
}

export function encodingView(info: SMSInfo): EncodingView {
  const name = info.encoding === 'gsm7' ? 'GSM-7' : 'UCS-2'
  const parts = info.parts === 1 ? '1 part' : `${info.parts} parts`
  const summary = info.parts === 0 ? name : `${name} · ${parts} · ${info.units} units`
  let warning: string | null = null
  if (info.encoding === 'ucs2') {
    const chars = info.non_gsm.map(showChar).join(' ')
    warning =
      `${chars} ${info.non_gsm.length === 1 ? 'is' : 'are'} not in the GSM-7 alphabet, ` +
      'so this SMS is sent as UCS-2: 70 units fit in one part instead of 160, ' +
      'and longer messages split into parts of 67.'
  }
  return { summary, warning, multipart: info.parts > 1 }
}
