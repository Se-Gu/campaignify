// Turns a validated segment rule into the words the segment card shows as
// chips. Every name and operator is looked up in GET /api/segment-schema, the
// same reference data the server's validator and rule_text use, so the chips
// and the server's prose say the same thing. A name the schema does not know
// (a schema older than the rule) is shown as it is rather than hidden.

import type { CompareOperator, Condition, Logic, Option, Rule, SegmentSchema } from '../api/types.ts'

/** One condition in plain words: "Added to cart" · "at least" · "1 time" · "in the last 30 days". */
export interface ConditionView {
  type: Condition['type']
  field: string
  operator: string
  value: string
  /** event conditions only */
  window: string | null
}

export interface GroupView {
  /** the word between this group's conditions: "AND" or "OR" */
  joiner: string
  /** the schema's label for the group's logic: "all of" or "any of" */
  logicLabel: string
  conditions: ConditionView[]
}

export interface RuleView {
  /** the word between groups: "AND" or "OR" */
  joiner: string
  logicLabel: string
  groups: GroupView[]
}

const joinerOf = (l: Logic) => (l === 'and' ? 'AND' : 'OR')

function labelIn(options: readonly Option[] | undefined, value: string): string {
  return options?.find((o) => o.value === value)?.label ?? value
}

const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`

export function describeCondition(c: Condition, schema: SegmentSchema): ConditionView {
  const compare = (op: CompareOperator) => labelIn(schema.compare_operators, op)
  switch (c.type) {
    case 'attribute_text': {
      const attr = schema.attributes.find((a) => a.name === c.attribute)
      return {
        type: c.type,
        field: attr?.label ?? c.attribute,
        operator: labelIn(schema.text_operators, c.operator),
        value: c.values.map((v) => labelIn(attr?.values, v)).join(', '),
        window: null,
      }
    }
    case 'attribute_number': {
      const attr = schema.attributes.find((a) => a.name === c.attribute)
      return {
        type: c.type,
        field: attr?.label ?? c.attribute,
        operator: compare(c.operator),
        value: String(c.value),
        window: null,
      }
    }
    case 'event': {
      const ev = schema.events.find((e) => e.name === c.event)
      return {
        type: c.type,
        field: ev?.label ?? c.event,
        operator: compare(c.count_operator),
        value: plural(c.count, 'time', 'times'),
        window: `in the last ${plural(c.in_the_last_days, 'day', 'days')}`,
      }
    }
  }
}

/** The condition as one sentence, e.g. "City is one of İstanbul". */
export function conditionSentence(v: ConditionView): string {
  return [v.field, v.operator, v.value, v.window].filter((p) => p !== null && p !== '').join(' ')
}

export function describeRule(rule: Rule, schema: SegmentSchema): RuleView {
  return {
    joiner: joinerOf(rule.groups_operator),
    logicLabel: labelIn(schema.logic, rule.groups_operator),
    groups: rule.groups.map((g) => ({
      joiner: joinerOf(g.operator),
      logicLabel: labelIn(schema.logic, g.operator),
      conditions: g.conditions.map((c) => describeCondition(c, schema)),
    })),
  }
}
