// The brief box on the home page, with the real store and client over a fake
// `fetch` that answers from the frozen fixtures.

import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, type Router } from 'vue-router'
import { readFixture } from '../__tests__/fixtures.ts'
import type { CampaignResponse, ErrorResponse } from '../api/types.ts'
import { createAppRouter } from '../router.ts'
import { TESTIDS } from '../testids.ts'
import BriefForm from './BriefForm.vue'
import { EXAMPLES } from './examples.ts'
import { useComposer } from './store.ts'

enableAutoUnmount(afterEach)

const draft = readFixture<CampaignResponse>('campaign-draft.json')
const invalid = readFixture<ErrorResponse>('error-invalid-request.json')

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

afterEach(() => {
  useComposer().reset()
  vi.unstubAllGlobals()
})

/** Create answers `create`; anything after it (segment generation) never settles. */
function stubFetch(create: () => Response) {
  const fn = vi.fn(async (url: string, init?: RequestInit) => {
    if (url === '/api/campaigns' && init?.method === 'POST') return create()
    return new Promise<Response>(() => {})
  })
  vi.stubGlobal('fetch', fn)
  return fn
}

async function mountForm(): Promise<{ w: VueWrapper; router: Router }> {
  const router = createAppRouter(createMemoryHistory())
  await router.push('/')
  await router.isReady()
  const w = mount(BriefForm, { global: { plugins: [router] }, attachTo: document.body })
  return { w, router }
}

const sel = (id: string) => `[data-testid="${id}"]`
const creates = (fetch: ReturnType<typeof stubFetch>) =>
  fetch.mock.calls.filter(([url, init]) => url === '/api/campaigns' && init?.method === 'POST')

describe('BriefForm', () => {
  it('is disabled until there is a brief, and over the limit', async () => {
    stubFetch(() => json(draft, 201))
    const { w } = await mountForm()
    const submit = w.get(sel(TESTIDS.briefSubmit))
    expect(submit.attributes('disabled')).toBeDefined()

    await w.get(sel(TESTIDS.briefInput)).setValue('   ')
    expect(submit.attributes('disabled')).toBeDefined()

    await w.get(sel(TESTIDS.briefInput)).setValue('a'.repeat(2001))
    expect(submit.attributes('disabled')).toBeDefined()
    expect(w.get('#brief-count').text()).toBe('2001 / 2000')
    expect(w.get(sel(TESTIDS.briefInput)).attributes('aria-invalid')).toBe('true')

    await w.get(sel(TESTIDS.briefInput)).setValue('Everyone in Ankara')
    expect(submit.attributes('disabled')).toBeUndefined()
  })

  it('counts characters as code points, so Turkish letters and emoji count once', async () => {
    stubFetch(() => json(draft, 201))
    const { w } = await mountForm()
    await w.get(sel(TESTIDS.briefInput)).setValue('İ'.repeat(1990) + '🎉'.repeat(10))
    expect(w.get('#brief-count').text()).toBe('2000 / 2000')
    expect(w.get(sel(TESTIDS.briefSubmit)).attributes('disabled')).toBeUndefined()
  })

  it('an example fills the brief, which stays editable', async () => {
    stubFetch(() => json(draft, 201))
    const { w } = await mountForm()
    const select = w.get('select')
    await select.setValue('2')
    const input = w.get(sel(TESTIDS.briefInput)).element as HTMLTextAreaElement
    expect(input.value).toBe(EXAMPLES[2].brief)
    // The picker resets, so the same example can be picked again.
    expect((select.element as HTMLSelectElement).value).toBe('')
    expect(document.activeElement).toBe(input)
  })

  it('submits the trimmed brief once and moves to the new campaign', async () => {
    const fetch = stubFetch(() => json(draft, 201))
    const { w, router } = await mountForm()
    await w.get(sel(TESTIDS.briefInput)).setValue('  Everyone in Ankara  ')
    await w.get('form').trigger('submit')
    await w.get('form').trigger('submit') // a double submit sends nothing more
    await flushPromises()

    expect(creates(fetch)).toHaveLength(1)
    expect(JSON.parse(String(creates(fetch)[0]?.[1]?.body))).toEqual({ brief: 'Everyone in Ankara' })
    expect(router.currentRoute.value.name).toBe('campaign')
    expect(router.currentRoute.value.params).toEqual({ id: draft.id })
  })

  it('Cmd or Ctrl+Enter submits; Enter alone is a new line', async () => {
    const fetch = stubFetch(() => json(draft, 201))
    const { w } = await mountForm()
    const input = w.get(sel(TESTIDS.briefInput))
    await input.setValue('Everyone in Ankara')
    await input.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(creates(fetch)).toHaveLength(0)

    await input.trigger('keydown', { key: 'Enter', ctrlKey: true })
    await flushPromises()
    expect(creates(fetch)).toHaveLength(1)
  })

  it('shows a failed create with a retry, and stays on the page with the brief kept', async () => {
    const fetch = stubFetch(() => json(invalid, 400))
    const { w, router } = await mountForm()
    await w.get(sel(TESTIDS.briefInput)).setValue('Everyone in Ankara')
    await w.get('form').trigger('submit')
    await flushPromises()

    expect(w.get('[role="alert"]').text()).toContain('Could not create the campaign')
    expect(router.currentRoute.value.name).toBe('campaigns')
    expect((w.get(sel(TESTIDS.briefInput)).element as HTMLTextAreaElement).value).toBe('Everyone in Ankara')

    const retry = w.findAll('button').find((b) => b.text() === 'Try again')
    await retry?.trigger('click')
    await flushPromises()
    expect(creates(fetch)).toHaveLength(2)
  })
})
