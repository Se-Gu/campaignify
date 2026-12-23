import { mount, type DOMWrapper, type VueWrapper } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { segmentSchemaFixture } from '../../__tests__/fixtures.ts'
import type { FieldError, Rule, SegmentSchema } from '../../api/types.ts'
import { TESTIDS } from '../../testids.ts'
import { clone } from './draft.ts'
import SegmentBuilder from './SegmentBuilder.vue'

const schema = segmentSchemaFixture()

const baseRule = (): Rule => ({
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
  assumptions: ['"recently" means the last 30 days'],
  unsupported: ['discount codes are not stored'],
})

interface Props {
  schema: SegmentSchema
  rule: Rule
  errors?: FieldError[]
  saving?: boolean
  disabled?: boolean
}
const mountBuilder = (p: Partial<Props> = {}) =>
  mount(SegmentBuilder, { props: { schema, rule: baseRule(), ...p } })

const sel = (id: string) => `[data-testid="${id}"]`
const groups = (w: VueWrapper) => w.findAll(sel(TESTIDS.builderGroup))
const conds = (w: VueWrapper, gi = 0) => groups(w)[gi]!.findAll(sel(TESTIDS.builderCondition))
const errorsIn = (w: DOMWrapper<Element> | VueWrapper) =>
  w.findAll(sel(TESTIDS.builderError)).map((e) => [e.attributes('data-path'), e.attributes('data-code')])

/** The control a label names, inside `root` (ids are generated, so look the label up). */
function control(root: DOMWrapper<Element> | VueWrapper, label: string): DOMWrapper<HTMLInputElement | HTMLSelectElement> {
  const l = root.findAll('label').find((x) => x.text() === label)
  if (!l) throw new Error(`no label "${label}"`)
  const found = root.find(`[id="${l.attributes('for')}"]`)
  if (!found.exists()) throw new Error(`label "${label}" names nothing`)
  return found as DOMWrapper<HTMLInputElement | HTMLSelectElement>
}
/** The DOM value of an option or checkbox (what a browser would submit). */
const val = (w: DOMWrapper<Element>) => (w.element as HTMLInputElement).value
const optionValues = (c: DOMWrapper<HTMLInputElement | HTMLSelectElement>) => c.findAll('option').map(val)
const checkedValues = (c: DOMWrapper<Element>) => checkboxes(c).filter((b) => (b.element as HTMLInputElement).checked).map(val)
const checkboxes = (c: DOMWrapper<Element>) => c.findAll('input[type="checkbox"]')

describe('SegmentBuilder offers exactly what the schema offers', () => {
  it('shows the rule as a draft: name, operators, every group and condition', () => {
    const w = mountBuilder()
    expect((w.find('input[type="text"]').element as HTMLInputElement).value).toBe('Abandoned carts in İstanbul')
    expect(groups(w)).toHaveLength(1)
    expect(conds(w)).toHaveLength(2)
    expect(optionValues(control(w, 'The audience is people who match'))).toEqual(schema.logic.map((o) => o.value))
    expect(optionValues(control(groups(w)[0]!, 'Match'))).toEqual(schema.logic.map((o) => o.value))
  })

  it('kind, fields, operators and values of a text condition', async () => {
    const w = mountBuilder()
    const c = conds(w)[0]!
    expect(optionValues(control(c, 'Kind'))).toEqual(schema.condition_types.map((o) => o.value))
    expect(optionValues(control(c, 'Field'))).toEqual(
      schema.attributes.filter((a) => a.type === 'attribute_text').map((a) => a.name),
    )
    expect(optionValues(control(c, 'Is'))).toEqual(schema.text_operators.map((o) => o.value))
    const city = schema.attributes.find((a) => a.name === 'city')!.values!
    expect(checkboxes(c).map(val)).toEqual(city.map((v) => v.value))
    expect(c.findAll('.value-option').map((l) => l.text())).toEqual(city.map((v) => v.label))
    expect(checkedValues(c)).toEqual(['İstanbul'])

    // another field offers its own values, with the first one selected
    await control(c, 'Field').setValue('country')
    const country = schema.attributes.find((a) => a.name === 'country')!.values!
    expect(checkboxes(c).map(val)).toEqual(country.map((v) => v.value))
    expect(checkedValues(c)).toEqual(['TR'])
  })

  it('a number condition offers the number attributes, compare operators and the schema range', async () => {
    const w = mountBuilder()
    const c = conds(w)[0]!
    await control(c, 'Kind').setValue('attribute_number')
    expect(optionValues(control(c, 'Field'))).toEqual(
      schema.attributes.filter((a) => a.type === 'attribute_number').map((a) => a.name),
    )
    expect(optionValues(control(c, 'Is'))).toEqual(schema.compare_operators.map((o) => o.value))
    const age = schema.attributes.find((a) => a.name === 'age')!
    const value = control(c, 'Value')
    expect(value.attributes('min')).toBe(String(age.min))
    expect(value.attributes('max')).toBe(String(age.max))
    expect(c.findAll('input[type="checkbox"]')).toHaveLength(0)
  })

  it('an event condition offers the events, compare operators and the schema limits', async () => {
    const w = mountBuilder()
    const c = conds(w)[1]!
    expect(optionValues(control(c, 'Event'))).toEqual(schema.events.map((e) => e.name))
    expect(optionValues(control(c, 'Happened'))).toEqual(schema.compare_operators.map((o) => o.value))
    const times = control(c, 'Times')
    expect([times.attributes('min'), times.attributes('max')]).toEqual([String(schema.limits.min_count), String(schema.limits.max_count)])
    const days = control(c, 'In the last (days)')
    expect([days.attributes('min'), days.attributes('max')]).toEqual([String(schema.limits.min_days), String(schema.limits.max_days)])
    expect(c.findAll('input[type="checkbox"]')).toHaveLength(0)
  })

  it('every limit in a hint comes from the schema, not from the component', () => {
    const odd = {
      ...schema,
      limits: {
        max_groups: 7,
        max_conditions_per_group: 9,
        max_values: 4,
        min_days: 3,
        max_days: 123,
        min_count: 2,
        max_count: 77,
        max_segment_name_length: 61,
      },
    }
    const w = mountBuilder({ schema: odd })
    const hints = w.findAll('.hint').map((h) => h.text().replace(/\s+/g, ' '))
    expect(hints).toContain('27 / 61') // the name counter
    expect(hints).toContain('1 of up to 4') // values of the text condition
    expect(hints).toContain('2 of up to 9') // conditions in the group
    expect(hints).toContain('1 of up to 7 groups')
    expect(hints).toContain('2 to 77') // event count
    expect(hints).toContain('3 to 123') // event window in days
  })

  it('every control has a label', () => {
    const w = mountBuilder()
    for (const el of w.findAll('input:not([type="checkbox"]), select')) {
      const id = el.attributes('id')
      expect(id, el.html()).toBeTruthy()
      expect(w.find(`label[for="${id}"]`).exists(), el.html()).toBe(true)
    }
    for (const b of w.findAll('button')) expect(b.text().length + (b.attributes('aria-label') ?? '').length).toBeGreaterThan(0)
  })
})

describe('SegmentBuilder enforces the schema limits', () => {
  it('cannot add a 4th group', async () => {
    const w = mountBuilder()
    const add = w.find(sel(TESTIDS.builderAddGroup))
    await add.trigger('click')
    await add.trigger('click')
    expect(groups(w)).toHaveLength(schema.limits.max_groups)
    expect(add.attributes('disabled')).toBeDefined()
    await add.trigger('click')
    expect(groups(w)).toHaveLength(schema.limits.max_groups)
  })

  it('cannot add an 11th condition to a group', async () => {
    const w = mountBuilder()
    const add = groups(w)[0]!.find(sel(TESTIDS.builderAddCondition))
    for (let i = 0; i < 20; i++) await add.trigger('click')
    expect(conds(w)).toHaveLength(schema.limits.max_conditions_per_group)
    expect(add.attributes('disabled')).toBeDefined()
  })

  it('limits follow the schema it is given, not constants', async () => {
    const small = clone(schema)
    small.limits.max_groups = 1
    small.limits.max_conditions_per_group = 2
    const w = mountBuilder({ schema: small })
    expect(w.find(sel(TESTIDS.builderAddGroup)).attributes('disabled')).toBeDefined()
    expect(groups(w)[0]!.find(sel(TESTIDS.builderAddCondition)).attributes('disabled')).toBeDefined()
  })

  it('caps the number of values at max_values', async () => {
    const small = clone(schema)
    small.limits.max_values = 2
    const w = mountBuilder({ schema: small })
    const boxes = checkboxes(conds(w)[0]!)
    const byValue = (v: string) => boxes.find((b) => val(b) === v)!
    await byValue('Ankara').setValue(true) // İstanbul + Ankara = 2
    expect(byValue('Bursa').attributes('disabled')).toBeDefined()
    // an already chosen value can still be unchecked, which frees a slot
    expect(byValue('Ankara').attributes('disabled')).toBeUndefined()
    await byValue('Ankara').setValue(false)
    expect(byValue('Bursa').attributes('disabled')).toBeUndefined()
    expect(checkedValues(conds(w)[0]!)).toEqual(['İstanbul'])
  })

  it('keeps at least one group and one condition', async () => {
    const w = mountBuilder({ rule: { ...baseRule(), groups: [{ operator: 'and', conditions: baseRule().groups[0]!.conditions.slice(0, 1) }] } })
    expect(w.find(sel(TESTIDS.builderRemoveCondition)).attributes('disabled')).toBeDefined()
    expect(w.find('[data-action="remove-group"]').attributes('disabled')).toBeDefined()
  })

  it('edits the structure: add and remove groups and conditions', async () => {
    const w = mountBuilder()
    await w.find(sel(TESTIDS.builderAddGroup)).trigger('click')
    expect(groups(w)).toHaveLength(2)
    await groups(w)[0]!.find(sel(TESTIDS.builderAddCondition)).trigger('click')
    expect(conds(w, 0)).toHaveLength(3)
    await conds(w, 0)[0]!.find(sel(TESTIDS.builderRemoveCondition)).trigger('click')
    expect(conds(w, 0)).toHaveLength(2)
    expect(conds(w, 0)[0]!.attributes('data-type')).toBe('event')
    await groups(w)[1]!.find('[data-action="remove-group"]').trigger('click')
    expect(groups(w)).toHaveLength(1)
  })
})

describe('SegmentBuilder mirrors the backend validation', () => {
  it('an invalid rule shows the backend\'s path and code at the right condition, and save emits nothing', async () => {
    const rule = baseRule()
    rule.groups[0]!.conditions[0] = { type: 'attribute_text', attribute: 'city', operator: 'is', values: ['Istanbul'] }
    ;(rule.groups[0]!.conditions[1] as { in_the_last_days: number }).in_the_last_days = 400
    const w = mountBuilder({ rule })
    expect(errorsIn(conds(w)[0]!)).toEqual([['groups[0].conditions[0].values[0]', 'unknown_value']])
    expect(errorsIn(conds(w)[1]!)).toEqual([['groups[0].conditions[1].in_the_last_days', 'out_of_range']])
    expect(errorsIn(w)).toHaveLength(2)
    expect(w.findAll(sel(TESTIDS.builderError)).every((e) => e.attributes('data-source') === 'local')).toBe(true)

    await w.find(sel(TESTIDS.builderSave)).trigger('click')
    expect(w.emitted('save')).toBeUndefined()
    expect(w.find('[role="alert"]').text()).toBe('2 problems to fix before saving.')
  })

  it('editing a field shows the error at once, and fixing it clears it', async () => {
    const w = mountBuilder()
    const c = conds(w)[1]!
    const days = control(c, 'In the last (days)')
    expect(errorsIn(c)).toEqual([])
    await days.setValue('400')
    expect(errorsIn(c)).toEqual([['groups[0].conditions[1].in_the_last_days', 'out_of_range']])
    expect(days.attributes('aria-invalid')).toBe('true')
    await w.find(sel(TESTIDS.builderSave)).trigger('click')
    expect(w.emitted('save')).toBeUndefined()
    await days.setValue('30')
    expect(errorsIn(w)).toEqual([])
    await w.find(sel(TESTIDS.builderSave)).trigger('click')
    expect(w.emitted('save')).toHaveLength(1)
  })

  it.each([
    ['an empty segment name', (w: VueWrapper) => w.find('input[type="text"]').setValue('  '), 'segment_name', 'required'],
    ['a segment name over the limit', (w: VueWrapper) => w.find('input[type="text"]').setValue('x'.repeat(81)), 'segment_name', 'too_long'],
    ['no value picked', (w: VueWrapper) => checkboxes(conds(w)[0]!)[0]!.setValue(false), 'groups[0].conditions[0].values', 'empty_values'],
    ['a count over the limit', (w: VueWrapper) => control(conds(w)[1]!, 'Times').setValue('1001'), 'groups[0].conditions[1].count', 'out_of_range'],
    ['an empty count', (w: VueWrapper) => control(conds(w)[1]!, 'Times').setValue(''), 'groups[0].conditions[1].count', 'required'],
    ['a fractional count', (w: VueWrapper) => control(conds(w)[1]!, 'Times').setValue('1.5'), 'groups[0].conditions[1].count', 'wrong_type'],
  ])('%s', async (_name, edit, path, code) => {
    const w = mountBuilder()
    await edit(w)
    expect(errorsIn(w)).toEqual([[path, code]])
    await w.find(sel(TESTIDS.builderSave)).trigger('click')
    expect(w.emitted('save')).toBeUndefined()
  })

  it('an out-of-range age and a never-matching comparison', async () => {
    const w = mountBuilder()
    const c = conds(w)[0]!
    await control(c, 'Kind').setValue('attribute_number')
    await control(c, 'Value').setValue('130')
    expect(errorsIn(c)).toEqual([['groups[0].conditions[0].value', 'out_of_range']])
    await control(c, 'Value').setValue('0')
    await control(c, 'Is').setValue('lt')
    expect(errorsIn(c)).toEqual([['groups[0].conditions[0].value', 'out_of_range']])
  })

  it('a contradiction is reported on the second condition', async () => {
    const rule = baseRule()
    rule.groups[0]!.conditions = [
      { type: 'attribute_text', attribute: 'city', operator: 'is', values: ['Ankara'] },
      { type: 'attribute_text', attribute: 'city', operator: 'is_not', values: ['Ankara'] },
    ]
    const w = mountBuilder({ rule })
    expect(errorsIn(conds(w)[0]!)).toEqual([])
    expect(errorsIn(conds(w)[1]!)).toEqual([['groups[0].conditions[1]', 'contradiction']])
  })

  it('a value the schema does not offer stays visible so it can be removed', async () => {
    const rule = baseRule()
    ;(rule.groups[0]!.conditions[0] as { values: string[] }).values = ['Istanbul']
    const w = mountBuilder({ rule })
    const c = conds(w)[0]!
    expect(c.text()).toContain('Istanbul (not offered)')
    await checkboxes(c).find((b) => val(b) === 'Istanbul')!.setValue(false)
    expect(errorsIn(c)).toEqual([['groups[0].conditions[0].values', 'empty_values']])
  })

  it('segment_name counts code points', async () => {
    const w = mountBuilder()
    await w.find('input[type="text"]').setValue('😀'.repeat(80))
    expect(errorsIn(w)).toEqual([])
    expect(w.text()).toContain('80 / 80')
  })
})

describe('SegmentBuilder save', () => {
  it('a valid draft emits the whole rule, notes included, unchanged', async () => {
    const rule = baseRule()
    const w = mountBuilder({ rule })
    await w.find(sel(TESTIDS.builderSave)).trigger('click')
    expect(w.emitted('save')).toEqual([[baseRule()]])
  })

  it('edits are in the saved rule; assumptions and unsupported still are what they were', async () => {
    const w = mountBuilder()
    await w.find('input[type="text"]').setValue('Ankara and Bursa')
    const c = conds(w)[0]!
    await checkboxes(c).find((b) => val(b) === 'Ankara')!.setValue(true)
    await control(groups(w)[0]!, 'Match').setValue('or')
    await control(w, 'The audience is people who match').setValue('or')
    await w.find(sel(TESTIDS.builderAddGroup)).trigger('click')
    await w.find(sel(TESTIDS.builderSave)).trigger('click')

    const saved = (w.emitted('save')![0] as [Rule])[0]
    expect(saved.segment_name).toBe('Ankara and Bursa')
    expect(saved.groups_operator).toBe('or')
    expect(saved.groups).toHaveLength(2)
    expect(saved.groups[0]!.operator).toBe('or')
    expect(saved.groups[0]!.conditions[0]).toEqual({ type: 'attribute_text', attribute: 'city', operator: 'is', values: ['İstanbul', 'Ankara'] })
    expect(saved.groups[0]!.conditions[1]).toEqual(baseRule().groups[0]!.conditions[1])
    expect(saved.assumptions).toEqual(baseRule().assumptions)
    expect(saved.unsupported).toEqual(baseRule().unsupported)
    // only fields of the condition's own type
    expect(Object.keys(saved.groups[1]!.conditions[0]!).sort()).toEqual(['attribute', 'operator', 'type', 'values'])
  })

  it('changing the kind of a condition leaves no fields of the old kind', async () => {
    const w = mountBuilder()
    await control(conds(w)[0]!, 'Kind').setValue('event')
    await w.find(sel(TESTIDS.builderSave)).trigger('click')
    const saved = (w.emitted('save')![0] as [Rule])[0]
    expect(Object.keys(saved.groups[0]!.conditions[0]!).sort()).toEqual(['count', 'count_operator', 'event', 'in_the_last_days', 'type'])
  })

  it('saving and disabled lock the editor and the save button', async () => {
    for (const p of [{ saving: true }, { disabled: true }]) {
      const w = mountBuilder(p)
      expect(w.find(sel(TESTIDS.builderSave)).attributes('disabled')).toBeDefined()
      expect(w.find('fieldset').attributes('disabled')).toBeDefined()
      await w.find(sel(TESTIDS.builderSave)).trigger('click')
      expect(w.emitted('save')).toBeUndefined()
    }
    expect(mountBuilder({ saving: true }).find(sel(TESTIDS.builderSave)).text()).toBe('Saving…')
  })

  it('cancel emits cancel', async () => {
    const w = mountBuilder()
    await w.find('[data-action="cancel"]').trigger('click')
    expect(w.emitted('cancel')).toHaveLength(1)
  })
})

describe('SegmentBuilder dirty and reset', () => {
  it('emits dirty when the draft differs from the rule, and again when it matches', async () => {
    const w = mountBuilder()
    expect(w.emitted('dirty')).toBeUndefined()
    const name = w.find('input[type="text"]')
    await name.setValue('Another name')
    expect(w.emitted('dirty')).toEqual([[true]])
    await name.setValue('Abandoned carts in İstanbul')
    expect(w.emitted('dirty')).toEqual([[true], [false]])
  })

  it('discards the draft when the rule prop changes', async () => {
    const w = mountBuilder()
    await w.find('input[type="text"]').setValue('Half-edited')
    await w.find(sel(TESTIDS.builderAddGroup)).trigger('click')
    const next = baseRule()
    next.segment_name = 'Regenerated'
    next.groups = [next.groups[0]!]
    await w.setProps({ rule: next })
    expect((w.find('input[type="text"]').element as HTMLInputElement).value).toBe('Regenerated')
    expect(groups(w)).toHaveLength(1)
    expect(w.emitted('dirty')!.at(-1)).toEqual([false])
  })
})

describe('SegmentBuilder shows the server errors', () => {
  const server: FieldError[] = [
    { path: 'groups[0].conditions[1].in_the_last_days', code: 'out_of_range', message: 'the server says no' },
    { path: 'groups[0].conditions[9]', code: 'contradiction', message: 'a condition that is not there' },
    { path: '', code: 'validation_failed', message: 'the whole document' },
  ]

  it('places each at its condition; one with no place is still shown, above the save button', () => {
    const w = mountBuilder({ errors: server })
    expect(errorsIn(conds(w)[1]!)).toEqual([['groups[0].conditions[1].in_the_last_days', 'out_of_range']])
    expect(conds(w)[1]!.find(sel(TESTIDS.builderError)).attributes('data-source')).toBe('server')
    expect(conds(w)[1]!.text()).toContain('the server says no')
    expect(errorsIn(w).map(([p]) => p).sort()).toEqual(['', 'groups[0].conditions[1].in_the_last_days', 'groups[0].conditions[9]'])
    expect(w.text()).toContain('a condition that is not there')
    expect(w.text()).toContain('the whole document')
  })

  it('shows a server error once when the mirror finds the same one', () => {
    const rule = baseRule()
    ;(rule.groups[0]!.conditions[1] as { in_the_last_days: number }).in_the_last_days = 400
    const w = mountBuilder({ rule, errors: [{ path: 'groups[0].conditions[1].in_the_last_days', code: 'out_of_range', message: 'server' }] })
    expect(errorsIn(w)).toEqual([['groups[0].conditions[1].in_the_last_days', 'out_of_range']])
  })

  it('errors arriving after a save are shown, and drop away when the draft changes', async () => {
    const w = mountBuilder()
    await w.setProps({ errors: [server[0]!] })
    expect(errorsIn(w)).toHaveLength(1)
    await control(conds(w)[1]!, 'Times').setValue('2')
    expect(errorsIn(w)).toEqual([])
  })
})
