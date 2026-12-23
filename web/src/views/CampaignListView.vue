<script setup lang="ts">
// Every campaign, newest first, with a way back to its composer or dashboard.
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { isAbortError, listCampaigns, toErrorBody } from '../api/client.ts'
import type { CampaignSummary, ErrorBody } from '../api/types.ts'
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
const linkFor = (c: CampaignSummary) =>
  c.status === 'sending' || c.status === 'completed'
    ? { name: 'campaign-dashboard', params: { id: c.id } }
    : { name: 'campaign', params: { id: c.id } }
</script>

<template>
  <section class="stack">
    <div class="card-head">
      <h1>Campaigns</h1>
      <RouterLink to="/campaigns/new" class="btn btn-primary" :data-testid="TESTIDS.newCampaign">
        New campaign
      </RouterLink>
    </div>

    <p v-if="loading && campaigns === null" class="status" role="status">Loading campaigns…</p>
    <ErrorNotice
      v-else-if="error"
      :error="error"
      title="Could not load the campaigns"
      retry-label="Try again"
      @retry="load"
    />
    <p v-else-if="campaigns !== null && campaigns.length === 0" class="muted">
      No campaigns yet. Start with a brief.
    </p>

    <ul v-if="campaigns && campaigns.length > 0" class="list" :data-testid="TESTIDS.campaignList">
      <li v-for="c in campaigns" :key="c.id" class="card item" :data-testid="TESTIDS.campaignRow">
        <div class="card-head">
          <RouterLink :to="linkFor(c)" class="name">
            {{ c.segment_name || 'Untitled draft' }}
          </RouterLink>
          <span class="pill">{{ c.status }}</span>
        </div>
        <p class="brief muted">{{ c.brief }}</p>
        <p class="muted small">Created {{ fmtDate(c.created_at) }}</p>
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
  overflow: hidden;
  text-overflow: ellipsis;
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
.btn {
  text-decoration: none;
}
</style>
