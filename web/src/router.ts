import {
  createRouter,
  createWebHistory,
  type RouteRecordRaw,
  type RouterHistory,
} from 'vue-router'
import CampaignListView from './views/CampaignListView.vue'
import ComposerView from './views/ComposerView.vue'
import DashboardView from './views/DashboardView.vue'

export const routes: RouteRecordRaw[] = [
  { path: '/', name: 'campaigns', component: CampaignListView },
  { path: '/campaigns/new', name: 'campaign-new', component: ComposerView },
  { path: '/campaigns/:id', name: 'campaign', component: ComposerView, props: true },
  {
    path: '/campaigns/:id/dashboard',
    name: 'campaign-dashboard',
    component: DashboardView,
    props: true,
  },
]

// History is injectable so tests can use createMemoryHistory().
export function createAppRouter(history: RouterHistory = createWebHistory()) {
  return createRouter({ history, routes })
}
