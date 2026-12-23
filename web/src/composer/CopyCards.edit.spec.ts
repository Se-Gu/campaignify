// Editing, saving and the stale-copy banner of the copy cards. Mounted in
// jsdom: these are interactions, unlike the render-only streaming spec.

import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { errorFixture, readFixture } from '../__tests__/fixtures.ts'
import type { CampaignResponse, Content, ErrorBody } from '../api/types.ts'
import { TESTIDS } from '../testids.ts'
import CopyCards from './CopyCards.vue'
import { initialContentState } from './contentStream.ts'

const ready = readFixture<CampaignResponse>('campaign-ready.json')
const stale = readFixture<CampaignResponse>('campaign-stale.json')

function mountCards(c: CampaignResponse, extra: Record<string, unknown> = {}) {
  return mount(CopyCards, {
    props: {
      content: c.content,
      stream: null,
      streaming: false,
      error: null,
      copyStale: c.copy_stale,
      hasSegment: c.segment !== null,
      editable: true,
      placeholderLengths: c.segment?.placeholder_lengths ?? null,
      ...extra,
    },
  })
}

const sel = (id: string) => `[data-testid="${id}"]`

describe('stale-copy detection', () => {
  it('the fixtures disagree on copy_stale, as the test needs', () => {
    expect(ready.copy_stale).toBe(false)
    expect(stale.copy_stale).toBe(true)
    expect(stale.content).not.toBeNull()
  })

  it('shows the banner for a stale campaign and offers regenerate inside it', async () => {
    const w = mountCards(stale)
    const banner = w.find(sel(TESTIDS.copyStaleBanner))
    expect(banner.exists()).toBe(true)
    // one regenerate button, and it is the banner's
    const regen = w.findAll(sel(TESTIDS.copyRegenerate))
    expect(regen).toHaveLength(1)
    expect(banner.find(sel(TESTIDS.copyRegenerate)).exists()).toBe(true)
    await regen[0]!.trigger('click')
    expect(w.emitted('generate')).toHaveLength(1)
  })

  it('shows no banner for fresh copy, and keeps the regenerate button in the header', () => {
    const w = mountCards(ready)
    expect(w.find(sel(TESTIDS.copyStaleBanner)).exists()).toBe(false)
    expect(w.findAll(sel(TESTIDS.copyRegenerate))).toHaveLength(1)
  })

  it('hides the banner while a new copy streams (it is about to be replaced)', () => {
    const w = mountCards(stale, { streaming: true, stream: initialContentState() })
    expect(w.find(sel(TESTIDS.copyStaleBanner)).exists()).toBe(false)
  })

  it('shows the banner but no regenerate once the campaign is not editable', () => {
    const w = mountCards(stale, { editable: false })
    expect(w.find(sel(TESTIDS.copyStaleBanner)).exists()).toBe(true)
    expect(w.find(sel(TESTIDS.copyRegenerate)).exists()).toBe(false)
  })
})

describe('editing the copy', () => {
  it('is read-only when the campaign is not editable, and while streaming', () => {
    expect(mountCards(ready, { editable: false }).find(sel(TESTIDS.copySms)).attributes('readonly')).toBeDefined()
    expect(mountCards(ready, { editable: false }).find(sel(TESTIDS.copySave)).exists()).toBe(false)
    const streaming = mountCards(ready, { streaming: true, stream: initialContentState() })
    expect(streaming.find(sel(TESTIDS.copySms)).attributes('readonly')).toBeDefined()
    expect(streaming.find(sel(TESTIDS.copySave)).exists()).toBe(false)
  })

  it('is editable otherwise, with save disabled until something changed', async () => {
    const w = mountCards(ready)
    expect(w.find(sel(TESTIDS.copySms)).attributes('readonly')).toBeUndefined()
    expect(w.find(sel(TESTIDS.copySave)).attributes('disabled')).toBeDefined()

    await w.find(sel(TESTIDS.copySms)).setValue('Hi {{first_name}}, a new offer')
    expect(w.find(sel(TESTIDS.copySave)).attributes('disabled')).toBeUndefined()
    expect(w.emitted('dirty')?.at(-1)).toEqual([true])
    expect(w.emitted('edit')).toBeDefined()
  })

  it('updates the live counter from the draft, using the audience lengths', async () => {
    const w = mountCards(ready, { placeholderLengths: { first_name: 25 } })
    await w.find(sel(TESTIDS.copySms)).setValue('{{first_name}}')
    expect(w.find(sel(TESTIDS.copySmsCounter)).text().replace(/\s+/g, ' ')).toBe('25 / 160 · as written 14')
  })

  it('saves the whole edited copy, changing only the edited field', async () => {
    const w = mountCards(ready)
    await w.find(sel(TESTIDS.copySubject)).setValue('A new subject')
    await w.find(sel(TESTIDS.copySave)).trigger('click')
    const saved = w.emitted('save')
    expect(saved).toHaveLength(1)
    expect(saved![0]![0]).toEqual({ ...ready.content!, email_subject: 'A new subject' } satisfies Content)
  })

  it('going back to the saved text is not a change', async () => {
    const w = mountCards(ready)
    await w.find(sel(TESTIDS.copySms)).setValue('something else')
    await w.find(sel(TESTIDS.copySms)).setValue(ready.content!.sms)
    expect(w.find(sel(TESTIDS.copySave)).attributes('disabled')).toBeDefined()
    expect(w.emitted('dirty')?.at(-1)).toEqual([false])
  })

  it('discarding restores the saved copy', async () => {
    const w = mountCards(ready)
    await w.find(sel(TESTIDS.copySms)).setValue('typing')
    await w.findAll('button').find((b) => b.text() === 'Discard changes')!.trigger('click')
    expect((w.find(sel(TESTIDS.copySms)).element as HTMLTextAreaElement).value).toBe(ready.content!.sms)
    expect(w.emitted('dirty')?.at(-1)).toEqual([false])
  })

  it('drops the draft when the saved copy changes (a save succeeded)', async () => {
    const w = mountCards(ready)
    await w.find(sel(TESTIDS.copySms)).setValue('typing')
    const saved = { ...ready.content!, sms: 'typing' }
    await w.setProps({ content: saved })
    expect((w.find(sel(TESTIDS.copySms)).element as HTMLTextAreaElement).value).toBe('typing')
    expect(w.find(sel(TESTIDS.copySave)).attributes('disabled')).toBeDefined()
  })
})

describe('a save that gets 422', () => {
  const error: ErrorBody = errorFixture('error-validation-content.json')

  it('shows each field error under its own field', () => {
    const w = mountCards(ready, { saveError: error })
    expect(error.fields).toHaveLength(2)
    expect(w.find('[data-field-error="sms"]').text()).toBe(error.fields![0]!.message)
    expect(w.find('[data-field-error="email_subject"]').text()).toBe(error.fields![1]!.message)
    expect(w.find('[data-field-error="email_body"]').exists()).toBe(false)
    expect(w.find(sel(TESTIDS.copySms)).attributes('aria-invalid')).toBe('true')
    expect(w.find(sel(TESTIDS.copySubject)).attributes('aria-invalid')).toBe('true')
    expect(w.find(sel(TESTIDS.copyBody)).attributes('aria-invalid')).toBe('false')
  })

  it('keeps the marketer’s text in place so it can be fixed', async () => {
    const w = mountCards(ready)
    await w.find(sel(TESTIDS.copySms)).setValue('x'.repeat(172))
    await w.setProps({ saveError: error })
    expect((w.find(sel(TESTIDS.copySms)).element as HTMLTextAreaElement).value).toBe('x'.repeat(172))
  })

  it('shows an error without field detail (not_editable) as a notice instead', () => {
    const w = mountCards(ready, { saveError: errorFixture('error-not-editable.json') })
    expect(w.text()).toContain('the campaign was approved and can no longer change')
    expect(w.find('[data-field-error]').exists()).toBe(false)
  })
})
