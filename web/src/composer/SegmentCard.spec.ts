import { mount, type VueWrapper } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { campaignSegmentFixtures, errorFixture, segmentSchemaFixture } from '../__tests__/fixtures.ts'
import type { ErrorBody, Rule, SegmentResponse, SegmentSchema } from '../api/types.ts'
import { TESTIDS } from '../testids.ts'
import SegmentBuilder from '../components/segment-builder/SegmentBuilder.vue'
import SegmentCard from './SegmentCard.vue'

const schema = segmentSchemaFixture()
const fixtures = campaignSegmentFixtures()
const fmt = new Intl.NumberFormat('en')

interface Props {
  segment: SegmentResponse | null
  schema: SegmentSchema | null
  loading: boolean
  error: ErrorBody | null
  editable: boolean
  editing?: boolean
}

function mountCard(p: Partial<Props> = {}) {
  return mount(SegmentCard, {
    props: { segment: null, schema, loading: false, error: null, editable: true, ...p },
  })
}

const sel = (id: string) => `[data-testid="${id}"]`
const text = (w: VueWrapper, selector: string) => w.find(selector).text().replace(/\s+/g, ' ').trim()

/** A segment from the first fixture with its rule and counts overridden. */
function segmentWith(rule: Partial<Rule> = {}, counts: Partial<SegmentResponse['counts']> = {}): SegmentResponse {
  const base = JSON.parse(JSON.stringify(fixtures[0]![1])) as SegmentResponse
  return { ...base, rule: { ...base.rule, ...rule }, counts: { ...base.counts, ...counts } }
}

describe('SegmentCard renders every campaign fixture with a segment', () => {
  it('has fixtures to render', () => {
    expect(fixtures.length).toBeGreaterThan(0)
  })

  it.each(fixtures)('%s', (_name, segment) => {
    const w = mountCard({ segment })

    expect(text(w, sel(TESTIDS.segmentName))).toBe(segment.rule.segment_name)
    expect(text(w, sel(TESTIDS.segmentRuleText))).toBe(segment.rule_text)

    // One chip per condition, and chips plus joiners read as the server's rule_text.
    const conditions = segment.rule.groups.flatMap((g) => g.conditions)
    expect(w.findAll('.chip')).toHaveLength(conditions.length)
    expect(conditions.map((c, i) => [c.type, w.findAll('.chip')[i]!.attributes('data-type')])).toEqual(
      conditions.map((c) => [c.type, c.type]),
    )
    expect(text(w, '.groups')).toBe(segment.rule_text)

    // Counts after consent, and who each channel leaves out.
    const { counts } = segment
    expect(text(w, sel(TESTIDS.segmentCountMatched))).toBe(fmt.format(counts.matched))
    expect(text(w, sel(TESTIDS.segmentCountSms))).toBe(fmt.format(counts.sms.reachable))
    expect(text(w, sel(TESTIDS.segmentCountEmail))).toBe(fmt.format(counts.email.reachable))
    for (const ch of ['sms', 'email'] as const) {
      for (const key of ['no_consent', 'invalid_address', 'duplicate_address'] as const) {
        expect(text(w, `[data-channel="${ch}"] [data-excluded="${key}"] dd`)).toBe(fmt.format(counts[ch][key]))
      }
    }

    // Assumptions and unsupported parts, exactly as the rule lists them.
    const assumptions = w.find(sel(TESTIDS.segmentAssumptions))
    expect(assumptions.exists()).toBe(segment.rule.assumptions.length > 0)
    if (assumptions.exists()) {
      expect(assumptions.findAll('li').map((li) => li.text())).toEqual(segment.rule.assumptions)
    }
    expect(w.find(sel(TESTIDS.segmentUnsupported)).exists()).toBe(segment.rule.unsupported.length > 0)

    expect(w.find(sel(TESTIDS.segmentError)).exists()).toBe(false)
    expect(text(w, sel(TESTIDS.segmentRegenerate))).toBe('Regenerate')
  })
})

describe('SegmentCard states', () => {
  it('empty: no segment yet offers to generate one', async () => {
    const w = mountCard()
    expect(w.text()).toContain('No audience yet. Generate one from the brief.')
    expect(w.find(sel(TESTIDS.segmentName)).exists()).toBe(false)
    const btn = w.find(sel(TESTIDS.segmentRegenerate))
    expect(btn.text()).toBe('Generate audience')
    await btn.trigger('click')
    expect(w.emitted('regenerate')).toHaveLength(1)
  })

  it('empty and not editable: no button, no call to action', () => {
    const w = mountCard({ editable: false })
    expect(w.find(sel(TESTIDS.segmentRegenerate)).exists()).toBe(false)
    expect(text(w, '.empty')).toBe('No audience yet.')
  })

  it('loading the first segment: status, disabled button, no empty message', () => {
    const w = mountCard({ loading: true })
    expect(w.find('[role="status"]').text()).toContain('Finding the audience')
    const btn = w.find(sel(TESTIDS.segmentRegenerate))
    expect(btn.attributes('disabled')).toBeDefined()
    expect(btn.text()).toBe('Generating…')
    expect(w.find('.empty').exists()).toBe(false)
    expect(w.find(sel(TESTIDS.segmentCard)).attributes('aria-busy')).toBe('true')
  })

  it('regenerating: the current segment stays visible, dimmed, until the new one arrives', () => {
    const w = mountCard({ loading: true, segment: fixtures[0]![1] })
    expect(w.find('[role="status"]').exists()).toBe(true)
    expect(w.find(sel(TESTIDS.segmentName)).exists()).toBe(true)
    expect(w.find('.segment').classes()).toContain('stale')
  })

  it('error without a segment: shows the field errors and retries', async () => {
    const error = errorFixture('error-generation-failed.json')
    const w = mountCard({ error })
    const notice = w.find(sel(TESTIDS.segmentError))
    expect(notice.attributes('role')).toBe('alert')
    expect(notice.text()).toContain(error.message)
    expect(notice.text()).toContain(error.fields![0]!.message)
    expect(w.find('.empty').exists()).toBe(false)
    await notice.find('button').trigger('click')
    expect(w.emitted('regenerate')).toHaveLength(1)
  })

  it('error after a regenerate: the previous segment is kept and said to be unchanged', () => {
    const w = mountCard({ error: errorFixture('error-generation-failed.json'), segment: fixtures[0]![1] })
    expect(w.find(sel(TESTIDS.segmentError)).text()).toContain('The audience below is unchanged.')
    expect(w.find(sel(TESTIDS.segmentName)).exists()).toBe(true)
  })

  it('error that retrying cannot fix: no retry button', () => {
    const w = mountCard({ error: errorFixture('error-not-editable.json') })
    expect(w.find(sel(TESTIDS.segmentError)).find('button').exists()).toBe(false)
  })

  it('model errors offer a retry', () => {
    const w = mountCard({ error: { code: 'model_timeout', message: 'the model did not answer in time' } })
    expect(w.find(sel(TESTIDS.segmentError)).find('button').text()).toBe('Try again')
  })

  it('without the schema, the server rule_text stands in for the chips', () => {
    const segment = fixtures[0]![1]
    const w = mountCard({ segment, schema: null })
    expect(w.find('.chip').exists()).toBe(false)
    expect(text(w, sel(TESTIDS.segmentRuleText))).toBe(segment.rule_text)
    expect(w.text()).not.toContain('In words:')
  })

  it('assumptions and unsupported parts are listed; an empty list shows nothing', () => {
    const unsupported = ['"loyal customers": there is no loyalty data', '"after payday": timing is not part of a rule']
    const w = mountCard({ segment: segmentWith({ assumptions: [], unsupported }) })
    expect(w.find(sel(TESTIDS.segmentAssumptions)).exists()).toBe(false)
    const warn = w.find(sel(TESTIDS.segmentUnsupported))
    expect(warn.attributes('role')).toBe('note')
    expect(warn.findAll('li').map((li) => li.text())).toEqual(unsupported)
  })

  it('several groups: group labels and the joiner between groups come from the rule', () => {
    const segment = segmentWith({
      groups_operator: 'or',
      groups: [
        { operator: 'and', conditions: [{ type: 'attribute_number', attribute: 'age', operator: 'gte', value: 18 }] },
        {
          operator: 'or',
          conditions: [
            { type: 'attribute_text', attribute: 'country', operator: 'is', values: ['DE', 'NL'] },
            { type: 'event', event: 'purchase', count_operator: 'eq', count: 0, in_the_last_days: 60 },
          ],
        },
      ],
    })
    const w = mountCard({ segment })
    expect(w.findAll('.group-label').map((l) => l.text())).toEqual(['Group 1 · all of', 'Group 2 · any of'])
    expect(text(w, '.joiner-groups')).toBe('OR')
    expect(w.findAll('.chip').map((c) => c.text().replace(/\s+/g, ' '))).toEqual([
      'Age at least 18',
      'Country is one of Germany, Netherlands',
      'Purchased exactly 0 times in the last 60 days',
    ])
    expect(w.findAll('.group')[1]!.find('.joiner').text()).toBe('OR')
  })

  it('an audience of nobody is called out', () => {
    const none = { reachable: 0, no_consent: 0, invalid_address: 0, duplicate_address: 0 }
    const w = mountCard({ segment: segmentWith({}, { matched: 0, sms: none, email: none }) })
    expect(w.text()).toContain('No one matches this rule')
    expect(text(w, sel(TESTIDS.segmentCountMatched))).toBe('0')
  })

  it('a channel nobody can be reached on is called out', () => {
    const w = mountCard({
      segment: segmentWith({}, { matched: 10, sms: { reachable: 0, no_consent: 10, invalid_address: 0, duplicate_address: 0 } }),
    })
    expect(w.find('[data-channel="sms"]').text()).toContain('Nobody here can be reached by SMS.')
    expect(w.find('[data-channel="email"]').text()).not.toContain('Nobody here')
    expect(w.text()).not.toContain('No one matches this rule')
  })

  it('regenerate with a segment emits once per click; hidden when not editable', async () => {
    const segment = fixtures[0]![1]
    const w = mountCard({ segment })
    await w.find(sel(TESTIDS.segmentRegenerate)).trigger('click')
    expect(w.emitted('regenerate')).toHaveLength(1)

    const locked = mountCard({ segment, editable: false })
    expect(locked.find(sel(TESTIDS.segmentRegenerate)).exists()).toBe(false)
    expect(locked.find(sel(TESTIDS.segmentName)).exists()).toBe(true)
  })
})

describe('SegmentCard closing the builder', () => {
  const editing = () => mountCard({ segment: fixtures[0]![1], editing: true })
  const dialog = (w: VueWrapper) => w.find('[role="alertdialog"]')

  it('with nothing unsaved closes at once, without asking', async () => {
    const w = editing()
    w.findComponent(SegmentBuilder).vm.$emit('cancel')
    await w.vm.$nextTick()
    expect(w.emitted('cancelEdit')).toHaveLength(1)
    expect(dialog(w).exists()).toBe(false)
  })

  it('with unsaved changes asks in the page, and "keep editing" keeps them', async () => {
    const w = editing()
    const builder = w.findComponent(SegmentBuilder)
    builder.vm.$emit('dirty', true)
    builder.vm.$emit('cancel')
    await w.vm.$nextTick()
    expect(dialog(w).exists()).toBe(true)
    expect(w.emitted('cancelEdit')).toBeUndefined()

    await w.get('[data-action="keep"]').trigger('click')
    expect(dialog(w).exists()).toBe(false)
    expect(w.emitted('cancelEdit')).toBeUndefined()
  })

  it('Escape in the dialog keeps the changes; "Discard changes" closes the builder', async () => {
    const w = editing()
    const builder = w.findComponent(SegmentBuilder)
    builder.vm.$emit('dirty', true)
    builder.vm.$emit('cancel')
    await w.vm.$nextTick()
    await dialog(w).trigger('keydown', { key: 'Escape' })
    expect(dialog(w).exists()).toBe(false)
    expect(w.emitted('cancelEdit')).toBeUndefined()

    builder.vm.$emit('cancel')
    await w.vm.$nextTick()
    await w.get('[data-action="discard"]').trigger('click')
    expect(w.emitted('cancelEdit')).toHaveLength(1)
    expect(dialog(w).exists()).toBe(false)
  })
})
