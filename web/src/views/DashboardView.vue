<script setup lang="ts">
// Live delivery status per channel, from the progress stream.
import { computed, toRef } from 'vue'
import { RouterLink } from 'vue-router'
import ChannelCard from '../dashboard/ChannelCard.vue'
import { channelSummaries } from '../dashboard/progress.ts'
import { useProgress } from '../dashboard/useProgress.ts'
import { TESTIDS } from '../testids.ts'
import ErrorNotice from '../ui/ErrorNotice.vue'

const props = defineProps<{ id: string }>()
const { state, connection, error, retry } = useProgress(toRef(props, 'id'))

const snapshot = computed(() => state.value.snapshot)
const summaries = computed(() => channelSummaries(snapshot.value))

const statusText = computed(() => {
  const snap = snapshot.value
  if (snap === null) return ''
  if (snap.status === 'completed') return 'Completed: every message is final.'
  if (snap.status === 'sending') return 'Sending'
  return `Status: ${snap.status}`
})

const time = new Intl.DateTimeFormat('en', { timeStyle: 'medium' })
const fmtTime = (iso: string) => {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : time.format(d)
}
</script>

<template>
  <section class="stack" :data-testid="TESTIDS.dashboard">
    <div class="card-head">
      <h1>Delivery</h1>
      <RouterLink :to="{ name: 'campaign', params: { id } }">Back to the campaign</RouterLink>
    </div>

    <ErrorNotice
      v-if="connection === 'failed' && error"
      :error="{ code: 'internal', message: error }"
      title="Live status unavailable"
      retry-label="Reconnect"
      @retry="retry"
    />

    <p v-else-if="snapshot === null" class="status" role="status">Connecting to live status…</p>

    <template v-if="snapshot">
      <p :data-testid="TESTIDS.dashboardStatus" aria-live="polite">
        <strong>{{ statusText }}</strong>
        <span v-if="connection === 'reconnecting'" class="muted"> · reconnecting…</span>
        <span v-else-if="!state.ended" class="muted"> · updated {{ fmtTime(snapshot.at) }}</span>
      </p>

      <div class="channels">
        <ChannelCard v-for="sum in summaries" :key="sum.channel" :summary="sum" />
      </div>

      <section class="card" aria-labelledby="errors-heading" :data-testid="TESTIDS.dashboardErrors">
        <h2 id="errors-heading">Recent problems</h2>
        <p v-if="snapshot.recent_errors.length === 0" class="muted">None so far.</p>
        <ul v-else class="errors">
          <li v-for="(e, i) in snapshot.recent_errors" :key="`${e.message_id}-${e.status}-${i}`">
            <span class="tag" :class="e.status">{{ e.status }}</span>
            <span class="muted">{{ e.channel === 'sms' ? 'SMS' : 'Email' }}</span>
            <span>{{ e.error }}</span>
            <span v-if="e.http_status !== null" class="muted tabular">HTTP {{ e.http_status }}</span>
            <time class="muted tabular" :datetime="e.at">{{ fmtTime(e.at) }}</time>
          </li>
        </ul>
      </section>
    </template>
  </section>
</template>

<style scoped>
.channels {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(320px, 1fr));
  gap: var(--space-4);
}
p {
  margin: 0;
}
.errors {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: var(--space-2);
}
.errors li {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2) var(--space-3);
  align-items: baseline;
}
.tag {
  font-size: 0.75rem;
  font-weight: 700;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  padding: 0 var(--space-2);
  border-radius: 4px;
  background: var(--warn-soft);
  color: var(--warn);
}
.tag.failed {
  background: var(--danger-soft);
  color: var(--danger);
}
.tag.dropped {
  background: var(--page);
  color: var(--ink-soft);
}
</style>
