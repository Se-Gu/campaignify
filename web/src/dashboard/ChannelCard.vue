<script setup lang="ts">
// One channel's live delivery counters.
import { computed } from 'vue'
import { TESTIDS } from '../testids.ts'
import type { ChannelSummary } from './progress.ts'

const props = defineProps<{ summary: ChannelSummary }>()

const fmt = new Intl.NumberFormat('en')
const rate = new Intl.NumberFormat('en', { maximumFractionDigits: 1 })
const label = computed(() => (props.summary.channel === 'sms' ? 'SMS' : 'Email'))
const percent = computed(() => Math.round(props.summary.fraction * 100))
</script>

<template>
  <section
    class="card"
    :data-testid="TESTIDS.dashboardChannel"
    :data-channel="summary.channel"
    :aria-label="`${label} delivery`"
  >
    <div class="card-head">
      <h2>{{ label }}</h2>
      <span class="muted tabular" :data-testid="TESTIDS.dashboardThroughput">
        {{ rate.format(summary.perSecond) }} msg/s
      </span>
    </div>

    <p v-if="summary.total === 0" class="muted">Nobody in this audience is reachable by {{ label }}.</p>

    <template v-else>
      <div
        class="bar"
        role="progressbar"
        :aria-label="`${label} messages finished`"
        aria-valuemin="0"
        aria-valuemax="100"
        :aria-valuenow="percent"
      >
        <span class="bar-fill" :style="{ width: `${percent}%` }" />
      </div>
      <p class="muted tabular small">
        {{ fmt.format(summary.finished) }} of {{ fmt.format(summary.total) }} finished ·
        {{ fmt.format(summary.pending) }} waiting
      </p>

      <dl class="counters">
        <div>
          <dt>Sent</dt>
          <dd class="tabular ok" :data-testid="TESTIDS.dashboardSent">{{ fmt.format(summary.sent) }}</dd>
        </div>
        <div>
          <dt>Retrying</dt>
          <dd class="tabular" :data-testid="TESTIDS.dashboardRetrying">
            {{ fmt.format(summary.retrying) }}
          </dd>
        </div>
        <div>
          <dt>Failed</dt>
          <dd class="tabular" :class="{ bad: summary.failed > 0 }" :data-testid="TESTIDS.dashboardFailed">
            {{ fmt.format(summary.failed) }}
          </dd>
        </div>
        <div>
          <dt title="Dropped before sending, e.g. because consent was withdrawn">Skipped</dt>
          <dd class="tabular" :data-testid="TESTIDS.dashboardDropped">{{ fmt.format(summary.skipped) }}</dd>
        </div>
      </dl>
    </template>
  </section>
</template>

<style scoped>
.bar {
  height: 8px;
  border-radius: 4px;
  background: var(--accent-soft);
  overflow: hidden;
}
.bar-fill {
  display: block;
  height: 100%;
  background: var(--accent);
  transition: width 0.4s ease;
}
@media (prefers-reduced-motion: reduce) {
  .bar-fill {
    transition: none;
  }
}
.small {
  margin: 0;
  font-size: 0.85rem;
}
.counters {
  margin: 0;
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: var(--space-3);
}
.counters dt {
  font-size: 0.85rem;
  color: var(--ink-soft);
}
.counters dd {
  margin: 0;
  font-size: 1.4rem;
  font-weight: 700;
}
.ok {
  color: var(--ok);
}
.bad {
  color: var(--danger);
}
</style>
