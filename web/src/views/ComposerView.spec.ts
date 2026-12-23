// The composer's edit-and-approve flow, with the real view, store, cards and
// client over a fake `fetch` that answers from the frozen API fixtures. It
// proves what the user can do and what the browser actually sends.

import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { readFixture, segmentSchemaFixture } from '../__tests__/fixtures.ts'
import type {
  ApproveResponse,
  CampaignResponse,
  ErrorResponse,
  PreviewResponse,
} from '../api/types.ts'
import SegmentBuilder from '../components/segment-builder/SegmentBuilder.vue'
import { useComposer } from '../composer/store.ts'
import { createAppRouter } from '../router.ts'
import { TESTIDS } from '../testids.ts'
import ComposerView from './ComposerView.vue'

const ready = readFixture<CampaignResponse>('campaign-ready.json')
const stale = readFixture<CampaignResponse>('campaign-stale.json')
const approved = readFixture<ApproveResponse>('approve.json')
const preview = readFixture<PreviewResponse>('preview.json')
const conflict = readFixture<ErrorResponse>('error-version-conflict.json')
const invalidSegment = readFixture<ErrorResponse>('error-validation-segment.json')
const invalidContent = readFixture<ErrorResponse>('error-validation-content.json')

interface Call {
  method: string
  path: string
  body: unknown
}
type Reply = Response | Promise<Response>
type Handler = (call: Call) => Reply | undefined

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

function deferred<T>() {
  let resolve!: (v: T) => void
  const promise = new Promise<T>((r) => (resolve = r))
  return { promise, resolve }
}

/** Installs a fake fetch: `handler` first, then the happy-path fixtures. Returns the calls made. */
function installFetch(handler: Handler = () => undefined): Call[] {
  const calls: Call[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit = {}) => {
      const call: Call = {
        method: init.method ?? 'GET',
        path: url,
        body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined,
      }
      calls.push(call)
      const reply = handler(call)
      if (reply !== undefined) return reply
      if (call.path === '/api/segment-schema') return json(segmentSchemaFixture())
      if (call.method === 'GET' && call.path.includes('/preview')) return json(preview)
      if (call.method === 'GET' && call.path.startsWith('/api/campaigns/')) return json(ready)
      return json({ error: { code: 'internal', message: `unexpected ${call.method} ${call.path}` } }, 500)
    }),
  )
  return calls
}

const count = (calls: Call[], method: string, pathPart: string) =>
  calls.filter((c) => c.method === method && c.path.includes(pathPart)).length

const sel = (id: string) => `[data-testid="${id}"]`

async function mountComposer(): Promise<{ w: VueWrapper; router: ReturnType<typeof createAppRouter> }> {
  const router = createAppRouter(createMemoryHistory())
  await router.push(`/campaigns/${ready.id}`)
  await router.isReady()
  const w = mount(ComposerView, { props: { id: ready.id }, global: { plugins: [router] } })
  await flushPromises()
  return { w, router }
}

// Every mounted view watches the shared store; unmount them so one test's
// view does not react to the next test's campaign.
enableAutoUnmount(afterEach)

beforeEach(() => useComposer().reset())
afterEach(() => {
  useComposer().reset()
  vi.unstubAllGlobals()
})

describe('approve', () => {
  it('a double click sends one request, for the version on the button', async () => {
    const reply = deferred<Response>()
    const calls = installFetch((c) => (c.method === 'POST' && c.path.endsWith('/approve') ? reply.promise : undefined))
    const { w, router } = await mountComposer()

    const button = w.find(sel(TESTIDS.approveButton))
    expect(button.text()).toBe(`Approve version ${ready.version} and send`)
    // Two clicks in the same tick, before Vue has re-rendered the button as disabled.
    const el = button.element as HTMLButtonElement
    el.click()
    el.click()
    await w.vm.$nextTick()
    expect(button.attributes('disabled')).toBeDefined()
    el.click() // and one more after it is disabled

    expect(count(calls, 'POST', '/approve')).toBe(1)
    expect(calls.find((c) => c.path.endsWith('/approve'))!.body).toEqual({ version: ready.version })

    reply.resolve(json(approved))
    await flushPromises()
    expect(count(calls, 'POST', '/approve')).toBe(1)
    expect(router.currentRoute.value.name).toBe('campaign-dashboard')
  })

  it('a version conflict reloads the campaign and explains what changed; nothing is sent', async () => {
    let gets = 0
    let approvals = 0
    const calls = installFetch((c) => {
      if (c.method === 'GET' && /\/api\/campaigns\/[^/]+$/.test(c.path)) return json(++gets === 1 ? ready : stale)
      if (c.method === 'POST' && c.path.endsWith('/approve')) {
        approvals++
        return approvals === 1 ? json(conflict, 409) : json(approved)
      }
      return undefined
    })
    const { w, router } = await mountComposer()
    expect(w.find(sel(TESTIDS.copyStaleBanner)).exists()).toBe(false)

    await w.find(sel(TESTIDS.approveButton)).trigger('click')
    await flushPromises()

    expect(calls.find((c) => c.path.endsWith('/approve'))!.body).toEqual({ version: ready.version })
    expect(gets).toBe(2) // the campaign was reloaded
    const err = w.find(sel(TESTIDS.approveError))
    expect(err.exists()).toBe(true)
    const text = err.text().replace(/\s+/g, ' ')
    expect(text).toContain(`You approved version ${ready.version}, but the campaign is now at version ${stale.version}`)
    expect(text).toContain('Nothing was sent')
    expect(text).toContain('The audience rule changed')
    expect(text).toContain('The copy was written for an earlier audience.')
    // The page now shows the version it will approve next, and the stale banner.
    expect(w.find(sel(TESTIDS.approveButton)).text()).toBe(`Approve version ${stale.version} and send`)
    expect(w.find(sel(TESTIDS.copyStaleBanner)).exists()).toBe(true)
    expect(router.currentRoute.value.name).toBe('campaign')

    // Approving again sends the new version, and the error is gone.
    await w.find(sel(TESTIDS.approveButton)).trigger('click')
    await flushPromises()
    const posts = calls.filter((c) => c.path.endsWith('/approve'))
    expect(posts.map((c) => c.body)).toEqual([{ version: ready.version }, { version: stale.version }])
    expect(router.currentRoute.value.name).toBe('campaign-dashboard')
  })

  it('any other error is shown in approve-error with a retry, and no reload', async () => {
    const calls = installFetch((c) =>
      c.method === 'POST' && c.path.endsWith('/approve')
        ? json({ error: { code: 'not_ready', message: 'the campaign has no valid copy' } }, 409)
        : undefined,
    )
    const { w } = await mountComposer()
    await w.find(sel(TESTIDS.approveButton)).trigger('click')
    await flushPromises()

    const err = w.find(sel(TESTIDS.approveError))
    expect(err.text()).toContain('the campaign has no valid copy')
    expect(err.text()).toContain('Try again')
    expect(err.find('[data-conflict]').exists()).toBe(false)
    expect(count(calls, 'GET', `/api/campaigns/${ready.id}`) - count(calls, 'GET', '/preview')).toBe(1)
    expect(w.find(sel(TESTIDS.approveButton)).attributes('disabled')).toBeUndefined()
  })

  it('is blocked while there are unsaved copy edits', async () => {
    installFetch()
    const { w } = await mountComposer()
    await w.find(sel(TESTIDS.copySms)).setValue('unsaved')
    expect(w.find(sel(TESTIDS.approveButton)).attributes('disabled')).toBeDefined()
    expect(w.text()).toContain('Save or discard your changes first')
  })
})

describe('writing new copy over unsaved edits', () => {
  it('asks in the page; keeping the edits sends nothing and leaves the text alone', async () => {
    const calls = installFetch()
    const { w } = await mountComposer()
    await w.find(sel(TESTIDS.copySms)).setValue('my own words')
    await w.find(sel(TESTIDS.copyRegenerate)).trigger('click')

    expect(w.find('[role="alertdialog"]').exists()).toBe(true)
    await w.get('[data-action="keep"]').trigger('click')
    await flushPromises()
    expect(w.find('[role="alertdialog"]').exists()).toBe(false)
    expect(count(calls, 'POST', '/content')).toBe(0)
    expect((w.get(sel(TESTIDS.copySms)).element as HTMLTextAreaElement).value).toBe('my own words')
  })

  it('without unsaved edits there is no question', async () => {
    installFetch()
    const { w } = await mountComposer()
    await w.find(sel(TESTIDS.copyRegenerate)).trigger('click')
    expect(w.find('[role="alertdialog"]').exists()).toBe(false)
  })
})

describe('the group builder', () => {
  const rule = ready.segment!.rule

  async function openBuilder(w: VueWrapper) {
    await w.find('[data-action="edit-segment"]').trigger('click')
    await flushPromises()
    return w.findComponent(SegmentBuilder)
  }

  it('is opened by Edit with the schema and the current rule', async () => {
    installFetch()
    const { w } = await mountComposer()
    expect(w.findComponent(SegmentBuilder).exists()).toBe(false)
    const builder = await openBuilder(w)
    expect(builder.exists()).toBe(true)
    expect(builder.props('rule')).toEqual(rule)
    expect(builder.props('schema')).toEqual(segmentSchemaFixture())
    expect(builder.props('saving')).toBeFalsy()
    expect(builder.props('disabled')).toBe(false)
  })

  it('save sends one PUT, sets saving meanwhile, and passes the 422 field errors back as errors', async () => {
    const reply = deferred<Response>()
    const calls = installFetch((c) => (c.method === 'PUT' && c.path.endsWith('/segment') ? reply.promise : undefined))
    const { w } = await mountComposer()
    const builder = await openBuilder(w)

    builder.vm.$emit('save', rule)
    await w.vm.$nextTick()
    expect(count(calls, 'PUT', '/segment')).toBe(1)
    expect(calls.find((c) => c.method === 'PUT')!.body).toEqual(rule)
    expect(builder.props('saving')).toBe(true)

    reply.resolve(json(invalidSegment, 422))
    await flushPromises()
    expect(builder.props('saving')).toBe(false)
    expect(builder.props('errors')).toEqual(invalidSegment.error.fields)
    expect(w.findComponent(SegmentBuilder).exists()).toBe(true) // stays open to fix
    expect(count(calls, 'PUT', '/segment')).toBe(1)
  })

  it('a successful save replaces the campaign, closes the builder and flags the copy as stale', async () => {
    const calls = installFetch((c) =>
      c.method === 'PUT' && c.path.endsWith('/segment') ? json(stale) : undefined,
    )
    const { w } = await mountComposer()
    const builder = await openBuilder(w)
    builder.vm.$emit('save', rule)
    await flushPromises()

    expect(w.findComponent(SegmentBuilder).exists()).toBe(false)
    expect(w.find(sel(TESTIDS.copyStaleBanner)).exists()).toBe(true)
    expect(w.find(sel(TESTIDS.segmentRuleText)).text()).toBe(stale.segment!.rule_text)
    // the new version changes the preview too
    expect(count(calls, 'GET', '/preview')).toBe(2)
  })

  it('cancel closes it without a request', async () => {
    const calls = installFetch()
    const { w } = await mountComposer()
    const builder = await openBuilder(w)
    builder.vm.$emit('cancel')
    await flushPromises()
    expect(w.findComponent(SegmentBuilder).exists()).toBe(false)
    expect(count(calls, 'PUT', '/segment')).toBe(0)
  })

  it('a dirty builder blocks approval until it is closed or saved', async () => {
    installFetch()
    const { w } = await mountComposer()
    const builder = await openBuilder(w)
    builder.vm.$emit('dirty', true)
    await flushPromises()
    expect(w.find(sel(TESTIDS.approveButton)).attributes('disabled')).toBeDefined()
    builder.vm.$emit('dirty', false)
    await flushPromises()
    expect(w.find(sel(TESTIDS.approveButton)).attributes('disabled')).toBeUndefined()
  })
})

describe('copy editing', () => {
  it('a save that gets 422 shows the field errors, keeps the text and sends one PUT', async () => {
    const calls = installFetch((c) =>
      c.method === 'PUT' && c.path.endsWith('/content') ? json(invalidContent, 422) : undefined,
    )
    const { w } = await mountComposer()
    const edited = 'x'.repeat(172)
    await w.find(sel(TESTIDS.copySms)).setValue(edited)
    await w.find(sel(TESTIDS.copySave)).trigger('click')
    await flushPromises()

    expect(count(calls, 'PUT', '/content')).toBe(1)
    expect(calls.find((c) => c.method === 'PUT')!.body).toEqual({ ...ready.content, sms: edited })
    expect(w.find('[data-field-error="sms"]').text()).toBe(invalidContent.error.fields![0]!.message)
    expect(w.find('[data-field-error="email_subject"]').text()).toBe(invalidContent.error.fields![1]!.message)
    expect((w.find(sel(TESTIDS.copySms)).element as HTMLTextAreaElement).value).toBe(edited)

    // typing again clears the old errors: they were about the old text
    await w.find(sel(TESTIDS.copySms)).setValue(edited.slice(0, 100))
    expect(w.find('[data-field-error]').exists()).toBe(false)
  })

  it('a successful save replaces the campaign and refreshes the preview', async () => {
    const savedCopy = { ...ready.content!, sms: 'Short and valid' }
    const calls = installFetch((c) =>
      c.method === 'PUT' && c.path.endsWith('/content')
        ? json({ ...ready, version: ready.version + 1, content: savedCopy })
        : undefined,
    )
    const { w } = await mountComposer()
    expect(count(calls, 'GET', '/preview')).toBe(1)
    await w.find(sel(TESTIDS.copySms)).setValue('Short and valid')
    await w.find(sel(TESTIDS.copySave)).trigger('click')
    await flushPromises()

    expect(w.find(sel(TESTIDS.approveButton)).text()).toBe(`Approve version ${ready.version + 1} and send`)
    expect((w.find(sel(TESTIDS.copySms)).element as HTMLTextAreaElement).value).toBe('Short and valid')
    expect(w.find(sel(TESTIDS.copySave)).attributes('disabled')).toBeDefined()
    expect(count(calls, 'GET', '/preview')).toBe(2)
  })
})

describe('preview', () => {
  it('renders the samples the server returned, with SMS encoding and parts, and null channels as not reachable', async () => {
    const calls = installFetch()
    const { w } = await mountComposer()
    const panel = w.find(sel(TESTIDS.previewPanel))
    expect(panel.exists()).toBe(true)
    expect(calls.find((c) => c.path.includes('/preview'))!.path).toContain('n=3')

    const samples = panel.findAll(sel(TESTIDS.previewSample))
    expect(samples).toHaveLength(preview.samples.length)
    const first = samples[0]!.text().replace(/\s+/g, ' ')
    expect(first).toContain(preview.samples[0]!.name)
    expect(first).toContain(preview.samples[0]!.sms!.text)
    expect(first).toContain('UCS-2 · 2 parts')
    expect(samples[1]!.text()).toContain('Not reachable by email')
    expect(samples[2]!.text()).toContain('Not reachable by SMS')
  })

  it('shows a loading state, then an error with a retry that refetches', async () => {
    const reply = deferred<Response>()
    let previews = 0
    const calls = installFetch((c) => {
      if (c.method === 'GET' && c.path.includes('/preview')) {
        previews++
        return previews === 1 ? reply.promise : undefined
      }
      return undefined
    })
    const { w } = await mountComposer()
    expect(w.find(sel(TESTIDS.previewPanel)).text()).toContain('Rendering the preview…')

    reply.resolve(json({ error: { code: 'internal', message: 'preview failed' } }, 500))
    await flushPromises()
    const panel = w.find(sel(TESTIDS.previewPanel))
    expect(panel.text()).toContain('preview failed')
    await panel.findAll('button').find((b) => b.text() === 'Try again')!.trigger('click')
    await flushPromises()
    expect(count(calls, 'GET', '/preview')).toBe(2)
    expect(w.findAll(sel(TESTIDS.previewSample))).toHaveLength(preview.samples.length)
  })
})
