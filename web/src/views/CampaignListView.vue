<script setup lang="ts">
// Every campaign, newest first, with a way back to its composer or dashboard.
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { isAbortError, listCampaigns, toErrorBody } from '../api/client.ts'
import type { CampaignStatus, CampaignSummary, ErrorBody } from '../api/types.ts'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'

const campaigns = ref<CampaignSummary[] | null>(null)
const loading = ref(false)
const error = ref<ErrorBody | null>(null)
let ctrl: AbortController | null = null

async function load() {
  ctrl?.abort()
  const mine = new AbortController()
  ctrl = mine
  loading.value = true
  error.value = null
  try {
    campaigns.value = (await listCampaigns(mine.signal)).campaigns
  } catch (err) {
    if (!isAbortError(err)) error.value = toErrorBody(err)
  } finally {
    if (ctrl === mine) loading.value = false
  }
}

onMounted(load)
onBeforeUnmount(() => ctrl?.abort())

const date = new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' })
const fmtDate = (iso: string) => {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : date.format(d)
}
const STATUS_LABEL: Record<CampaignStatus, string> = {
  draft: 'Draft',
  ready: 'Ready to approve',
  sending: 'Sending',
  completed: 'Completed',
}

/** Sending and finished campaigns open on the dashboard; the rest on the composer. */
const isLive = (c: CampaignSummary) => c.status === 'sending' || c.status === 'completed'
const linkFor = (c: CampaignSummary) =>
  isLive(c)
    ? { name: 'campaign-dashboard', params: { id: c.id } }
    : { name: 'campaign', params: { id: c.id } }
const actionLabel = (c: CampaignSummary) =>
  c.status === 'sending' ? 'Live status' : c.status === 'completed' ? 'View results' : 'Continue editing'
const title = (c: CampaignSummary) => c.segment_name || 'No segment yet'
</script>

<template>
  <section class="stack">
    <div class="card-head">
      <h1>Campaigns</h1>
      <RouterLink to="/campaigns/new" class="btn btn-primary" :data-testid="TESTIDS.newCampaign">
        New campaign
      </RouterLink>
    </div>

    <p v-if="loading && campaigns === null" class="muted" role="status" data-role="loading">
      Loading campaigns…
    </p>
    <ErrorNotice
      v-else-if="error"
      :error="error"
      title="Could not load the campaigns"
      retry-label="Try again"
      @retry="load"
    />
    <p v-else-if="campaigns !== null && campaigns.length === 0" class="muted" data-role="empty">
      No campaigns yet. Write a brief and the first one is a few minutes away.
    </p>

    <ul v-if="campaigns && campaigns.length > 0" class="list" :data-testid="TESTIDS.campaignList">
      <li
        v-for="c in campaigns"
        :key="c.id"
        class="card item"
        :data-testid="TESTIDS.campaignRow"
        :data-status="c.status"
      >
        <div class="card-head">
          <RouterLink :to="linkFor(c)" class="name">{{ title(c) }}</RouterLink>
          <span class="pill" :class="c.status">{{ STATUS_LABEL[c.status] }}</span>
        </div>
        <p class="brief muted" :title="c.brief">{{ c.brief }}</p>
        <div class="card-head">
          <p class="muted small times">
            <span>Created <time :datetime="c.created_at">{{ fmtDate(c.created_at) }}</time></span>
            <span v-if="c.approved_at">
              Approved <time :datetime="c.approved_at">{{ fmtDate(c.approved_at) }}</time>
            </span>
            <span v-if="c.completed_at">
              Completed <time :datetime="c.completed_at">{{ fmtDate(c.completed_at) }}</time>
            </span>
          </p>
          <RouterLink :to="linkFor(c)" class="action" :aria-label="`${actionLabel(c)}: ${title(c)}`">
            {{ actionLabel(c) }}
          </RouterLink>
        </div>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: var(--space-3);
}
.item {
  gap: var(--space-2);
  padding: var(--space-4) var(--space-5);
}
.item p {
  margin: 0;
}
.name {
  font-weight: 600;
  color: var(--ink);
}
.brief {
  display: -webkit-box;
  -webkit-line-clamp: 2;
  line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.times {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-4);
}
.action {
  font-weight: 600;
  white-space: nowrap;
}
.small {
  font-size: 0.85rem;
}
.pill {
  font-size: 0.8rem;
  padding: 0 var(--space-2);
  border-radius: 999px;
  background: var(--accent-soft);
  color: var(--accent);
}
.pill.sending {
  background: var(--warn-soft);
  color: var(--warn);
}
.pill.completed {
  background: #e4f3e8;
  color: var(--ok);
}
.pill.draft {
  background: var(--page);
  color: var(--ink-soft);
}
.btn {
  text-decoration: none;
}
</style>
