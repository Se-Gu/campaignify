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
  { path: '/', name: 'campaigns', component: CampaignListView },
  // The list lives at "/"; people type "/campaigns" anyway.
  { path: '/campaigns', redirect: { name: 'campaigns' } },
  { path: '/campaigns/new', name: 'campaign-new', component: ComposerView },
  { path: '/campaigns/:id', name: 'campaign', component: ComposerView, props: true },
  {
    path: '/campaigns/:id/dashboard',
    name: 'campaign-dashboard',
    component: DashboardView,
    props: true,
  },
  { path: '/:rest(.*)*', name: 'not-found', component: NotFoundView },
]

// History is injectable so tests can use createMemoryHistory().
export function createAppRouter(history: RouterHistory = createWebHistory()) {
  return createRouter({ history, routes })
}
