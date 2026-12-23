// The mirror must say what the backend says: same paths, same codes
// (backend/internal/segment/validate.go). Each case below was derived from
// that file's rules, not from running the mirror.

import { describe, expect, it } from 'vitest'
import { campaignSegmentFixtures, segmentSchemaFixture } from '../../__tests__/fixtures.ts'
import type { Rule, SegmentSchema } from '../../api/types.ts'
import { canon, clone, newCondition, toRule } from './draft.ts'
import { validateRule, type LooseCondition, type LooseRule } from './mirror.ts'

const schema = segmentSchemaFixture()

const valid = (): Rule => ({
  segment_name: 'Abandoned carts in İstanbul',
  groups_operator: 'and',
  groups: [
    {
      operator: 'and',
      conditions: [
        { type: 'attribute_text', attribute: 'city', operator: 'is', values: ['İstanbul'] },
        { type: 'event', event: 'item_added_to_cart', count_operator: 'gte', count: 1, in_the_last_days: 30 },
      ],
    },
  ],
  assumptions: ['"recently" means 30 days'],
  unsupported: [],
})

/** [path, code] pairs, sorted, for comparing with what the backend reports. */
const pairs = (r: LooseRule, s: SegmentSchema = schema) =>
  validateRule(r, s)
    .map((e) => [e.path, e.code])
    .sort()

/** A valid rule with one condition replaced or a rule field overridden. */
function withCond(c: object, i = 1): LooseRule {
  const r: LooseRule = valid()
  r.groups[0]!.conditions[i] = c as LooseCondition
  return r
}

describe('validation mirror', () => {
  it('accepts a valid rule', () => {
    expect(validateRule(valid(), schema)).toEqual([])
  })

  it.each(campaignSegmentFixtures())('accepts the rule in %s', (_name, segment) => {
    expect(validateRule(segment.rule, schema)).toEqual([])
  })

  it('reports what error-validation-segment.json shows: a misspelt city and days out of range', () => {
    const r = valid()
    r.groups[0]!.conditions[0] = { type: 'attribute_text', attribute: 'city', operator: 'is', values: ['Istanbul'] }
    ;(r.groups[0]!.conditions[1] as { in_the_last_days: number }).in_the_last_days = 400
    expect(pairs(r)).toEqual([
      ['groups[0].conditions[0].values[0]', 'unknown_value'],
      ['groups[0].conditions[1].in_the_last_days', 'out_of_range'],
    ])
    const hint = validateRule(r, schema).find((e) => e.code === 'unknown_value')
    expect(hint?.message).toBe('"Istanbul" is not a known city; did you mean "İstanbul"?')
  })

  it('segment_name: required, and counted in code points not UTF-16 units', () => {
    expect(pairs({ ...valid(), segment_name: '   ' })).toEqual([['segment_name', 'required']])
    expect(pairs({ ...valid(), segment_name: 'ş'.repeat(81) })).toEqual([['segment_name', 'too_long']])
    expect(pairs({ ...valid(), segment_name: '😀'.repeat(80) })).toEqual([]) // 80 code points, 160 units
  })

  it('logic: missing and unknown operators', () => {
    const r = valid()
    r.groups_operator = 'xor' as never
    r.groups[0]!.operator = '' as never
    expect(pairs(r)).toEqual([
      ['groups[0].operator', 'required'],
      ['groups_operator', 'invalid_logic'],
    ])
  })

  it('group and condition counts', () => {
    const four = valid()
    for (let i = 0; i < 3; i++) four.groups.push(clone(four.groups[0]!))
    // four identical groups also repeat the same conditions; only the count is wrong
    expect(pairs(four).filter(([, c]) => c === 'group_count')).toEqual([['groups', 'group_count']])

    const none: LooseRule = { ...valid(), groups: [] }
    expect(pairs(none)).toEqual([['groups', 'group_count']])

    const empty = valid()
    empty.groups[0]!.conditions = []
    expect(pairs(empty)).toEqual([['groups[0].conditions', 'condition_count']])

    const eleven = valid()
    eleven.groups[0]!.conditions = Array.from({ length: 11 }, (_, i) => ({
      type: 'attribute_number' as const,
      attribute: 'age',
      operator: 'gte' as const,
      value: i,
    }))
    expect(pairs(eleven).filter(([, c]) => c === 'condition_count')).toEqual([['groups[0].conditions', 'condition_count']])
  })

  it('condition type', () => {
    expect(pairs(withCond({}))).toEqual([['groups[0].conditions[1].type', 'required']])
    expect(pairs(withCond({ type: 'segment' }))).toEqual([['groups[0].conditions[1].type', 'unknown_condition_type']])
  })

  it('text condition: attribute, operator, values', () => {
    const t = (over: Record<string, unknown>) =>
      withCond({ type: 'attribute_text', attribute: 'country', operator: 'is', values: ['TR'], ...over }, 0)
    expect(pairs(t({ attribute: 'age' }))).toEqual([['groups[0].conditions[0].attribute', 'unknown_attribute']])
    expect(pairs(t({ attribute: '' }))).toEqual([['groups[0].conditions[0].attribute', 'required']])
    expect(pairs(t({ operator: 'gt' }))).toEqual([['groups[0].conditions[0].operator', 'invalid_operator']])
    expect(pairs(t({ operator: '' }))).toEqual([['groups[0].conditions[0].operator', 'required']])
    expect(pairs(t({ values: [] }))).toEqual([['groups[0].conditions[0].values', 'empty_values']])
    expect(pairs(t({ values: ['TR', 'FR'] }))).toEqual([['groups[0].conditions[0].values[1]', 'unknown_value']])
    expect(pairs(t({ values: ['TR', 'TR'] }))).toEqual([['groups[0].conditions[0].values[1]', 'duplicate_value']])
    // a value of another attribute is unknown for this one
    expect(pairs(t({ values: ['Ankara'] }))).toEqual([['groups[0].conditions[0].values[0]', 'unknown_value']])
  })

  it('too many values uses the schema limit', () => {
    const small = clone(schema)
    small.limits.max_values = 2
    const r = withCond({ type: 'attribute_text', attribute: 'city', operator: 'is', values: ['Ankara', 'Bursa', 'Adana'] }, 0)
    expect(pairs(r, small)).toEqual([['groups[0].conditions[0].values', 'too_many_values']])
    expect(pairs(r)).toEqual([])
  })

  it('fields that belong to another condition type are unexpected', () => {
    expect(
      pairs(withCond({ type: 'attribute_text', attribute: 'city', operator: 'is', values: ['Ankara'], value: 3 }, 0)),
    ).toEqual([['groups[0].conditions[0].value', 'unexpected_field']])
    expect(
      pairs(withCond({ type: 'event', event: 'purchase', count_operator: 'gte', count: 1, in_the_last_days: 7, attribute: 'city' })),
    ).toEqual([['groups[0].conditions[1].attribute', 'unexpected_field']])
    expect(
      pairs(withCond({ type: 'attribute_number', attribute: 'age', operator: 'gte', value: 3, values: [] }, 0)),
    ).toEqual([['groups[0].conditions[0].values', 'unexpected_field']])
  })

  it('number condition: range, never-matching comparison, whole numbers', () => {
    const n = (over: Record<string, unknown>) =>
      withCond({ type: 'attribute_number', attribute: 'age', operator: 'gte', value: 30, ...over }, 0)
    expect(pairs(n({ value: 130 }))).toEqual([['groups[0].conditions[0].value', 'out_of_range']])
    expect(pairs(n({ value: -1 }))).toEqual([['groups[0].conditions[0].value', 'out_of_range']])
    expect(pairs(n({ operator: 'lt', value: 0 }))).toEqual([['groups[0].conditions[0].value', 'out_of_range']]) // nobody is under 0
    expect(pairs(n({ operator: 'gt', value: 120 }))).toEqual([['groups[0].conditions[0].value', 'out_of_range']])
    expect(pairs(n({ operator: 'gte', value: 120 }))).toEqual([])
    expect(pairs(n({ value: undefined }))).toEqual([['groups[0].conditions[0].value', 'required']])
    expect(pairs(n({ value: 1.5 }))).toEqual([['groups[0].conditions[0].value', 'wrong_type']])
    expect(pairs(n({ attribute: 'city' }))).toEqual([['groups[0].conditions[0].attribute', 'unknown_attribute']])
  })

  it('event condition: name, operator, count, window', () => {
    const e = (over: Record<string, unknown>) =>
      withCond({ type: 'event', event: 'purchase', count_operator: 'gte', count: 1, in_the_last_days: 7, ...over })
    expect(pairs(e({ event: 'login' }))).toEqual([['groups[0].conditions[1].event', 'unknown_event']])
    expect(pairs(e({ event: '' }))).toEqual([['groups[0].conditions[1].event', 'required']])
    expect(pairs(e({ count_operator: 'is' }))).toEqual([['groups[0].conditions[1].count_operator', 'invalid_operator']])
    expect(pairs(e({ count: 1001 }))).toEqual([['groups[0].conditions[1].count', 'out_of_range']])
    expect(pairs(e({ count: -1 }))).toEqual([['groups[0].conditions[1].count', 'out_of_range']])
    expect(pairs(e({ count_operator: 'lt', count: 0 }))).toEqual([['groups[0].conditions[1].count', 'out_of_range']])
    expect(pairs(e({ count_operator: 'eq', count: 0 }))).toEqual([]) // "never purchased" is valid
    expect(pairs(e({ count: undefined }))).toEqual([['groups[0].conditions[1].count', 'required']])
    expect(pairs(e({ in_the_last_days: 0 }))).toEqual([['groups[0].conditions[1].in_the_last_days', 'out_of_range']])
    expect(pairs(e({ in_the_last_days: 366 }))).toEqual([['groups[0].conditions[1].in_the_last_days', 'out_of_range']])
    expect(pairs(e({ in_the_last_days: undefined }))).toEqual([['groups[0].conditions[1].in_the_last_days', 'required']])
    expect(pairs(e({ in_the_last_days: null }))).toEqual([['groups[0].conditions[1].in_the_last_days', 'required']])
  })

  describe('contradictions', () => {
    const text = (op: 'is' | 'is_not', values: string[]) => ({ type: 'attribute_text' as const, attribute: 'city', operator: op, values })
    const age = (operator: 'gt' | 'lt' | 'eq', value: number) => ({ type: 'attribute_number' as const, attribute: 'age', operator, value })
    const rule = (groupsOp: 'and' | 'or', groups: [('and' | 'or'), unknown[]][]): LooseRule => ({
      ...valid(),
      groups_operator: groupsOp,
      groups: groups.map(([operator, conditions]) => ({ operator, conditions })) as LooseRule['groups'],
    })

    it('a value both required and excluded in one AND group', () => {
      expect(pairs(rule('and', [['and', [text('is', ['Ankara']), text('is_not', ['Ankara'])]]]))).toEqual([
        ['groups[0].conditions[1]', 'contradiction'],
      ])
    })

    it('two "is" lists with nothing in common', () => {
      expect(pairs(rule('and', [['and', [text('is', ['Ankara']), text('is', ['Bursa'])]]]))).toEqual([
        ['groups[0].conditions[1]', 'contradiction'],
      ])
    })

    it('an OR group does not contradict itself', () => {
      expect(pairs(rule('and', [['or', [text('is', ['Ankara']), text('is', ['Bursa'])]]]))).toEqual([])
    })

    it('ranges with no number in common', () => {
      expect(pairs(rule('and', [['and', [age('gt', 50), age('lt', 20)]]]))).toEqual([['groups[0].conditions[1]', 'contradiction']])
      expect(pairs(rule('and', [['and', [age('gt', 20), age('lt', 50)]]]))).toEqual([])
    })

    it('across groups: they are joined by AND (one-condition groups) but not by OR', () => {
      const groups: [('and' | 'or'), unknown[]][] = [['and', [text('is', ['Ankara'])]], ['and', [text('is_not', ['Ankara'])]]]
      expect(pairs(rule('and', groups))).toEqual([['groups[1].conditions[0]', 'contradiction']])
      expect(pairs(rule('or', groups))).toEqual([])
    })

    it('are looked for only when nothing else is wrong', () => {
      const r = rule('and', [['and', [text('is', ['Ankara']), text('is_not', ['Ankara'])]]])
      r.segment_name = ''
      expect(pairs(r)).toEqual([['segment_name', 'required']])
    })
  })

  it('assumptions and unsupported: count, empty and long entries', () => {
    expect(pairs({ ...valid(), assumptions: Array.from({ length: 11 }, (_, i) => `n${i}`) })).toEqual([['assumptions', 'too_many_notes']])
    expect(pairs({ ...valid(), unsupported: ['  '] })).toEqual([['unsupported[0]', 'required']])
    expect(pairs({ ...valid(), assumptions: ['x'.repeat(301)] })).toEqual([['assumptions[0]', 'too_long']])
    expect(pairs({ ...valid(), assumptions: ['ş'.repeat(300)] })).toEqual([])
  })
})

describe('draft helpers', () => {
  it('a new condition of each type passes the mirror', () => {
    for (const o of schema.condition_types) {
      const r: LooseRule = valid()
      r.groups[0]!.conditions = [newCondition(schema, o.value as 'event')]
      expect(validateRule(r, schema), o.value).toEqual([])
    }
  })

  it('canon ignores key order and absent fields', () => {
    expect(canon({ a: 1, b: { d: undefined, c: null, e: 2 } })).toBe(canon({ b: { e: 2 }, a: 1 }))
  })

  it('toRule drops absent fields and keeps the notes', () => {
    const r = valid()
    ;(r.groups[0]!.conditions[1] as unknown as Record<string, unknown>).stray = undefined
    expect(toRule(r)).toEqual(valid())
    expect(toRule({ ...r, assumptions: undefined, unsupported: undefined }).assumptions).toEqual([])
  })
})
