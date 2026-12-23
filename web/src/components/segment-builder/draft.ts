// Helpers for the builder's draft: cloning, comparing, new conditions and
// turning the draft back into a Rule.

import type { Condition, FieldError, Rule, SegmentSchema } from '../../api/types.ts'
import type { LooseCondition, LooseRule } from './mirror.ts'

type ConditionType = Condition['type']

/** A field error with who found it: the builder's mirror or the server. */
export type BuilderError = FieldError & { source: 'local' | 'server' }

export const clone = <T>(v: T): T => JSON.parse(JSON.stringify(v)) as T

// null and undefined mean "absent", whichever key order the draft grew in.
function sortKeys(_key: string, v: unknown): unknown {
  if (v === null) return undefined
  if (v && typeof v === 'object' && !Array.isArray(v)) {
    return Object.fromEntries(Object.entries(v).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
  }
  return v
}

/** A canonical string: equal rules give equal strings. */
export const canon = (r: unknown): string => JSON.stringify(r, sortKeys)

/** The draft as a Rule for the save event: absent fields dropped, notes carried through. */
export function toRule(draft: LooseRule): Rule {
  const out = JSON.parse(canon(draft)) as LooseRule
  return { ...out, assumptions: out.assumptions ?? [], unsupported: out.unsupported ?? [] } as Rule
}

/** A new condition of a type, filled with values the validator accepts. */
export function newCondition(schema: SegmentSchema, type: ConditionType): LooseCondition {
  const lim = schema.limits
  const first = (t: string) => schema.attributes.find((a) => a.type === t)
  switch (type) {
    case 'attribute_text': {
      const a = first('attribute_text')
      const v = a?.values?.[0]?.value
      return {
        type,
        attribute: a?.name ?? '',
        operator: schema.text_operators[0]?.value ?? 'is',
        values: v === undefined ? [] : [v],
      }
    }
    case 'attribute_number': {
      const a = first('attribute_number')
      return {
        type,
        attribute: a?.name ?? '',
        operator: 'gte',
        value: a?.min ?? 0,
      }
    }
    case 'event':
      return {
        type,
        event: schema.events[0]?.name ?? '',
        count_operator: 'gte',
        count: Math.max(1, lim.min_count),
        in_the_last_days: Math.min(Math.max(30, lim.min_days), lim.max_days),
      }
  }
}
