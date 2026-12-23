// The builder's mirror of the backend's rule validation
// (backend/internal/segment/validate.go). It gives instant feedback only: the
// server validates every save and stays the source of truth. Paths and codes
// are the backend's, so an error shows at the same condition whichever side
// found it. Everything is read from the schema (GET /api/segment-schema)
// except the two note limits, which the schema does not carry.

import type { FieldError, SegmentSchema } from '../../api/types.ts'

/** assumptions / unsupported limits; not in the schema, from segment/refdata.go. */
export const MAX_NOTES = 10
export const MAX_NOTE_LENGTH = 300

/** A rule as the draft holds it: a half-edited condition may lack fields. */
export interface LooseCondition {
  type?: string
  attribute?: string
  operator?: string
  values?: string[] | null
  value?: number | null
  event?: string
  count_operator?: string
  count?: number | null
  in_the_last_days?: number | null
}
export interface LooseGroup {
  operator?: string
  conditions: LooseCondition[]
}
export interface LooseRule {
  segment_name?: string
  groups_operator?: string
  groups: LooseGroup[]
  assumptions?: string[]
  unsupported?: string[]
}

const runes = (s: string) => [...s].length
const present = (v: unknown) => v !== undefined && v !== null && v !== ''

// Lowercases and strips the Turkish letters' marks, as the backend's fold does,
// so "Istanbul" can suggest "İstanbul".
const TURKISH: Record<string, string> = {
  İ: 'i', I: 'i', ı: 'i', Ş: 's', ş: 's', Ğ: 'g', ğ: 'g', Ü: 'u', ü: 'u', Ö: 'o', ö: 'o', Ç: 'c', ç: 'c',
}
export function fold(s: string): string {
  return s
    .trim()
    .replace(/[İIıŞşĞğÜüÖöÇç]/g, (ch) => TURKISH[ch] ?? ch)
    .toLowerCase()
    .replaceAll('i̇', 'i')
}

/** The set of integers x with "x op v", inclusive; lo > hi is empty. */
interface Span {
  lo: number
  hi: number
}
const intersect = (a: Span, b: Span): Span => ({ lo: Math.max(a.lo, b.lo), hi: Math.min(a.hi, b.hi) })
const isEmpty = (s: Span) => s.lo > s.hi
function compareRange(op: string, v: number): Span {
  switch (op) {
    case 'eq':
      return { lo: v, hi: v }
    case 'gt':
      return { lo: v + 1, hi: Infinity }
    case 'gte':
      return { lo: v, hi: Infinity }
    case 'lt':
      return { lo: -Infinity, hi: v - 1 }
    case 'lte':
      return { lo: -Infinity, hi: v }
  }
  return { lo: -Infinity, hi: Infinity } // neq: the whole line
}

interface Pathed {
  path: string
  cond: LooseCondition
}

export function validateRule(rule: LooseRule, schema: SegmentSchema): FieldError[] {
  const errs: FieldError[] = []
  const add = (path: string, code: string, message: string) => errs.push({ path, code, message })
  const lim = schema.limits

  const attrs = new Map(schema.attributes.map((a) => [a.name, a]))
  const events = new Set(schema.events.map((e) => e.name))
  const logicValues = schema.logic.map((o) => o.value)
  const textOps = schema.text_operators.map((o) => o.value)
  const compareOps = schema.compare_operators.map((o) => o.value)
  const compareLabel = (op: string) => schema.compare_operators.find((o) => o.value === op)?.label ?? op
  const attrNames = (t: string) => schema.attributes.filter((a) => a.type === t).map((a) => a.name).join(', ')

  const logic = (path: string, l: string | undefined) => {
    if (!present(l)) add(path, 'required', `${path} is required: "and" or "or"`)
    else if (!logicValues.includes(l as string)) add(path, 'invalid_logic', `${path} must be "and" or "or", not "${l}"`)
  }
  const operator = (path: string, op: string | undefined, allowed: string[]): boolean => {
    const name = path.slice(path.lastIndexOf('.') + 1)
    if (!present(op)) {
      add(path, 'required', `${name} is required`)
      return false
    }
    if (!allowed.includes(op as string)) {
      add(path, 'invalid_operator', `${name} must be one of ${allowed.join(', ')}, not "${op}"`)
      return false
    }
    return true
  }
  const unexpected = (p: string, cond: LooseCondition, fields: (keyof LooseCondition)[]) => {
    for (const f of fields) {
      if (present(cond[f]) || (f === 'values' && cond.values != null)) {
        add(`${p}.${f}`, 'unexpected_field', `${f} does not belong to a ${cond.type} condition`)
      }
    }
  }
  // A number field: required, an integer (the server's decoder says wrong_type
  // otherwise), then the caller's range checks.
  const integer = (path: string, v: number | null | undefined, name: string): boolean => {
    if (v === undefined || v === null) {
      add(path, 'required', `${name} is required`)
      return false
    }
    if (typeof v !== 'number' || !Number.isInteger(v)) {
      add(path, 'wrong_type', `${name} must be a whole number`)
      return false
    }
    return true
  }

  const condition = (p: string, cond: LooseCondition) => {
    switch (cond.type) {
      case 'attribute_text': {
        unexpected(p, cond, ['value', 'event', 'count_operator', 'count', 'in_the_last_days'])
        const a = attrs.get(cond.attribute ?? '')
        if (!present(cond.attribute)) add(`${p}.attribute`, 'required', 'attribute is required')
        else if (!a || a.type !== 'attribute_text') {
          add(`${p}.attribute`, 'unknown_attribute', `"${cond.attribute}" is not a text attribute; use one of ${attrNames('attribute_text')}`)
        }
        operator(`${p}.operator`, cond.operator, textOps)
        const values = cond.values ?? []
        if (values.length === 0) add(`${p}.values`, 'empty_values', 'values must list at least one value')
        else if (values.length > lim.max_values) {
          add(`${p}.values`, 'too_many_values', `values lists ${values.length} values; the limit is ${lim.max_values}`)
        }
        // Like the backend, the enumeration is checked whenever the attribute exists.
        const allowed = a && a.type === 'attribute_text' ? a.values ?? [] : null
        const seen = new Set<string>()
        values.forEach((v, vi) => {
          const vp = `${p}.values[${vi}]`
          if (allowed && a && !allowed.some((o) => o.value === v)) {
            const noun = a.label.toLowerCase()
            const hint = allowed.find((o) => fold(o.value) === fold(v))
            add(vp, 'unknown_value', hint ? `"${v}" is not a known ${noun}; did you mean "${hint.value}"?` : `"${v}" is not a known ${noun}`)
          }
          if (seen.has(v)) add(vp, 'duplicate_value', `"${v}" is listed more than once`)
          seen.add(v)
        })
        return
      }
      case 'attribute_number': {
        unexpected(p, cond, ['values', 'event', 'count_operator', 'count', 'in_the_last_days'])
        let a = attrs.get(cond.attribute ?? '')
        if (!present(cond.attribute)) add(`${p}.attribute`, 'required', 'attribute is required')
        else if (!a || a.type !== 'attribute_number') {
          add(`${p}.attribute`, 'unknown_attribute', `"${cond.attribute}" is not a number attribute; use one of ${attrNames('attribute_number')}`)
          a = undefined
        }
        const opOK = operator(`${p}.operator`, cond.operator, compareOps)
        if (integer(`${p}.value`, cond.value, 'value')) {
          const v = cond.value as number
          if (a && a.min !== undefined && a.max !== undefined) {
            if (v < a.min || v > a.max) {
              add(`${p}.value`, 'out_of_range', `${a.name} must be between ${a.min} and ${a.max}, got ${v}`)
            } else if (opOK && isEmpty(intersect(compareRange(cond.operator as string, v), { lo: a.min, hi: a.max }))) {
              add(`${p}.value`, 'out_of_range', `${a.name} ${compareLabel(cond.operator as string)} ${v} can never match: ${a.name} is between ${a.min} and ${a.max}`)
            }
          }
        }
        return
      }
      case 'event': {
        unexpected(p, cond, ['attribute', 'operator', 'values', 'value'])
        if (!present(cond.event)) add(`${p}.event`, 'required', 'event is required')
        else if (!events.has(cond.event as string)) {
          add(`${p}.event`, 'unknown_event', `"${cond.event}" is not a known event; use one of ${[...events].join(', ')}`)
        }
        const opOK = operator(`${p}.count_operator`, cond.count_operator, compareOps)
        if (integer(`${p}.count`, cond.count, 'count')) {
          const n = cond.count as number
          if (n < lim.min_count || n > lim.max_count) {
            add(`${p}.count`, 'out_of_range', `count must be between ${lim.min_count} and ${lim.max_count}, got ${n}`)
          } else if (opOK && isEmpty(intersect(compareRange(cond.count_operator as string, n), { lo: lim.min_count, hi: Infinity }))) {
            add(`${p}.count`, 'out_of_range', `${compareLabel(cond.count_operator as string)} ${n} times can never match: a count is never negative`)
          }
        }
        if (integer(`${p}.in_the_last_days`, cond.in_the_last_days, 'in_the_last_days')) {
          const d = cond.in_the_last_days as number
          if (d < lim.min_days || d > lim.max_days) {
            add(`${p}.in_the_last_days`, 'out_of_range', `in_the_last_days must be between ${lim.min_days} and ${lim.max_days}, got ${d}`)
          }
        }
        return
      }
    }
    if (!present(cond.type)) add(`${p}.type`, 'required', 'type is required: attribute_text, attribute_number or event')
    else add(`${p}.type`, 'unknown_condition_type', `type must be attribute_text, attribute_number or event, not "${cond.type}"`)
  }

  // ---- the rule ----
  const name = rule.segment_name ?? ''
  if (name.trim() === '') add('segment_name', 'required', 'segment_name is required')
  else if (runes(name) > lim.max_segment_name_length) {
    add('segment_name', 'too_long', `segment_name is ${runes(name)} characters; the limit is ${lim.max_segment_name_length}`)
  }
  logic('groups_operator', rule.groups_operator)
  const groups = rule.groups ?? []
  if (groups.length < 1 || groups.length > lim.max_groups) {
    add('groups', 'group_count', `a rule needs 1 to ${lim.max_groups} groups; it has ${groups.length}`)
  }
  groups.forEach((g, gi) => {
    const gp = `groups[${gi}]`
    logic(`${gp}.operator`, g.operator)
    const conds = g.conditions ?? []
    if (conds.length < 1 || conds.length > lim.max_conditions_per_group) {
      add(`${gp}.conditions`, 'condition_count', `a group needs 1 to ${lim.max_conditions_per_group} conditions; it has ${conds.length}`)
    }
    conds.forEach((c, ci) => condition(`${gp}.conditions[${ci}]`, c))
  })

  // Contradictions only on a rule whose conditions are individually valid.
  if (errs.length === 0) contradictions(rule, schema, add, compareLabel)

  notes('assumptions', rule.assumptions ?? [], add)
  notes('unsupported', rule.unsupported ?? [], add)
  return errs
}

function notes(field: string, list: string[], add: (p: string, c: string, m: string) => void) {
  if (list.length > MAX_NOTES) add(field, 'too_many_notes', `${field} has ${list.length} entries; the limit is ${MAX_NOTES}`)
  list.forEach((n, i) => {
    const p = `${field}[${i}]`
    if (n.trim() === '') add(p, 'required', `${p} is empty; remove it or say what it means`)
    else if (runes(n) > MAX_NOTE_LENGTH) add(p, 'too_long', `${p} is ${runes(n)} characters; the limit is ${MAX_NOTE_LENGTH}`)
  })
}

// Conditions that can never hold together, over each set that must all be
// true: with groups_operator "and", every condition of an "and" group and the
// single condition of any one-condition group, across groups; with "or", each
// such group on its own (validate.go `contradictions`).
function contradictions(
  rule: LooseRule,
  schema: SegmentSchema,
  add: (p: string, c: string, m: string) => void,
  compareLabel: (op: string) => string,
) {
  const sets: Pathed[][] = []
  const shared: Pathed[] = []
  rule.groups.forEach((g, gi) => {
    if (g.operator !== 'and' && g.conditions.length !== 1) return
    const set = g.conditions.map((cond, ci) => ({ path: `groups[${gi}].conditions[${ci}]`, cond }))
    if (rule.groups_operator === 'and') shared.push(...set)
    else sets.push(set)
  })
  if (shared.length > 0) sets.push(shared)

  const attrs = new Map(schema.attributes.map((a) => [a.name, a]))
  for (const set of sets) {
    // text: a value both required and excluded, or two "is" lists with nothing in common
    const required = new Map<string, Set<string>>()
    for (const { path, cond } of set) {
      if (cond.type !== 'attribute_text' || cond.operator !== 'is') continue
      const attr = cond.attribute as string
      const vals = new Set(cond.values ?? [])
      const prev = required.get(attr)
      if (!prev) {
        required.set(attr, vals)
        continue
      }
      const both = new Set([...vals].filter((v) => prev.has(v)))
      if (both.size === 0) {
        add(path, 'contradiction', `${attr} cannot be one of ${[...prev].join(', ')} and also one of ${[...vals].join(', ')}: the lists have nothing in common, so nobody matches`)
      }
      required.set(attr, both)
    }
    for (const { path, cond } of set) {
      if (cond.type !== 'attribute_text' || cond.operator !== 'is_not') continue
      for (const v of cond.values ?? []) {
        if (required.get(cond.attribute as string)?.has(v)) {
          add(path, 'contradiction', `${cond.attribute} is both required and excluded to be "${v}", so nobody matches`)
        }
      }
    }
    // numbers and event counts: comparisons with no value in common
    const ranges = new Map<string, Span>()
    for (const { path, cond } of set) {
      let key: string
      let op: string
      let v: number
      let domain: Span
      let what: string
      if (cond.type === 'attribute_number') {
        const a = attrs.get(cond.attribute as string)
        key = `n:${cond.attribute}`
        op = cond.operator as string
        v = cond.value as number
        domain = { lo: a?.min ?? -Infinity, hi: a?.max ?? Infinity }
        what = cond.attribute as string
      } else if (cond.type === 'event') {
        key = `e:${cond.event}:${cond.in_the_last_days}`
        op = cond.count_operator as string
        v = cond.count as number
        domain = { lo: schema.limits.min_count, hi: Infinity }
        what = `the ${cond.event} count in the last ${cond.in_the_last_days} days`
      } else continue
      if (op === 'neq') continue // excludes one value; never empties a range alone
      const prev = ranges.get(key) ?? domain
      const next = intersect(prev, compareRange(op, v))
      if (isEmpty(next) && !isEmpty(prev)) {
        add(path, 'contradiction', `${what} cannot be ${compareLabel(op)} ${v} together with the other conditions on it in this group, so nobody matches`)
      }
      ranges.set(key, next)
    }
  }
}
