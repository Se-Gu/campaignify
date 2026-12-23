import { describe, expect, it } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { createAppRouter } from './router.ts'
import CampaignListView from './views/CampaignListView.vue'
import ComposerView from './views/ComposerView.vue'
import DashboardView from './views/DashboardView.vue'
import NotFoundView from './views/NotFoundView.vue'

describe('router', () => {
  const router = createAppRouter(createMemoryHistory())

  it.each([
    ['/', 'campaigns', CampaignListView, {}],
    ['/campaigns/new', 'campaign-new', ComposerView, {}],
    ['/campaigns/c-123', 'campaign', ComposerView, { id: 'c-123' }],
    ['/campaigns/c-123/dashboard', 'campaign-dashboard', DashboardView, { id: 'c-123' }],
  ])('resolves %s', (path, name, component, params) => {
    const resolved = router.resolve(path)
    expect(resolved.name).toBe(name)
    expect(resolved.params).toEqual(params)
    expect(resolved.matched.at(-1)?.components?.default).toBe(component)
  })

  it('does not mistake "new" for a campaign id', () => {
    expect(router.resolve('/campaigns/new').name).toBe('campaign-new')
  })

  it.each(['/nope', '/campaigns/c-123/nope', '/campaigns/c-123/dashboard/extra'])(
    'shows the not-found view for the unknown path %s',
    (path) => {
      const resolved = router.resolve(path)
      expect(resolved.name).toBe('not-found')
      expect(resolved.matched.at(-1)?.components?.default).toBe(NotFoundView)
    },
  )

  it('puts the page in the document title', async () => {
    const r = createAppRouter(createMemoryHistory())
    await r.push('/campaigns/new')
    expect(document.title).toBe('New campaign · Campaign Composer')
    await r.push('/nowhere')
    expect(document.title).toBe('Page not found · Campaign Composer')
  })

  it('redirects /campaigns to the list', async () => {
    const r = createAppRouter(createMemoryHistory())
    await r.push('/campaigns')
    expect(r.currentRoute.value.name).toBe('campaigns')
    expect(r.currentRoute.value.path).toBe('/')
  })
})
