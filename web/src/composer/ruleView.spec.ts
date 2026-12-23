// @vitest-environment node

import { describe, expect, it } from 'vitest'
import { campaignSegmentFixtures, segmentSchemaFixture } from '../__tests__/fixtures.ts'
import type { CompareOperator, Condition, Rule } from '../api/types.ts'
import { conditionSentence, describeCondition, describeRule } from './ruleView.ts'

const schema = segmentSchemaFixture()
const sentence = (c: Condition) => conditionSentence(describeCondition(c, schema))

describe('describeRule on the fixtures', () => {
  const cases = campaignSegmentFixtures()

  it('has fixtures to check', () => {
    expect(cases.length).toBeGreaterThan(0)
  })

  // The chips must say what the server's rule_text says: same labels, same
  // operator words, same plurals. The fixtures hold one group each, which
  // rule_text writes as the conditions joined by the group's operator.
  it.each(cases)('%s: the chips read exactly as the server rule_text', (_name, segment) => {
    const view = describeRule(segment.rule, schema)
    expect(view.groups).toHaveLength(1)
    const [group] = view.groups
    const text = group!.conditions.map(conditionSentence).join(` ${group!.joiner} `)
    expect(text).toBe(segment.rule_text)
  })
})

describe('describeCondition', () => {
  it('shows text values by their schema label, not their code', () => {
    const c: Condition = { type: 'attribute_text', attribute: 'country', operator: 'is_not', values: ['TR', 'GB'] }
    expect(describeCondition(c, schema)).toEqual({
      type: 'attribute_text',
      field: 'Country',
      operator: 'is none of',
      value: 'Türkiye, United Kingdom',
      window: null,
    })
  })

  it('keeps Turkish values intact', () => {
    const c: Condition = { type: 'attribute_text', attribute: 'city', operator: 'is', values: ['İzmir', 'Diyarbakır'] }
    expect(sentence(c)).toBe('City is one of İzmir, Diyarbakır')
  })

  const compare: [CompareOperator, string][] = [
    ['eq', 'Age exactly 30'],
    ['neq', 'Age not exactly 30'],
    ['gt', 'Age more than 30'],
    ['gte', 'Age at least 30'],
    ['lt', 'Age fewer than 30'],
    ['lte', 'Age at most 30'],
  ]
  it.each(compare)('number attribute with %s', (operator, want) => {
    expect(sentence({ type: 'attribute_number', attribute: 'age', operator, value: 30 })).toBe(want)
  })

  it('event counts and windows use singular and plural', () => {
    expect(
      sentence({ type: 'event', event: 'product_detail_page_view', count_operator: 'gt', count: 1, in_the_last_days: 1 }),
    ).toBe('Viewed a product more than 1 time in the last 1 day')
    expect(
      sentence({ type: 'event', event: 'purchase', count_operator: 'gte', count: 3, in_the_last_days: 7 }),
    ).toBe('Purchased at least 3 times in the last 7 days')
  })

  it('shows a name the schema does not know as it is, instead of dropping it', () => {
    const c: Condition = { type: 'attribute_text', attribute: 'loyalty_tier', operator: 'is', values: ['gold'] }
    expect(sentence(c)).toBe('loyalty_tier is one of gold')
    const e: Condition = { type: 'event', event: 'app_opened', count_operator: 'eq', count: 0, in_the_last_days: 30 }
    expect(describeCondition(e, schema).field).toBe('app_opened')
    const v: Condition = { type: 'attribute_text', attribute: 'city', operator: 'is', values: ['Paris'] }
    expect(describeCondition(v, schema).value).toBe('Paris')
  })
})

describe('describeRule logic', () => {
  it('labels group and between-group logic from the schema', () => {
    const rule: Rule = {
      segment_name: 'Young or lapsed',
      groups_operator: 'or',
      groups: [
        { operator: 'and', conditions: [{ type: 'attribute_number', attribute: 'age', operator: 'lt', value: 25 }] },
        {
          operator: 'or',
          conditions: [
            { type: 'event', event: 'purchase', count_operator: 'eq', count: 0, in_the_last_days: 90 },
            { type: 'attribute_text', attribute: 'language', operator: 'is', values: ['en'] },
          ],
        },
      ],
      assumptions: [],
      unsupported: [],
    }
    const view = describeRule(rule, schema)
    expect(view.joiner).toBe('OR')
    expect(view.logicLabel).toBe('any of')
    expect(view.groups.map((g) => [g.joiner, g.logicLabel])).toEqual([
      ['AND', 'all of'],
      ['OR', 'any of'],
    ])
    expect(view.groups[1]!.conditions.map(conditionSentence)).toEqual([
      'Purchased exactly 0 times in the last 90 days',
      'Language is one of English',
    ])
  })
})
