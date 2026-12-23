import { describe, expect, it } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { createAppRouter } from './router.ts'
import CampaignListView from './views/CampaignListView.vue'
import ComposerView from './views/ComposerView.vue'
import DashboardView from './views/DashboardView.vue'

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

  it('matches nothing for an unknown path', () => {
    expect(router.resolve('/nope').matched).toHaveLength(0)
  })
})
