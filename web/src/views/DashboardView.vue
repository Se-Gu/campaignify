<script setup lang="ts">
// Live delivery status per channel, from the progress stream.
import { ArrowLeft } from '@lucide/vue'
import { computed, onBeforeUnmount, ref, toRef, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { getCampaign, isAbortError } from '../api/client.ts'
import ChannelCard from '../dashboard/ChannelCard.vue'
import { channelSummaries, describeReason, statusLabel } from '../dashboard/progress.ts'
import { useProgress } from '../dashboard/useProgress.ts'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'

const props = defineProps<{ id: string }>()
const { state, connection, error, retry } = useProgress(toRef(props, 'id'))

const snapshot = computed(() => state.value.snapshot)
const summaries = computed(() => channelSummaries(snapshot.value))
const completed = computed(() => snapshot.value?.status === 'completed')

// The campaign's name is context only: the page works without it.
const name = ref<string | null>(null)
let abort: AbortController | null = null
watch(
  () => props.id,
  (id) => {
    abort?.abort()
    abort = new AbortController()
    name.value = null
    getCampaign(id, abort.signal)
      .then((c) => (name.value = c.segment?.rule.segment_name || null))
      .catch((e: unknown) => {
        if (!isAbortError(e)) name.value = null
      })
  },
  { immediate: true },
)
onBeforeUnmount(() => abort?.abort())

const statusText = computed(() => {
  const snap = snapshot.value
  if (snap === null) return ''
  if (snap.status === 'completed') return 'Completed: every message is final'
  if (snap.status === 'sending') return 'Sending'
  return 'Not sent yet: approve the campaign to start sending'
})

const time = new Intl.DateTimeFormat('en', { timeStyle: 'medium' })
const fmtTime = (iso: string) => {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : time.format(d)
}
</script>

<template>
  <section class="page" :data-testid="TESTIDS.dashboard" :data-connection="connection">
    <RouterLink :to="{ name: 'campaign', params: { id } }" class="back">
      <ArrowLeft :size="16" :stroke-width="1.75" aria-hidden="true" />Back to the campaign
    </RouterLink>

    <header class="title">
      <h1>Delivery</h1>
      <p v-if="name" class="name">{{ name }}</p>
    </header>

    <ErrorNotice
      v-if="connection === 'failed'"
      :error="{
        code: 'internal',
        message: error ?? 'Lost the connection to the live status.',
      }"
      title="Live status unavailable"
      retry-label="Reconnect"
      @retry="retry"
    >
      <RouterLink to="/" class="btn">All campaigns</RouterLink>
    </ErrorNotice>

    <p v-else-if="connection === 'reconnecting'" class="notice notice-warn" role="status" data-role="reconnecting">
      Connection lost. Reconnecting; the figures below may be a few seconds behind.
    </p>

    <p v-else-if="snapshot === null" class="muted" role="status" data-role="loading">Connecting to live status…</p>

    <template v-if="snapshot">
      <p class="status-line" :data-testid="TESTIDS.dashboardStatus" :data-status="snapshot.status">
        <strong class="state" :data-state="snapshot.status" aria-live="polite">{{ statusText }}</strong>
        <span v-if="completed" class="muted">Final figures as of {{ fmtTime(snapshot.at) }}</span>
        <span v-else class="muted">Updated {{ fmtTime(snapshot.at) }}</span>
      </p>

      <div class="channels">
        <ChannelCard v-for="sum in summaries" :key="sum.channel" :summary="sum" :final="completed" />
      </div>
      <p class="muted legend">
        Retrying: a try failed and the next one is scheduled with the same idempotency key, or the provider asked us to
        slow down (429) and the whole channel waits out its Retry-After. Skipped: dropped before sending, for example
        because consent was withdrawn. At most 100 messages a second go out on each channel.
      </p>

      <section aria-labelledby="errors-heading" :data-testid="TESTIDS.dashboardErrors">
        <h2 id="errors-heading">Recent problems</h2>
        <p v-if="snapshot.recent_errors.length === 0" class="muted">None so far.</p>
        <table v-else class="errors">
          <thead>
            <tr>
              <th scope="col">Status</th>
              <th scope="col">Channel</th>
              <th scope="col">Reason</th>
              <th scope="col">HTTP</th>
              <th scope="col">Time</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(e, i) in snapshot.recent_errors" :key="`${e.message_id}-${e.status}-${i}`">
              <td>
                <span class="tag" :class="e.status">{{ statusLabel(e.status) }}</span>
              </td>
              <td>{{ e.channel === 'sms' ? 'SMS' : 'Email' }}</td>
              <td>{{ describeReason(e.error) }}</td>
              <td class="tabular muted">
                <template v-if="e.http_status !== null">HTTP {{ e.http_status }}</template>
              </td>
              <td>
                <time class="muted tabular" :datetime="e.at">{{ fmtTime(e.at) }}</time>
              </td>
            </tr>
          </tbody>
        </table>
      </section>
    </template>
  </section>
</template>

<style scoped>
.page {
  display: grid;
  gap: var(--space-5);
  padding-top: var(--space-6);
  padding-bottom: var(--space-7);
}
p {
  margin: 0;
}
.back {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  justify-self: start;
  color: var(--ink-soft);
  font-size: var(--text-sm);
  text-decoration: none;
}
.back:hover {
  color: var(--ink);
}
.title {
  display: grid;
  gap: var(--space-1);
}
h1 {
  margin: 0;
  font-size: var(--text-2xl);
  font-weight: 600;
  letter-spacing: -0.02em;
}
.name {
  color: var(--ink-soft);
  font-size: var(--text-md);
}
h2 {
  margin: 0 0 var(--space-3);
  font-size: var(--text-md);
  font-weight: 600;
}
.status-line {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-3);
  align-items: baseline;
}
.channels {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  border: 1px solid var(--line);
  border-radius: var(--radius);
  background: var(--surface);
}
.channels > :deep(.channel + .channel) {
  border-left: 1px solid var(--line);
}
.legend {
  font-size: var(--text-sm);
  margin-top: calc(-1 * var(--space-2));
}
.errors {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--text-sm);
}
.errors th {
  text-align: left;
  font-weight: 500;
  color: var(--ink-soft);
  padding: 0 var(--space-3) var(--space-2) 0;
  border-bottom: 1px solid var(--line);
}
.errors td {
  padding: var(--space-3) var(--space-3) var(--space-3) 0;
  border-bottom: 1px solid var(--line);
  vertical-align: baseline;
}
.tag {
  font-size: var(--text-xs);
  font-weight: 600;
  text-transform: capitalize;
  padding: 2px var(--space-2);
  border-radius: var(--radius-sm);
  background: var(--warn-soft);
  color: var(--warn);
}
.tag.failed {
  background: var(--danger-soft);
  color: var(--danger);
}
.tag.dropped {
  background: var(--surface-sunken);
  color: var(--ink-soft);
}
@media (max-width: 760px) {
  .channels {
    grid-template-columns: minmax(0, 1fr);
  }
  .channels > :deep(.channel + .channel) {
    border-left: 0;
    border-top: 1px solid var(--line);
  }
  .errors thead {
    display: none;
  }
  .errors tr {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-1) var(--space-3);
    padding: var(--space-3) 0;
    border-bottom: 1px solid var(--line);
  }
  .errors td {
    padding: 0;
    border: 0;
  }
}
</style>
