<script setup lang="ts">
// Home: the brief box for a new campaign, then every campaign, newest first.
import { ChevronRight, Search } from '@lucide/vue'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { isAbortError, listCampaigns, toErrorBody } from '../api/client.ts'
import type { CampaignStatus, CampaignSummary, ErrorBody } from '../api/types.ts'
import BriefForm from '../composer/BriefForm.vue'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'

const campaigns = ref<CampaignSummary[] | null>(null)
const loading = ref(false)
const error = ref<ErrorBody | null>(null)
const query = ref('')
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

const date = new Intl.DateTimeFormat('en', { dateStyle: 'medium' })
const time = new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' })
const fmt = (f: Intl.DateTimeFormat, iso: string) => {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : f.format(d)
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
/** When it was approved or finished: a tooltip, and read out after the status. */
const when = (c: CampaignSummary) =>
  c.completed_at
    ? `finished ${fmt(time, c.completed_at)}`
    : c.approved_at
      ? `approved ${fmt(time, c.approved_at)}`
      : ''
const title = (c: CampaignSummary) => c.segment_name || 'Untitled draft'

// The list is small (no paging in the API), so search filters what is loaded.
// Lenient matching: case and accents ignored, and the Turkish dotted and
// dotless i (İ I ı i) all the same, so "istanbul" finds "İstanbul" and
// "izmir" finds "Izmir".
const fold = (t: string) =>
  t.toLocaleLowerCase('tr').normalize('NFD').replace(/\p{M}/gu, '').replace(/ı/g, 'i')
const shown = computed(() => {
  const q = fold(query.value.trim())
  const all = campaigns.value ?? []
  return q === '' ? all : all.filter((c) => fold(`${c.segment_name} ${c.brief}`).includes(q))
})
const countLabel = computed(() => {
  const total = campaigns.value?.length ?? 0
  const n = shown.value.length
  const noun = (k: number) => (k === 1 ? 'campaign' : 'campaigns')
  return n === total ? `${total} ${noun(total)}` : `${n} of ${total} ${noun(total)}`
})
</script>

<template>
  <div class="home">
    <section class="new" aria-labelledby="new-heading">
      <h1 id="new-heading">New campaign</h1>
      <BriefForm />
    </section>

    <section class="list" aria-labelledby="list-heading">
      <div class="list-head">
        <h2 id="list-heading">Campaigns</h2>
        <div v-if="campaigns && campaigns.length > 0" class="search">
          <Search :size="18" aria-hidden="true" />
          <input v-model="query" type="search" aria-label="Search campaigns" placeholder="Search campaigns" />
        </div>
      </div>

      <p v-if="loading && campaigns === null" class="status" role="status" data-role="loading">
        Loading campaigns…
      </p>
      <ErrorNotice
        v-else-if="error"
        :error="error"
        title="Could not load the campaigns"
        retry-label="Try again"
        @retry="load"
      />
      <p v-else-if="campaigns !== null && campaigns.length === 0" class="empty muted" data-role="empty">
        No campaigns yet. Write a brief above, or start from an example.
      </p>

      <template v-if="campaigns && campaigns.length > 0">
        <table class="table">
          <thead>
            <tr>
              <th scope="col">Campaign</th>
              <th scope="col">Status</th>
              <th scope="col" class="created">Created</th>
              <th scope="col"><span class="sr-only">Open</span></th>
            </tr>
          </thead>
          <tbody :data-testid="TESTIDS.campaignList">
            <tr
              v-for="c in shown"
              :key="c.id"
              :data-testid="TESTIDS.campaignRow"
              :data-status="c.status"
            >
              <td class="name-cell">
                <RouterLink :to="linkFor(c)" class="name" :aria-label="`${title(c)}: ${actionLabel(c)}`">
                  {{ title(c) }}
                </RouterLink>
                <span class="brief muted" :title="c.brief">{{ c.brief }}</span>
              </td>
              <td :title="when(c)">
                <span class="state" :data-state="c.status">{{ STATUS_LABEL[c.status] }}</span>
                <span v-if="when(c)" class="sr-only">, {{ when(c) }}</span>
              </td>
              <td class="created muted tabular">
                <time :datetime="c.created_at" :title="fmt(time, c.created_at)">{{ fmt(date, c.created_at) }}</time>
              </td>
              <td class="go" aria-hidden="true">
                <ChevronRight :size="18" />
              </td>
            </tr>
          </tbody>
        </table>
        <p v-if="shown.length === 0" class="empty muted">No campaign matches “{{ query.trim() }}”.</p>
        <p class="count muted" aria-live="polite">{{ countLabel }}</p>
      </template>
    </section>
  </div>
</template>

<style scoped>
.home {
  display: grid;
  gap: var(--space-7);
}
.new {
  display: grid;
  gap: var(--space-5);
}
.list {
  display: grid;
  gap: var(--space-4);
}
.list-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-4);
}
.list-head h2 {
  font-size: var(--text-2xl);
  font-weight: 700;
}
.search {
  position: relative;
  width: min(320px, 100%);
}
.search svg {
  position: absolute;
  left: var(--space-3);
  top: 50%;
  transform: translateY(-50%);
  color: var(--ink-soft);
  pointer-events: none;
}
.search input {
  height: var(--control-height);
  padding-left: calc(var(--space-3) + 18px + var(--space-2));
}

.table {
  width: 100%;
  border-collapse: collapse;
  table-layout: fixed;
}
th {
  text-align: left;
  font-weight: 400;
  font-size: var(--text-base);
  color: var(--ink-soft);
  padding: 0 var(--space-3) var(--space-3);
  border-bottom: 1px solid var(--line);
}
th:first-child,
td:first-child {
  padding-left: 0;
}
th:nth-child(2) {
  width: 210px;
}
th:nth-child(3) {
  width: 140px;
}
th:nth-child(4) {
  width: 32px;
}
td {
  padding: var(--space-3);
  border-bottom: 1px solid var(--line);
  vertical-align: middle;
}
tbody tr {
  position: relative;
}
tbody tr:hover {
  background: var(--surface-sunken);
}
.name-cell {
  min-width: 0;
}
.name {
  display: block;
  font-size: var(--text-md);
  font-weight: 650;
  letter-spacing: -0.01em;
  color: var(--ink);
  text-decoration: none;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
/* The whole row opens the campaign; the name is the one real link. */
.name::after {
  content: '';
  position: absolute;
  inset: 0;
}
tbody tr:hover .name {
  text-decoration: underline;
}
.brief {
  display: block;
  font-size: var(--text-sm);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.go {
  color: var(--ink-soft);
  padding-right: 0;
  text-align: right;
}
.count {
  margin: 0;
  font-size: var(--text-sm);
}
.empty {
  margin: 0;
  padding: var(--space-5) 0;
}

/* Phones: each row stacks, name and brief on top, status and date below. */
@media (max-width: 640px) {
  .search {
    width: 100%;
  }
  thead {
    display: none;
  }
  .table,
  tbody {
    display: block;
  }
  tbody tr {
    display: grid;
    grid-template-columns: 1fr auto;
    align-items: center;
    border-bottom: 1px solid var(--line);
    padding: var(--space-3) 0;
  }
  td {
    border: 0;
    padding: 0;
  }
  .name-cell {
    grid-column: 1 / -1;
    margin-bottom: var(--space-2);
  }
  .go {
    display: none;
  }
}
</style>
