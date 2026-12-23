// Live counters for the copy cards. Pure; a mirror of the backend's
// content.Measure (backend/internal/content/types.go, architecture §7.3), pinned
// to every vector in contracts/fixtures/content/golden.json by copyMeasure.spec.ts.
// The server's validator stays the source of truth: these numbers give instant
// feedback, and a save is judged by the server.

import type { ContentField, Encoding, FieldMeasure, Measurement, SMSInfo } from '../api/types.ts'

/** The longest real value per placeholder in the audience, in code points. */
export type PlaceholderLengths = Record<string, number>

/** The placeholder whitelist (content.Placeholders). */
export const PLACEHOLDERS = ['first_name', 'last_name', 'city'] as const

export const LIMITS: Record<ContentField, number> = {
  sms: 160,
  email_subject: 80,
  email_body: 2000,
}

const NAME = /^[a-z][a-z0-9_]*$/

/** Length in Unicode code points, never UTF-16 units. */
export const codePoints = (s: string): number => [...s].length

// ---- Template parsing ------------------------------------------------------

type Piece =
  | { kind: 'text'; text: string }
  | { kind: 'placeholder'; name: string; fallback: string }

export interface PlaceholderIssue {
  /** the backend's error code */
  code: 'unknown_placeholder' | 'malformed_placeholder'
  /** the offending text as typed */
  text: string
}

interface Parsed {
  pieces: Piece[]
  issues: PlaceholderIssue[]
}

/**
 * Splits a template into literal text and valid placeholders.
 * Mirrors the backend as the golden vectors define it:
 * - {{name}} / {{name|fallback}}, name lowercase snake_case, at most one fallback;
 * - an unknown name is an error and renders as nothing;
 * - anything malformed (unclosed, stray }}, uppercase, two fallbacks) is an
 *   error and counts as the literal text it is.
 */
export function parseTemplate(s: string): Parsed {
  const pieces: Piece[] = []
  const issues: PlaceholderIssue[] = []
  let lit = ''
  const flush = () => {
    if (lit !== '') pieces.push({ kind: 'text', text: lit })
    lit = ''
  }
  let i = 0
  while (i < s.length) {
    const open = s.indexOf('{{', i)
    const stop = open === -1 ? s.length : open
    const chunk = s.slice(i, stop)
    // Literal text holds no "{{", but may hold a stray "}}" or a single
    // brace; the backend rejects both (content/placeholder.go).
    for (let k = 0; k < chunk.length; k++) {
      if (chunk.startsWith('}}', k)) {
        issues.push({ code: 'malformed_placeholder', text: '}}' })
        k++
      } else if (chunk[k] === '{' || chunk[k] === '}') {
        issues.push({ code: 'malformed_placeholder', text: chunk[k]! })
      }
    }
    lit += chunk
    if (open === -1) break
    const close = s.indexOf('}}', open + 2)
    if (close === -1) {
      issues.push({ code: 'malformed_placeholder', text: s.slice(open) })
      lit += s.slice(open)
      break
    }
    const inner = s.slice(open + 2, close)
    if (inner.includes('{') || inner.includes('}')) {
      // Another {{ inside: this one is unclosed; rescan from the next brace pair.
      issues.push({ code: 'malformed_placeholder', text: '{{' })
      lit += '{{'
      i = open + 2
      continue
    }
    const raw = s.slice(open, close + 2)
    const parts = inner.split('|')
    const name = parts[0] ?? ''
    if (parts.length > 2 || !NAME.test(name)) {
      issues.push({ code: 'malformed_placeholder', text: raw })
      lit += raw
    } else if (!(PLACEHOLDERS as readonly string[]).includes(name)) {
      issues.push({ code: 'unknown_placeholder', text: raw })
      // As in the backend, it has no real values but still counts its
      // fallback, so the counters agree with the server's.
      flush()
      pieces.push({ kind: 'placeholder', name, fallback: parts[1] ?? '' })
    } else {
      flush()
      pieces.push({ kind: 'placeholder', name, fallback: parts[1] ?? '' })
    }
    i = close + 2
  }
  flush()
  return { pieces, issues }
}

/** The placeholder problems of a template, in order, without duplicates. */
export function placeholderIssues(s: string): PlaceholderIssue[] {
  const seen = new Set<string>()
  return parseTemplate(s).issues.filter((x) => {
    const key = `${x.code}:${x.text}`
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
}

// ---- Length ---------------------------------------------------------------

/** One placeholder counts as the longer of its longest real value and its fallback. */
const placeholderLen = (name: string, fallback: string, lengths: PlaceholderLengths) =>
  Math.max(lengths[name] ?? 0, codePoints(fallback))

export function measureField(
  field: ContentField,
  template: string,
  lengths: PlaceholderLengths,
): FieldMeasure {
  let worst = 0
  for (const p of parseTemplate(template).pieces) {
    worst += p.kind === 'text' ? codePoints(p.text) : placeholderLen(p.name, p.fallback, lengths)
  }
  return { field, length: codePoints(template), worst_case: worst, limit: LIMITS[field] }
}

// ---- SMS encoding ---------------------------------------------------------

// GSM 03.38 basic character set and its extension table (each extension
// character is an escape plus the character: 2 septets).
const GSM_BASIC = new Set(
  [
    '@£$¥èéùìòÇ\nØø\rÅå',
    'Δ_ΦΓΛΩΠΨΣΘΞ',
    'ÆæßÉ',
    ' !"#¤%&\'()*+,-./0123456789:;<=>?',
    '¡ABCDEFGHIJKLMNOPQRSTUVWXYZÄÖÑÜ§',
    '¿abcdefghijklmnopqrstuvwxyzäöñüà',
  ].join(''),
)
const GSM_EXT = new Set('^{}\\[~]|€')

const gsmUnits = (ch: string): number | null =>
  GSM_BASIC.has(ch) ? 1 : GSM_EXT.has(ch) ? 2 : null

const utf16Units = (s: string) => s.length

/** Septets of text that is known to be GSM-7. */
const septets = (s: string) => [...s].reduce((n, ch) => n + (gsmUnits(ch) ?? 1), 0)

export function smsInfo(template: string, lengths: PlaceholderLengths): SMSInfo {
  const { pieces } = parseTemplate(template)

  // The encoding is decided by what is known: literal text and fallbacks.
  // A real value such as "Şule" can still switch one recipient to UCS-2; the
  // preview shows that per recipient.
  const nonGsm: string[] = []
  for (const p of pieces) {
    for (const ch of p.kind === 'text' ? p.text : p.fallback) {
      if (gsmUnits(ch) === null && !nonGsm.includes(ch)) nonGsm.push(ch)
    }
  }
  const encoding: Encoding = nonGsm.length > 0 ? 'ucs2' : 'gsm7'
  const unitsOf = encoding === 'gsm7' ? septets : utf16Units

  let units = 0
  for (const p of pieces) {
    if (p.kind === 'text') units += unitsOf(p.text)
    else units += Math.max(lengths[p.name] ?? 0, unitsOf(p.fallback)) // real values: 1 unit each
  }

  let parts = 0
  if (units > 0) {
    parts =
      encoding === 'gsm7'
        ? units <= 160 ? 1 : Math.ceil(units / 153)
        : units <= 70 ? 1 : Math.ceil(units / 67)
  }
  return { encoding, units, parts, non_gsm: nonGsm }
}

/** All three fields and the SMS encoding, as the backend's Measure returns them. */
export function measureContent(
  c: { sms: string; email_subject: string; email_body: string },
  lengths: PlaceholderLengths,
): Measurement {
  return {
    sms: measureField('sms', c.sms, lengths),
    email_subject: measureField('email_subject', c.email_subject, lengths),
    email_body: measureField('email_body', c.email_body, lengths),
    sms_info: smsInfo(c.sms, lengths),
  }
}
