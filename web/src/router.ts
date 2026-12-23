import {
  createRouter,
  createWebHistory,
  type RouteRecordRaw,
  type RouterHistory,
} from 'vue-router'
import CampaignListView from './views/CampaignListView.vue'
import ComposerView from './views/ComposerView.vue'
import DashboardView from './views/DashboardView.vue'
import NotFoundView from './views/NotFoundView.vue'

export const routes: RouteRecordRaw[] = [
  { path: '/', name: 'campaigns', component: CampaignListView, meta: { title: 'Campaigns' } },
  // The list lives at "/"; people type "/campaigns" anyway.
  { path: '/campaigns', redirect: { name: 'campaigns' } },
  // New campaigns start from the brief box on the home page.
  { path: '/campaigns/new', name: 'campaign-new', redirect: { name: 'campaigns' } },
  {
    path: '/campaigns/:id',
    name: 'campaign',
    component: ComposerView,
    props: true,
    meta: { title: 'Review campaign', wide: true },
  },
  {
    path: '/campaigns/:id/dashboard',
    name: 'campaign-dashboard',
    component: DashboardView,
    props: true,
    meta: { title: 'Delivery' },
  },
  { path: '/:rest(.*)*', name: 'not-found', component: NotFoundView, meta: { title: 'Page not found' } },
]

// History is injectable so tests can use createMemoryHistory().
export function createAppRouter(history: RouterHistory = createWebHistory()) {
  const router = createRouter({ history, routes })
  // The tab and screen readers announce where the user is.
  router.afterEach((to) => {
    const title = typeof to.meta.title === 'string' ? to.meta.title : null
    document.title = title === null ? 'Campaignify' : `${title} · Campaignify`
  })
  return router
}
