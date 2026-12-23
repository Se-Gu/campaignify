<script setup lang="ts">
// One channel's live delivery counters.
import { computed } from 'vue'
import { TESTIDS } from '../testids.ts'
import { barSegments, type ChannelSummary } from './progress.ts'

const props = defineProps<{ summary: ChannelSummary }>()

const fmt = new Intl.NumberFormat('en')
const rate = new Intl.NumberFormat('en', { maximumFractionDigits: 1 })
const label = computed(() => (props.summary.channel === 'sms' ? 'SMS' : 'Email'))
const percent = computed(() => Math.round(props.summary.fraction * 100))
const segments = computed(() => barSegments(props.summary).filter((seg) => seg.count > 0))
const progressText = computed(
  () => `${fmt.format(props.summary.finished)} of ${fmt.format(props.summary.total)} finished`,
)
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

    <p v-if="summary.total === 0" class="muted empty">
      Nobody in this audience is reachable by {{ label }}, so nothing is sent on this channel.
    </p>

    <template v-else>
      <div
        class="bar"
        role="progressbar"
        :aria-label="`${label} messages finished`"
        aria-valuemin="0"
        aria-valuemax="100"
        :aria-valuenow="percent"
        :aria-valuetext="progressText"
      >
        <span
          v-for="seg in segments"
          :key="seg.key"
          class="seg"
          :class="seg.key"
          :data-segment="seg.key"
          :data-count="seg.count"
          :style="{ width: `${seg.percent}%` }"
        />
      </div>
      <p class="muted tabular small" data-role="progress-text">{{ progressText }}</p>

      <dl class="counters">
        <div>
          <dt>Sent</dt>
          <dd class="tabular ok" :data-testid="TESTIDS.dashboardSent">{{ fmt.format(summary.sent) }}</dd>
        </div>
        <div>
          <dt title="Failed on a try and waiting for the next one">Retrying</dt>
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

      <dl class="counters inflight">
        <div>
          <dt>Queued</dt>
          <dd class="tabular" data-role="queued">{{ fmt.format(summary.queued) }}</dd>
        </div>
        <div>
          <dt title="Picked up by a worker. Includes messages waiting for their turn under the rate limit.">
            In progress
          </dt>
          <dd class="tabular" data-role="in-progress">{{ fmt.format(summary.inProgress) }}</dd>
        </div>
      </dl>
      <p v-if="summary.inProgress > 0" class="muted small">
        In progress includes messages waiting for their turn under the 100 messages per second limit.
      </p>
    </template>
  </section>
</template>

<style scoped>
.bar {
  display: flex;
  height: 8px;
  border-radius: 4px;
  background: var(--accent-soft);
  overflow: hidden;
}
/* No width transition: the bar must always show the current figures. */
.seg {
  display: block;
  height: 100%;
}
.seg.sent {
  background: var(--ok);
}
.seg.skipped {
  background: var(--ink-soft);
}
.seg.failed {
  background: var(--danger);
}
.seg.retrying {
  background: var(--warn);
}
.empty {
  margin: 0;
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
.inflight {
  grid-template-columns: repeat(2, 1fr);
}
.inflight dd {
  font-size: 1.1rem;
  font-weight: 600;
}
.ok {
  color: var(--ok);
}
.bad {
  color: var(--danger);
}
</style>
